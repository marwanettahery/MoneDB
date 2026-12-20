package recovery

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/storage/heap"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// env is a database as the server builds it: a log, a data file and a pool
// connected to the log. The tests write records in the log by hand, or use the
// engine, then recover.
type env struct {
	t    *testing.T
	dir  string
	log  *wal.Log
	dm   *disk.Manager
	pool *buffer.Pool
}

func newEnv(t *testing.T) *env { return newEnvWith(t, t.TempDir(), wal.Options{}, 16) }

// newEnvWith opens the database stored in dir. The pool has poolSize pages.
func newEnvWith(t *testing.T, dir string, opts wal.Options, poolSize int) *env {
	t.Helper()
	l, err := wal.Open(filepath.Join(dir, "wal"), opts)
	if err != nil {
		t.Fatal(err)
	}
	dm, err := disk.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	pool := buffer.New(dm, poolSize)
	pool.SetLog(l)
	e := &env{t: t, dir: dir, log: l, dm: dm, pool: pool}
	t.Cleanup(func() { _ = dm.Close(); _ = l.Close() })
	return e
}

// reopen is what a restart is: the files are the same, nothing else is. The log
// is not closed first (it would flush what a crash loses): what was not flushed
// is lost, as it is in a crash. The old pool is abandoned with its dirty pages.
func (e *env) reopen() *env {
	e.t.Helper()
	return newEnvWith(e.t, e.dir, wal.Options{}, 16)
}

// append writes a record of transaction tx, after prev, and returns its LSN.
func (e *env) append(tx uint64, prev wal.LSN, b wal.Body) wal.LSN {
	e.t.Helper()
	lsn, err := e.log.Append(wal.NewRecord(tx, prev, b))
	if err != nil {
		e.t.Fatal(err)
	}
	return lsn
}

// flush makes everything that was appended durable: what a commit does.
func (e *env) flush() {
	e.t.Helper()
	if err := e.log.Flush(e.log.EndLSN()); err != nil {
		e.t.Fatal(err)
	}
}

// recover flushes the log, runs Recover and returns its statistics.
func (e *env) recover() Stats {
	e.t.Helper()
	e.flush()
	st, err := Recover(e.log, e.pool)
	if err != nil {
		e.t.Fatalf("Recover: %v", err)
	}
	return st
}

// tuples returns the live tuples of page id, by slot, and its header. It reads
// through the pool, like the engine does.
func (e *env) tuples(id page.ID) (map[uint16]string, page.Header) {
	e.t.Helper()
	pg, err := e.pool.FetchPage(id)
	if err != nil {
		e.t.Fatalf("page %d: %v", id, err)
	}
	defer func() { _ = e.pool.Unpin(id, false) }()
	h, err := pg.Header()
	if err != nil {
		e.t.Fatalf("page %d: %v", id, err)
	}
	out := map[uint16]string{}
	for s := uint16(0); s < h.NumSlots; s++ {
		data, err := pg.Get(s)
		if err == nil {
			out[s] = string(data)
		}
	}
	return out, h
}

func ins(rel, pg uint32, slot uint16, tuple string) wal.Insert {
	return wal.Insert{RelID: rel, Page: pg, Slot: slot, Tuple: []byte(tuple)}
}

func del(rel, pg uint32, slot uint16, tuple string) wal.Delete {
	return wal.Delete{RelID: rel, Page: pg, Slot: slot, Tuple: []byte(tuple)}
}

func wantTuples(t *testing.T, got map[uint16]string, want map[uint16]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("tuples = %v, want %v", got, want)
		return
	}
	for s, w := range want {
		if got[s] != w {
			t.Errorf("tuples = %v, want %v", got, want)
			return
		}
	}
}

func wantStats(t *testing.T, got, want Stats) {
	t.Helper()
	if got != want {
		t.Errorf("stats = %+v, want %+v", got, want)
	}
}

// TestEmptyLog : nothing to do, and nothing done: no page appears.
func TestEmptyLog(t *testing.T) {
	e := newEnv(t)
	st := e.recover()
	wantStats(t, st, Stats{NextTxID: 1})
	if e.dm.NumPages() != 0 {
		t.Errorf("NumPages = %d, want 0", e.dm.NumPages())
	}
}

