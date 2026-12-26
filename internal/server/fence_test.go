//go:build unix

package server

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// TestFencedServerRefusesWritesAndKeepsReading : nothing is written, nothing moves
// in the log, and what was there can still be read.
func TestFencedServerRefusesWritesAndKeepsReading(t *testing.T) {
	primary, _ := primaryWithUsers(t)
	if err := primary.Fence(); err != nil {
		t.Fatalf("Fence: %v", err)
	}
	end := primary.log.EndLSN()

	for _, query := range []string{
		"INSERT INTO users VALUES (9, 'x')",
		"UPDATE users SET name = 'x'",
		"DELETE FROM users",
		"CREATE TABLE t (a INT)",
	} {
		if got := primary.execute(query); !strings.HasPrefix(got, "ERROR") || !strings.Contains(got, "fenced") {
			t.Errorf("%q on a fenced server = %q, want a fenced error", query, got)
		}
	}
	if n := rows(t, primary, "SELECT * FROM users"); n != 3 {
		t.Errorf("users has %d rows, want 3: a refused statement changed something", n)
	}
	if got := primary.log.EndLSN(); got != end {
		t.Errorf("the log of a fenced server moved from %d to %d", end, got)
	}
}

// TestFenceSaysSoInTheStatus : a primary that is suspended, not demoted.
func TestFenceSaysSoInTheStatus(t *testing.T) {
	primary, _ := primaryWithUsers(t)
	if got := primary.Status(); got.Fenced {
		t.Fatalf("Status before Fence = %+v, want fenced false", got)
	}
	if err := primary.Fence(); err != nil {
		t.Fatal(err)
	}
	if got := primary.Status(); got.Role != RolePrimary || !got.Fenced {
		t.Errorf("Status = %+v, want a primary that is fenced", got)
	}
}

// TestFenceIsIdempotent : the operator asks again at every pass.
func TestFenceIsIdempotent(t *testing.T) {
	primary, _ := primaryWithUsers(t)
	for range 3 {
		if err := primary.Fence(); err != nil {
			t.Fatalf("Fence: %v", err)
		}
	}
	if got := primary.Status(); !got.Fenced {
		t.Errorf("Status = %+v, want fenced", got)
	}
}

// TestFenceWaitsForTheStatementThatRuns : a statement holds s.mu from its first
// line to its last. Fence must not return before it is over, or a write could
// still reach the log after the operator was told that the server is fenced.
func TestFenceWaitsForTheStatementThatRuns(t *testing.T) {
	primary, _ := primaryWithUsers(t)
	primary.mu.Lock() // a statement that runs
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = primary.Fence()
	}()

	select {
	case <-done:
		primary.mu.Unlock()
		t.Fatal("Fence returned while a statement was running")
	case <-time.After(settle):
	}
	primary.mu.Unlock()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatal("Fence did not return once the statement was over")
	}
}

// TestFenceStopsAServerThatWrites : when Fence returns, the statement that was
// running is over and no other starts, so the log does not move any more. A Fence
// that did not wait for the statements would let one commit after it returned
// (run with -race).
func TestFenceStopsAServerThatWrites(t *testing.T) {
	primary, _ := primaryWithUsers(t)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				primary.execute(fmt.Sprintf("INSERT INTO users VALUES (%d, 'u%d')", 100+i, i))
			}
		}
	}()
	waitUntil(t, "the writer did not write", func() bool { return primary.log.EndLSN() > 100 })

	if err := primary.Fence(); err != nil {
		t.Fatal(err)
	}
	end := primary.log.EndLSN()
	if flushed := primary.log.FlushedLSN(); flushed != end {
		t.Errorf("the log is durable up to %d, it ends at %d: a statement was still running when Fence returned", flushed, end)
	}
	time.Sleep(settle)
	close(stop)
	wg.Wait()

	if got := primary.log.EndLSN(); got != end {
		t.Errorf("the log moved from %d to %d after Fence returned", end, got)
	}
}

