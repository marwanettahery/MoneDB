package recovery

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// ---- helpers ---------------------------------------------------------------

// logDir is the directory of the log, where the control file is.
func (e *env) logDir() string { return e.log.Dir() }

// putOnPage does to page pg what the engine does after it wrote the record lsn:
// it puts the tuple in the page, gives the page the LSN of the record and marks it
// dirty. The slot it gets must be the one of the record.
func (e *env) putOnPage(pg uint32, slot uint16, tuple string, lsn wal.LSN) {
	e.t.Helper()
	id := page.ID(pg)
	p, err := e.pool.RecoverPage(id)
	if err != nil {
		e.t.Fatal(err)
	}
	got, err := p.Insert([]byte(tuple))
	if err != nil || got != slot {
		_ = e.pool.Unpin(id, false)
		e.t.Fatalf("Insert on page %d = slot %d, %v, want slot %d", pg, got, err, slot)
	}
	p.SetLSN(uint64(lsn))
	if err := e.pool.Unpin(id, true); err != nil {
		e.t.Fatal(err)
	}
}

// checkpoint takes a checkpoint and returns its LSN.
func (e *env) checkpoint(m *txn.Manager) wal.LSN {
	e.t.Helper()
	lsn, err := Checkpoint(e.log, e.pool, m)
	if err != nil {
		e.t.Fatalf("Checkpoint: %v", err)
	}
	return lsn
}

// checkpointBody returns the body of the Checkpoint record at lsn.
func (e *env) checkpointBody(lsn wal.LSN) wal.Checkpoint {
	e.t.Helper()
	for _, rec := range e.records(lsn) {
		if rec.LSN != lsn {
			continue
		}
		if rec.Type != wal.TypeCheckpoint || rec.TxID != 0 {
			e.t.Fatalf("record at LSN %d = type %d, TxID %d, want a Checkpoint with TxID 0", lsn, rec.Type, rec.TxID)
		}
		return decode(e.t, rec).(wal.Checkpoint)
	}
	e.t.Fatalf("no record at LSN %d", lsn)
	return wal.Checkpoint{}
}

func (e *env) control() wal.LSN {
	e.t.Helper()
	lsn, err := wal.ReadControl(e.logDir())
	if err != nil {
		e.t.Fatal(err)
	}
	return lsn
}

func wantCheckpoint(t *testing.T, got, want wal.Checkpoint) {
	t.Helper()
	if got.RedoLSN != want.RedoLSN || got.NextTxID != want.NextTxID || len(got.Txs) != len(want.Txs) {
		t.Fatalf("checkpoint = %+v, want %+v", got, want)
	}
	for i := range want.Txs {
		if got.Txs[i] != want.Txs[i] {
			t.Fatalf("checkpoint = %+v, want %+v", got, want)
		}
	}
}

// ---- taking a checkpoint ---------------------------------------------------

// TestCheckpointWritesItsRecord : the record says where the redo starts (the end
// of the log when the checkpoint began), the next TxID, and the transactions that
// have no Commit, each with its last record.
func TestCheckpointWritesItsRecord(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	running := m.Begin()
	_, _ = running.Append(ins(1, 0, 0, "running"))
	l2, _ := running.Append(ins(1, 0, 1, "running too"))
	done := m.Begin()
	_, _ = done.Append(ins(1, 0, 2, "done"))
	if err := done.Commit(); err != nil {
		t.Fatal(err)
	}
	end := e.log.EndLSN()

	lsn := e.checkpoint(m)

	if lsn != end {
		t.Errorf("the record is at LSN %d, want the end of the log before it (%d)", lsn, end)
	}
	recs := e.records(end)
	if len(recs) != 1 {
		t.Fatalf("%d records written, want only the Checkpoint", len(recs))
	}
	if recs[0].PrevLSN != wal.InvalidLSN {
		t.Errorf("PrevLSN = %d: a checkpoint belongs to no transaction", recs[0].PrevLSN)
	}
	wantCheckpoint(t, e.checkpointBody(lsn), wal.Checkpoint{
		RedoLSN:  end,
		NextTxID: 3,
		Txs:      []wal.TxState{{TxID: running.ID(), LastLSN: l2}},
	})
}