// TestRedoInsertInAPageTheFileDoesNotHave : the data file lost everything (or
// never got anything): the tuples come back from the log alone.
func TestRedoInsertInAPageTheFileDoesNotHave(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "alice"))
	b := e.append(1, a, ins(1, 0, 1, "bob"))
	e.append(1, b, wal.Commit{})
	st := e.recover()
	wantStats(t, st, Stats{Records: 3, Redone: 2, Committed: 1, NextTxID: 2})
	got, h := e.tuples(0)
	wantTuples(t, got, map[uint16]string{0: "alice", 1: "bob"})
	if h.ID != 0 || h.LSN != uint64(b) {
		t.Errorf("page 0: ID = %d, LSN = %d, want 0 and %d (the LSN of the last record)", h.ID, h.LSN, b)
	}
	if e.dm.NumPages() != 1 {
		t.Errorf("NumPages = %d, want 1", e.dm.NumPages())
	}
}

// TestRedoSkipsWhatThePageHas : recovery twice gives the same database. The
// second one finds every page up to date and changes nothing.
func TestRedoSkipsWhatThePageHas(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "alice"))
	b := e.append(1, a, ins(1, 0, 1, "bob"))
	c := e.append(1, b, del(1, 0, 0, "alice"))
	e.append(1, c, wal.Commit{})
	first := e.recover()
	wantStats(t, first, Stats{Records: 4, Redone: 3, Committed: 1, NextTxID: 2})
	before, _ := e.pool.FetchPage(0)
	snapshot := append([]byte(nil), before.Data[:]...)
	_ = e.pool.Unpin(0, false)

	second, err := Recover(e.log, e.pool)
	if err != nil {
		t.Fatal(err)
	}
	wantStats(t, second, Stats{Records: 4, Skipped: 3, Committed: 1, NextTxID: 2})
	after, _ := e.pool.FetchPage(0)
	if !bytes.Equal(snapshot, after.Data[:]) {
		t.Error("the second recovery changed the page")
	}
	_ = e.pool.Unpin(0, false)
}

// TestRedoOnlyWhatThePageLacks : a page that has the first two records of four
// (it was written to disk in between) gets the last two, not all four.
func TestRedoOnlyWhatThePageLacks(t *testing.T) {
	e := newEnv(t)
	l1 := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "one"))
	l2 := e.append(1, l1, ins(1, 0, 1, "two"))
	l3 := e.append(1, l2, ins(1, 0, 2, "three"))
	l4 := e.append(1, l3, ins(1, 0, 3, "four"))
	e.append(1, l4, wal.Commit{})
	e.flush()

	// the disk has the page as it was after the second record
	pg, err := e.dm.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"one", "two"} {
		if _, err := pg.Insert([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	pg.SetLSN(uint64(l2))
	if err := e.dm.Write(pg); err != nil {
		t.Fatal(err)
	}

	st, err := Recover(e.log, e.pool)
	if err != nil {
		t.Fatal(err)
	}
	wantStats(t, st, Stats{Records: 5, Redone: 2, Skipped: 2, Committed: 1, NextTxID: 2})
	got, h := e.tuples(0)
	wantTuples(t, got, map[uint16]string{0: "one", 1: "two", 2: "three", 3: "four"})
	if h.LSN != uint64(l4) {
		t.Errorf("LSN = %d, want %d", h.LSN, l4)
	}
}

// TestRedoDelete : a delete is redone after the insert it follows.
func TestRedoDelete(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "alice"))
	b := e.append(1, a, ins(1, 0, 1, "bob"))
	c := e.append(1, b, wal.Commit{})
	d := e.append(2, wal.InvalidLSN, del(1, 0, 0, "alice"))
	e.append(2, d, wal.Commit{})
	_ = c
	st := e.recover()
	wantStats(t, st, Stats{Records: 5, Redone: 3, Committed: 2, NextTxID: 3})
	got, h := e.tuples(0)
	wantTuples(t, got, map[uint16]string{1: "bob"})
	if h.LSN != uint64(d) {
		t.Errorf("LSN = %d, want %d", h.LSN, d)
	}
}

