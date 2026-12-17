package buffer

import (
	"errors"
	"sync"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// fakeLog records the calls to Flush. onFlush, if set, runs inside Flush: it
// sees the state of the disk at the moment the log is made durable.
type fakeLog struct {
	mu      sync.Mutex
	flushes []wal.LSN
	err     error
	onFlush func(upTo wal.LSN)
}

func (f *fakeLog) Flush(upTo wal.LSN) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flushes = append(f.flushes, upTo)
	if f.onFlush != nil {
		f.onFlush(upTo)
	}
	return f.err
}

func (f *fakeLog) calls() []wal.LSN {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]wal.LSN(nil), f.flushes...)
}

// dirtyWithLSN fetches page id, gives it the LSN lsn, and unpins it dirty.
func dirtyWithLSN(t *testing.T, p *Pool, id page.ID, lsn uint64) {
	t.Helper()
	pg := mustFetch(t, p, id)
	pg.SetLSN(lsn)
	if err := p.Unpin(id, true); err != nil {
		t.Fatal(err)
	}
}

// diskLSN is the LSN of page id as it is on disk right now.
func diskLSN(t *testing.T, dm *disk.Manager, id page.ID) uint64 {
	t.Helper()
	pg, err := dm.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	return pg.LSN()
}

// TestFlushPageFlushesTheLogFirst : the log is made durable up to the LSN of the
// page, and only then is the page written.
func TestFlushPageFlushesTheLogFirst(t *testing.T) {
	dm, _ := newDisk(t, 3)
	p := newPool(t, dm, 3)
	l := &fakeLog{}
	l.onFlush = func(wal.LSN) {
		if got := diskLSN(t, dm, 1); got != 0 {
			t.Errorf("when the log was flushed, the page was already on disk (LSN %d)", got)
		}
	}
	p.SetLog(l)
	dirtyWithLSN(t, p, 1, 500)

	if err := p.FlushPage(1); err != nil {
		t.Fatal(err)
	}
	if got := l.calls(); len(got) != 1 || got[0] != 500 {
		t.Errorf("Flush calls = %v, want [500]", got)
	}
	if got := diskLSN(t, dm, 1); got != 500 {
		t.Errorf("LSN of the page on disk = %d, want 500", got)
	}
}

// TestFlushPageLogError : if the log cannot be made durable, the page is not
// written, and it stays dirty so that a later flush writes it.
func TestFlushPageLogError(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 2)
	boom := errors.New("disk full")
	l := &fakeLog{err: boom}
	p.SetLog(l)
	dirtyWithLSN(t, p, 1, 500)

	if err := p.FlushPage(1); !errors.Is(err, boom) {
		t.Fatalf("FlushPage: err = %v, want the error of the log", err)
	}
	if got := diskLSN(t, dm, 1); got != 0 {
		t.Errorf("the page was written (LSN %d) although the log could not be flushed", got)
	}
	l.err = nil
	if err := p.FlushPage(1); err != nil {
		t.Fatalf("FlushPage again: %v", err)
	}
	if got := diskLSN(t, dm, 1); got != 500 {
		t.Errorf("LSN of the page on disk = %d, want 500: the page did not stay dirty", got)
	}
}

// TestPageWithoutLSN : a page that no record changed does not wait for the log.
func TestPageWithoutLSN(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 2)
	l := &fakeLog{}
	p.SetLog(l)
	dirtyWithLSN(t, p, 1, 0)
	if err := p.FlushPage(1); err != nil {
		t.Fatal(err)
	}
	if got := l.calls(); len(got) != 0 {
		t.Errorf("Flush calls = %v, want none for a page with the LSN 0", got)
	}
}

// TestCleanPageDoesNotTouchTheLog : nothing to write, nothing to wait for.
func TestCleanPageDoesNotTouchTheLog(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 2)
	l := &fakeLog{}
	p.SetLog(l)
	pg := mustFetch(t, p, 1)
	pg.SetLSN(900) // changed in memory, but never reported dirty
	if err := p.Unpin(1, false); err != nil {
		t.Fatal(err)
	}
	if err := p.FlushPage(1); err != nil {
		t.Fatal(err)
	}
	if got := l.calls(); len(got) != 0 {
		t.Errorf("Flush calls = %v, want none for a clean page", got)
	}
}