// TestCheckpointKeepsAbortedTransactions : an Abort undoes nothing, so the
// aborted transaction is still to be undone: it is in the record, with the LSN
// of its Abort.
func TestCheckpointKeepsAbortedTransactions(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	tx := m.Begin()
	if _, err := tx.Append(ins(1, 0, 0, "x")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Abort(); err != nil {
		t.Fatal(err)
	}
	abort := tx.LastLSN()

	lsn := e.checkpoint(m)

	cp := e.checkpointBody(lsn)
	if len(cp.Txs) != 1 || cp.Txs[0] != (wal.TxState{TxID: tx.ID(), LastLSN: abort}) {
		t.Errorf("Txs = %+v, want the aborted transaction with LastLSN %d", cp.Txs, abort)
	}
}

// TestCheckpointOfAnEmptyDatabase : nothing happened, and the checkpoint says so.
func TestCheckpointOfAnEmptyDatabase(t *testing.T) {
	e := newEnv(t)
	lsn := e.checkpoint(txn.NewManager(e.log, 1))
	if lsn != wal.FirstLSN {
		t.Errorf("LSN = %d, want the first of the log (%d)", lsn, wal.FirstLSN)
	}
	wantCheckpoint(t, e.checkpointBody(lsn), wal.Checkpoint{RedoLSN: wal.FirstLSN, NextTxID: 1})
}

// TestCheckpointWritesTheControlFile : the control file points at the record, and
// the record is durable by the time Checkpoint returns.
func TestCheckpointWritesTheControlFile(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	tx := m.Begin()
	_, _ = tx.Append(ins(1, 0, 0, "x"))
	if got := e.control(); got != wal.InvalidLSN {
		t.Fatalf("control file before the checkpoint = %d, want none", got)
	}

	lsn := e.checkpoint(m)

	if got := e.control(); got != lsn {
		t.Errorf("control file = %d, want the LSN of the record (%d)", got, lsn)
	}
	if e.log.FlushedLSN() != e.log.EndLSN() {
		t.Errorf("FlushedLSN = %d, EndLSN = %d: the checkpoint record is not on disk", e.log.FlushedLSN(), e.log.EndLSN())
	}
}

// TestCheckpointWritesThePages : the pages that were only in memory are in the
// data file when Checkpoint returns. This is what lets the redo start later.
func TestCheckpointWritesThePages(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	tx := m.Begin()
	l, _ := tx.Append(ins(1, 0, 0, "in memory"))
	e.putOnPage(0, 0, "in memory", l)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	e.checkpoint(m)

	onDisk, err := e.dm.Read(0)
	if err != nil {
		t.Fatalf("page 0 is not in the data file: %v", err)
	}
	got, err := onDisk.Get(0)
	if err != nil || string(got) != "in memory" {
		t.Errorf("page 0 on disk, slot 0 = %q, %v, want \"in memory\"", got, err)
	}
	if onDisk.LSN() != uint64(l) {
		t.Errorf("LSN of the page on disk = %d, want %d", onDisk.LSN(), l)
	}
}

// TestCheckpointTwice : the control file follows the last one, the first record
// stays in the log (nothing is removed).
func TestCheckpointTwice(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	first := e.checkpoint(m)
	tx := m.Begin()
	_, _ = tx.Append(ins(1, 0, 0, "x"))
	second := e.checkpoint(m)
	if second <= first {
		t.Fatalf("second checkpoint at %d, first at %d", second, first)
	}
	if got := e.control(); got != second {
		t.Errorf("control file = %d, want the second (%d)", got, second)
	}
	if cp := e.checkpointBody(first); cp.RedoLSN != first {
		t.Errorf("the first record changed: %+v", cp)
	}
	cp := e.checkpointBody(second)
	if cp.RedoLSN <= first || len(cp.Txs) != 1 {
		t.Errorf("second checkpoint = %+v, want a RedoLSN after the first and one transaction", cp)
	}
}

// TestCheckpointFailure : a checkpoint that cannot be written is an error, and the
// control file keeps pointing at the previous one.
func TestCheckpointFailure(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	first := e.checkpoint(m)
	if err := e.log.Close(); err != nil {
		t.Fatal(err)
	}
	if lsn, err := Checkpoint(e.log, e.pool, m); err == nil {
		t.Errorf("Checkpoint on a closed log = %d, nil, want an error", lsn)
	}
	if got := e.control(); got != first {
		t.Errorf("control file = %d, want the previous checkpoint (%d)", got, first)
	}
}

// ---- starting at the checkpoint ----------------------------------------------

// crashAndRecover is a restart: the pool is lost, the log is what was flushed.
func (e *env) crashAndRecover() (*env, Stats) {
	e.t.Helper()
	e.flush()
	e2 := e.reopen()
	st, err := Recover(e2.log, e2.pool)
	if err != nil {
		e.t.Fatalf("Recover: %v", err)
	}
	return e2, st
}

// TestRecoverStartsAtTheCheckpoint : what is before the checkpoint is in the data
// file, and recovery does not read it. The same log, recovered without the control
// file, is read from its first record.
func TestRecoverStartsAtTheCheckpoint(t *testing.T) {
	for _, withControl := range []bool{true, false} {
		name := "with the control file"
		if !withControl {
			name = "without the control file"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			m := txn.NewManager(e.log, 1)
			tx1 := m.Begin()
			l1, _ := tx1.Append(ins(1, 0, 0, "before"))
			e.putOnPage(0, 0, "before", l1)
			if err := tx1.Commit(); err != nil {
				t.Fatal(err)
			}
			e.checkpoint(m)
			tx2 := m.Begin()
			_, _ = tx2.Append(ins(1, 0, 1, "after"))
			if err := tx2.Commit(); err != nil {
				t.Fatal(err)
			}
			if !withControl {
				if err := os.Remove(filepath.Join(e.logDir(), "checkpoint.ctl")); err != nil {
					t.Fatal(err)
				}
			}

			e2, st := e.crashAndRecover()

			got, _ := e2.tuples(0)
			wantTuples(t, got, map[uint16]string{0: "before", 1: "after"})
			if withControl {
				// the checkpoint record, then the insert and the commit of tx2
				wantStats(t, st, Stats{Records: 3, Redone: 1, Committed: 1, NextTxID: 3})
			} else {
				// insert and commit of tx1, the checkpoint, insert and commit of tx2
				wantStats(t, st, Stats{Records: 5, Redone: 1, Skipped: 1, Committed: 2, NextTxID: 3})
			}
		})
	}
}

