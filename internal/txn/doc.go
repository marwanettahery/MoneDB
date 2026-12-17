// Package txn manages transactions: BEGIN / COMMIT / ROLLBACK, isolation
// (MVCC like PostgreSQL) and the lock manager.
//
// For now it only does what the write-ahead log needs: it gives every
// transaction its id, and it writes the records of a transaction in the log,
// chained by PrevLSN, with the COMMIT that makes the transaction durable. Every
// statement runs in a transaction of its own (an implicit transaction); the
// statements BEGIN / COMMIT / ROLLBACK, isolation and locks come later.
package txn
