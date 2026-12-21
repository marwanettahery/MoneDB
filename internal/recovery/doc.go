// Package recovery brings the database back to a consistent state when the server
// starts, after a crash (or after a clean stop: the same code runs).
//
// # What a crash leaves
//
// A statement is durable as soon as its COMMIT record is in the log (txn.Commit
// flushes the log). The pages of the database are not: the buffer pool keeps them
// in memory, and writes them when it needs room or when the server stops. After a
// crash the data file is therefore behind the log, by an amount nobody knows: some
// pages are as they were, some are up to date, and the file may even lack pages
// that were allocated but never reached the disk. The log is complete, and is
// written before the pages (see the package buffer), so it is enough to rebuild
// the pages.
//
// # Redo
//
// Recover reads the log from its first record and applies to the pages every
// change that they do not have yet. This is called repeating history: every
// change is applied, whatever the transaction that made it became, so that the
// pages end up exactly as they were at the crash.
//
// A page knows which changes it has: its LSN is the LSN of the last record that
// changed it (see heap.File.Insert). A record is applied to a page if, and only
// if, the LSN of the page is lower than the LSN of the record; the page then gets
// the LSN of the record. This makes redo idempotent: it can be interrupted and
// started again, or run on a database that did not crash, and it does nothing
// that was not needed.
//
// The records that change a page are Insert, Delete, LinkPage and the two
// compensation records of the undo (see below). A page that the
// file does not have, or that is a hole of zeros, is created first
// (buffer.Pool.RecoverPage). CreateTable only makes sure that the first page of
// the table exists; Commit, Abort and DropTable change no page (what a table
// creation or a drop does to the catalog is in the Insert and Delete records of
// the system heap file, RelID 0).
//
// # Analysis
//
// Before redo, a pass over the log finds the transactions: which ones are
// committed (they have a Commit record), which are not (the losers), and the
// largest TxID, so that the server does not give an id twice. For every loser it
// also finds where its undo starts (see below).
//
// # Undo
//
// After redo the pages are in the state of the crash, the changes of the losers
// included: a statement that was running is there half done. The undo pass takes
// these changes back. A loser is a transaction without a Commit record, whether
// it was running at the crash or has an Abort record: the abort of the engine
// only writes that record, it undoes nothing.
//
// The records of a transaction are chained by their PrevLSN. The undo of a loser
// follows that chain backwards, and undoes the Insert (it removes the tuple) and
// the Delete (it puts the tuple back, in the same slot) that it meets. The
// other records are jumped over: a page that was linked stays linked, and a table
// is created or dropped by the Insert and Delete of the system heap file, which
// are undone like the others. The losers are taken together, the newest record
// first, so that the pages go back the way they came.
//
// Each undo is written in the log first, as a compensation record (UndoInsert,
// UndoDelete: package wal), under the TxID of the loser, then applied to the page,
// which takes its LSN. A compensation record says where the undo of the
// transaction goes on (UndoNext, the PrevLSN of the record that was undone) and is
// never undone itself. This is what makes recovery repeatable: if the server dies
// during the undo, the next recovery repeats the compensation records like any
// change of a page, then finds in the log, for each loser, where it stopped, and
// does the rest. A change is never undone twice, and a transaction that is rolled
// back completely has nothing left to undo: a second recovery writes nothing.
//
// # Checkpoint
//
// Reading the whole log at every start takes longer and longer. A checkpoint
// (Checkpoint) bounds it. It must be taken when no statement runs (the server
// holds the lock of the statements): it notes the end of the log (the RedoLSN),
// the next TxID and the transactions that have no Commit (txn.Manager.Unfinished:
// the running ones, and the aborted ones, because an Abort undoes nothing), then
// writes every dirty page to disk (pool.FlushAll). Every change of the log before
// the RedoLSN is then in the data file. It writes a Checkpoint record in the log
// (under the TxID 0, flushed), then the LSN of that record in the control file
// (wal.WriteControl), last: a crash before that leaves the previous checkpoint
// valid, and the control file never points at a record that is not in the log.
//
// Recover asks the control file where the last checkpoint is (wal.ReadControl). No
// file means no checkpoint: the log is read from its first record, as before. With
// a checkpoint, the analysis and the redo start at its RedoLSN, and the analysis
// begins with what the record says: the next TxID, and the transactions that had no
// Commit, for which the undo starts at their last record. The undo then follows the
// PrevLSN of a transaction as far back as it must, even before the RedoLSN: this is
// why the segments before can only be removed when no unfinished transaction needs
// them (a later change).
//
// Stats counts what recovery read: Records, Committed and Losers are about the
// records from the RedoLSN on, plus the transactions that the checkpoint carried.
// The Checkpoint record itself belongs to no transaction (TxID 0): it is never a
// loser. A control file that is invalid (wal.ErrCorrupt), or that does not point at
// a Checkpoint record of the log (ErrInconsistent), stops recovery: it must not
// guess, the segments before the checkpoint may be gone.
//
// # Replaying on a replica
//
// Replay is the redo of Recover without an end: it applies the records of the log
// to the pages as they become durable (wal.Log.WaitFlushed). A replica runs it on
// its own log, which the replication fills with the records of the primary. It
// never undoes anything and never writes in the log.
//
// # What is not done yet
//
// The rollback of a statement that fails while the server runs (the Abort of the
// engine) still undoes nothing: it is undone at the next start only. The segments
// that a checkpoint makes useless are not removed: it comes later. The server
// takes checkpoints by itself (server.Config.CheckpointInterval).
package recovery