// TestRecoverNextTxIDComesFromTheCheckpoint : the records that carried the ids are
// not read, so the checkpoint must say.
func TestRecoverNextTxIDComesFromTheCheckpoint(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 50)
	tx := m.Begin()
	_, _ = tx.Append(ins(1, 0, 0, "x"))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	e.checkpoint(m)

	_, st := e.crashAndRecover()

	if st.NextTxID != 51 {
		t.Errorf("NextTxID = %d, want 51 (the id after the one of the transaction before the checkpoint)", st.NextTxID)
	}
}

// TestRecoverNextTxIDAfterTheCheckpoint : an id that is in the log after the
// checkpoint wins over the one of the checkpoint.
func TestRecoverNextTxIDAfterTheCheckpoint(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	e.checkpoint(m)
	for i := range 3 {
		tx := m.Begin()
		_, _ = tx.Append(ins(1, 0, uint16(i), "x"))
		_ = tx.Abort()
	}
	_, st := e.crashAndRecover()
	if st.NextTxID != 4 {
		t.Errorf("NextTxID = %d, want 4", st.NextTxID)
	}
}

// TestRecoverUndoesATransactionThatBeganBeforeTheCheckpoint : the loser has two
// changes before the checkpoint (in the data file) and one after (not). The undo
// goes back before the RedoLSN to find the first two: the checkpoint gave it the
// last record of the transaction, and the PrevLSN chain does the rest.
func TestRecoverUndoesATransactionThatBeganBeforeTheCheckpoint(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	win := m.Begin()
	w, _ := win.Append(ins(1, 0, 0, "committed"))
	e.putOnPage(0, 0, "committed", w)
	if err := win.Commit(); err != nil {
		t.Fatal(err)
	}
	loser := m.Begin()
	l1, _ := loser.Append(ins(1, 0, 1, "loser 1"))
	e.putOnPage(0, 1, "loser 1", l1)
	l2, _ := loser.Append(ins(1, 0, 2, "loser 2"))
	e.putOnPage(0, 2, "loser 2", l2)
	e.checkpoint(m)
	l3, _ := loser.Append(ins(1, 0, 3, "loser 3")) // after the checkpoint: the page does not have it
	e.flush()
	end := e.log.EndLSN()

	e2, st := e.crashAndRecover()

	wantStats(t, st, Stats{Records: 2, Redone: 1, Losers: 1, Undone: 3, NextTxID: 3})
	got, h := e2.tuples(0)
	wantTuples(t, got, map[uint16]string{0: "committed"})
	if h.NumSlots != 4 {
		t.Errorf("NumSlots = %d, want 4", h.NumSlots)
	}
	cs := compensations(t, e2.records(end))
	if len(cs) != 3 {
		t.Fatalf("%d compensation records, want 3: %+v", len(cs), cs)
	}
	wantCLR(t, cs[0], clr{lsn: end, prev: l3, tx: loser.ID(), typ: wal.TypeUndoInsert, page: 0, slot: 3, undoNext: l2, tuple: "loser 3"})
	wantCLR(t, cs[1], clr{lsn: cs[1].lsn, prev: cs[0].lsn, tx: loser.ID(), typ: wal.TypeUndoInsert, page: 0, slot: 2, undoNext: l1, tuple: "loser 2"})
	wantCLR(t, cs[2], clr{lsn: cs[2].lsn, prev: cs[1].lsn, tx: loser.ID(), typ: wal.TypeUndoInsert, page: 0, slot: 1, undoNext: wal.InvalidLSN, tuple: "loser 1"})
}

