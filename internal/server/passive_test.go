//go:build unix

package server

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// syncBuffer is a log destination that the goroutines of a server can write to
// while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startPassive opens a passive server that serves clients, on dir, and writes its
// log in logs.
func startPassive(t *testing.T, dir string, logs *syncBuffer) (*Server, func()) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(logs, nil))
	s, err := New(Config{DataDir: dir, Passive: true, ReconnectInterval: retry}, logger)
	if err != nil {
		t.Fatal(err)
	}
	stop := serving(t, s)
	return s, func() { stop(); _ = s.Close() }
}

// crashedPrimaryWithUsers leaves in dir the files of a primary that was killed:
// the log has a table of three rows and a transaction that never ended (it added
// two rows and deleted one), the data file knows nothing of it. It returns dir and
// the end of the log.
func crashedPrimaryWithUsers(t *testing.T) (string, wal.LSN) {
	t.Helper()
	dir := t.TempDir()
	s := crash(t, dir)
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol')")
	startLoserOf(t, s, false)
	if err := s.log.Flush(s.log.EndLSN()); err != nil {
		t.Fatal(err)
	}
	return dir, s.log.EndLSN()
}

// historyIsRepeated waits until the server has applied the whole log: the rows of
// the transaction that never ended are there too (3 rows, 2 added, 1 deleted).
func historyIsRepeated(t *testing.T, s *Server) {
	t.Helper()
	waitUntil(t, "the passive server did not apply its log", func() bool {
		return strings.Contains(s.execute("SELECT * FROM users"), "(4 rows)")
	})
}

// TestPassiveServerIsAReplicaThatFollowsNobody : what an operator reads in its
// status, and what a client can do: read, and nothing else.
func TestPassiveServerIsAReplicaThatFollowsNobody(t *testing.T) {
	passive, stop := startPassive(t, t.TempDir(), &syncBuffer{})
	t.Cleanup(stop)

	got := passive.Status()
	want := Status{Role: RoleReplica, FlushedLSN: uint64(passive.log.FlushedLSN())}
	if got != want {
		t.Errorf("Status = %+v, want %+v: a replica that follows nobody", got, want)
	}
	for _, query := range []string{"CREATE TABLE t (a INT)", "INSERT INTO t VALUES (1)"} {
		if got := passive.execute(query); !strings.Contains(got, "read-only") {
			t.Errorf("%q on a passive server = %q, want a read-only error", query, got)
		}
	}
}

// TestPassiveServerDoesNotLookForAPrimary : with no address to follow, a loop that
// connects again every ReconnectInterval would fail and log, again and again.
func TestPassiveServerDoesNotLookForAPrimary(t *testing.T) {
	logs := &syncBuffer{}
	_, stop := startPassive(t, t.TempDir(), logs)
	t.Cleanup(stop)

	time.Sleep(5 * retry) // several reconnection attempts, if it made any
	if got := logs.String(); strings.Contains(got, "connection to the primary") {
		t.Errorf("a passive server tried to reach a primary:\n%s", got)
	}
}

// TestPassiveWithAPrimaryToFollowStillFollowsIt : Passive adds nothing to ReplicaOf.
// A server with both (MONEDB_PASSIVE left in the environment of a replica) must not
// lose its primary silently.
func TestPassiveWithAPrimaryToFollowStillFollowsIt(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	s, err := New(Config{DataDir: t.TempDir(), ReplicaOf: addr, Passive: true, ReconnectInterval: retry}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	stop := serving(t, s)
	t.Cleanup(func() { stop(); _ = s.Close() })

	sameAnswer(t, primary, s, "SELECT * FROM users ORDER BY id")
	if got := s.Status().Following; got != addr {
		t.Errorf("Following = %q, want %q", got, addr)
	}
}

// TestPassiveServerAppliesItsLogAndWritesNothingInIt : a server that was a primary
// and was killed starts again as a passive one. Its pages are behind its log, and
// the log is all it has: it applies it, as a replica that restarts does. It does
// not recover: the undo of the transaction that never ended would write in the
// log, which only the primary that is chosen may do.
func TestPassiveServerAppliesItsLogAndWritesNothingInIt(t *testing.T) {
	dir, end := crashedPrimaryWithUsers(t)
	passive, stop := startPassive(t, dir, &syncBuffer{})
	t.Cleanup(stop)

	historyIsRepeated(t, passive)
	if got := passive.log.EndLSN(); got != end {
		t.Errorf("the log ends at %d, was %d: a passive server must not write in it", got, end)
	}
}

// TestPassiveServerCanBePromoted : the order that an operator gives to the server
// it chooses. The transaction that never ended is undone, the server writes, and
// it survives a crash.
func TestPassiveServerCanBePromoted(t *testing.T) {
	dir, _ := crashedPrimaryWithUsers(t)
	passive, stop := startPassive(t, dir, &syncBuffer{})
	historyIsRepeated(t, passive)

	if err := passive.Promote(); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	if got := passive.Status(); got.Role != RolePrimary || got.Following != "" {
		t.Errorf("Status after Promote = %+v, want a primary", got)
	}
	if n := rows(t, passive, "SELECT * FROM users"); n != 3 {
		t.Errorf("users has %d rows after the promotion, want 3 (the transaction is undone)", n)
	}
	run(t, passive, "INSERT INTO users VALUES (4, 'dave')")
	if n := rows(t, passive, "SELECT * FROM users"); n != 4 {
		t.Errorf("users has %d rows after an insert, want 4", n)
	}

	stop()
	if n := rows(t, crash(t, dir), "SELECT * FROM users"); n != 4 {
		t.Errorf("users has %d rows after a restart, want 4", n)
	}
}
