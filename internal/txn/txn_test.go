package txn

import (
	"errors"
	"sync"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// fakeLog records what the transactions write, gives LSNs 8, 18, 28, ... and
// can be told to fail.
type fakeLog struct {
	mu        sync.Mutex
	recs      []wal.Record
	flushes   []wal.LSN
	appendErr error
	flushErr  error
}

func (f *fakeLog) Append(r wal.Record) (wal.LSN, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.appendErr != nil {
		return wal.InvalidLSN, f.appendErr
	}
	r.LSN = wal.FirstLSN + wal.LSN(len(f.recs))*10
	f.recs = append(f.recs, r)
	return r.LSN, nil
}

func (f *fakeLog) Flush(upTo wal.LSN) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.flushErr != nil {
		return f.flushErr
	}
	f.flushes = append(f.flushes, upTo)
	return nil
}

func (f *fakeLog) last(t *testing.T) wal.Record {
	t.Helper()
	if len(f.recs) == 0 {
		t.Fatal("nothing was written to the log")
	}
	return f.recs[len(f.recs)-1]
}

var (
	insertBody = wal.Insert{RelID: 1, Page: 2, Slot: 3, Tuple: []byte("alice")}
	deleteBody = wal.Delete{RelID: 1, Page: 2, Slot: 3, Tuple: []byte("alice")}
)

// TestBeginIDs : the ids increase from the first one given; 0 is never an id.
func TestBeginIDs(t *testing.T) {
	m := NewManager(&fakeLog{}, 100)
	for want := uint64(100); want < 105; want++ {
		if got := m.Begin().ID(); got != want {
			t.Fatalf("ID = %d, want %d", got, want)
		}
	}
	for _, first := range []uint64{0, 1} {
		if got := NewManager(&fakeLog{}, first).Begin().ID(); got != 1 {
			t.Errorf("first id with firstTxID = %d: %d, want 1", first, got)
		}
	}
}

// TestBeginWritesNothing : a transaction has no record until it writes one.
func TestBeginWritesNothing(t *testing.T) {
	log := &fakeLog{}
	tx := NewManager(log, 1).Begin()
	if len(log.recs) != 0 {
		t.Errorf("Begin wrote %d records", len(log.recs))
	}
	if got := tx.LastLSN(); got != wal.InvalidLSN {
		t.Errorf("LastLSN = %d, want InvalidLSN", got)
	}
}

// TestAppendChainsPrevLSN : the records of a transaction carry its id and the
// LSN of its previous record.
func TestAppendChainsPrevLSN(t *testing.T) {
	log := &fakeLog{}
	m := NewManager(log, 1)
	tx := m.Begin()

	lsn1, err := tx.Append(insertBody)
	if err != nil {
		t.Fatal(err)
	}
	if lsn1 != wal.FirstLSN {
		t.Errorf("first LSN = %d, want the LSN given by the log (%d)", lsn1, wal.FirstLSN)
	}
	rec := log.last(t)
	if rec.TxID != tx.ID() || rec.PrevLSN != wal.InvalidLSN || rec.Type != wal.TypeInsert {
		t.Errorf("first record = %+v, want TxID %d, PrevLSN 0, TypeInsert", rec, tx.ID())
	}
	if want := insertBody.Encode(); string(rec.Data) != string(want) {
		t.Errorf("first record Data = % x, want % x", rec.Data, want)
	}
	if got := tx.LastLSN(); got != lsn1 {
		t.Errorf("LastLSN = %d, want %d", got, lsn1)
	}

	lsn2, err := tx.Append(deleteBody)
	if err != nil {
		t.Fatal(err)
	}
	rec = log.last(t)
	if rec.PrevLSN != lsn1 || rec.Type != wal.TypeDelete || rec.TxID != tx.ID() {
		t.Errorf("second record = %+v, want PrevLSN %d, TypeDelete", rec, lsn1)
	}
	if got := tx.LastLSN(); got != lsn2 {
		t.Errorf("LastLSN = %d, want %d", got, lsn2)
	}
}

