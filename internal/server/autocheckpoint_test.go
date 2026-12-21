//go:build unix

package server

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

const (
	// tick is the interval of the automatic checkpoints in these tests.
	tick = 10 * time.Millisecond
	// settle is how long the tests watch that nothing happens: several ticks.
	settle = 15 * tick
	// patience is how long they wait for something that must happen.
	patience = 5 * time.Second
)

// serving starts s.Serve on a free port and returns the function that cancels it
// and waits for Serve to return: it fails the test if Serve does not return, or
// returns an error.
func serving(t *testing.T, s *Server) (stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Serve = %v, want nil", err)
				}
			case <-time.After(patience):
				t.Error("Serve did not return after the cancellation")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

// withInterval opens a server on dir that takes a checkpoint every tick.
func withInterval(t *testing.T, dir string, interval time.Duration) *Server {
	t.Helper()
	s, err := New(Config{DataDir: dir, CheckpointInterval: interval}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(patience)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestAutoCheckpoint : while it serves, the server takes checkpoints by itself;
// they delete nothing; and what they wrote is what a restart recovers.
func TestAutoCheckpoint(t *testing.T) {
	dir := t.TempDir()
	s := withInterval(t, dir, tick)
	stop := serving(t, s)
	run(t, s, "CREATE TABLE users (id INT, name TEXT)")
	run(t, s, "INSERT INTO users VALUES (1, 'alice'), (2, 'bob')")

	waitUntil(t, "no checkpoint was taken", func() bool {
		return controlLSN(t, dir) != wal.InvalidLSN
	})
	stop()

	segment := filepath.Join(dir, walDirName, "0000000000000000.wal")
	if _, err := os.Stat(segment); err != nil {
		t.Errorf("the first segment of the log is gone: %v", err)
	}
	if n := rows(t, crash(t, dir), "SELECT * FROM users"); n != 2 {
		t.Errorf("users has %d rows after the restart, want 2", n)
	}
}

// TestAutoCheckpointIsOffByDefault : without an interval, only Checkpoint takes one.
func TestAutoCheckpointIsOffByDefault(t *testing.T) {
	dir := t.TempDir()
	s := withInterval(t, dir, 0)
	serving(t, s)
	run(t, s, "CREATE TABLE users (id INT)")
	time.Sleep(settle)
	if lsn := controlLSN(t, dir); lsn != wal.InvalidLSN {
		t.Errorf("a checkpoint was taken (control LSN %d) with no interval", lsn)
	}
}

// TestAutoCheckpointSkipsAnIdleServer : once the log was checkpointed and nobody
// writes, the log does not grow, whatever the number of ticks.
func TestAutoCheckpointSkipsAnIdleServer(t *testing.T) {
	dir := t.TempDir()
	s := withInterval(t, dir, tick)
	serving(t, s)
	run(t, s, "CREATE TABLE users (id INT)")
	waitUntil(t, "no checkpoint was taken", func() bool {
		return controlLSN(t, dir) != wal.InvalidLSN
	})
	time.Sleep(3 * tick) // lets a checkpoint that was already running end
	end := s.log.EndLSN()
	time.Sleep(settle)
	if got := s.log.EndLSN(); got != end {
		t.Errorf("the log grew from %d to %d while the server was idle", end, got)
	}
}

// TestAutoCheckpointTakesTheNextOne : after an idle period, a new write is
// followed by a new checkpoint.
func TestAutoCheckpointTakesTheNextOne(t *testing.T) {
	dir := t.TempDir()
	s := withInterval(t, dir, tick)
	serving(t, s)
	run(t, s, "CREATE TABLE users (id INT)")
	waitUntil(t, "no checkpoint was taken", func() bool {
		return controlLSN(t, dir) != wal.InvalidLSN
	})
	time.Sleep(settle)
	first := controlLSN(t, dir)
	run(t, s, "INSERT INTO users VALUES (1)")
	waitUntil(t, "no checkpoint after the insert", func() bool {
		return controlLSN(t, dir) > first
	})
}

// TestAutoCheckpointStopsWithServe : once Serve returned, no checkpoint starts.
func TestAutoCheckpointStopsWithServe(t *testing.T) {
	dir := t.TempDir()
	s := withInterval(t, dir, tick)
	stop := serving(t, s)
	run(t, s, "CREATE TABLE users (id INT)")
	waitUntil(t, "no checkpoint was taken", func() bool {
		return controlLSN(t, dir) != wal.InvalidLSN
	})
	stop()

	last := controlLSN(t, dir)
	run(t, s, "INSERT INTO users VALUES (1)") // the log grows: a loop still alive would act
	time.Sleep(settle)
	if got := controlLSN(t, dir); got != last {
		t.Errorf("a checkpoint was taken after Serve returned (control LSN %d, was %d)", got, last)
	}
}

// TestAutoCheckpointWithConcurrentStatements : the statements and the checkpoints
// share the server without losing a row (run with -race).
func TestAutoCheckpointWithConcurrentStatements(t *testing.T) {
	const (
		clients   = 4
		perClient = 25
	)
	dir := t.TempDir()
	s := withInterval(t, dir, time.Millisecond)
	stop := serving(t, s)
	run(t, s, "CREATE TABLE users (id INT)")

	var wg sync.WaitGroup
	for c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range perClient {
				run(t, s, fmt.Sprintf("INSERT INTO users VALUES (%d)", c*perClient+i))
			}
		}()
	}
	wg.Wait()
	stop()

	if lsn := controlLSN(t, dir); lsn == wal.InvalidLSN {
		t.Error("no checkpoint was taken")
	}
	if n := rows(t, crash(t, dir), "SELECT * FROM users"); n != clients*perClient {
		t.Errorf("users has %d rows after the restart, want %d", n, clients*perClient)
	}
}