// TestFencedServerTakesNoCheckpoint : a checkpoint writes in the log. Not the
// automatic ones, not the one that is asked for.
func TestFencedServerTakesNoCheckpoint(t *testing.T) {
	const interval = 20 * tick // the first tick comes long after Fence
	dir := t.TempDir()
	logs := &syncBuffer{}
	s, err := New(Config{DataDir: dir, CheckpointInterval: interval}, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	serving(t, s)
	run(t, s, "CREATE TABLE users (id INT)") // the log grew: the first tick would take one
	if err := s.Fence(); err != nil {
		t.Fatal(err)
	}

	time.Sleep(2 * interval)
	if lsn := controlLSN(t, dir); lsn != wal.InvalidLSN {
		t.Errorf("a fenced server took a checkpoint (control LSN %d)", lsn)
	}
	if got := logs.String(); strings.Contains(got, "checkpoint failed") {
		t.Errorf("the loop of the checkpoints tried one on a fenced server:\n%s", got)
	}
	if err := s.Checkpoint(); !errors.Is(err, ErrFenced) {
		t.Errorf("Checkpoint on a fenced server = %v, want ErrFenced", err)
	}
}

// TestFencedServerCannotBePromoted : a replica that was fenced stays a replica, and
// the refusal comes before anything is stopped: it still follows its primary.
func TestFencedServerCannotBePromoted(t *testing.T) {
	primary, addr := primaryWithUsers(t)
	replica, stop := startNode(t, Config{ReplicaOf: addr}, nil)
	t.Cleanup(stop)
	caughtUp(t, primary, replica)

	if err := replica.Fence(); err != nil {
		t.Fatalf("Fence on a replica: %v", err)
	}
	if err := replica.Promote(); !errors.Is(err, ErrFenced) {
		t.Errorf("Promote on a fenced replica = %v, want ErrFenced", err)
	}
	if got := replica.Status(); got.Role != RoleReplica || !got.Fenced {
		t.Errorf("Status = %+v, want a replica that is fenced", got)
	}
	run(t, primary, "INSERT INTO users VALUES (4, 'dave')")
	sameAnswer(t, primary, replica, "SELECT * FROM users ORDER BY id")
	if err := primary.Promote(); !errors.Is(err, ErrNotReplica) {
		t.Errorf("Promote on a primary = %v, want ErrNotReplica", err)
	}
}

// TestFenceOfTheOldPrimaryBeforeAFailover : the story that Fence is for. The old
// primary is fenced, a replica is promoted, and only the new primary writes.
func TestFenceOfTheOldPrimaryBeforeAFailover(t *testing.T) {
	f := newFailover(t) // the promotion is done by the helper: fence the old one now
	if err := f.oldPrimary.Fence(); err != nil {
		t.Fatal(err)
	}

	if got := f.oldPrimary.execute("INSERT INTO users VALUES (9, 'late')"); !strings.Contains(got, "fenced") {
		t.Errorf("the old primary answered %q, want a fenced error", got)
	}
	run(t, f.promoted, "INSERT INTO users VALUES (4, 'dave')")
	if n := rows(t, f.promoted, "SELECT * FROM users"); n != 4 {
		t.Errorf("the new primary has %d rows, want 4", n)
	}
	if n := rows(t, f.oldPrimary, "SELECT * FROM users"); n != 3 {
		t.Errorf("the old primary has %d rows, want 3", n)
	}
}

// TestFenceDoesNotSurviveARestart : the way back is a restart: a fresh server is
// not fenced.
func TestFenceDoesNotSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	run(t, s, "CREATE TABLE users (id INT)")
	if err := s.Fence(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	again := open(t, dir)
	if got := again.Status(); got.Fenced {
		t.Errorf("Status after a restart = %+v, want not fenced", got)
	}
	run(t, again, "INSERT INTO users VALUES (1)")
}
