package heap

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// env is a heap file with a real write-ahead log and a transaction manager.
type env struct {
	f    *File
	pool *buffer.Pool
	log  *wal.Log
	mgr  *txn.Manager
}

// newLogged builds a heap file (RelID testRelID) whose pool is not connected to
// the log: the tests that need the connection call e.pool.SetLog(e.log).
func newLogged(t *testing.T) *env {
	t.Helper()
	dm, err := disk.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	l, err := wal.Open(t.TempDir(), wal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	pool := buffer.New(dm, 16)
	f, err := New(pool, testRelID)
	if err != nil {
		t.Fatal(err)
	}
	return &env{f: f, pool: pool, log: l, mgr: txn.NewManager(l, 1)}
}

// records flushes the log and returns the records it holds, with their bodies.
func (e *env) records(t *testing.T) ([]wal.Record, []wal.Body) {
	t.Helper()
	if err := e.log.Flush(e.log.EndLSN()); err != nil {
		t.Fatal(err)
	}
	r, err := e.log.NewReader(wal.FirstLSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	var recs []wal.Record
	var bodies []wal.Body
	for r.Next() {
		rec := r.Record()
		b, err := wal.DecodeBody(rec)
		if err != nil {
			t.Fatalf("record at %d: %v", rec.LSN, err)
		}
		recs = append(recs, rec)
		bodies = append(bodies, b)
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	return recs, bodies
}

// pageLSN is the LSN of page id, as the pool has it.
func (e *env) pageLSN(t *testing.T, id page.ID) uint64 {
	t.Helper()
	p, err := e.pool.FetchPage(id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.pool.Unpin(id, false) }()
	return p.LSN()
}

func insert(t *testing.T, f *File, tx Logger, tuple []byte) RID {
	t.Helper()
	rid, err := f.Insert(tx, tuple)
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	return rid
}

func countTuples(t *testing.T, f *File) int {
	t.Helper()
	it := f.Scan()
	defer it.Close()
	n := 0
	for it.Next() {
		n++
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestInsertIsLogged : one Insert, one record, with the address of the tuple, the
// transaction, and the LSN of the record in the page.
func TestInsertIsLogged(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	rid := insert(t, e.f, tx, []byte("alice"))

	recs, bodies := e.records(t)
	if len(recs) != 1 {
		t.Fatalf("%d records, want 1", len(recs))
	}
	want := wal.Insert{RelID: testRelID, Page: uint32(rid.Page), Slot: rid.Slot, Tuple: []byte("alice")}
	got, ok := bodies[0].(wal.Insert)
	if !ok || got.RelID != want.RelID || got.Page != want.Page || got.Slot != want.Slot || string(got.Tuple) != "alice" {
		t.Errorf("body = %+v, want %+v", bodies[0], want)
	}
	if recs[0].TxID != tx.ID() {
		t.Errorf("TxID = %d, want %d", recs[0].TxID, tx.ID())
	}
	if recs[0].LSN != tx.LastLSN() {
		t.Errorf("LSN = %d, want the LastLSN of the transaction %d", recs[0].LSN, tx.LastLSN())
	}
	if got := e.pageLSN(t, rid.Page); got != uint64(recs[0].LSN) {
		t.Errorf("LSN of the page = %d, want the LSN of the record %d", got, recs[0].LSN)
	}
	if v, err := e.f.Get(rid); err != nil || string(v) != "alice" {
		t.Errorf("Get = %q, %v", v, err)
	}
}

// TestDeleteIsLogged : the record of a delete carries the tuple that was removed.
func TestDeleteIsLogged(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	rid := insert(t, e.f, tx, []byte("alice"))
	insert(t, e.f, tx, []byte("bob"))
	if err := e.f.Delete(tx, rid); err != nil {
		t.Fatal(err)
	}

	recs, bodies := e.records(t)
	if len(recs) != 3 {
		t.Fatalf("%d records, want 3", len(recs))
	}
	del, ok := bodies[2].(wal.Delete)
	if !ok || del.RelID != testRelID || del.Page != uint32(rid.Page) || del.Slot != rid.Slot || string(del.Tuple) != "alice" {
		t.Errorf("third body = %+v, want the delete of alice at %+v", bodies[2], rid)
	}
	if got := e.pageLSN(t, rid.Page); got != uint64(recs[2].LSN) {
		t.Errorf("LSN of the page = %d, want the LSN of the delete %d", got, recs[2].LSN)
	}
	if recs[2].PrevLSN != recs[1].LSN || recs[1].PrevLSN != recs[0].LSN {
		t.Errorf("PrevLSN chain = %d, %d, want %d, %d", recs[1].PrevLSN, recs[2].PrevLSN, recs[0].LSN, recs[1].LSN)
	}
	if _, err := e.f.Get(rid); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete: err = %v, want ErrNotFound", err)
	}
}

// TestNoLoggerNoRecord : with a nil Logger, nothing is logged and the LSN of the
// pages is left alone.
func TestNoLoggerNoRecord(t *testing.T) {
	e := newLogged(t)
	rid := insert(t, e.f, nil, []byte("alice"))
	if err := e.f.Delete(nil, rid); err != nil {
		t.Fatal(err)
	}
	if recs, _ := e.records(t); len(recs) != 0 {
		t.Errorf("%d records, want none", len(recs))
	}
	if got := e.pageLSN(t, rid.Page); got != 0 {
		t.Errorf("LSN of the page = %d, want 0", got)
	}
}

// TestAddingAPageIsLogged : when the last page is full, the new page is linked to
// the file by a LinkPage record, before the record of the tuple, and each of the
// two pages has the LSN of the record that changed it.
func TestAddingAPageIsLogged(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	var rids []RID
	for i := 0; i < 100; i++ {
		rids = append(rids, insert(t, e.f, tx, makeTuple(i)))
		if rids[i].Page != rids[0].Page {
			break
		}
	}
	first, last := rids[0].Page, rids[len(rids)-1]
	if last.Page == first {
		t.Fatal("the file never grew: the test proves nothing")
	}
	recs, bodies := e.records(t)
	n := len(recs)
	if n != len(rids)+1 {
		t.Fatalf("%d records for %d inserts, want one more (the link)", n, len(rids))
	}
	link, ok := bodies[n-2].(wal.LinkPage)
	if !ok || link.RelID != testRelID || link.Page != uint32(first) || link.Next != uint32(last.Page) {
		t.Errorf("second to last body = %+v, want LinkPage %d -> %d", bodies[n-2], first, last.Page)
	}
	ins, ok := bodies[n-1].(wal.Insert)
	if !ok || ins.Page != uint32(last.Page) || ins.Slot != 0 {
		t.Errorf("last body = %+v, want the Insert at slot 0 of page %d", bodies[n-1], last.Page)
	}
	if got := e.pageLSN(t, first); got != uint64(recs[n-2].LSN) {
		t.Errorf("LSN of the first page = %d, want the LSN of the link %d", got, recs[n-2].LSN)
	}
	if got := e.pageLSN(t, last.Page); got != uint64(recs[n-1].LSN) {
		t.Errorf("LSN of the new page = %d, want the LSN of the insert %d", got, recs[n-1].LSN)
	}
	if got := countTuples(t, e.f); got != len(rids) {
		t.Errorf("Scan finds %d tuples, want %d", got, len(rids))
	}
}

// TestPageLSNIsTheLastRecord : several changes of one page, the page has the LSN
// of the last.
func TestPageLSNIsTheLastRecord(t *testing.T) {
	e := newLogged(t)
	tx1, tx2 := e.mgr.Begin(), e.mgr.Begin()
	a := insert(t, e.f, tx1, []byte("a"))
	insert(t, e.f, tx2, []byte("b"))
	insert(t, e.f, tx1, []byte("c"))
	if err := e.f.Delete(tx2, a); err != nil {
		t.Fatal(err)
	}
	recs, _ := e.records(t)
	if len(recs) != 4 {
		t.Fatalf("%d records, want 4", len(recs))
	}
	if got, want := e.pageLSN(t, a.Page), uint64(recs[len(recs)-1].LSN); got != want {
		t.Errorf("LSN of the page = %d, want the LSN of the last record %d", got, want)
	}
}

// TestRelID : the records carry the RelID the file was created or opened with.
func TestRelID(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	rid := insert(t, e.f, tx, []byte("alice"))
	g, err := Open(e.pool, e.f.FirstPage(), 11)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Delete(tx, rid); err != nil {
		t.Fatal(err)
	}
	_, bodies := e.records(t)
	if len(bodies) != 2 {
		t.Fatalf("%d records, want 2", len(bodies))
	}
	if ins, ok := bodies[0].(wal.Insert); !ok || ins.RelID != testRelID {
		t.Errorf("first body = %+v, want an Insert of the RelID %d", bodies[0], testRelID)
	}
	if del, ok := bodies[1].(wal.Delete); !ok || del.RelID != 11 {
		t.Errorf("second body = %+v, want a Delete of the RelID 11", bodies[1])
	}
}

// TestRejectedChangesAreNotLogged : an operation that fails because of its
// arguments writes nothing.
func TestRejectedChangesAreNotLogged(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	rid := insert(t, e.f, tx, []byte("alice"))
	if err := e.f.Delete(tx, rid); err != nil {
		t.Fatal(err)
	}
	endLSN, last := e.log.EndLSN(), tx.LastLSN()

	if _, err := e.f.Insert(tx, make([]byte, page.MaxTupleSize+1)); !errors.Is(err, ErrTupleTooLarge) {
		t.Errorf("too large: err = %v, want ErrTupleTooLarge", err)
	}
	if _, err := e.f.Insert(tx, nil); !errors.Is(err, page.ErrEmptyTuple) {
		t.Errorf("empty: err = %v, want ErrEmptyTuple", err)
	}
	if err := e.f.Delete(tx, rid); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete twice: err = %v, want ErrNotFound", err)
	}
	if err := e.f.Delete(tx, RID{Page: rid.Page, Slot: 99}); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete of an unknown slot: err = %v, want ErrNotFound", err)
	}
	if got := e.log.EndLSN(); got != endLSN {
		t.Errorf("the log grew from %d to %d: a rejected change was logged", endLSN, got)
	}
	if tx.LastLSN() != last {
		t.Errorf("LastLSN changed from %d to %d", last, tx.LastLSN())
	}
}

// flaky is a Logger that fails at its failAt-th Append.
type flaky struct {
	inner  Logger
	failAt int
	n      int
}

var errBoom = errors.New("boom")

func (l *flaky) Append(b wal.Body) (wal.LSN, error) {
	l.n++
	if l.n == l.failAt {
		return wal.InvalidLSN, errBoom
	}
	return l.inner.Append(b)
}

// TestLogFailureChangesNothing : the record is written before the page is
// changed, so when it cannot be written the page is as it was.
func TestLogFailureChangesNothing(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	rid := insert(t, e.f, tx, []byte("alice"))
	lsnBefore := e.pageLSN(t, rid.Page)

	if _, err := e.f.Insert(&flaky{inner: tx, failAt: 1}, []byte("bob")); !errors.Is(err, errBoom) {
		t.Fatalf("Insert: err = %v, want the error of the log", err)
	}
	if got := countTuples(t, e.f); got != 1 {
		t.Errorf("after the failed Insert, Scan finds %d tuples, want 1", got)
	}
	if err := e.f.Delete(&flaky{inner: tx, failAt: 1}, rid); !errors.Is(err, errBoom) {
		t.Fatalf("Delete: err = %v, want the error of the log", err)
	}
	if v, err := e.f.Get(rid); err != nil || string(v) != "alice" {
		t.Errorf("after the failed Delete, Get = %q, %v: the tuple should be there", v, err)
	}
	if got := e.pageLSN(t, rid.Page); got != lsnBefore {
		t.Errorf("LSN of the page changed from %d to %d", lsnBefore, got)
	}
	// And the file is still usable.
	rid2 := insert(t, e.f, tx, []byte("bob"))
	if rid2.Page != rid.Page || rid2.Slot != rid.Slot+1 {
		t.Errorf("the next Insert is at %+v, want slot %d of page %d", rid2, rid.Slot+1, rid.Page)
	}
}

// TestLogFailureWhileAddingAPage : the failure of the link, or of the record of
// the tuple after the link, leaves a file that is consistent and usable.
func TestLogFailureWhileAddingAPage(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		e := newLogged(t)
		tx := e.mgr.Begin()
		full := insert(t, e.f, tx, make([]byte, page.MaxTupleSize)) // the page has no room left

		_, err := e.f.Insert(&flaky{inner: tx, failAt: failAt}, []byte("bob"))
		if !errors.Is(err, errBoom) {
			t.Fatalf("failAt %d: Insert: err = %v, want the error of the log", failAt, err)
		}
		if got := countTuples(t, e.f); got != 1 {
			t.Errorf("failAt %d: Scan finds %d tuples, want 1", failAt, got)
		}
		rid := insert(t, e.f, tx, []byte("bob"))
		if rid.Page == full.Page {
			t.Errorf("failAt %d: the tuple is in the full page", failAt)
		}
		if got := countTuples(t, e.f); got != 2 {
			t.Errorf("failAt %d: Scan finds %d tuples after the retry, want 2", failAt, got)
		}
		if v, err := e.f.Get(rid); err != nil || string(v) != "bob" {
			t.Errorf("failAt %d: Get = %q, %v", failAt, v, err)
		}
	}
}

// TestWriteAheadOfThePages : with the pool connected to the log, writing the
// pages makes the records that changed them durable first, even though the
// transaction never committed.
func TestWriteAheadOfThePages(t *testing.T) {
	e := newLogged(t)
	e.pool.SetLog(e.log)
	tx := e.mgr.Begin()
	rid := insert(t, e.f, tx, []byte("alice"))
	lsn := tx.LastLSN()
	if e.log.FlushedLSN() > lsn {
		t.Fatal("the record is already durable: the test proves nothing")
	}
	if got := e.pageLSN(t, rid.Page); got != uint64(lsn) {
		t.Fatalf("LSN of the page = %d, want %d", got, lsn)
	}
	if err := e.pool.FlushAll(); err != nil {
		t.Fatal(err)
	}
	if e.log.FlushedLSN() <= lsn {
		t.Errorf("FlushedLSN = %d: the record at %d is not durable although its page was written", e.log.FlushedLSN(), lsn)
	}
}

// TestTupleThatExactlyFits : a tuple as large as the room left in the page is
// stored there: no page is added, so no link is logged.
func TestTupleThatExactlyFits(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	rid := insert(t, e.f, tx, make([]byte, page.MaxTupleSize))
	if rid.Page != e.f.FirstPage() || rid.Slot != 0 {
		t.Errorf("RID = %+v, want slot 0 of the first page %d", rid, e.f.FirstPage())
	}
	recs, bodies := e.records(t)
	if len(recs) != 1 {
		t.Fatalf("%d records, want 1 (the insert, no link)", len(recs))
	}
	if _, ok := bodies[0].(wal.Insert); !ok {
		t.Errorf("body = %+v, want an Insert", bodies[0])
	}
}