// TestRedoDeleteOfADeletedTuple : deleting what is deleted already is not an
// error: the page may have been written after the delete, but with the LSN of an
// older record (it cannot, but the rule is about the LSN, not about the state).
func TestRedoDeleteOfADeletedTuple(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "alice"))
	b := e.append(1, a, del(1, 0, 0, "alice"))
	e.append(1, b, del(1, 0, 0, "alice"))
	e.recover()
	got, _ := e.tuples(0)
	wantTuples(t, got, map[uint16]string{})
}

// TestRedoLinkPage : the chain of the pages of a table is rebuilt, and the
// tuples of the new page are reachable through the heap file.
func TestRedoLinkPage(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(7, 0, 0, "first"))
	b := e.append(1, a, wal.LinkPage{RelID: 7, Page: 0, Next: 1})
	c := e.append(1, b, ins(7, 1, 0, "second"))
	e.append(1, c, wal.Commit{})
	st := e.recover()
	wantStats(t, st, Stats{Records: 4, Redone: 3, Committed: 1, NextTxID: 2})
	_, h0 := e.tuples(0)
	if h0.NextPage != 1 {
		t.Errorf("NextPage of page 0 = %d, want 1", h0.NextPage)
	}
	if h0.LSN != uint64(b) {
		t.Errorf("LSN of page 0 = %d, want %d (the link, which came after the tuple)", h0.LSN, b)
	}
	f, err := heap.Open(e.pool, 0, 7)
	if err != nil {
		t.Fatal(err)
	}
	it := f.Scan()
	defer it.Close()
	var seen []string
	for it.Next() {
		_, tup := it.Tuple()
		seen = append(seen, string(tup))
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seen) != "[first second]" {
		t.Errorf("scan = %v, want [first second]", seen)
	}
}

// TestLinkPageCreatesTheNextPageEvenWhenTheLinkIsOnTheDisk : the page that has
// the link was written, the page it points to was not (its allocation is not
// logged and may be lost on its own). The chain must not lead nowhere.
func TestLinkPageCreatesTheNextPageEvenWhenTheLinkIsOnTheDisk(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(7, 0, 0, "first"))
	b := e.append(1, a, wal.LinkPage{RelID: 7, Page: 0, Next: 1})
	e.append(1, b, wal.Commit{})
	e.flush()
	pg, err := e.dm.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Insert([]byte("first")); err != nil {
		t.Fatal(err)
	}
	h, _ := pg.Header()
	h.NextPage = 1
	pg.SetHeader(h)
	pg.SetLSN(uint64(b))
	if err := e.dm.Write(pg); err != nil {
		t.Fatal(err)
	}
	if e.dm.NumPages() != 1 {
		t.Fatal("the test needs a file with page 0 only")
	}

	st, err := Recover(e.log, e.pool)
	if err != nil {
		t.Fatal(err)
	}
	wantStats(t, st, Stats{Records: 3, Skipped: 2, Committed: 1, NextTxID: 2})
	if e.dm.NumPages() != 2 {
		t.Fatalf("NumPages = %d, want 2: page 1 is missing", e.dm.NumPages())
	}
	if _, err := heap.Open(e.pool, 0, 7); err != nil {
		t.Errorf("the heap file cannot be reopened: %v", err)
	}
}

// TestCreateTableCreatesItsFirstPage : a table without any row has no record
// but its CreateTable. Its page must exist after recovery, or the catalog could
// not reopen the table.
func TestCreateTableCreatesItsFirstPage(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, wal.CreateTable{RelID: 5, FirstPage: 3, Name: "t", Columns: []wal.Column{{Name: "a", Type: 1}}})
	e.append(1, a, wal.Commit{})
	st := e.recover()
	wantStats(t, st, Stats{Records: 2, Committed: 1, NextTxID: 2})
	if e.dm.NumPages() != 4 {
		t.Fatalf("NumPages = %d, want 4", e.dm.NumPages())
	}
	got, h := e.tuples(3)
	wantTuples(t, got, map[uint16]string{})
	if h.ID != 3 || h.LSN != 0 {
		t.Errorf("page 3: ID = %d, LSN = %d, want an empty page 3 with no LSN", h.ID, h.LSN)
	}
}

