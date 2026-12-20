package recovery

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"sort"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/heap"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// The undo pass: the changes of the transactions that did not commit are taken
// back, newest first, and every undo is a compensation record in the log.

func pageID(id uint32) page.ID { return page.ID(id) }

// records returns the records of the log, from the LSN from.
func (e *env) records(from wal.LSN) []wal.Record {
	e.t.Helper()
	r, err := e.log.NewReader(from)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	var out []wal.Record
	for r.Next() {
		out = append(out, r.Record())
	}
	if err := r.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// pageLSN returns the LSN of page id, as the pool has it.
func (e *env) pageLSN(id uint32) wal.LSN {
	e.t.Helper()
	pg, err := e.pool.FetchPage(pageID(id))
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = e.pool.Unpin(pageID(id), false) }()
	return wal.LSN(pg.LSN())
}

// decode returns the body of rec.
func decode(t *testing.T, rec wal.Record) wal.Body {
	t.Helper()
	b, err := wal.DecodeBody(rec)
	if err != nil {
		t.Fatalf("record at LSN %d: %v", rec.LSN, err)
	}
	return b
}

// clr is a compensation record, decoded: what it undoes (Insert or Delete), where,
// and where the undo goes on.
type clr struct {
	lsn, prev wal.LSN
	tx        uint64
	typ       wal.Type
	page      uint32
	slot      uint16
	undoNext  wal.LSN
	tuple     string
}

// compensations returns the compensation records among recs, in the order of the log.
func compensations(t *testing.T, recs []wal.Record) []clr {
	t.Helper()
	var out []clr
	for _, rec := range recs {
		switch b := decode(t, rec).(type) {
		case wal.UndoInsert:
			out = append(out, clr{rec.LSN, rec.PrevLSN, rec.TxID, rec.Type, b.Page, b.Slot, b.UndoNext, string(b.Tuple)})
		case wal.UndoDelete:
			out = append(out, clr{rec.LSN, rec.PrevLSN, rec.TxID, rec.Type, b.Page, b.Slot, b.UndoNext, string(b.Tuple)})
		}
	}
	return out
}

func undoIns(rel, pg uint32, slot uint16, next wal.LSN, tuple string) wal.UndoInsert {
	return wal.UndoInsert{RelID: rel, Page: pg, Slot: slot, UndoNext: next, Tuple: []byte(tuple)}
}

func undoDel(rel, pg uint32, slot uint16, next wal.LSN, tuple string) wal.UndoDelete {
	return wal.UndoDelete{RelID: rel, Page: pg, Slot: slot, UndoNext: next, Tuple: []byte(tuple)}
}

func wantCLR(t *testing.T, got, want clr) {
	t.Helper()
	if got != want {
		t.Errorf("compensation record = %+v, want %+v", got, want)
	}
}

// --- what is undone -------------------------------------------------------------

// TestUndoRemovesWhatALoserInserted : the tuple of a transaction that did not
// commit is gone, the committed one stays, and the undo is in the log.
func TestUndoRemovesWhatALoserInserted(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "committed"))
	e.append(1, a, wal.Commit{})
	b := e.append(2, wal.InvalidLSN, ins(1, 0, 1, "running"))
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	wantStats(t, st, Stats{Records: 3, Redone: 2, Undone: 1, Committed: 1, Losers: 1, NextTxID: 3})
	got, _ := e.tuples(0)
	wantTuples(t, got, map[uint16]string{0: "committed"})

	cs := compensations(t, e.records(end))
	if len(cs) != 1 || len(e.records(end)) != 1 {
		t.Fatalf("the log gained %d records (%d compensation records), want exactly 1", len(e.records(end)), len(cs))
	}
	wantCLR(t, cs[0], clr{lsn: end, prev: b, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 1, undoNext: wal.InvalidLSN, tuple: "running"})
	if got := e.pageLSN(0); got != cs[0].lsn {
		t.Errorf("LSN of the page = %d, want the LSN of the compensation record, %d", got, cs[0].lsn)
	}
}

