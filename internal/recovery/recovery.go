package recovery

import (
	"errors"
	"fmt"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// ErrInconsistent is returned when the log and the pages cannot both be right:
// a record places a tuple in a slot that the page cannot give it, or deletes a
// slot that the page does not have. It is the sign of a corrupt database (a page
// that is newer than its log, a log that is not the one of the file), which
// recovery does not try to repair.
var ErrInconsistent = errors.New("recovery: the log does not match the pages")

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
	// were running at the crash, and the ones that aborted.
	Losers int
	// NextTxID is the id the next transaction must have so that no id of the log
	// is reused: one more than the largest TxID of the log, or 1 for an empty log.
	NextTxID uint64
}

// Recover repairs the pages of the database after a crash, from the log, and
// reports what it found.
//
// It makes three steps, in this order:
//
//  1. analysis: a pass over the log to find the transactions (analyze);
//  2. redo: a second pass that applies to the pages what they lack (redo);
//  3. the pages are written to disk (pool.FlushAll), so that the next start does
//     not redo the same work.
//
// It writes nothing in the log. pool must be connected to log (SetLog), and not
// be used by anyone else: Recover runs before the catalog is opened. It returns
// the first error it meets (ErrInconsistent, wal.ErrUnknownType for a record that
// it does not know, or an error of the log or of the disk); the database must not
// be used then.
func Recover(log *wal.Log, pool *buffer.Pool) (Stats, error) {
	a, err := analyze(log)
	if err != nil {
		return Stats{}, fmt.Errorf("analysis: %w", err)
	}
	redone, skipped, err := redo(log, pool)
	if err != nil {
		return Stats{}, fmt.Errorf("redo: %w", err)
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
	}, nil
}

// analysis is what the first pass learns from the log.
type analysis struct {
	records   int    // records read
	nextTxID  uint64 // largest TxID + 1, 1 for an empty log
	committed int    // transactions with a Commit
	losers    int    // transactions without
}

// analyze reads the whole log of log, from wal.FirstLSN, and counts. A record
// whose body is not decoded here: only its header (TxID, Type) is needed.
func analyze(log *wal.Log) (analysis, error) {
	a := analysis{}
	seenTxIDsWithoutCommit := make(map[uint64]bool)
	r, err := log.NewReader(wal.FirstLSN)
	if err != nil {
		return a, err
	}
	defer func() { _ = r.Close() }()
	a.nextTxID = 1
	for r.Next() {
		record := r.Record()
		seenTxIDsWithoutCommit[record.TxID] = true
		if record.Type == wal.TypeCommit {
			a.committed++
			delete(seenTxIDsWithoutCommit, record.TxID)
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
	return a, nil

}

// redo reads the whole log again, from wal.FirstLSN, and applies every record
// to the pages (see the package documentation). It returns how many records it
// applied and how many the pages already had; the records that change no page
// are in neither. A record of an unknown type is an error: it cannot be skipped
// safely.
func redo(log *wal.Log, pool *buffer.Pool) (redone, skipped int, err error) {
	r, err := log.NewReader(wal.FirstLSN)
	if err != nil {
		return -1, -1, err
	}
	defer func() { _ = r.Close() }()
	for r.Next() {
		record := r.Record()
		body, err := wal.DecodeBody(record)
		if err != nil {
			return redone, skipped, fmt.Errorf("record at LSN %d: %w", record.LSN, err)
		}
		var applied bool
		switch b := body.(type) {
		case wal.Insert:
			applied, err = redoInsert(pool, record.LSN, b)
		case wal.Delete:
			applied, err = redoDelete(pool, record.LSN, b)
		case wal.LinkPage:
			applied, err = redoLinkPage(pool, record.LSN, b)
		case wal.CreateTable:
			if err := redoCreateTable(pool, b); err != nil {
				return redone, skipped, fmt.Errorf("record at LSN %d: %w", record.LSN, err)
			}
			continue
		default:
			// Commit, Abort, DropTable: they change no page.
			continue
		}
		if err != nil {
			return redone, skipped, fmt.Errorf("record at LSN %d: %w", record.LSN, err)
		}
		if applied {
			redone++
		} else {
			skipped++
		}
	}
	return redone, skipped, r.Err()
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
