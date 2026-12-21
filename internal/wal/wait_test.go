package wal

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

const (
	// blockedFor is how long a test watches that a waiter stays blocked.
	blockedFor = 50 * time.Millisecond
	// patience is how long a test waits for something that must happen.
	patience = 5 * time.Second
)

type waited struct {
	lsn LSN
	err error
}

// waitAsync calls l.WaitFlushed in a goroutine; the result comes on the channel.
func waitAsync(ctx context.Context, l *Log, after LSN) <-chan waited {
	ch := make(chan waited, 1)
	go func() {
		lsn, err := l.WaitFlushed(ctx, after)
		ch <- waited{lsn, err}
	}()
	return ch
}

// stillBlocked fails the test if the waiter returned.
func stillBlocked(t *testing.T, what string, ch <-chan waited) {
	t.Helper()
	select {
	case w := <-ch:
		t.Fatalf("%s: WaitFlushed returned (%d, %v), want it blocked", what, w.lsn, w.err)
	case <-time.After(blockedFor):
	}
}

// result waits for the waiter to return.
func result(t *testing.T, what string, ch <-chan waited) waited {
	t.Helper()
	select {
	case w := <-ch:
		return w
	case <-time.After(patience):
		t.Fatalf("%s: WaitFlushed did not return", what)
		return waited{}
	}
}

// TestWaitFlushedAlreadyThere : when the log is durable beyond after, it answers
// at once, even for a context that is over.
func TestWaitFlushedAlreadyThere(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 4096)
	recs := appendSamples(t, l, 3)
	if err := l.Flush(recs[2].LSN); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, after := range []LSN{InvalidLSN, FirstLSN, recs[1].LSN, l.FlushedLSN() - 1} {
		w := result(t, "already durable", waitAsync(ctx, l, after))
		if w.err != nil || w.lsn != l.FlushedLSN() {
			t.Errorf("WaitFlushed(after=%d) = (%d, %v), want (%d, nil)", after, w.lsn, w.err, l.FlushedLSN())
		}
	}
}

// TestWaitFlushedWaitsForAFlush : an Append does not wake the waiter, nor a Flush
// with nothing to write; a Flush that makes records durable does. Meanwhile the
// log works.
func TestWaitFlushedWaitsForAFlush(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 4096)
	first := appendSamples(t, l, 2)
	if err := l.Flush(first[1].LSN); err != nil {
		t.Fatal(err)
	}
	durable := l.FlushedLSN()

	ch := waitAsync(context.Background(), l, durable)
	stillBlocked(t, "nothing new", ch)

	if err := l.Flush(l.EndLSN()); err != nil { // nothing in the buffer
		t.Fatal(err)
	}
	stillBlocked(t, "a Flush with nothing to write", ch)

	more := appendSamples(t, l, 2) // the log is not locked by the waiter
	stillBlocked(t, "an Append without Flush", ch)

	if err := l.Flush(more[1].LSN); err != nil {
		t.Fatal(err)
	}
	w := result(t, "after the Flush", ch)
	if w.err != nil || w.lsn != l.FlushedLSN() || w.lsn <= durable {
		t.Errorf("WaitFlushed = (%d, %v), want (%d, nil) with %d < %d", w.lsn, w.err, l.FlushedLSN(), durable, w.lsn)
	}
}

// TestWaitFlushedWakesEveryWaiter : one Flush, every waiter returns.
func TestWaitFlushedWakesEveryWaiter(t *testing.T) {
	const waiters = 5
	l := mustOpen(t, t.TempDir(), 4096)
	var chans []<-chan waited
	for range waiters {
		chans = append(chans, waitAsync(context.Background(), l, l.FlushedLSN()))
	}
	for _, ch := range chans {
		stillBlocked(t, "before the Flush", ch)
	}
	recs := appendSamples(t, l, 1)
	if err := l.Flush(recs[0].LSN); err != nil {
		t.Fatal(err)
	}
	for _, ch := range chans {
		if w := result(t, "after the Flush", ch); w.err != nil || w.lsn != l.FlushedLSN() {
			t.Errorf("WaitFlushed = (%d, %v), want (%d, nil)", w.lsn, w.err, l.FlushedLSN())
		}
	}
}

// TestWaitFlushedContext : a context that ends frees the waiter with its error,
// and the log is still usable.
func TestWaitFlushedContext(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 4096)
	ctx, cancel := context.WithCancel(context.Background())
	ch := waitAsync(ctx, l, l.FlushedLSN())
	stillBlocked(t, "before the cancellation", ch)
	cancel()
	if w := result(t, "canceled", ch); !errors.Is(w.err, context.Canceled) {
		t.Errorf("WaitFlushed after cancel = %v, want context.Canceled", w.err)
	}

	short, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if w := result(t, "deadline", waitAsync(short, l, l.FlushedLSN())); !errors.Is(w.err, context.DeadlineExceeded) {
		t.Errorf("WaitFlushed after the deadline = %v, want context.DeadlineExceeded", w.err)
	}

	recs := appendSamples(t, l, 1)
	if err := l.Flush(recs[0].LSN); err != nil {
		t.Errorf("Flush after the cancellations: %v", err)
	}
}

// TestWaitFlushedClose : closing the log frees the waiters with ErrClosed, and a
// closed log answers ErrClosed.
func TestWaitFlushedClose(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 4096)
	ch := waitAsync(context.Background(), l, l.FlushedLSN())
	stillBlocked(t, "before Close", ch)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if w := result(t, "closed", ch); !errors.Is(w.err, ErrClosed) {
		t.Errorf("WaitFlushed while the log closes = %v, want ErrClosed", w.err)
	}
	if _, err := l.WaitFlushed(context.Background(), InvalidLSN); !errors.Is(err, ErrClosed) {
		t.Errorf("WaitFlushed on a closed log = %v, want ErrClosed", err)
	}
}

// TestWaitFlushedFollowsTheLog : the use that replication makes of it. A reader
// follows a log that grows by batches, across segments, and sees every record
// once, in order.
func TestWaitFlushedFollowsTheLog(t *testing.T) {
	const (
		total = 60
		batch = 7
	)
	l := mustOpen(t, t.TempDir(), 128)

	var want []Record
	var produced sync.WaitGroup
	produced.Add(1)
	go func() {
		defer produced.Done()
		for len(want) < total {
			recs := appendSamples(t, l, min(batch, total-len(want)))
			if err := l.Flush(recs[len(recs)-1].LSN); err != nil {
				t.Errorf("Flush: %v", err)
				return
			}
			want = append(want, recs...)
			time.Sleep(time.Millisecond)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	var got []Record
	pos := FirstLSN
	for len(got) < total {
		flushed, err := l.WaitFlushed(ctx, pos)
		if err != nil {
			t.Fatalf("WaitFlushed(after=%d) after %d records: %v", pos, len(got), err)
		}
		r, err := l.NewReader(pos)
		if err != nil {
			t.Fatal(err)
		}
		for r.Next() && r.EndLSN() <= flushed {
			got = append(got, r.Record())
		}
		pos = r.EndLSN()
		_ = r.Close()
		if pos > flushed { // the reader went past what was durable: it must not happen
			t.Fatalf("read up to %d, but only %d is durable", pos, flushed)
		}
	}
	produced.Wait()
	checkRecords(t, "followed log", got, want)
}
