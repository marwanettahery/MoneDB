package wal

// LSN is the position of a record in the log: the offset of its first byte in
// the stream formed by all the segments. See the package documentation.
type LSN uint64

// InvalidLSN is never the LSN of a record. It is what a page that was never
// logged, or a transaction without a previous record, carries.
const InvalidLSN LSN = 0

// Magic is the first thing in the log: the first 8 bytes of the first segment.
const Magic = "MONEWAL1"

// FirstLSN is the LSN of the first record of a log: it starts right after the magic.
const FirstLSN LSN = LSN(len(Magic))

const (
	// DefaultSegmentSize is the size of a segment when Options does not say.
	DefaultSegmentSize = 16 << 20
	// MinSegmentSize is the smallest size of a segment Open accepts.
	MinSegmentSize = 64
	// MaxDataSize is the largest Data of a record.
	MaxDataSize = 1 << 20
	// recordHeaderSize is the size of the header of a record (see the package documentation).
	recordHeaderSize = 25
)

// Options configures a Log.
type Options struct {
	// SegmentSize is the size in bytes of every segment but the last one.
	// 0 means DefaultSegmentSize. It must be the same every time a log is
	// opened: it is not stored, Open detects a different one when it checks
	// the size of the segments.
	SegmentSize int64
}

// Type tells what a record is about. 0 is invalid. This package does not
// interpret it: the types are defined by the code that writes the log.
type Type uint8

// Record is one entry of the log.
type Record struct {
	// LSN is the position of the record. It is set by the Reader, and ignored
	// by Append (which returns the LSN it gave to the record).
	LSN LSN
	// PrevLSN is the LSN of the previous record of the same transaction, or
	// InvalidLSN. Undo follows this chain backwards.
	PrevLSN LSN
	// TxID is the transaction that wrote the record.
	TxID uint64
	// Type is what the record is about; it must not be 0.
	Type Type
	// Data is the body of the record, opaque to this package. At most MaxDataSize bytes.
	Data []byte
}