// TestUndoPutsBackWhatALoserDeleted : the tuple that a transaction deleted and did
// not commit is back, in the same slot.
func TestUndoPutsBackWhatALoserDeleted(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "alice"))
	b := e.append(1, a, ins(1, 0, 1, "bob"))
	e.append(1, b, wal.Commit{})
	d := e.append(2, wal.InvalidLSN, del(1, 0, 0, "alice"))
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	wantStats(t, st, Stats{Records: 4, Redone: 3, Undone: 1, Committed: 1, Losers: 1, NextTxID: 3})
	got, _ := e.tuples(0)
	wantTuples(t, got, map[uint16]string{0: "alice", 1: "bob"})

	cs := compensations(t, e.records(end))
	if len(cs) != 1 {
		t.Fatalf("%d compensation records, want 1", len(cs))
	}
	wantCLR(t, cs[0], clr{lsn: end, prev: d, tx: 2, typ: wal.TypeUndoDelete, page: 0, slot: 0, undoNext: wal.InvalidLSN, tuple: "alice"})
}

// TestUndoGoesBackwards : the changes of a loser are undone from the last to the
// first. Every compensation record is chained to the previous record of the
// transaction (PrevLSN), and says which record is next (UndoNext).
func TestUndoGoesBackwards(t *testing.T) {
	e := newEnv(t)
	b0 := e.append(2, wal.InvalidLSN, ins(1, 0, 0, "zero"))
	b1 := e.append(2, b0, ins(1, 0, 1, "one"))
	b2 := e.append(2, b1, ins(1, 0, 2, "two"))
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	wantStats(t, st, Stats{Records: 3, Redone: 3, Undone: 3, Losers: 1, NextTxID: 3})
	got, _ := e.tuples(0)
	wantTuples(t, got, map[uint16]string{})

	cs := compensations(t, e.records(end))
	if len(cs) != 3 {
		t.Fatalf("%d compensation records, want 3: %+v", len(cs), cs)
	}
	wantCLR(t, cs[0], clr{lsn: end, prev: b2, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 2, undoNext: b1, tuple: "two"})
	wantCLR(t, cs[1], clr{lsn: cs[1].lsn, prev: cs[0].lsn, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 1, undoNext: b0, tuple: "one"})
	wantCLR(t, cs[2], clr{lsn: cs[2].lsn, prev: cs[1].lsn, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 0, undoNext: wal.InvalidLSN, tuple: "zero"})
	if cs[1].lsn <= cs[0].lsn || cs[2].lsn <= cs[1].lsn {
		t.Errorf("the LSNs of the compensation records do not grow: %d, %d, %d", cs[0].lsn, cs[1].lsn, cs[2].lsn)
	}
}

// TestUndoUndoesDeletesAndInsertsInOrder : a loser that inserts then deletes the
// same tuple. Undoing the delete first puts it back, undoing the insert then
// removes it: the slot is deleted in the end.
func TestUndoUndoesDeletesAndInsertsInOrder(t *testing.T) {
	e := newEnv(t)
	a := e.append(2, wal.InvalidLSN, ins(1, 0, 0, "short lived"))
	b := e.append(2, a, del(1, 0, 0, "short lived"))
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	wantStats(t, st, Stats{Records: 2, Redone: 2, Undone: 2, Losers: 1, NextTxID: 3})
	got, h := e.tuples(0)
	wantTuples(t, got, map[uint16]string{})
	if h.NumSlots != 1 {
		t.Errorf("NumSlots = %d, want 1: slots are never given back", h.NumSlots)
	}
	cs := compensations(t, e.records(end))
	if len(cs) != 2 {
		t.Fatalf("%d compensation records, want 2: %+v", len(cs), cs)
	}
	wantCLR(t, cs[0], clr{lsn: end, prev: b, tx: 2, typ: wal.TypeUndoDelete, page: 0, slot: 0, undoNext: a, tuple: "short lived"})
	wantCLR(t, cs[1], clr{lsn: cs[1].lsn, prev: cs[0].lsn, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 0, undoNext: wal.InvalidLSN, tuple: "short lived"})
}

