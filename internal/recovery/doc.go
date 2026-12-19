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
// The records that change a page are Insert, Delete and LinkPage. A page that the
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
// largest TxID, so that the server does not give an id twice.
//
// # What is not done yet
//
// The changes of the losers are redone with the others, and not undone: the
// atomicity of a statement that was running at the crash comes with the undo
// pass (rollback with compensation records), which is the next step. The log is
// read from its beginning every time: a checkpoint that bounds it comes later.
package recovery