// TestInterleavedTransactions : every transaction has its own chain.
func TestInterleavedTransactions(t *testing.T) {
	log := &fakeLog{}
	m := NewManager(log, 1)
	a, b := m.Begin(), m.Begin()
	if a.ID() == b.ID() {
		t.Fatalf("two transactions have the id %d", a.ID())
	}
	a1, _ := a.Append(insertBody)
	b1, _ := b.Append(insertBody)
	a2, _ := a.Append(deleteBody)
	b2, _ := b.Append(deleteBody)

	prev := map[wal.LSN]wal.LSN{a1: 0, a2: a1, b1: 0, b2: b1}
	owner := map[wal.LSN]uint64{a1: a.ID(), a2: a.ID(), b1: b.ID(), b2: b.ID()}
	for _, rec := range log.recs {
		if rec.PrevLSN != prev[rec.LSN] || rec.TxID != owner[rec.LSN] {
			t.Errorf("record %d: PrevLSN %d, TxID %d; want PrevLSN %d, TxID %d",
				rec.LSN, rec.PrevLSN, rec.TxID, prev[rec.LSN], owner[rec.LSN])
		}
	}
}

// TestAppendError : a failed Append changes nothing.
func TestAppendError(t *testing.T) {
	log := &fakeLog{}
	tx := NewManager(log, 1).Begin()
	lsn1, err := tx.Append(insertBody)
	if err != nil {
		t.Fatal(err)
	}

	boom := errors.New("disk full")
	log.appendErr = boom
	if _, err := tx.Append(deleteBody); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if got := tx.LastLSN(); got != lsn1 {
		t.Errorf("LastLSN after the failure = %d, want %d", got, lsn1)
	}

	log.appendErr = nil
	if _, err := tx.Append(deleteBody); err != nil {
		t.Fatal(err)
	}
	if rec := log.last(t); rec.PrevLSN != lsn1 {
		t.Errorf("PrevLSN after the failure = %d, want %d", rec.PrevLSN, lsn1)
	}
}