// TestUndoOfDeletesResumes : the same as TestUndoResumesAfterACrashDuringRecovery,
// for the changes that are deletes: the compensation record of the last one is in
// the log, the first one is still to undo.
func TestUndoOfDeletesResumes(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "alice"))
	b := e.append(1, a, ins(1, 0, 1, "bob"))
	e.append(1, b, wal.Commit{})
	d0 := e.append(2, wal.InvalidLSN, del(1, 0, 0, "alice"))
	d1 := e.append(2, d0, del(1, 0, 1, "bob"))
	c := e.append(2, d1, undoDel(1, 0, 1, d0, "bob")) // the undo of the last delete
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	if st.Undone != 1 {
		t.Errorf("Undone = %d, want 1 (%+v)", st.Undone, st)
	}
	got, _ := e.tuples(0)
	wantTuples(t, got, map[uint16]string{0: "alice", 1: "bob"})
	cs := compensations(t, e.records(end))
	if len(cs) != 1 {
		t.Fatalf("%d new compensation records, want 1: %+v", len(cs), cs)
	}
	wantCLR(t, cs[0], clr{lsn: end, prev: c, tx: 2, typ: wal.TypeUndoDelete, page: 0, slot: 0, undoNext: wal.InvalidLSN, tuple: "alice"})
}

// TestUndoJumpsOverWhatIsNotUndone : LinkPage, CreateTable and DropTable are not
// undone, and they do not stop the undo of the records before them. A page that
// was linked stays linked and the table pages stay.
func TestUndoJumpsOverWhatIsNotUndone(t *testing.T) {
	e := newEnv(t)
	b0 := e.append(2, wal.InvalidLSN, ins(1, 0, 0, "on page 0"))
	b1 := e.append(2, b0, wal.LinkPage{RelID: 1, Page: 0, Next: 1})
	b2 := e.append(2, b1, ins(1, 1, 0, "on page 1"))
	b3 := e.append(2, b2, wal.CreateTable{RelID: 5, FirstPage: 2, Name: "t", Columns: []wal.Column{{Name: "id", Type: 1}}})
	b4 := e.append(2, b3, wal.DropTable{RelID: 6})
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	wantStats(t, st, Stats{Records: 5, Redone: 3, Undone: 2, Losers: 1, NextTxID: 3})

	cs := compensations(t, e.records(end))
	if len(cs) != 2 {
		t.Fatalf("%d compensation records, want 2: %+v", len(cs), cs)
	}
	wantCLR(t, cs[0], clr{lsn: end, prev: b4, tx: 2, typ: wal.TypeUndoInsert, page: 1, slot: 0, undoNext: b1, tuple: "on page 1"})
	wantCLR(t, cs[1], clr{lsn: cs[1].lsn, prev: cs[0].lsn, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 0, undoNext: wal.InvalidLSN, tuple: "on page 0"})
	for _, id := range []uint32{0, 1} {
		got, _ := e.tuples(pageID(id))
		wantTuples(t, got, map[uint16]string{})
	}
	_, h := e.tuples(0)
	if h.NextPage != 1 {
		t.Errorf("NextPage of page 0 = %d, want 1: the link is not undone", h.NextPage)
	}
	if e.dm.NumPages() != 3 {
		t.Errorf("NumPages = %d, want 3: the first page of the table stays", e.dm.NumPages())
	}
}

// TestUndoSeveralLosers : the changes of every loser are undone, whatever the
// order in which the transactions interleave, newest first over all of them; the
// committed transaction is not touched.
func TestUndoSeveralLosers(t *testing.T) {
	e := newEnv(t)
	a0 := e.append(2, wal.InvalidLSN, ins(1, 0, 0, "tx2 first"))
	b0 := e.append(3, wal.InvalidLSN, ins(1, 0, 1, "tx3 first"))
	a1 := e.append(2, a0, ins(1, 0, 2, "tx2 second"))
	c0 := e.append(4, wal.InvalidLSN, ins(1, 0, 3, "kept"))
	e.append(4, c0, wal.Commit{})
	b1 := e.append(3, b0, ins(1, 0, 4, "tx3 second"))
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	wantStats(t, st, Stats{Records: 6, Redone: 5, Undone: 4, Committed: 1, Losers: 2, NextTxID: 5})
	got, _ := e.tuples(0)
	wantTuples(t, got, map[uint16]string{3: "kept"})

	cs := compensations(t, e.records(end))
	if len(cs) != 4 {
		t.Fatalf("%d compensation records, want 4: %+v", len(cs), cs)
	}
	var slots []uint16
	for _, c := range cs {
		slots = append(slots, c.slot)
	}
	if fmt.Sprint(slots) != "[4 2 1 0]" {
		t.Errorf("slots undone in the order %v, want [4 2 1 0]: the newest change first", slots)
	}
	// each compensation record belongs to its transaction and follows its chain
	wantCLR(t, cs[0], clr{lsn: cs[0].lsn, prev: b1, tx: 3, typ: wal.TypeUndoInsert, page: 0, slot: 4, undoNext: b0, tuple: "tx3 second"})
	wantCLR(t, cs[1], clr{lsn: cs[1].lsn, prev: a1, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 2, undoNext: a0, tuple: "tx2 second"})
	wantCLR(t, cs[2], clr{lsn: cs[2].lsn, prev: cs[0].lsn, tx: 3, typ: wal.TypeUndoInsert, page: 0, slot: 1, undoNext: wal.InvalidLSN, tuple: "tx3 first"})
	wantCLR(t, cs[3], clr{lsn: cs[3].lsn, prev: cs[1].lsn, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 0, undoNext: wal.InvalidLSN, tuple: "tx2 first"})
}

