// Package replication sends the write-ahead log of a primary to its replicas, as
// it is written.
//
// # The idea
//
// The replication is physical: a replica gets the records of the log, in order,
// and appends them to its own log. The LSN of a record is its position in the
// stream, so a replica whose log is the same as the primary's up to a point gives
// every record it receives the same LSN as the primary did. The pages of the
// replica are then brought up to date from its log, like a recovery does.
//
// This package holds both sides: the primary sends (Stream, Serve), the replica
// receives (Follow) and keeps a durable copy of the log. Bringing the pages of the
// replica up to date from that copy comes after.
//
// # The connection
//
// A replica connects (TCP) to the primary and sends where it wants to start (see
// WriteStart): the LSN of the end of its own log, FirstLSN when it is empty. The
// primary answers with the records from there: the ones already durable, and then
// every new one, as soon as it is durable (Log.WaitFlushed). It never sends a
// record that is not durable: a crash of the primary could take it back, and the
// replica would have a record that the primary never had. The stream goes on
// until one of the two sides leaves. The replica sends nothing else.
//
// # A frame
//
// One record per frame, all numbers little endian:
//
//	offset  size  field
//	0       8     LSN of the record
//	8       1     type (never 0)
//	9       8     TxID
//	17      8     PrevLSN
//	25      4     length n of Data (at most wal.MaxDataSize)
//	29      n     Data
//
// The start sent by the replica is one number of 8 bytes: the LSN.
package replication

import "errors"

// Errors returned by the package.
var (
	// ErrBadFrame is returned by ReadRecord for a frame that cannot be one: a
	// type 0, or a length of Data above wal.MaxDataSize.
	ErrBadFrame = errors.New("replication: bad frame")
	// ErrBadStart is returned by Stream for a start that is not the LSN of a
	// record of the log (the middle of a record, for instance).
	ErrBadStart = errors.New("replication: the start is not the LSN of a record")
	// ErrDiverged is returned by Follow when the primary sends a record whose LSN
	// is not the end of the log of the replica: the two logs are not the same up
	// to there, and nothing can be repaired by receiving more.
	ErrDiverged = errors.New("replication: the log of the replica differs from the primary's")
	// ErrAhead is returned by Stream for a start after the end of the durable
	// log of the primary: the replica has records that the primary does not have.
	ErrAhead = errors.New("replication: the replica is ahead of the primary")
)