// TestRecordsThatChangeNoPage : Commit, Abort and DropTable are read, counted,
// and applied to nothing.
func TestRecordsThatChangeNoPage(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, wal.DropTable{RelID: 9})
	e.append(1, a, wal.Commit{})
	b := e.append(2, wal.InvalidLSN, wal.DropTable{RelID: 8})
	e.append(2, b, wal.Abort{})
	st := e.recover()
	wantStats(t, st, Stats{Records: 4, Committed: 1, Losers: 1, NextTxID: 3})
	if e.dm.NumPages() != 0 {
		t.Errorf("NumPages = %d, want 0", e.dm.NumPages())
	}
}

// TestRedoRepeatsTheHistoryOfLosersToo : the changes of a transaction that did not
// commit are redone like the others (redo alone, without the undo that follows
// it in Recover, tested in undo_test.go).
func TestRedoRepeatsTheHistoryOfLosersToo(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "committed"))
	e.append(1, a, wal.Commit{})
	e.append(2, wal.InvalidLSN, ins(1, 0, 1, "running at the crash"))
	e.flush()
	redone, skipped, err := redo(e.log, e.pool, wal.FirstLSN)
	if err != nil {
		t.Fatal(err)
	}
	if redone != 2 || skipped != 0 {
		t.Errorf("redone, skipped = %d, %d, want 2, 0", redone, skipped)
	}
	got, _ := e.tuples(0)
	wantTuples(t, got, map[uint16]string{0: "committed", 1: "running at the crash"})
}

// TestStatsCountTheTransactions : the transactions are counted once, however
// many records they have, and a transaction that aborted did not commit.
func TestStatsCountTheTransactions(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "a"))
	b := e.append(2, wal.InvalidLSN, ins(1, 0, 1, "b"))
	c := e.append(1, a, ins(1, 0, 2, "c"))
	e.append(1, c, wal.Commit{})
	d := e.append(2, b, wal.Abort{})
	_ = d
	e.append(3, wal.InvalidLSN, ins(1, 0, 3, "d"))
	f := e.append(4, wal.InvalidLSN, ins(1, 0, 4, "e"))
	e.append(4, f, wal.Commit{})
	st := e.recover()
	wantStats(t, st, Stats{Records: 8, Redone: 5, Undone: 2, Committed: 2, Losers: 2, NextTxID: 5})
}

// TestNextTxIDIsAfterTheLargest : the largest TxID of the log counts, wherever it
// is, not the last one nor the first one.
func TestNextTxIDIsAfterTheLargest(t *testing.T) {
	e := newEnv(t)
	e.append(4, wal.InvalidLSN, wal.DropTable{RelID: 1})
	e.append(9, wal.InvalidLSN, wal.DropTable{RelID: 1})
	e.append(3, wal.InvalidLSN, wal.DropTable{RelID: 1})
	st := e.recover()
	if st.NextTxID != 10 {
		t.Errorf("NextTxID = %d, want 10", st.NextTxID)
	}
}

// TestInconsistentInsert : the slot of a record that the page cannot give.
func TestInconsistentInsert(t *testing.T) {
	e := newEnv(t)
	e.append(1, wal.InvalidLSN, ins(1, 0, 5, "x")) // the page is empty: its next slot is 0
	e.flush()
	_, err := Recover(e.log, e.pool)
	if !errors.Is(err, ErrInconsistent) {
		t.Fatalf("err = %v, want ErrInconsistent", err)
	}
	// the page was not changed by the record that failed
	if got, _ := e.tuples(0); len(got) != 0 {
		t.Errorf("tuples = %v, want none", got)
	}
}