// TestUndoAbortedTransaction : an Abort in the log does not mean that the
// changes were undone (the abort of the engine only writes the record), so the
// transaction is a loser like the others, and its chain is followed from the
// record before the Abort. The compensation records follow the Abort.
func TestUndoAbortedTransaction(t *testing.T) {
	e := newEnv(t)
	a := e.append(2, wal.InvalidLSN, ins(1, 0, 0, "x"))
	ab := e.append(2, a, wal.Abort{})
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	wantStats(t, st, Stats{Records: 2, Redone: 1, Undone: 1, Losers: 1, NextTxID: 3})
	got, _ := e.tuples(0)
	wantTuples(t, got, map[uint16]string{})
	cs := compensations(t, e.records(end))
	if len(cs) != 1 {
		t.Fatalf("%d compensation records, want 1", len(cs))
	}
	wantCLR(t, cs[0], clr{lsn: end, prev: ab, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 0, undoNext: wal.InvalidLSN, tuple: "x"})
}

// TestUndoToleratesADeletedTuple : the tuple that an Insert put is already
// deleted (by a transaction that committed): undoing the insert is fine.
func TestUndoToleratesADeletedTuple(t *testing.T) {
	e := newEnv(t)
	e.append(2, wal.InvalidLSN, ins(1, 0, 0, "x"))
	d := e.append(3, wal.InvalidLSN, del(1, 0, 0, "x"))
	e.append(3, d, wal.Commit{})
	st := e.recover()
	wantStats(t, st, Stats{Records: 3, Redone: 2, Undone: 1, Committed: 1, Losers: 1, NextTxID: 4})
	got, _ := e.tuples(0)
	wantTuples(t, got, map[uint16]string{})
}

// TestLoserWithNothingToUndo : a transaction without a Commit whose records are
// not undone (a link, a table) writes nothing in the log.
func TestLoserWithNothingToUndo(t *testing.T) {
	e := newEnv(t)
	a := e.append(2, wal.InvalidLSN, wal.LinkPage{RelID: 1, Page: 0, Next: 1})
	e.append(2, a, wal.CreateTable{RelID: 5, FirstPage: 2, Name: "t"})
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	wantStats(t, st, Stats{Records: 2, Redone: 1, Losers: 1, NextTxID: 3})
	if e.log.EndLSN() != end {
		t.Errorf("the log grew from %d to %d: there was nothing to undo", end, e.log.EndLSN())
	}
}

// TestUndoFlushesTheLog : once Recover returned, the compensation records are
// durable: a restart finds them.
func TestUndoFlushesTheLog(t *testing.T) {
	e := newEnv(t)
	e.append(2, wal.InvalidLSN, ins(1, 0, 0, "x"))
	e.flush()
	end := e.log.EndLSN()
	e.recover()
	if got := e.log.FlushedLSN(); got != e.log.EndLSN() || got <= end {
		t.Errorf("FlushedLSN = %d, EndLSN = %d, the log had %d: the compensation records are not flushed", got, e.log.EndLSN(), end)
	}
	again := e.reopen()
	if cs := compensations(t, again.records(wal.FirstLSN)); len(cs) != 1 {
		t.Errorf("after a restart: %d compensation records, want 1", len(cs))
	}
}

