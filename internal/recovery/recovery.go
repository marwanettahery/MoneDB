package recovery

import (
	"errors"
	"fmt"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// ErrInconsistent is returned when the log and the pages cannot both be right:
// a record places a tuple in a slot that the page cannot give it, or deletes a
// slot that the page does not have. It is the sign of a corrupt database (a page
// that is newer than its log, a log that is not the one of the file), which
// recovery does not try to repair.
var ErrInconsistent = errors.New("recovery: the log does not match the pages")

// Checkpoint takes a checkpoint (see the package documentation) and returns the
// LSN of its record. The caller must make sure that no statement runs: the pages
// are written while nothing changes them, and no transaction appends a record
// between the moment the checkpoint notes the log and the moment it is written.
//
// In this order:
//
//  1. note the RedoLSN (log.EndLSN), the next TxID (txns.NextTxID) and the
//     unfinished transactions (txns.Unfinished);
//  2. write every dirty page to disk (pool.FlushAll);
//  3. append the Checkpoint record, under the TxID 0, and flush the log;
//  4. write its LSN in the control file of the log (wal.WriteControl, in log.Dir()).
//
// If a step fails, the error is returned and the next steps are not done: the
// control file keeps pointing at the previous checkpoint, if there is one. A
// Checkpoint record that was appended is harmless: nothing points at it.
func Checkpoint(log *wal.Log, pool *buffer.Pool, txns *txn.Manager) (wal.LSN, error) {
	checkpoint := wal.Checkpoint{}
	redoLSN := log.EndLSN()
	checkpoint.RedoLSN = redoLSN
	checkpoint.NextTxID = txns.NextTxID()
	checkpoint.Txs = txns.Unfinished()
	if err := pool.FlushAll(); err != nil {
		return wal.InvalidLSN, fmt.Errorf("flush pages: %w", err)
	}
	encodedCheckpoint := checkpoint.Encode()
	checkpointRecord := wal.Record{
		Type: wal.TypeCheckpoint,
		TxID: 0,
		Data: encodedCheckpoint,
	}
	lsn, err := log.Append(checkpointRecord)
	if err != nil {
		return wal.InvalidLSN, fmt.Errorf("append checkpoint record: %w", err)
	}
	if err := log.Flush(lsn); err != nil {
		return wal.InvalidLSN, fmt.Errorf("flush checkpoint record: %w", err)
	}
	if err := wal.WriteControl(log.Dir(), lsn); err != nil {
		return wal.InvalidLSN, fmt.Errorf("write control file: %w", err)
	}
	return lsn, nil

}

// startPoint tells where recovery starts. It reads the control file of the log: if
// there is none it returns found false (read the log from wal.FirstLSN). Otherwise
// it reads the Checkpoint record that the file points at, and returns it with
// found true.
//
// It returns wal.ErrCorrupt (as the control file reports it) when the file is
// invalid, and an ErrInconsistent when it points at something that is not a
// Checkpoint record: beyond the end of the log, at the middle of a record, or at a
// record of another type.
func startPoint(log *wal.Log) (cp wal.Checkpoint, found bool, err error) {
	recoveredLSN, err := wal.ReadControl(log.Dir())
	if err != nil {
		return cp, false, fmt.Errorf("read control file: %w", err)
	}
	if recoveredLSN == wal.InvalidLSN {
		return cp, false, nil
	}
	r, err := log.NewReader(recoveredLSN)
	if err != nil {
		return cp, false, fmt.Errorf("read checkpoint record at LSN %d: %w", recoveredLSN, err)
	}
	defer func() { _ = r.Close() }()
	if !r.Next() {
		if err := r.Err(); err != nil {
			return cp, false, fmt.Errorf("read checkpoint record at LSN %d: %w", recoveredLSN, err)
		}
		return cp, false, fmt.Errorf("%w: no record at LSN %d", ErrInconsistent, recoveredLSN)
	}
	record := r.Record()
	if record.Type != wal.TypeCheckpoint {
		return cp, false, fmt.Errorf("%w: record at LSN %d is type %v, not Checkpoint", ErrInconsistent, recoveredLSN, record.Type)
	}
	body, err := wal.DecodeBody(record)
	if err != nil {
		return cp, false, fmt.Errorf("decode checkpoint record at LSN %d: %w", recoveredLSN, err)
	}
	cp, ok := body.(wal.Checkpoint)
	if !ok {
		return cp, false, fmt.Errorf("%w: record at LSN %d is type %v, not Checkpoint", ErrInconsistent, recoveredLSN, record.Type)
	}
	return cp, true, nil

}

// Stats says what Recover found and did.
type Stats struct {
	// Records is the number of records of the log.
	Records int
	// Redone is the number of records that changed a page and were applied
	// (Insert, Delete, LinkPage).
	Redone int
	// Skipped is the number of records that changed a page and that the page
	// already had.
	Skipped int
	// Committed is the number of transactions with a Commit record.
	Committed int
	// Losers is the number of transactions without a Commit record: the ones that
	// were running at the crash, the ones that aborted, and the ones that an earlier
	// recovery already rolled back.
	Losers int
	// Undone is the number of changes of the losers that this recovery undid: the
	// compensation records it wrote (UndoInsert, UndoDelete). A change that an
	// earlier recovery undid is not counted.
	Undone int
	// NextTxID is the id the next transaction must have so that no id of the log
	// is reused: one more than the largest TxID of the log, or 1 for an empty log.
	NextTxID uint64
}

// Recover repairs the pages of the database after a crash, from the log, and
// reports what it found.
//
// It makes four steps, in this order:
//
//  1. analysis: a pass over the log to find the transactions and, for the losers,
//     where their undo has to start (analyze);
//  2. redo: a second pass that applies to the pages what they lack, the changes
//     of the losers included (redo);
//  3. undo: the changes of the losers are undone, newest first, each undo being
//     written in the log as a compensation record (undo);
//  4. the pages are written to disk (pool.FlushAll), so that the next start does
//     not redo the same work.
//
// It writes in the log only the compensation records of the undo (none when there
// is no loser with a change left to undo, in particular on a second recovery),
// and flushes them. pool must be connected to log (SetLog), and not
// be used by anyone else: Recover runs before the catalog is opened. It returns
// the first error it meets (ErrInconsistent, wal.ErrUnknownType for a record that
// it does not know, or an error of the log or of the disk); the database must not
// be used then.
func Recover(log *wal.Log, pool *buffer.Pool) (Stats, error) {
	cp, found, err := startPoint(log)
	if err != nil {
		return Stats{}, fmt.Errorf("start point: %w", err)
	}
	if !found {
		cp = wal.Checkpoint{RedoLSN: wal.FirstLSN, NextTxID: 1}
	}
	a, err := analyze(log, cp.RedoLSN, &cp)
	if err != nil {
		return Stats{}, fmt.Errorf("analysis: %w", err)
	}
	redone, skipped, err := redo(log, pool, cp.RedoLSN)
	if err != nil {
		return Stats{}, fmt.Errorf("redo: %w", err)
	}
	undone, err := undo(log, pool, a.undo)
	if err != nil {
		return Stats{}, fmt.Errorf("undo: %w", err)
	}
	if err := pool.FlushAll(); err != nil {
		return Stats{}, fmt.Errorf("flush: %w", err)
	}
	return Stats{
		Records:   a.records,
		Redone:    redone,
		Skipped:   skipped,
		Committed: a.committed,
		Losers:    a.losers,
		NextTxID:  a.nextTxID,
		Undone:    undone,
	}, nil
}

// analysis is what the first pass learns from the log.
type analysis struct {
	records   int    // records read
	nextTxID  uint64 // largest TxID + 1, 1 for an empty log
	committed int    // transactions with a Commit
	losers    int    // transactions without
	// undo holds the losers that still have a change to undo, by TxID.
	undo map[uint64]loser
}

// loser is a transaction without a Commit record, as the analysis saw it.
type loser struct {
	// last is the LSN of its last record, whatever it is: the PrevLSN of the
	// next record that recovery writes for it.
	last wal.LSN
	// next is the LSN of the next record to undo: the last record that is not
	// an Abort and that no compensation record has undone yet (a compensation
	// record says where the undo goes on, its UndoNext). InvalidLSN when nothing
	// is left to undo.
	next wal.LSN
}

// analyze reads the log of log, from start, and counts. It finds the
// transactions without a Commit and, for each one, the record where its undo
// starts (see loser). Only the compensation records have their body decoded, for
// their UndoNext: for any other record the header (TxID, Type) is enough.
//
// start is where the pass begins: wal.FirstLSN, or the RedoLSN of a checkpoint. cp
// is that checkpoint, nil when there is none; the analysis then begins with what
// the record says: nextTxID is at least cp.NextTxID, and the transactions cp.Txs
// are losers from the start (they count in losers), whose undo starts at their
// LastLSN (last and next are both LastLSN: the undo jumps over an Abort by itself).
// The records that follow update them like the others. A record of TxID 0 belongs
// to no transaction (a Checkpoint): it counts in records, and it is never a loser.
func analyze(log *wal.Log, start wal.LSN, cp *wal.Checkpoint) (analysis, error) {
	a := analysis{}
	a.undo = make(map[uint64]loser)
	seenTxIDsWithoutCommit := make(map[uint64]bool)
	r, err := log.NewReader(start)
	if err != nil {
		return a, err
	}
	defer func() { _ = r.Close() }()
	if cp != nil {
		a.nextTxID = cp.NextTxID
		for _, tx := range cp.Txs {
			a.undo[tx.TxID] = loser{last: tx.LastLSN, next: tx.LastLSN}
			seenTxIDsWithoutCommit[tx.TxID] = true
		}
	} else {
		a.nextTxID = 1
	}

	for r.Next() {
		record := r.Record()
		if record.TxID == 0 { // belongs to no transaction (a Checkpoint): never a loser
			a.records++
			continue
		}
		seenTxIDsWithoutCommit[record.TxID] = true
		if record.Type == wal.TypeCommit {
			a.committed++
			delete(seenTxIDsWithoutCommit, record.TxID)
			delete(a.undo, record.TxID)
		} else {
			l, ok := a.undo[record.TxID]
			if !ok {
				l = loser{}
			}
			l.last = record.LSN
			if record.Type != wal.TypeAbort { // an Abort is not a change to undo
				l.next = record.LSN
			}
			a.undo[record.TxID] = l
		}
		if record.Type == wal.TypeUndoInsert || record.Type == wal.TypeUndoDelete {
			decodedRecord, err := wal.DecodeBody(record)
			if err != nil {
				return a, fmt.Errorf("record at LSN %d: %w", record.LSN, err)
			}
			switch b := decodedRecord.(type) {
			case wal.UndoInsert:
				l := a.undo[record.TxID]
				l.next = b.UndoNext
				a.undo[record.TxID] = l
			case wal.UndoDelete:
				l := a.undo[record.TxID]
				l.next = b.UndoNext
				a.undo[record.TxID] = l
			default:
				return a, fmt.Errorf("unexpected record type %v for undo record at LSN %d", record.Type, record.LSN)
			}
		}
		if record.TxID >= a.nextTxID {
			a.nextTxID = record.TxID + 1
		}
		a.records++

	}
	if err := r.Err(); err != nil {
		return a, err
	}
	a.losers = len(seenTxIDsWithoutCommit)
	// A loser with nothing left to undo (an earlier recovery rolled it back) is
	// still a loser, but the undo has nothing to do for it.
	for txID, l := range a.undo {
		if l.next == wal.InvalidLSN {
			delete(a.undo, txID)
		}
	}
	return a, nil

}

// redo reads the log again, from start, and applies every record
// to the pages (see the package documentation). It returns how many records it
// applied and how many the pages already had; the records that change no page
// are in neither. A record of an unknown type is an error: it cannot be skipped
// safely.
func redo(log *wal.Log, pool *buffer.Pool, start wal.LSN) (redone, skipped int, err error) {
	r, err := log.NewReader(start)
	if err != nil {
		return -1, -1, err
	}
	defer func() { _ = r.Close() }()
	for r.Next() {
		record := r.Record()
		applied, relevant, err := redoRecord(pool, record)
		if err != nil {
			return redone, skipped, err
		}
		if !relevant {
			continue
		}
		if applied {
			redone++
		} else {
			skipped++
		}
	}
	return redone, skipped, r.Err()
}

// redoRecord applies one record to the pages. relevant is false for the records
// that are counted as neither applied nor skipped.
func redoRecord(pool *buffer.Pool, record wal.Record) (applied, relevant bool, err error) {
	body, err := wal.DecodeBody(record)
	if err != nil {
		return false, false, fmt.Errorf("record at LSN %d: %w", record.LSN, err)
	}
	switch b := body.(type) {
	case wal.UndoInsert:
		applied, err = redoUndoInsert(pool, record.LSN, b)
	case wal.UndoDelete:
		applied, err = redoUndoDelete(pool, record.LSN, b)
	case wal.Insert:
		applied, err = redoInsert(pool, record.LSN, b)
	case wal.Delete:
		applied, err = redoDelete(pool, record.LSN, b)
	case wal.LinkPage:
		applied, err = redoLinkPage(pool, record.LSN, b)
	case wal.CreateTable:
		if err := redoCreateTable(pool, b); err != nil {
			return false, false, fmt.Errorf("record at LSN %d: %w", record.LSN, err)
		}
		return false, false, nil
	default:
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("record at LSN %d: %w", record.LSN, err)
	}
	return applied, true, nil
}

// redoOnPage is the rule that makes redo idempotent. It gets page id from the
// pool (RecoverPage: the page may not exist yet) and, if its LSN is lower than
// lsn, calls change on it, gives it the LSN lsn and unpins it dirty. It returns
// whether the change was applied. A page that has lsn already is left alone and
// unpinned clean. When change fails the page is unpinned clean, left as it was,
// and the error is returned.
func redoOnPage(pool *buffer.Pool, id page.ID, lsn wal.LSN, change func(p *page.Page) error) (bool, error) {
	p, err := pool.RecoverPage(id)
	if err != nil {
		return false, err
	}
	if p.LSN() >= uint64(lsn) {
		if err := pool.Unpin(id, false); err != nil {
			return false, err
		}
		return false, nil
	}
	if err := change(p); err != nil {
		_ = pool.Unpin(id, false) // the error of change is the one to report
		return false, err
	}
	p.SetLSN(uint64(lsn))
	if err := pool.Unpin(id, true); err != nil {
		return false, err
	}
	return true, nil

}

// redoInsert redoes an Insert: the tuple goes to the slot of the record. The
// slots of a page are given in order, so the page must give exactly the slot of
// the record (the next one, NumSlots); otherwise the log and the page disagree
// and it is an ErrInconsistent.
func redoInsert(pool *buffer.Pool, lsn wal.LSN, b wal.Insert) (bool, error) {
	return redoOnPage(pool, page.ID(b.Page), lsn, func(p *page.Page) error {
		h, err := p.Header()
		if err != nil {
			return err
		}
		if h.NumSlots != b.Slot {
			return fmt.Errorf("%w: insert at slot %d of page %d, which has %d slots",
				ErrInconsistent, b.Slot, b.Page, h.NumSlots)
		}
		if _, err := p.Insert(b.Tuple); err != nil {
			return fmt.Errorf("%w: insert at slot %d of page %d: %v",
				ErrInconsistent, b.Slot, b.Page, err)
		}
		return nil
	})
}

// redoDelete redoes a Delete: the slot of the record is deleted. A slot that the
// page does not have is an ErrInconsistent; one that is deleted already is fine
// (deleting is idempotent).
func redoDelete(pool *buffer.Pool, lsn wal.LSN, b wal.Delete) (bool, error) {
	return redoOnPage(pool, page.ID(b.Page), lsn, func(p *page.Page) error {
		h, err := p.Header()
		if err != nil {
			return err
		}
		if b.Slot >= h.NumSlots {
			return fmt.Errorf("%w: delete of slot %d of page %d, which has %d slots",
				ErrInconsistent, b.Slot, b.Page, h.NumSlots)
		}
		return p.Delete(b.Slot)
	})
}

// redoLinkPage redoes a LinkPage: the NextPage of b.Page becomes b.Next. The page
// b.Next must exist when the redo is over, whether the link was applied or the
// page had it already (page allocation is not logged, and may be lost on its own).
func redoLinkPage(pool *buffer.Pool, lsn wal.LSN, b wal.LinkPage) (bool, error) {
	applied, err := redoOnPage(pool, page.ID(b.Page), lsn, func(p *page.Page) error {
		h, err := p.Header()
		if err != nil {
			return err
		}
		h.NextPage = page.ID(b.Next)
		p.SetHeader(h)
		return nil
	})
	if err != nil {
		return false, err
	}
	// Next must exist whether the link was applied or the page had it already.
	if _, err := pool.RecoverPage(page.ID(b.Next)); err != nil {
		return false, err
	}
	if err := pool.Unpin(page.ID(b.Next), false); err != nil {
		return false, err
	}
	return applied, nil
}

// redoCreateTable redoes a CreateTable: the first page of the table must exist.
// The page was allocated without a record, and the table may have no row yet.
// Nothing is applied to it, so the LSN of the page does not change.
func redoCreateTable(pool *buffer.Pool, b wal.CreateTable) error {
	id := page.ID(b.FirstPage)
	if _, err := pool.RecoverPage(id); err != nil {
		return err
	}
	return pool.Unpin(id, false)
}

// undo rolls back the losers: the changes they made that no compensation record
// has undone yet, from the newest to the oldest, whatever the transaction (so
// that the pages go back the way they came). For each change it appends to the
// log a compensation record (see wal.UndoInsert), under the TxID of the loser and
// chained to its last record, then applies the undo to the page, which takes the
// LSN of the compensation record. When it is over the log is flushed.
//
// Following the chain of a loser (PrevLSN) from loser.next:
//   - an Insert is undone: the tuple is removed (an UndoInsert);
//   - a Delete is undone: the tuple is put back (an UndoDelete);
//   - the other records (LinkPage, CreateTable, DropTable, Abort) are not undone,
//     they are jumped over: a page that was linked stays linked, a table is
//     created or dropped by the Insert and Delete of the system heap file.
//
// It returns how many changes it undid. A slot that is already deleted when an
// Insert is undone is fine. A Delete whose tuple is not the one on the page, or
// that designates a slot the page does not have, is an ErrInconsistent.
func undo(log *wal.Log, pool *buffer.Pool, losers map[uint64]loser) (int, error) {
	undone := 0
outer:
	for {
		txCandidate := uint64(0)
		lCandidate := loser{}
		for tx, l := range losers {
			if l.next > lCandidate.next && l.next != wal.InvalidLSN {
				txCandidate = tx
				lCandidate = l
			}
		}
		if txCandidate == 0 || lCandidate == (loser{}) {
			break outer // no loser has a change left to undo
		}
		l := lCandidate
		tx := txCandidate
		reader, err := log.NewReader(l.next)
		if err != nil {
			return 0, fmt.Errorf("read record at LSN %d: %w", l.next, err)
		}
		if !reader.Next() { // the record must exist, it is in the log
			err := reader.Err()
			_ = reader.Close()
			if err != nil {
				return 0, fmt.Errorf("read record at LSN %d: %w", l.next, err)
			}
			return 0, fmt.Errorf("read record at LSN %d: %w", l.next, ErrInconsistent)
		}
		record := reader.Record()
		if err := reader.Close(); err != nil { // the record is in memory, no need to keep the reader
			return 0, fmt.Errorf("close reader at LSN %d: %w", l.next, err)
		}
		if record.LSN != l.next {
			return 0, fmt.Errorf("%w: read record at LSN %d, expected %d", ErrInconsistent, record.LSN, l.next)
		}
		if record.TxID != tx {
			return 0, fmt.Errorf("%w: read record at LSN %d, expected TxID %d, got %d", ErrInconsistent, record.LSN, tx, record.TxID)
		}
		decodedRecord, err := wal.DecodeBody(record)
		if err != nil {
			return 0, fmt.Errorf("decode record at LSN %d: %w", l.next, err)
		}
		switch b := decodedRecord.(type) {
		case wal.Insert:
			clr := wal.UndoInsert{
				RelID:    b.RelID,
				Page:     b.Page,
				Slot:     b.Slot,
				UndoNext: record.PrevLSN, // the next record of the transaction to undo
				Tuple:    b.Tuple,
			}
			// Check first that the page accepts the undo (nothing is changed): if it
			// does not, no compensation record must be written in the log.
			pageID := page.ID(b.Page)
			p, err := pool.RecoverPage(pageID)
			if err != nil {
				return 0, fmt.Errorf("undo insert at LSN %d: %w", record.LSN, err)
			}
			h, err := p.Header()
			if unpinErr := pool.Unpin(pageID, false); unpinErr != nil {
				return 0, fmt.Errorf("undo insert at LSN %d: %w", record.LSN, unpinErr)
			}
			if err != nil {
				return 0, fmt.Errorf("undo insert at LSN %d: %w", record.LSN, err)
			}
			if b.Slot >= h.NumSlots {
				return 0, fmt.Errorf("%w: undo insert at LSN %d: slot %d of page %d, which has %d slots",
					ErrInconsistent, record.LSN, b.Slot, b.Page, h.NumSlots)
			}
			// Write-ahead: the compensation record goes in the log first, the page
			// takes its LSN.
			clrLSN, err := log.Append(wal.NewRecord(record.TxID, l.last, clr))
			if err != nil {
				return 0, fmt.Errorf("append undo insert at LSN %d: %w", record.LSN, err)
			}
			ok, err := redoUndoInsert(pool, clrLSN, clr)
			if err != nil {
				return 0, fmt.Errorf("undo insert at LSN %d: %w", record.LSN, err)
			}
			if !ok {
				return 0, fmt.Errorf("%w: undo insert at LSN %d: the page already has the record", ErrInconsistent, record.LSN)
			}
			l.last = clrLSN
			l.next = record.PrevLSN
			undone++

		case wal.Delete:
			clr := wal.UndoDelete{
				RelID:    b.RelID,
				Page:     b.Page,
				Slot:     b.Slot,
				UndoNext: record.PrevLSN,
				Tuple:    b.Tuple,
			}
			// Check first that the page accepts the undo, on a copy of the page: if
			// it does not, no compensation record must be written in the log.
			pageID := page.ID(b.Page)
			p, err := pool.RecoverPage(pageID)
			if err != nil {
				return 0, fmt.Errorf("undo delete at LSN %d: %w", record.LSN, err)
			}
			probe := *p // copied before Unpin: the frame can be reused after it
			if err := pool.Unpin(pageID, false); err != nil {
				return 0, fmt.Errorf("undo delete at LSN %d: %w", record.LSN, err)
			}
			if err := probe.Restore(b.Slot, b.Tuple); err != nil {
				if errors.Is(err, page.ErrInvalidSlot) || errors.Is(err, page.ErrTupleMismatch) {
					err = fmt.Errorf("%w: %w", ErrInconsistent, err)
				}
				return 0, fmt.Errorf("undo delete at LSN %d: %w", record.LSN, err)
			}
			clrLSN, err := log.Append(wal.NewRecord(record.TxID, l.last, clr))
			if err != nil {
				return 0, fmt.Errorf("append undo delete at LSN %d: %w", record.LSN, err)
			}
			ok, err := redoUndoDelete(pool, clrLSN, clr)
			if err != nil {
				return 0, fmt.Errorf("undo delete at LSN %d: %w", record.LSN, err)
			}
			if !ok {
				return 0, fmt.Errorf("%w: undo delete at LSN %d: the page already has the record", ErrInconsistent, record.LSN)
			}
			l.last = clrLSN
			l.next = record.PrevLSN
			undone++
		default:
			l.next = record.PrevLSN // jump over the record, it is not a change to undo
		}
		losers[tx] = l
	}
	// The compensation records must be on disk before Recover goes on: after a
	// crash the next recovery must find them, and not undo the same changes again.
	if err := log.Flush(log.EndLSN()); err != nil {
		return undone, fmt.Errorf("flush the compensation records: %w", err)
	}
	return undone, nil
}

// redoUndoInsert redoes an UndoInsert: the slot of the record is deleted, like a
// Delete. It is applied only if the page does not have the record yet.
func redoUndoInsert(pool *buffer.Pool, lsn wal.LSN, b wal.UndoInsert) (bool, error) {
	// The page does the same as for a Delete: the slot is deleted.
	return redoDelete(pool, lsn, wal.Delete{RelID: b.RelID, Page: b.Page, Slot: b.Slot, Tuple: b.Tuple})
}

// redoUndoDelete redoes an UndoDelete: the tuple of the record is put back in its
// slot (page.Restore). It is applied only if the page does not have the record
// yet; a slot that the page does not have, or that holds another tuple, is an
// ErrInconsistent.
func redoUndoDelete(pool *buffer.Pool, lsn wal.LSN, b wal.UndoDelete) (bool, error) {
	return redoOnPage(pool, page.ID(b.Page), lsn, func(p *page.Page) error {
		err := p.Restore(b.Slot, b.Tuple)
		if errors.Is(err, page.ErrInvalidSlot) || errors.Is(err, page.ErrTupleMismatch) {
			return fmt.Errorf("%w: undo of the delete of slot %d of page %d: %w", ErrInconsistent, b.Slot, b.Page, err)
		}
		return err
	})
}
