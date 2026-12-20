package txn

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

// ErrTxDone is returned when a transaction that was already committed or
// aborted is used again.
var ErrTxDone = errors.New("txn: transaction already committed or aborted")

// Log is what the transactions need from the write-ahead log. *wal.Log is one.
type Log interface {
	// Append adds a record to the log and returns its LSN.
	Append(r wal.Record) (wal.LSN, error)
	// Flush returns once every record up to upTo is on stable storage.
	Flush(upTo wal.LSN) error
}

var _ Log = (*wal.Log)(nil)

// Manager gives the transactions their ids and the log they write to. It is
// safe for concurrent use; a Tx is not (one goroutine at a time).
type Manager struct {
	log   Log
	next  atomic.Uint64
	mu    sync.Mutex         // mutex for the transactions: only one at a time can append to the log
	table map[uint64]wal.LSN // TxID -> last LSN of the transactions running or aborted, not committed
}

// NewManager returns a Manager that writes to log, and whose first transaction
// has the id firstTxID. The id 0 is never given (a record with TxID 0 would
// belong to no transaction): 0 is taken as 1.
//
// A new database starts at 1. Ids must never be reused, because the log holds
// the ids of every transaction since the beginning: after a restart, the caller
// (recovery, later) passes an id greater than any id found in the log.
func NewManager(log Log, firstTxID uint64) *Manager {

	manager := &Manager{}
	manager.table = make(map[uint64]wal.LSN)
	manager.log = log
	if firstTxID == 0 {
		firstTxID = 1
	}
	manager.next.Store(firstTxID)
	return manager
}

// Begin starts a transaction. Nothing is written to the log: the first record
// of the transaction is the first one it appends. Ids are given in increasing
// order, and two concurrent calls never get the same one.
func (m *Manager) Begin() *Tx {
	tx := &Tx{}
	tx.m = m
	tx.id = (m.next.Add(1) - 1)
	return tx

}

// NextTxID is the id that the next call to Begin gives: one more than the id of
// the last transaction started. A checkpoint records it, so that the ids of the
// records that recovery no longer reads are not given twice.
func (m *Manager) NextTxID() uint64 {
	return m.next.Load()
}

// Unfinished returns the transactions that wrote at least one record and have no
// Commit record: the ones that are running, and the ones that aborted (Abort
// undoes nothing, recovery does, so for the log they are still to be undone).
// For each one, LastLSN is the LSN of its last record: the Abort record for an
// aborted transaction, which the undo jumps over. They are sorted by TxID.
//
// A transaction that wrote nothing is not in the result (it has no record to
// undo), and a transaction whose Commit failed is (it is still open). The result
// is a copy: changing it changes nothing in the Manager. It is safe to call while
// other goroutines use the transactions; the answer is a consistent picture of
// one moment, and every record that a transaction appended before the call is
// in it.
func (m *Manager) Unfinished() []wal.TxState {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]wal.TxState, 0, len(m.table))
	for txID, lastLSN := range m.table {

		result = append(result, wal.TxState{TxID: txID, LastLSN: lastLSN})

	}
	slices.SortFunc(result, func(a, b wal.TxState) int {
		if a.TxID < b.TxID {
			return -1
		}
		if a.TxID > b.TxID {
			return 1
		}
		return 0
	})
	return result
}

// Tx is a transaction: its id, and the LSN of the last record it wrote, which
// the next record carries as its PrevLSN.
type Tx struct {
	m       *Manager
	id      uint64
	lastLSN wal.LSN
	done    bool
}

// ID is the id of the transaction: the TxID of its records.
func (t *Tx) ID() uint64 {
	return t.id
}

// LastLSN is the LSN of the last record the transaction wrote, or
// wal.InvalidLSN if it wrote none.
func (t *Tx) LastLSN() wal.LSN {
	if t.lastLSN == 0 {
		return wal.InvalidLSN
	}
	return t.lastLSN

}

// Append writes a record for b in the log, for this transaction: its TxID is the
// id of the transaction and its PrevLSN is LastLSN (see wal.NewRecord). It
// returns the LSN of the record, which becomes LastLSN. When it fails, nothing
// changes: LastLSN is the same. It returns ErrTxDone once the transaction is
// committed or aborted.
func (t *Tx) Append(b wal.Body) (wal.LSN, error) {
	if t.done {
		return wal.InvalidLSN, ErrTxDone
	}
	data := b.Encode()
	typ := b.Type()
	r := wal.Record{}
	r.Data = data
	r.Type = typ
	r.TxID = t.ID()
	r.PrevLSN = t.lastLSN

	lsn, err := t.m.log.Append(r)

	if err != nil {
		return wal.InvalidLSN, err
	}
	t.lastLSN = lsn
	t.m.mu.Lock()
	defer t.m.mu.Unlock()
	t.m.table[t.id] = lsn
	return lsn, nil
}

// Commit makes the transaction durable: it appends a COMMIT record and flushes
// the log up to it, so the changes survive a crash once Commit returned nil.
//
// A transaction that wrote nothing (a SELECT) has nothing to commit: Commit
// writes nothing, flushes nothing, and returns nil. If Append or Flush fails,
// Commit returns that error and the transaction stays open. It returns
// ErrTxDone when the transaction is already committed or aborted.
func (t *Tx) Commit() error {
	if t.done {
		return ErrTxDone
	}
	if t.lastLSN == 0 { // aucun record écrit : rien à valider
		t.done = true
		return nil
	}
	commit := wal.Commit{}
	lsn, err := t.Append(commit)
	if err != nil {
		return err
	}
	err = t.m.log.Flush(lsn)
	if err != nil {
		return err
	}
	t.done = true
	t.m.mu.Lock()
	defer t.m.mu.Unlock()
	delete(t.m.table, t.id)
	return nil
}

// Abort ends the transaction without committing it: it appends an ABORT record
// (not flushed: a crash before it reaches the disk leaves a transaction without
// COMMIT, which recovery rolls back all the same). A transaction that wrote
// nothing writes nothing. It returns ErrTxDone when the transaction is already
// committed or aborted.
//
// Abort does not undo the changes of the transaction. Recovery does, at the next
// start, for every transaction without a Commit record: it is a transaction that
// aborted as much as one that was running at the crash.
func (t *Tx) Abort() error {
	if t.done {
		return ErrTxDone
	}
	if t.lastLSN == 0 { // aucun record écrit : rien à annuler
		t.done = true
		return nil
	}
	abort := wal.Abort{}
	_, err := t.Append(abort)
	if err != nil {
		return err
	}
	t.done = true
	return nil
}