// TestEvictionFlushesTheLogFirst : a dirty page that is evicted to make room
// follows the same rule.
func TestEvictionFlushesTheLogFirst(t *testing.T) {
	dm, _ := newDisk(t, 3)
	p := newPool(t, dm, 1)
	l := &fakeLog{}
	l.onFlush = func(wal.LSN) {
		if got := diskLSN(t, dm, 0); got != 0 {
			t.Errorf("when the log was flushed, the page was already on disk (LSN %d)", got)
		}
	}
	p.SetLog(l)
	dirtyWithLSN(t, p, 0, 300)

	mustFetch(t, p, 1) // evicts page 0
	if err := p.Unpin(1, false); err != nil {
		t.Fatal(err)
	}
	if got := l.calls(); len(got) != 1 || got[0] != 300 {
		t.Errorf("Flush calls = %v, want [300]", got)
	}
	if got := diskLSN(t, dm, 0); got != 300 {
		t.Errorf("LSN of the evicted page on disk = %d, want 300", got)
	}
}

// TestEvictionLogError : if the log fails, the page is neither written nor lost:
// the fetch fails, and the dirty page is still in the pool.
func TestEvictionLogError(t *testing.T) {
	dm, _ := newDisk(t, 3)
	p := newPool(t, dm, 1)
	boom := errors.New("disk full")
	l := &fakeLog{err: boom}
	p.SetLog(l)
	dirtyWithLSN(t, p, 0, 300)

	if _, err := p.FetchPage(1); !errors.Is(err, boom) {
		t.Fatalf("FetchPage: err = %v, want the error of the log", err)
	}
	if got := diskLSN(t, dm, 0); got != 0 {
		t.Errorf("the page was written (LSN %d) although the log could not be flushed", got)
	}
	l.err = nil
	pg := mustFetch(t, p, 0) // still cached, with its change
	if got := pg.LSN(); got != 300 {
		t.Errorf("LSN of page 0 = %d, want 300", got)
	}
	if err := p.Unpin(0, false); err != nil {
		t.Fatal(err)
	}
	mustFetch(t, p, 1) // now the eviction works
	if err := p.Unpin(1, false); err != nil {
		t.Fatal(err)
	}
	if got := diskLSN(t, dm, 0); got != 300 {
		t.Errorf("LSN of the evicted page on disk = %d, want 300", got)
	}
}

// TestFlushAllFlushesTheLogFirst : every dirty page is written after the log is
// durable up to its own LSN.
func TestFlushAllFlushesTheLogFirst(t *testing.T) {
	dm, _ := newDisk(t, 4)
	p := newPool(t, dm, 4)
	l := &fakeLog{}
	flushedUpTo := wal.LSN(0)
	l.onFlush = func(upTo wal.LSN) {
		flushedUpTo = max(flushedUpTo, upTo)
	}
	p.SetLog(l)
	dirtyWithLSN(t, p, 0, 100)
	dirtyWithLSN(t, p, 2, 700)
	dirtyWithLSN(t, p, 3, 400)

	if err := p.FlushAll(); err != nil {
		t.Fatal(err)
	}
	if flushedUpTo != 700 {
		t.Errorf("the log was flushed up to %d, want 700 (the highest LSN)", flushedUpTo)
	}
	for id, want := range map[page.ID]uint64{0: 100, 2: 700, 3: 400} {
		if got := diskLSN(t, dm, id); got != want {
			t.Errorf("LSN of page %d on disk = %d, want %d", id, got, want)
		}
	}
}

// TestSetLogNil : without a log, or after SetLog(nil), nothing waits for it.
func TestSetLogNil(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 2)
	dirtyWithLSN(t, p, 0, 100)
	if err := p.FlushPage(0); err != nil {
		t.Fatalf("FlushPage without log: %v", err)
	}
	l := &fakeLog{}
	p.SetLog(l)
	p.SetLog(nil)
	dirtyWithLSN(t, p, 1, 200)
	if err := p.FlushPage(1); err != nil {
		t.Fatalf("FlushPage after SetLog(nil): %v", err)
	}
	if got := l.calls(); len(got) != 0 {
		t.Errorf("Flush calls = %v, want none after SetLog(nil)", got)
	}
	if got := diskLSN(t, dm, 1); got != 200 {
		t.Errorf("LSN of the page on disk = %d, want 200", got)
	}
}

// TestWithARealLog : the rule with the real log. A record that only lives in the
// buffer of the log is made durable by the flush of the page that it changed.
func TestWithARealLog(t *testing.T) {
	l, err := wal.Open(t.TempDir(), wal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 2)
	p.SetLog(l)

	lsn, err := l.Append(wal.NewRecord(1, 0, wal.Insert{RelID: 1, Page: 1, Slot: 0, Tuple: []byte("x")}))
	if err != nil {
		t.Fatal(err)
	}
	if l.FlushedLSN() > lsn {
		t.Fatal("the record is already durable: the test proves nothing")
	}
	dirtyWithLSN(t, p, 1, uint64(lsn))
	if err := p.FlushAll(); err != nil {
		t.Fatal(err)
	}
	if l.FlushedLSN() <= lsn {
		t.Errorf("FlushedLSN = %d: the record at %d is not durable although its page was written", l.FlushedLSN(), lsn)
	}
}
