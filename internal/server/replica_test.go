//go:build unix

package server

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// retry is the ReconnectInterval of the replicas of these tests.
const retry = 10 * time.Millisecond

// startPrimary opens a primary that serves clients and replicas, on dir.
func startPrimary(t *testing.T, dir, replicationAddr string) (*Server, func()) {
	t.Helper()
	s, err := New(Config{DataDir: dir, ReplicationAddr: replicationAddr}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	stop := serving(t, s)
	return s, func() { stop(); _ = s.Close() }
}

// startReplica opens a replica of the primary at addr that serves clients, on dir.
func startReplica(t *testing.T, dir, addr string, interval time.Duration) (*Server, func()) {
	t.Helper()
	s, err := New(Config{DataDir: dir, ReplicaOf: addr, ReconnectInterval: retry, CheckpointInterval: interval}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	stop := serving(t, s)
	return s, func() { stop(); _ = s.Close() }
}

// primaryWithUsers is a primary that serves replicas, with a table of three rows.
func primaryWithUsers(t *testing.T) (*Server, string) {
	t.Helper()
	s, stop := startPrimary(t, t.TempDir(), "127.0.0.1:0")
	t.Cleanup(stop)
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol')")
	return s, s.ReplicationAddr()
}

// sameAnswer waits until the replica answers query as the primary does.
func sameAnswer(t *testing.T, primary, replica *Server, query string) {
	t.Helper()
	deadline := time.Now().Add(patience)
	for {
		want := primary.execute(query)
		got := replica.execute(query)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%q on the replica:\n%s\nwant (the primary):\n%s", query, got, want)
		}
		time.Sleep(time.Millisecond)
	}
}

// caughtUp waits until the replica has the whole durable log of the primary.
func caughtUp(t *testing.T, primary, replica *Server) {
	t.Helper()
	waitUntil(t, "the replica is behind the primary", func() bool {
		return replica.log.FlushedLSN() == primary.log.FlushedLSN()
	})
}

func logOf(t *testing.T, s *Server) []wal.Record {
	t.Helper()
	r, err := s.log.NewReader(wal.FirstLSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	var recs []wal.Record
	for r.Next() {
		recs = append(recs, r.Record())
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	return recs
}

func sameLog(t *testing.T, primary, replica *Server) {
	t.Helper()
	want, got := logOf(t, primary), logOf(t, replica)
	if len(got) != len(want) {
		t.Fatalf("the replica has %d records, the primary %d", len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.LSN != w.LSN || g.Type != w.Type || g.TxID != w.TxID || g.PrevLSN != w.PrevLSN || string(g.Data) != string(w.Data) {
			t.Fatalf("record %d of the replica is %+v, the primary's is %+v", i, g, w)
		}
	}
}

// TestReplicaFollowsThePrimary : what the primary does, in the order it does it,
// is what a SELECT on the replica sees; and its log is the primary's.
func TestReplicaFollowsThePrimary(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	replica, stop := startReplica(t, t.TempDir(), addr, 0)
	t.Cleanup(stop)

	const query = "SELECT * FROM users ORDER BY id"
	sameAnswer(t, primary, replica, query)

	run(t, primary, "INSERT INTO users VALUES (4, 'dave'), (5, 'erin')")
	run(t, primary, "UPDATE users SET name = 'zed' WHERE id = 1")
	run(t, primary, "DELETE FROM users WHERE id = 2")
	run(t, primary, "CREATE TABLE tags (id INT)") // a table that appears after the replica started
	run(t, primary, "INSERT INTO tags VALUES (7)")
	sameAnswer(t, primary, replica, query)
	sameAnswer(t, primary, replica, "SELECT * FROM tags")

	caughtUp(t, primary, replica)
	sameLog(t, primary, replica)
}

// TestReplicaIsReadOnly : nothing but a SELECT, and a refusal changes nothing.
func TestReplicaIsReadOnly(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	replica, stop := startReplica(t, t.TempDir(), addr, 0)
	t.Cleanup(stop)
	sameAnswer(t, primary, replica, "SELECT * FROM users ORDER BY id")
	caughtUp(t, primary, replica)
	end := replica.log.EndLSN()

	for _, query := range []string{
		"INSERT INTO users VALUES (9, 'x')",
		"UPDATE users SET name = 'x'",
		"DELETE FROM users",
		"CREATE TABLE t (a INT)",
	} {
		got := replica.execute(query)
		if !strings.HasPrefix(got, "ERROR") || !strings.Contains(got, "read-only") {
			t.Errorf("%q on a replica = %q, want a read-only error", query, got)
		}
	}
	if got := replica.log.EndLSN(); got != end {
		t.Errorf("the log of the replica grew from %d to %d", end, got)
	}
	if n := rows(t, replica, "SELECT * FROM users"); n != 3 {
		t.Errorf("users has %d rows on the replica, want 3", n)
	}
}

// TestReplicaTakesNoCheckpoint : the checkpoints of a replica would write in its
// log, which is the primary's.
func TestReplicaTakesNoCheckpoint(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	dir := t.TempDir()
	replica, stop := startReplica(t, dir, addr, tick)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)
	time.Sleep(settle)
	if lsn := controlLSN(t, dir); lsn != wal.InvalidLSN {
		t.Errorf("a replica took a checkpoint (control LSN %d)", lsn)
	}
	sameLog(t, primary, replica)
}

// TestReplicaRestarts : the replica stops, the primary goes on, the replica
// starts again on the same files and catches up: no row twice, no row missing.
func TestReplicaRestarts(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	dir := t.TempDir()
	replica, stop := startReplica(t, dir, addr, 0)
	sameAnswer(t, primary, replica, "SELECT * FROM users ORDER BY id")
	stop()

	run(t, primary, "INSERT INTO users VALUES (4, 'dave'), (5, 'erin')")
	replica, stop = startReplica(t, dir, addr, 0)
	t.Cleanup(stop)
	sameAnswer(t, primary, replica, "SELECT * FROM users ORDER BY id")
	caughtUp(t, primary, replica)
	sameLog(t, primary, replica)
}

// TestReplicaWaitsForItsPrimary : a replica whose primary is not there yet serves
// (empty), connects as soon as the primary is, and stops without waiting for it.
func TestReplicaWaitsForItsPrimary(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nobody is there

	replica, stop := startReplica(t, t.TempDir(), addr, 0)
	t.Cleanup(stop)
	if got := replica.execute("SELECT * FROM users"); !strings.HasPrefix(got, "ERROR") {
		t.Errorf("SELECT on an empty replica = %q, want an error (no such table)", got)
	}
	time.Sleep(3 * retry) // a few failed attempts

	primary, stopPrimary := startPrimary(t, t.TempDir(), addr)
	t.Cleanup(stopPrimary)
	run(t, primary, "CREATE TABLE users (id INT, name TEXT)")
	run(t, primary, "INSERT INTO users VALUES (1, 'alice')")
	sameAnswer(t, primary, replica, "SELECT * FROM users")
}

// TestPromote : the replica becomes a primary. What the primary had not finished
// is undone, the replica writes, it follows nothing any more, and what it holds
// survives a crash.
func TestPromote(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	startLoserOf(t, primary, false) // a transaction that never ends
	if err := primary.log.Flush(primary.log.EndLSN()); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	replica, stop := startReplica(t, dir, addr, 0)
	caughtUp(t, primary, replica)
	waitUntil(t, "the replica did not apply the log", func() bool {
		// the loser's rows are there once the log is applied: history is repeated
		got := replica.execute("SELECT * FROM users")
		return !strings.HasPrefix(got, "ERROR") && !strings.Contains(got, "(3 rows)")
	})

	if got := replica.execute("PROMOTE"); got != "PROMOTED" {
		t.Fatalf("PROMOTE = %q, want PROMOTED", got)
	}
	if n := rows(t, replica, "SELECT * FROM users"); n != 3 {
		t.Errorf("users has %d rows after the promotion, want 3 (the transaction is undone)", n)
	}
	run(t, replica, "INSERT INTO users VALUES (4, 'dave')")
	if n := rows(t, replica, "SELECT * FROM users"); n != 4 {
		t.Errorf("users has %d rows after an insert, want 4", n)
	}

	run(t, primary, "INSERT INTO users VALUES (9, 'late')") // the replica follows nothing now
	time.Sleep(settle)
	if n := rows(t, replica, "SELECT * FROM users"); n != 4 {
		t.Errorf("users has %d rows, want 4: the promoted server still follows the old primary", n)
	}

	stop()
	if n := rows(t, crash(t, dir), "SELECT * FROM users"); n != 4 {
		t.Errorf("users has %d rows after a restart of the promoted server, want 4", n)
	}
}

// TestPromoteRefused : only a replica can be promoted, and only once.
func TestPromoteRefused(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	if err := primary.Promote(); !errors.Is(err, ErrNotReplica) {
		t.Errorf("Promote on a primary = %v, want ErrNotReplica", err)
	}
	if got := primary.execute("PROMOTE"); !strings.HasPrefix(got, "ERROR") {
		t.Errorf("PROMOTE on a primary = %q, want an error", got)
	}
	replica, stop := startReplica(t, t.TempDir(), addr, 0)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)
	if err := replica.Promote(); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	if err := replica.Promote(); !errors.Is(err, ErrNotReplica) {
		t.Errorf("a second Promote = %v, want ErrNotReplica", err)
	}
}

// TestPromotedServerFollowsNothing : with nothing to undo, the log of the promoted
// server is still the primary's, so a loop that kept following would append what
// the old primary writes next, and the rows would appear.
func TestPromotedServerFollowsNothing(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	replica, stop := startReplica(t, t.TempDir(), addr, 0)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)
	if err := replica.Promote(); err != nil {
		t.Fatal(err)
	}
	run(t, primary, "INSERT INTO users VALUES (9, 'late')")
	time.Sleep(settle)
	if n := rows(t, replica, "SELECT * FROM users"); n != 3 {
		t.Errorf("users has %d rows on the promoted server, want 3: it still follows", n)
	}
}

// TestReplicaReadsWhileItApplies : the statements of a replica and the replay
// share the pages, and the lock keeps them apart (run with -race).
func TestReplicaReadsWhileItApplies(t *testing.T) {
	const inserts = 150
	primary, addr := primaryWithUsers(t)
	replica, stop := startReplica(t, t.TempDir(), addr, 0)
	t.Cleanup(stop)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < inserts; i++ {
			primary.execute(fmt.Sprintf("INSERT INTO users VALUES (%d, 'u%d')", 100+i, i))
		}
	}()
	for {
		select {
		case <-done:
			sameAnswer(t, primary, replica, "SELECT * FROM users ORDER BY id")
			return
		default:
			replica.execute("SELECT * FROM users")
		}
	}
}