// --- repeating ----------------------------------------------------------------------

// TestUndoIsDoneOnce : a second recovery finds the transaction rolled back (its
// last compensation record has nothing after it to undo): it undoes and writes
// nothing, whatever the state of the data file.
func TestUndoIsDoneOnce(t *testing.T) {
	for _, state := range []string{"data file kept", "data file lost"} {
		t.Run(state, func(t *testing.T) {
			e := newEnv(t)
			a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "kept"))
			e.append(1, a, wal.Commit{})
			b := e.append(2, wal.InvalidLSN, ins(1, 0, 1, "lost"))
			e.append(2, b, del(1, 0, 0, "kept"))
			first := e.recover()
			if first.Undone != 2 {
				t.Fatalf("first recovery: %+v", first)
			}
			end := e.log.EndLSN()
			if state == "data file lost" {
				_ = e.dm.Close()
				removeFile(t, filepath.Join(e.dir, "data.db"))
			}
			again := e.reopen()
			st := again.recover()
			if st.Undone != 0 || st.Losers != 1 || st.Committed != 1 {
				t.Errorf("second recovery: %+v, want nothing undone", st)
			}
			if again.log.EndLSN() != end {
				t.Errorf("the log grew from %d to %d", end, again.log.EndLSN())
			}
			got, _ := again.tuples(0)
			wantTuples(t, got, map[uint16]string{0: "kept"})
			if state == "data file kept" && st.Redone != 0 {
				t.Errorf("second recovery redid %d records: the pages were flushed", st.Redone)
			}
		})
	}
}

// TestUndoResumesAfterACrashDuringRecovery : a recovery was interrupted: the log
// has the compensation record of the last change of the loser and not the others.
// The next recovery repeats it (it is a change of the page like the others) and
// undoes only what is left, jumping with its UndoNext.
func TestUndoResumesAfterACrashDuringRecovery(t *testing.T) {
	for _, state := range []string{"data file lost", "pages as the interrupted recovery left them"} {
		t.Run(state, func(t *testing.T) {
			e := newEnv(t)
			a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "kept"))
			e.append(1, a, wal.Commit{})
			b0 := e.append(2, wal.InvalidLSN, ins(1, 0, 1, "one"))
			b1 := e.append(2, b0, ins(1, 0, 2, "two"))
			b2 := e.append(2, b1, ins(1, 0, 3, "three"))
			c := e.append(2, b2, undoIns(1, 0, 3, b1, "three")) // the undo of the last change
			e.flush()
			if state != "data file lost" {
				// the redo and the flush of the interrupted recovery were done
				if _, _, err := redo(e.log, e.pool, wal.FirstLSN); err != nil {
					t.Fatal(err)
				}
				if err := e.pool.FlushAll(); err != nil {
					t.Fatal(err)
				}
				e = e.reopen()
			}
			end := e.log.EndLSN()
			st := e.recover()
			if st.Undone != 2 {
				t.Errorf("Undone = %d, want 2: the change of slot 3 was undone before the crash (%+v)", st.Undone, st)
			}
			got, _ := e.tuples(0)
			wantTuples(t, got, map[uint16]string{0: "kept"})
			cs := compensations(t, e.records(end))
			if len(cs) != 2 {
				t.Fatalf("%d new compensation records, want 2: %+v", len(cs), cs)
			}
			wantCLR(t, cs[0], clr{lsn: end, prev: c, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 2, undoNext: b0, tuple: "two"})
			wantCLR(t, cs[1], clr{lsn: cs[1].lsn, prev: cs[0].lsn, tx: 2, typ: wal.TypeUndoInsert, page: 0, slot: 1, undoNext: wal.InvalidLSN, tuple: "one"})
			if all := compensations(t, e.records(wal.FirstLSN)); len(all) != 3 {
				t.Errorf("%d compensation records in all, want 3: the one of slot 3 is not written twice", len(all))
			}
		})
	}
}

