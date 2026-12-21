// Package wal implements the write-ahead log used for durability and
// crash recovery (ARIES-style redo / undo), and later for logical replication.
//
// # The log
//
// The log is one stream of bytes, cut into segment files of a fixed size
// (SegmentSize). A segment is named after its number, in hexadecimal:
// 0000000000000000.wal, 0000000000000001.wal, ... The stream starts with the
// magic Magic (8 bytes, at the beginning of the first segment) and then holds
// the records one after the other. A record may start in a segment and end in
// the next one.
//
// The LSN (log sequence number) of a record is the offset of its first byte in
// the stream. It grows with every record, never repeats, and is the position
// that recovery and replication use to resume reading. The first record has the
// LSN FirstLSN. InvalidLSN (0) is never the LSN of a record: a page whose LSN is
// 0 was never logged.
//
// # A record
//
// All numbers are little endian:
//
//	offset  size  field
//	0       4     total length of the record, header included
//	4       4     CRC-32C (Castagnoli) of the bytes [8, total)
//	8       1     type (never 0)
//	9       8     TxID, the transaction that wrote the record
//	17      8     PrevLSN, the previous record of the same transaction (0 for the first)
//	25      n     Data, opaque to this package
//
// # What the records hold
//
// This package does not interpret Data, except through the bodies defined in
// body.go (Insert, Delete, Commit, Abort, CreateTable, DropTable, LinkPage,
// UndoInsert, UndoDelete): the types of the records written by the engine, and
// the layout of their Data. A table is
// designated there by its RelID, the stable number given by the catalog.
//
// # The end of the log
//
// A crash can leave a half-written record at the end of the log. The first
// record that is incomplete, or whose length, type or checksum is wrong, is
// the end of the log: it and everything after it are ignored (and removed by
// Open). Nothing is ever reported as an error for that, it is the normal
// state of a log after a crash.
//
// # Durability
//
// Append only adds a record to memory. A record is on stable storage once
// Flush (or Close) returned for its LSN.
//
// # Following the log
//
// A reader that wants the records as they become durable (replication) reads up
// to FlushedLSN, then calls WaitFlushed to be woken when more is durable. Only
// what is durable should be sent elsewhere: a record that is in the files but not
// synced yet can be lost in a crash.
package wal
