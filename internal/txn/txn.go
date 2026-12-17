package txn

import (
	"errors"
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

// NextTxID returns the id that the next transaction must have so that no id of
// the log is ever reused: one more than the largest TxID of the records of l, or
// 1 for an empty log. A server calls it when it starts, to give the result to
// NewManager.
//
// It reads the records that are in the files of the log (the Reader does not see
// those that are still in the buffer of l), which is all of them right after
// Open. It reads the whole log, which is fine until recovery, which reads it
// anyway, takes this over.
func NextTxID(l *wal.Log) (uint64, error) {
	r, err := l.NewReader(wal.FirstLSN)

	if err != nil {
		return 0, err
	}
	defer func() { _ = r.Close() }()
	var nextTxID uint64
	for r.Next() {
		if r.Record().TxID > nextTxID {
			nextTxID = r.Record().TxID
		}
	}
	if err := r.Err(); err != nil {
		return 0, err
	}
	nextTxID++
	return nextTxID, nil
}

// Manager gives the transactions their ids and the log they write to. It is
// safe for concurrent use; a Tx is not (one goroutine at a time).
type Manager struct {
	log  Log
	next atomic.Uint64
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
	return nil
}

// Abort ends the transaction without committing it: it appends an ABORT record
// (not flushed: a crash before it reaches the disk leaves a transaction without
// COMMIT, which recovery rolls back all the same). A transaction that wrote
// nothing writes nothing. It returns ErrTxDone when the transaction is already
// committed or aborted.
//
// Abort does not undo the changes of the transaction: that comes with recovery,
// which will call it once the changes are undone.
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