// TestRedoRepeatsCompensationRecords : the compensation records are changes of the
// pages like the others: redo applies them when the page lacks them (the data file
// is lost), and skips them when it has them.
func TestRedoRepeatsCompensationRecords(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "kept"))
	e.append(1, a, wal.Commit{})
	b := e.append(2, wal.InvalidLSN, ins(1, 0, 1, "inserted"))
	c := e.append(2, b, undoIns(1, 0, 1, wal.InvalidLSN, "inserted"))
	d := e.append(3, wal.InvalidLSN, del(1, 0, 0, "kept"))
	e.append(3, d, undoDel(1, 0, 0, wal.InvalidLSN, "kept"))
	_ = c
	e.flush()
	end := e.log.EndLSN()
	st := e.recover()
	wantStats(t, st, Stats{Records: 6, Redone: 5, Committed: 1, Losers: 2, NextTxID: 4})
	got, h := e.tuples(0)
	wantTuples(t, got, map[uint16]string{0: "kept"})
	if h.NumSlots != 2 {
		t.Errorf("NumSlots = %d, want 2", h.NumSlots)
	}
	if e.log.EndLSN() != end {
		t.Errorf("the log grew: both transactions were rolled back already")
	}

	again := e.reopen() // the pages were flushed by the recovery
	st = again.recover()
	wantStats(t, st, Stats{Records: 6, Skipped: 5, Committed: 1, Losers: 2, NextTxID: 4})
}

// TestInconsistentUndoDelete : the tuple of a Delete is not the one that is on the
// page: it cannot be put back.
func TestInconsistentUndoDelete(t *testing.T) {
	e := newEnv(t)
	a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "alice"))
	e.append(1, a, wal.Commit{})
	e.append(2, wal.InvalidLSN, del(1, 0, 0, "alicf")) // the record lies
	e.flush()
	end := e.log.EndLSN()
	_, err := Recover(e.log, e.pool)
	if !errors.Is(err, ErrInconsistent) {
		t.Fatalf("Recover: err = %v, want ErrInconsistent", err)
	}
	if e.log.EndLSN() != end {
		t.Errorf("the log grew from %d to %d: a compensation record was written for a change that cannot be undone", end, e.log.EndLSN())
	}
}

// TestUndoWithABrokenChain : the PrevLSN of a record of a loser leads to a record
// of another transaction, to the middle of a record, or to nowhere: the log is not
// what the engine wrote, and recovery says so instead of undoing what it should not.
func TestUndoWithABrokenChain(t *testing.T) {
	cases := map[string]func(e *env) wal.LSN{
		"another transaction": func(e *env) wal.LSN {
			return e.append(3, wal.InvalidLSN, ins(1, 0, 0, "of transaction 3"))
		},
		"the middle of a record": func(e *env) wal.LSN {
			return e.append(1, wal.InvalidLSN, ins(1, 0, 0, "x")) + 3
		},
		"nowhere": func(e *env) wal.LSN {
			e.append(1, wal.InvalidLSN, ins(1, 0, 0, "x"))
			return 1 << 30
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			prev := setup(e)
			e.append(2, prev, ins(1, 0, 1, "y"))
			e.flush()
			_, err := Recover(e.log, e.pool)
			if err == nil {
				t.Fatal("Recover: no error")
			}
		})
	}
}

// TestInconsistentRedoOfCompensation : a compensation record that the page cannot
// take is as much an inconsistency as an Insert in the wrong slot.
func TestInconsistentRedoOfCompensation(t *testing.T) {
	cases := map[string]wal.Body{
		"undo delete in a slot the page does not have": undoDel(1, 0, 4, wal.InvalidLSN, "x"),
		"undo delete in the slot after the last":       undoDel(1, 0, 1, wal.InvalidLSN, "x"),
		"undo delete of another tuple":                 undoDel(1, 0, 0, wal.InvalidLSN, "y"),
		"undo insert in a slot the page does not have": undoIns(1, 0, 4, wal.InvalidLSN, "x"),
		"undo insert in the slot after the last":       undoIns(1, 0, 1, wal.InvalidLSN, "x"),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			a := e.append(1, wal.InvalidLSN, ins(1, 0, 0, "x"))
			b := e.append(1, a, del(1, 0, 0, "x"))
			e.append(1, b, body)
			e.flush()
			_, err := Recover(e.log, e.pool)
			if !errors.Is(err, ErrInconsistent) {
				t.Errorf("Recover: err = %v, want ErrInconsistent", err)
			}
		})
	}
}

