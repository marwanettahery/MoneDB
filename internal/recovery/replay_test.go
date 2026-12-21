package recovery

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

const (
	// quiet is how long a test watches that nothing happens.
	quiet = 50 * time.Millisecond
	// patience is how long it waits for something that must happen.
	patience = 5 * time.Second
)

// replayer is a Replay running on the log and the pool of e, with the lock that a
// reader of the pages takes.
type replayer struct {
	e      *env
	mu     *sync.Mutex
	cancel context.CancelFunc
	done   chan error
}

func startReplay(t *testing.T, e *env, from wal.LSN) *replayer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &replayer{e: e, mu: &sync.Mutex{}, cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- Replay(ctx, e.log, e.pool, from, r.mu) }()
	t.Cleanup(cancel)
	return r
}

// page returns the live tuples of page id, read under the lock; false if the file
// does not have the page yet.
func (r *replayer) page(id page.ID) (map[uint16]string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pageLocked(id)
}

func (r *replayer) pageLocked(id page.ID) (map[uint16]string, bool) {
	if r.e.dm.NumPages() <= id {
		return nil, false
	}
	got, _ := r.e.tuples(id)
	return got, true
}

func sameTuples(a, b map[uint16]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// waitPage waits until page id has exactly the tuples want.
func (r *replayer) waitPage(t *testing.T, id page.ID, want map[uint16]string) {
	t.Helper()
	deadline := time.Now().Add(patience)
	for {
		got, ok := r.page(id)
		if ok && sameTuples(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("page %d = %v (present: %v), want %v", id, got, ok, want)
		}
		time.Sleep(time.Millisecond)
	}
}

// staysPage fails if page id is not, for a while, exactly as want (absent if want
// is nil).
func (r *replayer) staysPage(t *testing.T, what string, id page.ID, want map[uint16]string) {
	t.Helper()
	time.Sleep(quiet)
	got, ok := r.page(id)
	if want == nil && ok || want != nil && (!ok || !sameTuples(got, want)) {
		t.Fatalf("%s: page %d = %v (present: %v), want %v", what, id, got, ok, want)
	}
}

// result waits for Replay to return.
func (r *replayer) result(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(patience):
		t.Fatal("Replay did not return")
		return nil
	}
}

func createTable(e *env, tx uint64) wal.LSN {
	return e.append(tx, wal.InvalidLSN, wal.CreateTable{RelID: 1, FirstPage: 1, Name: "t", Columns: []wal.Column{{Name: "a", Type: 1}}})
}

// TestReplayAppliesTheDurableLog : what the log holds is applied, in order.
func TestReplayAppliesTheDurableLog(t *testing.T) {
	e := newEnv(t)
	c := createTable(e, 1)
	a := e.append(1, c, ins(1, 1, 0, "a"))
	b := e.append(1, a, ins(1, 1, 1, "b"))
	d := e.append(1, b, del(1, 1, 0, "a"))
	e.append(1, d, wal.Commit{})
	e.flush()
	r := startReplay(t, e, wal.FirstLSN)
	r.waitPage(t, 1, map[uint16]string{1: "b"})
}

// TestReplayFollowsTheLog : the records that arrive later are applied, but only
// when they are durable.
func TestReplayFollowsTheLog(t *testing.T) {
	e := newEnv(t)
	r := startReplay(t, e, wal.FirstLSN)
	r.staysPage(t, "an empty log", 1, nil)

	c := createTable(e, 1)
	a := e.append(1, c, ins(1, 1, 0, "a"))
	e.flush()
	r.waitPage(t, 1, map[uint16]string{0: "a"})

	b := e.append(1, a, ins(1, 1, 1, "b")) // appended, not durable
	r.staysPage(t, "a record that is not durable", 1, map[uint16]string{0: "a"})
	e.flush()
	r.waitPage(t, 1, map[uint16]string{0: "a", 1: "b"})

	e.append(1, b, ins(1, 1, 2, "c"))
	e.flush()
	r.waitPage(t, 1, map[uint16]string{0: "a", 1: "b", 2: "c"})
}

// TestReplayFromTheMiddle : the records before from are not applied.
func TestReplayFromTheMiddle(t *testing.T) {
	e := newEnv(t)
	c := createTable(e, 1)
	e.append(1, c, ins(1, 1, 0, "before"))
	d := e.append(2, wal.InvalidLSN, wal.CreateTable{RelID: 2, FirstPage: 3, Name: "u", Columns: []wal.Column{{Name: "a", Type: 1}}})
	e.append(2, d, ins(2, 3, 0, "after"))
	e.flush()
	r := startReplay(t, e, d)
	r.waitPage(t, 3, map[uint16]string{0: "after"})
	r.staysPage(t, "before from", 1, map[uint16]string{}) // the file grew up to page 3: page 1 is there, empty
}