// TestCommit : a COMMIT record, chained, flushed up to itself, once.
func TestCommit(t *testing.T) {
	log := &fakeLog{}
	tx := NewManager(log, 1).Begin()
	lsn1, _ := tx.Append(insertBody)
	if len(log.flushes) != 0 {
		t.Fatal("Append flushed the log")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rec := log.last(t)
	if rec.Type != wal.TypeCommit || rec.TxID != tx.ID() || rec.PrevLSN != lsn1 || len(rec.Data) != 0 {
		t.Errorf("last record = %+v, want a COMMIT of tx %d after %d", rec, tx.ID(), lsn1)
	}
	if len(log.flushes) != 1 || log.flushes[0] != rec.LSN {
		t.Errorf("flushes = %v, want exactly one, up to the COMMIT (%d)", log.flushes, rec.LSN)
	}
	if got := tx.LastLSN(); got != rec.LSN {
		t.Errorf("LastLSN = %d, want %d", got, rec.LSN)
	}
}

// TestAbort : an ABORT record, chained, not flushed.
func TestAbort(t *testing.T) {
	log := &fakeLog{}
	tx := NewManager(log, 1).Begin()
	lsn1, _ := tx.Append(insertBody)
	if err := tx.Abort(); err != nil {
		t.Fatal(err)
	}
	rec := log.last(t)
	if rec.Type != wal.TypeAbort || rec.TxID != tx.ID() || rec.PrevLSN != lsn1 || len(rec.Data) != 0 {
		t.Errorf("last record = %+v, want an ABORT of tx %d after %d", rec, tx.ID(), lsn1)
	}
	if len(log.flushes) != 0 {
		t.Errorf("Abort flushed the log: %v", log.flushes)
	}
}

// TestEmptyTransaction : a transaction that wrote nothing (a SELECT) costs
// nothing at the end.
func TestEmptyTransaction(t *testing.T) {
	for name, end := range map[string]func(*Tx) error{
		"commit": (*Tx).Commit,
		"abort":  (*Tx).Abort,
	} {
		log := &fakeLog{}
		tx := NewManager(log, 1).Begin()
		if err := end(tx); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(log.recs) != 0 || len(log.flushes) != 0 {
			t.Errorf("%s: wrote %d records, flushed %d times, want nothing", name, len(log.recs), len(log.flushes))
		}
		if err := end(tx); !errors.Is(err, ErrTxDone) {
			t.Errorf("%s twice: err = %v, want ErrTxDone", name, err)
		}
	}
}

// TestUseAfterEnd : once committed or aborted, a transaction refuses everything.
func TestUseAfterEnd(t *testing.T) {
	for name, end := range map[string]func(*Tx) error{
		"commit": (*Tx).Commit,
		"abort":  (*Tx).Abort,
	} {
		log := &fakeLog{}
		tx := NewManager(log, 1).Begin()
		if _, err := tx.Append(insertBody); err != nil {
			t.Fatal(err)
		}
		if err := end(tx); err != nil {
			t.Fatal(err)
		}
		n, flushes, last := len(log.recs), len(log.flushes), tx.LastLSN()

		if _, err := tx.Append(insertBody); !errors.Is(err, ErrTxDone) {
			t.Errorf("%s then Append: err = %v, want ErrTxDone", name, err)
		}
		if err := tx.Commit(); !errors.Is(err, ErrTxDone) {
			t.Errorf("%s then Commit: err = %v, want ErrTxDone", name, err)
		}
		if err := tx.Abort(); !errors.Is(err, ErrTxDone) {
			t.Errorf("%s then Abort: err = %v, want ErrTxDone", name, err)
		}
		if len(log.recs) != n || len(log.flushes) != flushes || tx.LastLSN() != last {
			t.Errorf("%s: the log or the transaction changed after the end", name)
		}
	}
}

// TestCommitErrors : the error of the log is returned, and the transaction is
// still open.
func TestCommitErrors(t *testing.T) {
	boom := errors.New("boom")

	log := &fakeLog{}
	tx := NewManager(log, 1).Begin()
	if _, err := tx.Append(insertBody); err != nil {
		t.Fatal(err)
	}
	log.appendErr = boom
	if err := tx.Commit(); !errors.Is(err, boom) {
		t.Errorf("Append fails: Commit err = %v, want %v", err, boom)
	}
	log.appendErr = nil
	if err := tx.Commit(); err != nil {
		t.Errorf("Commit again once the log works: %v", err)
	}

	log = &fakeLog{}
	tx = NewManager(log, 1).Begin()
	if _, err := tx.Append(insertBody); err != nil {
		t.Fatal(err)
	}
	log.flushErr = boom
	if err := tx.Commit(); !errors.Is(err, boom) {
		t.Errorf("Flush fails: Commit err = %v, want %v", err, boom)
	}
}

// TestConcurrentBegin : 8 goroutines, 800 transactions, no id twice (run with -race).
func TestConcurrentBegin(t *testing.T) {
	m := NewManager(&fakeLog{}, 1)
	const workers, each = 8, 100
	ids := make(chan uint64, workers*each)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range each {
				ids <- m.Begin().ID()
			}
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[uint64]bool{}
	for id := range ids {
		if id == 0 || seen[id] {
			t.Fatalf("id %d is 0 or given twice", id)
		}
		seen[id] = true
	}
	if len(seen) != workers*each {
		t.Errorf("%d ids, want %d", len(seen), workers*each)
	}
}

// TestWithARealLog : two interleaved transactions on a wal.Log, read back after
// a restart: the chains, the bodies, and a commit that is on disk.
func TestWithARealLog(t *testing.T) {
	dir := t.TempDir()
	l, err := wal.Open(dir, wal.Options{SegmentSize: 128})
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(l, 1)
	a, b := m.Begin(), m.Begin()

	a1, err := a.Append(wal.CreateTable{RelID: 1, FirstPage: 5, Name: "t", Columns: []wal.Column{{Name: "x", Type: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := b.Append(insertBody)
	a2, _ := a.Append(insertBody)
	if err := a.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := l.FlushedLSN(); got <= a.LastLSN() {
		t.Errorf("FlushedLSN = %d, want it past the COMMIT at %d", got, a.LastLSN())
	}
	if err := b.Abort(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l2, err := wal.Open(dir, wal.Options{SegmentSize: 128})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l2.Close() }()
	r, err := l2.NewReader(wal.FirstLSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()

	type want struct {
		typ  wal.Type
		tx   *Tx
		prev wal.LSN
	}
	wants := []want{
		{wal.TypeCreateTable, a, wal.InvalidLSN},
		{wal.TypeInsert, b, wal.InvalidLSN},
		{wal.TypeInsert, a, a1},
		{wal.TypeCommit, a, a2},
		{wal.TypeAbort, b, b1},
	}
	var got []wal.Record
	for r.Next() {
		got = append(got, r.Record())
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(wants) {
		t.Fatalf("%d records after the restart, want %d", len(got), len(wants))
	}
	for i, w := range wants {
		rec := got[i]
		if rec.Type != w.typ || rec.TxID != w.tx.ID() || rec.PrevLSN != w.prev {
			t.Errorf("record %d = type %d, tx %d, prev %d; want type %d, tx %d, prev %d",
				i, rec.Type, rec.TxID, rec.PrevLSN, w.typ, w.tx.ID(), w.prev)
		}
		if _, err := wal.DecodeBody(rec); err != nil {
			t.Errorf("record %d: DecodeBody: %v", i, err)
		}
	}
}

// ---- unfinished transactions (what a checkpoint records) ----------------------

// wantUnfinished checks the result of Unfinished.
func wantUnfinished(t *testing.T, m *Manager, want ...wal.TxState) {
	t.Helper()
	got := m.Unfinished()
	if len(got) != len(want) {
		t.Fatalf("Unfinished() = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Unfinished() = %+v, want %+v", got, want)
		}
	}
}

// TestNextTxID : the id that Begin gives next, before and after.
func TestNextTxID(t *testing.T) {
	m := NewManager(&fakeLog{}, 100)
	if got := m.NextTxID(); got != 100 {
		t.Errorf("NextTxID() = %d, want 100", got)
	}
	for range 3 {
		m.Begin()
	}
	if got := m.NextTxID(); got != 103 {
		t.Errorf("NextTxID() after 3 Begin = %d, want 103", got)
	}
	if got := m.Begin().ID(); got != 103 {
		t.Errorf("the next transaction has the id %d, want what NextTxID said (103)", got)
	}
	// like NewManager: the id 0 is never given
	if got := NewManager(&fakeLog{}, 0).NextTxID(); got != 1 {
		t.Errorf("NextTxID() of a Manager started at 0 = %d, want 1", got)
	}
}

// TestUnfinishedEmpty : nothing is running.
func TestUnfinishedEmpty(t *testing.T) {
	m := NewManager(&fakeLog{}, 1)
	wantUnfinished(t, m)
	m.Begin()
	wantUnfinished(t, m) // Begin writes nothing: no record to undo
}

// TestUnfinishedAfterAnAppend : a transaction is unfinished from its first
// record, with the LSN of its last one.
func TestUnfinishedAfterAnAppend(t *testing.T) {
	m := NewManager(&fakeLog{}, 7)
	tx := m.Begin()
	lsn1, err := tx.Append(insertBody)
	if err != nil {
		t.Fatal(err)
	}
	wantUnfinished(t, m, wal.TxState{TxID: tx.ID(), LastLSN: lsn1})
	lsn2, err := tx.Append(deleteBody)
	if err != nil {
		t.Fatal(err)
	}
	wantUnfinished(t, m, wal.TxState{TxID: tx.ID(), LastLSN: lsn2})
}

// TestUnfinishedForgetsACommit : a committed transaction is not to be undone.
func TestUnfinishedForgetsACommit(t *testing.T) {
	m := NewManager(&fakeLog{}, 1)
	tx := m.Begin()
	if _, err := tx.Append(insertBody); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wantUnfinished(t, m)
}

// TestUnfinishedKeepsAnAbort : an Abort undoes nothing, so an aborted transaction
// is still to be undone. Its last record is the Abort.
func TestUnfinishedKeepsAnAbort(t *testing.T) {
	log := &fakeLog{}
	m := NewManager(log, 1)
	tx := m.Begin()
	if _, err := tx.Append(insertBody); err != nil {
		t.Fatal(err)
	}
	if err := tx.Abort(); err != nil {
		t.Fatal(err)
	}
	abort := log.last(t)
	if abort.Type != wal.TypeAbort {
		t.Fatalf("the last record is a %d, want the Abort", abort.Type)
	}
	wantUnfinished(t, m, wal.TxState{TxID: tx.ID(), LastLSN: abort.LSN})
}

// TestUnfinishedIgnoresATransactionWithoutRecord : a SELECT, committed or aborted,
// wrote nothing.
func TestUnfinishedIgnoresATransactionWithoutRecord(t *testing.T) {
	m := NewManager(&fakeLog{}, 1)
	a, b := m.Begin(), m.Begin()
	if err := a.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := b.Abort(); err != nil {
		t.Fatal(err)
	}
	wantUnfinished(t, m)
}

// TestUnfinishedIsSorted : by TxID, whatever the order of the records.
func TestUnfinishedIsSorted(t *testing.T) {
	m := NewManager(&fakeLog{}, 1)
	a, b, c := m.Begin(), m.Begin(), m.Begin()
	lc, _ := c.Append(insertBody)
	la, _ := a.Append(insertBody)
	lb, _ := b.Append(insertBody)
	wantUnfinished(t, m,
		wal.TxState{TxID: a.ID(), LastLSN: la},
		wal.TxState{TxID: b.ID(), LastLSN: lb},
		wal.TxState{TxID: c.ID(), LastLSN: lc})
	if err := b.Commit(); err != nil {
		t.Fatal(err)
	}
	wantUnfinished(t, m,
		wal.TxState{TxID: a.ID(), LastLSN: la},
		wal.TxState{TxID: c.ID(), LastLSN: lc})
}

// TestUnfinishedFailedAppend : a record that was not written changes nothing.
func TestUnfinishedFailedAppend(t *testing.T) {
	log := &fakeLog{}
	m := NewManager(log, 1)
	fresh, running := m.Begin(), m.Begin()
	before, err := running.Append(insertBody)
	if err != nil {
		t.Fatal(err)
	}
	log.appendErr = errors.New("disk full")
	if _, err := fresh.Append(insertBody); err == nil {
		t.Fatal("Append succeeded")
	}
	if _, err := running.Append(deleteBody); err == nil {
		t.Fatal("Append succeeded")
	}
	wantUnfinished(t, m, wal.TxState{TxID: running.ID(), LastLSN: before})
}

// TestUnfinishedFailedCommit : a Commit that fails leaves the transaction open.
func TestUnfinishedFailedCommit(t *testing.T) {
	log := &fakeLog{}
	m := NewManager(log, 1)
	tx := m.Begin()
	if _, err := tx.Append(insertBody); err != nil {
		t.Fatal(err)
	}
	log.flushErr = errors.New("disk full")
	if err := tx.Commit(); err == nil {
		t.Fatal("Commit succeeded")
	}
	if got := m.Unfinished(); len(got) != 1 || got[0].TxID != tx.ID() {
		t.Errorf("Unfinished() = %+v, want the transaction, still open", got)
	}
}

// TestUnfinishedIsACopy : the caller can do what it wants with the result.
func TestUnfinishedIsACopy(t *testing.T) {
	m := NewManager(&fakeLog{}, 1)
	tx := m.Begin()
	lsn, _ := tx.Append(insertBody)
	got := m.Unfinished()
	if len(got) != 1 {
		t.Fatalf("Unfinished() = %+v", got)
	}
	got[0].LastLSN = 12345
	got = append(got, wal.TxState{TxID: 99})
	_ = got
	wantUnfinished(t, m, wal.TxState{TxID: tx.ID(), LastLSN: lsn})
}

// TestUnfinishedWithConcurrentTransactions : goroutines write and commit while
// another one looks. Run with -race. Every answer is sorted, with an id once, and
// at the end nothing is left.
func TestUnfinishedWithConcurrentTransactions(t *testing.T) {
	m := NewManager(&fakeLog{}, 1)
	stop := make(chan struct{})
	var looker sync.WaitGroup
	looker.Add(1)
	go func() {
		defer looker.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			got := m.Unfinished()
			for i := 1; i < len(got); i++ {
				if got[i-1].TxID >= got[i].TxID {
					t.Errorf("Unfinished() is not sorted, or repeats an id: %+v", got)
					return
				}
			}
			for _, tx := range got {
				if tx.LastLSN == wal.InvalidLSN {
					t.Errorf("an unfinished transaction without LSN: %+v", tx)
					return
				}
			}
		}
	}()
	var writers sync.WaitGroup
	for range 8 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for range 100 {
				tx := m.Begin()
				if _, err := tx.Append(insertBody); err != nil {
					t.Error(err)
					return
				}
				if _, err := tx.Append(deleteBody); err != nil {
					t.Error(err)
					return
				}
				if err := tx.Commit(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	writers.Wait()
	close(stop)
	looker.Wait()
	wantUnfinished(t, m)
}