// TestInconsistentDelete : a slot that the page does not have, the one right after
// the last included (a page of one slot has the slot 0, not the slot 1).
func TestInconsistentDelete(t *testing.T) {
	for _, slot := range []uint16{1, 3} {
		t.Run(fmt.Sprintf("slot %d", slot), func(t *testing.T) {
			e := newEnv(t)
			a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "x"))
			e.append(1, a, del(1, 0, slot, "y"))
			e.flush()
			_, err := Recover(e.log, e.pool)
			if !errors.Is(err, ErrInconsistent) {
				t.Fatalf("err = %v, want ErrInconsistent", err)
			}
		})
	}
}

// TestUnknownRecordType : a record that recovery cannot read is not skipped.
func TestUnknownRecordType(t *testing.T) {
	e := newEnv(t)
	e.append(1, wal.InvalidLSN, ins(1, 0, 0, "x"))
	if _, err := e.log.Append(wal.Record{Type: 99, TxID: 1}); err != nil {
		t.Fatal(err)
	}
	e.flush()
	_, err := Recover(e.log, e.pool)
	if !errors.Is(err, wal.ErrUnknownType) {
		t.Fatalf("err = %v, want ErrUnknownType", err)
	}
}

// TestUnreadableLog : an error of the file system is an error of Recover, not the
// end of the log: stopping there would make the recovery skip what it cannot read
// and start the server on pages that are behind.
func TestUnreadableLog(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "x"))
	e.append(1, a, wal.Commit{})
	e.flush()
	segments, err := filepath.Glob(filepath.Join(e.dir, "wal", "*.wal"))
	if err != nil || len(segments) == 0 {
		t.Fatalf("no segment: %v", err)
	}
	for _, seg := range segments {
		if err := os.Chmod(seg, 0); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(seg, 0o600) }()
	}
	if _, err := Recover(e.log, e.pool); err == nil {
		t.Fatal("Recover succeeded on a log that cannot be read")
	}
}

// TestRecoverWritesNoRecord : redo only reads the log.
func TestRecoverWritesNoRecord(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "x"))
	e.append(1, a, wal.Commit{})
	e.flush()
	end := e.log.EndLSN()
	if _, err := Recover(e.log, e.pool); err != nil {
		t.Fatal(err)
	}
	if e.log.EndLSN() != end {
		t.Errorf("the log grew from %d to %d", end, e.log.EndLSN())
	}
}

// TestRecoverWritesThePagesToDisk : once Recover returned, the data file has the
// changes: a second restart does not need the log for them.
func TestRecoverWritesThePagesToDisk(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "alice"))
	e.append(1, a, wal.Commit{})
	e.recover()
	other, err := disk.Open(filepath.Join(e.dir, "data.db")) // the file, as it is on the disk
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	if other.NumPages() != 1 {
		t.Fatalf("NumPages = %d, want 1", other.NumPages())
	}
	pg, err := other.Read(0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := pg.Get(0)
	if err != nil || string(data) != "alice" {
		t.Errorf("slot 0 on the disk = %q, %v, want alice", data, err)
	}
	if pg.LSN() != uint64(a) {
		t.Errorf("LSN on the disk = %d, want %d", pg.LSN(), a)
	}
}

// TestSecondStartSkipsEverything : recovery wrote the pages to disk, so after a
// restart (the pool is abandoned, as the process is) the pages have every record,
// and nothing is redone.
func TestSecondStartSkipsEverything(t *testing.T) {
	e := newEnv(t)
	var prev wal.LSN
	for i := 0; i < 40; i++ {
		prev = e.append(1, prev, ins(1, 0, uint16(i), fmt.Sprintf("row-%02d", i)))
	}
	e.append(1, prev, wal.Commit{})
	first := e.recover()
	if first.Redone != 40 {
		t.Fatalf("first recovery: %+v", first)
	}
	again := e.reopen()
	st := again.recover()
	if st.Redone != 0 || st.Skipped != 40 {
		t.Errorf("stats = %+v, want everything skipped after a recovery that was flushed", st)
	}
	got, _ := again.tuples(0)
	if len(got) != 40 || got[39] != "row-39" {
		t.Errorf("%d tuples, want 40", len(got))
	}
}