// TestReplayTwiceChangesNothing : a second Replay over what the first applied
// finds every record already in the pages.
func TestReplayTwiceChangesNothing(t *testing.T) {
	e := newEnv(t)
	c := createTable(e, 1)
	a := e.append(1, c, ins(1, 1, 0, "a"))
	e.append(1, a, ins(1, 1, 1, "b"))
	e.flush()
	first := startReplay(t, e, wal.FirstLSN)
	first.waitPage(t, 1, map[uint16]string{0: "a", 1: "b"})
	first.cancel()
	if err := first.result(t); err != nil {
		t.Fatal(err)
	}

	second := startReplay(t, e, wal.FirstLSN)
	second.staysPage(t, "a second Replay", 1, map[uint16]string{0: "a", 1: "b"})
	second.cancel()
	if err := second.result(t); err != nil {
		t.Errorf("the second Replay = %v, want nil", err)
	}
}

// TestReplayUndoesNothingAndWritesNothing : a transaction that never ends is
// applied as the primary wrote it, and the log does not grow.
func TestReplayUndoesNothingAndWritesNothing(t *testing.T) {
	e := newEnv(t)
	c := createTable(e, 1)
	e.append(1, c, ins(1, 1, 0, "loser")) // no Commit, no Abort
	e.flush()
	end := e.log.EndLSN()
	r := startReplay(t, e, wal.FirstLSN)
	r.waitPage(t, 1, map[uint16]string{0: "loser"})
	r.staysPage(t, "a loser", 1, map[uint16]string{0: "loser"})
	if got := e.log.EndLSN(); got != end {
		t.Errorf("the log grew from %d to %d", end, got)
	}
}

// TestReplayDoesNotHoldTheLockWhileItWaits : the readers of the pages run while
// nothing arrives, and Replay waits for the lock that a reader holds before it
// changes a page.
func TestReplayDoesNotHoldTheLockWhileItWaits(t *testing.T) {
	e := newEnv(t)
	r := startReplay(t, e, wal.FirstLSN)
	time.Sleep(quiet) // Replay waits for the log

	locked := make(chan struct{})
	go func() { r.mu.Lock(); close(locked) }()
	select {
	case <-locked:
	case <-time.After(patience):
		t.Fatal("Replay holds the lock while it waits for the log")
	}
	// the reader holds it now: a record arrives, and must not be applied
	c := createTable(e, 1)
	e.append(1, c, ins(1, 1, 0, "a"))
	e.flush()
	time.Sleep(quiet)
	if e.dm.NumPages() != 0 {
		t.Error("Replay changed the pages while a reader held the lock")
	}
	r.mu.Unlock()
	r.waitPage(t, 1, map[uint16]string{0: "a"})
}

// TestReplayStops : a wanted stop is not an error; a closed log is.
func TestReplayStops(t *testing.T) {
	e := newEnv(t)
	r := startReplay(t, e, wal.FirstLSN)
	time.Sleep(quiet)
	r.cancel()
	if err := r.result(t); err != nil {
		t.Errorf("Replay after the cancellation = %v, want nil", err)
	}

	e2 := newEnv(t)
	r2 := startReplay(t, e2, wal.FirstLSN)
	time.Sleep(quiet)
	if err := e2.log.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r2.result(t); !errors.Is(err, wal.ErrClosed) {
		t.Errorf("Replay on a closed log = %v, want wal.ErrClosed", err)
	}
}

// TestReplayRefuses : an inconsistent record stops it, and nothing after it is
// applied; so do a start that is not a record and a start before the log.
func TestReplayRefuses(t *testing.T) {
	t.Run("inconsistent record", func(t *testing.T) {
		e := newEnv(t)
		c := createTable(e, 1)
		bad := e.append(1, c, ins(1, 1, 5, "x")) // the page is empty: its next slot is 0
		e.append(1, bad, wal.Commit{})
		d := e.append(2, wal.InvalidLSN, wal.CreateTable{RelID: 2, FirstPage: 3, Name: "u", Columns: []wal.Column{{Name: "a", Type: 1}}})
		e.append(2, d, ins(2, 3, 0, "after"))
		e.flush()
		r := startReplay(t, e, wal.FirstLSN)
		if err := r.result(t); !errors.Is(err, ErrInconsistent) {
			t.Fatalf("Replay = %v, want ErrInconsistent", err)
		}
		if got, ok := r.page(3); ok && len(got) != 0 {
			t.Errorf("a record after the error was applied: %v", got)
		}
	})
	t.Run("start inside a record", func(t *testing.T) {
		e := newEnv(t)
		c := createTable(e, 1)
		e.append(1, c, ins(1, 1, 0, "a"))
		e.flush()
		r := startReplay(t, e, c+1)
		if err := r.result(t); !errors.Is(err, ErrInconsistent) {
			t.Errorf("Replay = %v, want ErrInconsistent", err)
		}
	})
	t.Run("start before the log", func(t *testing.T) {
		e := newEnv(t)
		createTable(e, 1)
		e.flush()
		r := startReplay(t, e, wal.FirstLSN-1)
		if err := r.result(t); !errors.Is(err, wal.ErrBadLSN) {
			t.Errorf("Replay = %v, want wal.ErrBadLSN", err)
		}
	})
}