// TestRecoverUndoesAnAbortedTransactionBeforeTheCheckpoint : an Abort undoes
// nothing. The change is in the data file and the Abort is before the RedoLSN: the
// checkpoint is the only thing that tells recovery that it is still to be undone.
func TestRecoverUndoesAnAbortedTransactionBeforeTheCheckpoint(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	tx := m.Begin()
	l, _ := tx.Append(ins(1, 0, 0, "aborted"))
	e.putOnPage(0, 0, "aborted", l)
	if err := tx.Abort(); err != nil {
		t.Fatal(err)
	}
	abort := tx.LastLSN()
	e.checkpoint(m)
	e.flush()
	end := e.log.EndLSN()

	e2, st := e.crashAndRecover()

	wantStats(t, st, Stats{Records: 1, Losers: 1, Undone: 1, NextTxID: 2})
	got, _ := e2.tuples(0)
	wantTuples(t, got, map[uint16]string{})
	cs := compensations(t, e2.records(end))
	if len(cs) != 1 {
		t.Fatalf("%d compensation records, want 1: %+v", len(cs), cs)
	}
	wantCLR(t, cs[0], clr{lsn: end, prev: abort, tx: tx.ID(), typ: wal.TypeUndoInsert, page: 0, slot: 0, undoNext: wal.InvalidLSN, tuple: "aborted"})
}