// --- the engine ---------------------------------------------------------------

// scanAll returns every live tuple of the heap file as "page/slot=value", sorted.
func scanAll(t *testing.T, f *heap.File) []string {
	t.Helper()
	it := f.Scan()
	defer it.Close()
	var out []string
	for it.Next() {
		rid, tup := it.Tuple()
		out = append(out, fmt.Sprintf("%d/%d=%s", rid.Page, rid.Slot, tup))
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// TestRecoveryRebuildsAHeapFromTheLogAlone : a workload of inserts and deletes made by
// the real heap file, transaction after transaction, then a restart on a data
// file in a given state. Whatever the state, the table is what the committed
// transactions made it. A small pool and small segments make the pages leave
// the cache and the log span many files.
func TestRecoveryRebuildsAHeapFromTheLogAlone(t *testing.T) {
	for _, state := range []string{"data file lost", "data file as the crash left it", "data file flushed half way"} {
		for seed := int64(1); seed <= 2; seed++ {
			t.Run(fmt.Sprintf("%s/seed %d", state, seed), func(t *testing.T) {
				rng := rand.New(rand.NewSource(seed))
				dir := t.TempDir()
				e := newEnvWith(t, dir, wal.Options{SegmentSize: 4096}, 6)
				mgr := txn.NewManager(e.log, 1)
				f, err := heap.New(e.pool, 1)
				if err != nil {
					t.Fatal(err)
				}
				var live []heap.RID
				content := map[heap.RID][]byte{} // what the transactions made, kept apart from the pool
				for i := 0; i < 120; i++ {
					tx := mgr.Begin()
					for j := 0; j < 1+rng.Intn(4); j++ {
						if len(live) > 0 && rng.Intn(3) == 0 {
							k := rng.Intn(len(live))
							if err := f.Delete(tx, live[k]); err != nil {
								t.Fatal(err)
							}
							delete(content, live[k])
							live = append(live[:k], live[k+1:]...)
							continue
						}
						tuple := bytes.Repeat([]byte{byte('a' + rng.Intn(26))}, 100+rng.Intn(1500))
						rid, err := f.Insert(tx, tuple)
						if err != nil {
							t.Fatal(err)
						}
						live = append(live, rid)
						content[rid] = tuple
					}
					if err := tx.Commit(); err != nil {
						t.Fatal(err)
					}
					if state == "data file flushed half way" && i == 60 {
						if err := e.pool.FlushAll(); err != nil {
							t.Fatal(err)
						}
					}
				}
				// the expectation comes from what was done, not from a scan: a scan
				// would load pages and push the dirty ones out of the pool, to the disk,
				// and the crash would not be one
				var want []string
				for rid, tup := range content {
					want = append(want, fmt.Sprintf("%d/%d=%s", rid.Page, rid.Slot, tup))
				}
				sort.Strings(want)
				if len(want) == 0 {
					t.Fatal("the workload left nothing: the test proves nothing")
				}
				// the crash: the pool is lost with its dirty pages; the data file
				// is what it is, or is gone
				path := filepath.Join(dir, "data.db")
				_ = e.dm.Close()
				if state == "data file lost" {
					removeFile(t, path)
				}
				e2 := newEnvWith(t, dir, wal.Options{SegmentSize: 4096}, 6)
				st, err := Recover(e2.log, e2.pool)
				if err != nil {
					t.Fatalf("Recover: %v (stats %+v)", err, st)
				}
				t.Logf("stats: %+v", st)
				if st.Redone == 0 {
					t.Errorf("nothing was redone: %+v", st)
				}
				if state != "data file lost" && st.Skipped == 0 {
					t.Errorf("no record was skipped: the data file was not a mixture of old and recent pages: %+v", st)
				}
				f2, err := heap.Open(e2.pool, 0, 1)
				if err != nil {
					t.Fatal(err)
				}
				got := scanAll(t, f2)
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("after recovery %d tuples, want %d\n got %.200v\nwant %.200v", len(got), len(want), got, want)
				}
			})
		}
	}
}
