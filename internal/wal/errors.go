package wal

import "errors"

// Errors returned by the package.
var (
	// ErrTruncated is returned by decodeRecord when the bytes it is given are
	// the beginning of a record but stop before its end.
	ErrTruncated = errors.New("wal: truncated record")
	// ErrCorrupt is returned for a record that fails its checks (length, type,
	// checksum), and by Open when the files of the log are not a valid log (bad
	// magic, missing segment, segment of the wrong size).
	ErrCorrupt = errors.New("wal: corrupt log")
	// ErrInvalidType is returned by Append for a record of type 0.
	ErrInvalidType = errors.New("wal: invalid record type")
	// ErrRecordTooLarge is returned by Append for a record whose data is
	// larger than MaxDataSize.
	ErrRecordTooLarge = errors.New("wal: record too large")
	// ErrBadLSN is returned by NewReader for an LSN before FirstLSN.
	ErrBadLSN = errors.New("wal: invalid LSN")
	// ErrInvalidOptions is returned by Open for options that cannot work.
	ErrInvalidOptions = errors.New("wal: invalid options")
	// ErrClosed is returned by the methods of a Log that was closed.
	ErrClosed = errors.New("wal: log is closed")
	// ErrBadBody is returned by DecodeBody when the Data of a record is not
	// the encoding of a body of its type (too short, trailing bytes, ...).
	ErrBadBody = errors.New("wal: malformed record body")
	// ErrUnknownType is returned by DecodeBody for a record whose type is not
	// one of the types defined in this package.
	ErrUnknownType = errors.New("wal: unknown record type")
)