// --- the engine -----------------------------------------------------------------------

// TestUndoWithARealHeap : a workload of the real heap file (inserts and deletes,
// pages that fill and link), transactions that commit, then transactions that do
// not: one that is running at the crash, one that aborted (the record only). The
// restart, on a data file in a given state, gives back the table of the committed
// transactions, and a second restart changes nothing.
func TestUndoWithARealHeap(t *testing.T) {
	for _, state := range []string{"data file lost", "data file as the crash left it", "data file flushed half way"} {
		for seed := int64(1); seed <= 2; seed++ {
			t.Run(fmt.Sprintf("%s/seed %d", state, seed), func(t *testing.T) {
				rng := rand.New(rand.NewSource(seed))
				dir := t.TempDir()
				opts := wal.Options{SegmentSize: 4096}
				e := newEnvWith(t, dir, opts, 6)
				mgr := txn.NewManager(e.log, 1)
				f, err := heap.New(e.pool, 1)
				if err != nil {
					t.Fatal(err)
				}
				var live []heap.RID
				content := map[heap.RID][]byte{} // what the committed transactions made
				for i := 0; i < 60; i++ {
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
					if state == "data file flushed half way" && i == 30 {
						if err := e.pool.FlushAll(); err != nil {
							t.Fatal(err)
						}
					}
				}
				// the losers: they delete committed tuples and insert enough to fill
				// pages and link new ones; none of it is in `content`
				deleted := map[heap.RID]bool{}
				for _, aborts := range []bool{true, false} {
					tx := mgr.Begin()
					for j := 0; j < 12; j++ {
						if j%3 == 0 && len(live) > 0 {
							rid := live[rng.Intn(len(live))]
							if deleted[rid] {
								continue
							}
							deleted[rid] = true
							if err := f.Delete(tx, rid); err != nil {
								t.Fatal(err)
							}
							continue
						}
						if _, err := f.Insert(tx, bytes.Repeat([]byte{'Z'}, 200+rng.Intn(1500))); err != nil {
							t.Fatal(err)
						}
					}
					if aborts {
						if err := tx.Abort(); err != nil {
							t.Fatal(err)
						}
					}
					// the other one is left running
				}
				if err := e.log.Flush(e.log.EndLSN()); err != nil { // what the pool does before it writes a page
					t.Fatal(err)
				}
				var want []string
				for rid, tup := range content {
					want = append(want, fmt.Sprintf("%d/%d=%s", rid.Page, rid.Slot, tup))
				}
				sort.Strings(want)
				if len(want) == 0 {
					t.Fatal("the workload left nothing: the test proves nothing")
				}

				// the crash
				path := filepath.Join(dir, "data.db")
				_ = e.dm.Close()
				if state == "data file lost" {
					removeFile(t, path)
				}
				e2 := newEnvWith(t, dir, opts, 6)
				st, err := Recover(e2.log, e2.pool)
				if err != nil {
					t.Fatalf("Recover: %v (stats %+v)", err, st)
				}
				t.Logf("stats: %+v", st)
				if st.Losers != 2 || st.Undone == 0 {
					t.Errorf("stats = %+v: want 2 losers and some changes undone", st)
				}
				f2, err := heap.Open(e2.pool, 0, 1)
				if err != nil {
					t.Fatal(err)
				}
				got := scanAll(t, f2)
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("after recovery %d tuples, want %d\n got %.200v\nwant %.200v", len(got), len(want), got, want)
				}

				// a second restart: nothing more to undo, the same table
				end := e2.log.EndLSN()
				e3 := newEnvWith(t, dir, opts, 6)
				st3, err := Recover(e3.log, e3.pool)
				if err != nil {
					t.Fatal(err)
				}
				if st3.Undone != 0 || e3.log.EndLSN() != end {
					t.Errorf("second recovery: %+v, the log went from %d to %d", st3, end, e3.log.EndLSN())
				}
				f3, err := heap.Open(e3.pool, 0, 1)
				if err != nil {
					t.Fatal(err)
				}
				if got := scanAll(t, f3); fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("after the second recovery %d tuples, want %d", len(got), len(want))
				}
			})
		}
	}
}