// TestRecoverUndoesADeleteBeforeTheCheckpoint : the same for a Delete, whose undo
// puts the tuple back.
func TestRecoverUndoesADeleteBeforeTheCheckpoint(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	creator := m.Begin()
	c, _ := creator.Append(ins(1, 0, 0, "alice"))
	e.putOnPage(0, 0, "alice", c)
	if err := creator.Commit(); err != nil {
		t.Fatal(err)
	}
	loser := m.Begin()
	d, _ := loser.Append(del(1, 0, 0, "alice"))
	p, err := e.pool.RecoverPage(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(0); err != nil {
		t.Fatal(err)
	}
	p.SetLSN(uint64(d))
	if err := e.pool.Unpin(0, true); err != nil {
		t.Fatal(err)
	}
	e.checkpoint(m)

	e2, st := e.crashAndRecover()

	wantStats(t, st, Stats{Records: 1, Losers: 1, Undone: 1, NextTxID: 3})
	got, _ := e2.tuples(0)
	wantTuples(t, got, map[uint16]string{0: "alice"})
}

// TestRecoverTwiceFromTheCheckpoint : a second recovery finds the same checkpoint
// and has nothing to undo: the compensation records written by the first are
// after the RedoLSN, and they are repeated, not undone.
func TestRecoverTwiceFromTheCheckpoint(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	tx := m.Begin()
	l, _ := tx.Append(ins(1, 0, 0, "loser"))
	e.putOnPage(0, 0, "loser", l)
	e.checkpoint(m)

	e2, first := e.crashAndRecover()
	if first.Undone != 1 {
		t.Fatalf("first recovery: %+v, want 1 undone", first)
	}
	end := e2.log.EndLSN()
	e3, second := e2.crashAndRecover()

	if second.Undone != 0 {
		t.Errorf("second recovery undid %d changes, want 0: %+v", second.Undone, second)
	}
	if e3.log.EndLSN() != end {
		t.Errorf("the second recovery wrote in the log (%d, was %d)", e3.log.EndLSN(), end)
	}
	got, _ := e3.tuples(0)
	wantTuples(t, got, map[uint16]string{})
}

// TestRecoverUsesTheLastCheckpoint : there are two, the control file points at the
// second.
func TestRecoverUsesTheLastCheckpoint(t *testing.T) {
	e := newEnv(t)
	m := txn.NewManager(e.log, 1)
	for i := range 3 {
		tx := m.Begin()
		l, _ := tx.Append(ins(1, 0, uint16(i), "x"))
		e.putOnPage(0, uint16(i), "x", l)
		_ = tx.Commit()
		if i == 0 {
			e.checkpoint(m)
		}
	}
	e.checkpoint(m)
	tx := m.Begin()
	_, _ = tx.Append(ins(1, 0, 3, "last"))
	_ = tx.Commit()

	_, st := e.crashAndRecover()

	// the second checkpoint, the insert and the commit after it
	wantStats(t, st, Stats{Records: 3, Redone: 1, Committed: 1, NextTxID: 5})
}

// TestRecoverNeverTakesTheCheckpointForALoser : the record has the TxID 0, which is
// not a transaction. With or without the control file, it is not a loser, and the
// undo has nothing to do for it.
func TestRecoverNeverTakesTheCheckpointForALoser(t *testing.T) {
	for _, withControl := range []bool{true, false} {
		e := newEnv(t)
		m := txn.NewManager(e.log, 1)
		tx := m.Begin()
		_, _ = tx.Append(ins(1, 0, 0, "x"))
		_ = tx.Commit()
		e.checkpoint(m)
		if !withControl {
			if err := os.Remove(filepath.Join(e.logDir(), "checkpoint.ctl")); err != nil {
				t.Fatal(err)
			}
		}
		end := e.log.EndLSN()

		e2, st := e.crashAndRecover()

		if st.Losers != 0 || st.Undone != 0 {
			t.Errorf("control file %v: stats %+v, want no loser and nothing undone", withControl, st)
		}
		if e2.log.EndLSN() != end {
			t.Errorf("control file %v: recovery wrote in the log", withControl)
		}
	}
}

// ---- a control file that cannot be trusted ---------------------------------

// TestRecoverRefusesACorruptControlFile : it must not guess: the segments before
// the checkpoint may be gone.
func TestRecoverRefusesACorruptControlFile(t *testing.T) {
	e := newEnv(t)
	e.checkpoint(txn.NewManager(e.log, 1))
	path := filepath.Join(e.logDir(), "checkpoint.ctl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[10] ^= 0xFF
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	e.flush()
	e2 := e.reopen()
	if st, err := Recover(e2.log, e2.pool); !errors.Is(err, wal.ErrCorrupt) {
		t.Errorf("Recover = %+v, %v, want wal.ErrCorrupt", st, err)
	}
}

// TestRecoverRefusesAControlFileThatPointsNowhere : the LSN is valid for the
// control file, but it is not the LSN of a Checkpoint record of this log.
func TestRecoverRefusesAControlFileThatPointsNowhere(t *testing.T) {
	build := func(t *testing.T) (*env, wal.LSN, wal.LSN) {
		e := newEnv(t)
		m := txn.NewManager(e.log, 1)
		tx := m.Begin()
		insert, _ := tx.Append(ins(1, 0, 0, "x"))
		_ = tx.Commit()
		cp := e.checkpoint(m)
		e.flush()
		return e, insert, cp
	}
	cases := map[string]func(insert, cp, end wal.LSN) wal.LSN{
		"an Insert":              func(insert, _, _ wal.LSN) wal.LSN { return insert },
		"the middle of a record": func(_, cp, _ wal.LSN) wal.LSN { return cp + 3 },
		"the end of the log":     func(_, _, end wal.LSN) wal.LSN { return end },
		"beyond the end":         func(_, _, end wal.LSN) wal.LSN { return end + 1000 },
	}
	for name, target := range cases {
		t.Run(name, func(t *testing.T) {
			e, insert, cp := build(t)
			if err := wal.WriteControl(e.logDir(), target(insert, cp, e.log.EndLSN())); err != nil {
				t.Fatal(err)
			}
			e2 := e.reopen()
			if st, err := Recover(e2.log, e2.pool); !errors.Is(err, ErrInconsistent) {
				t.Errorf("Recover = %+v, %v, want ErrInconsistent", st, err)
			}
		})
	}
}
