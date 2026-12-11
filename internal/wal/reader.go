package wal

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Reader reads the records of the log one after the other, in LSN order. It is
// used by recovery now, and by logical replication later. It reads the segment
// files directly, so it works on a directory whether or not a Log is open on it.
//
// Usage, like the iterator of the heap:
//
//	r, err := log.NewReader(wal.FirstLSN)
//	if err != nil { ... }
//	defer r.Close()
//	for r.Next() {
//		rec := r.Record()
//		...
//	}
//	if err := r.Err(); err != nil { ... }
//
// The end of the log is not an error: Next returns false, and Err is nil, at the
// first incomplete or corrupt record (see the package documentation), and when
// a segment that should come next does not exist. Err is only for the errors of
// the file system. After Next returned false, EndLSN is the LSN where the log
// ends: where the next record would be appended.
type Reader struct {
	dir     string // directory of the segment files
	segSize int64  // size of a segment

	next LSN    // LSN of the record Next will read next
	cur  Record // record found by the last Next, returned by Record
	err  error  // I/O error that stopped the reading, nil at the end of the log
	done bool   // Next returned false: nothing more to read

	file    *os.File // the segment file in cache (one at a time), nil if none
	fileSeg uint64   // number of the segment held by file
}

// newReader returns a Reader over the segments of dir, whose size is segSize,
// positioned on the record at LSN from. It returns ErrBadLSN when from is
// before FirstLSN. It opens no file: files are opened (and cached, one at a
// time) while reading. Log.NewReader and Open both use it.
//
// Reading n bytes at an LSN may cross the end of a segment, and continue at the
// beginning of the next one (use locate). Fewer bytes than asked means that the
// log ends there.
func newReader(dir string, segSize int64, from LSN) (*Reader, error) {
	r := &Reader{}
	r.dir = dir
	r.segSize = segSize
	if from < FirstLSN {
		return nil, ErrBadLSN
	}
	r.next = from
	return r, nil
}

// readAt fills b with the bytes of the log that start at lsn, continuing in the
// next segments when b crosses the end of a segment. It returns the number of
// bytes read: fewer than len(b), with a nil error, means that the log ends
// there (the file is shorter, or the next segment does not exist). Only a real
// I/O error is returned as an error.
func (r *Reader) readAt(b []byte, lsn LSN) (int, error) {
	total := 0
	for total < len(b) {
		segment, offset := locate(lsn+LSN(total), r.segSize)

		if r.file == nil || r.fileSeg != segment {
			if r.file != nil {
				err := r.file.Close()
				r.file = nil
				if err != nil {
					return total, err
				}
			}
			f, err := os.Open(filepath.Join(r.dir, segmentName(segment)))
			if errors.Is(err, os.ErrNotExist) {
				return total, nil // no such segment: the log ends here
			}
			if err != nil {
				return total, err
			}
			r.file = f
			r.fileSeg = segment
		}

		// Read at most what is left of this segment: the rest is in the next one.
		want := min(len(b)-total, int(r.segSize-offset))
		n, err := r.file.ReadAt(b[total:total+want], offset)
		total += n
		if errors.Is(err, io.EOF) {
			return total, nil // the file is shorter than the segment: the log ends here
		}
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// Next moves to the next record. It returns false at the end of the log or on
// an error (see Err).
func (r *Reader) Next() bool {
	if r.done {
		return false
	}

	// The first 4 bytes of a record are its length. They may already be cut by
	// the end of a segment, readAt takes care of it.
	head := make([]byte, 4)
	n, err := r.readAt(head, r.next)
	if err != nil {
		r.done = true
		r.err = err
		return false
	}
	if n < len(head) {
		r.done = true // the log ends here
		return false
	}

	length := binary.LittleEndian.Uint32(head)
	if length < recordHeaderSize || length > recordHeaderSize+MaxDataSize {
		r.done = true // not a record: the log ends here
		return false
	}

	b := make([]byte, length)
	n, err = r.readAt(b, r.next)
	if err != nil {
		r.done = true
		r.err = err
		return false
	}
	if n < len(b) {
		r.done = true // the last record is incomplete: the log ends here
		return false
	}

	rec, size, err := decodeRecord(b)
	if err != nil {
		r.done = true // corrupt record: the log ends here, it is not an I/O error
		return false
	}
	rec.LSN = r.next
	r.cur = rec
	r.next += LSN(size)
	return true
}

// Record returns the current record, with its LSN set. Valid after Next
// returned true. Its Data is owned by the caller.
func (r *Reader) Record() Record {
	return r.cur
}

// Err returns the error that stopped the reading, if any: an I/O error, never
// the end of the log.
func (r *Reader) Err() error {
	return r.err
}

// EndLSN is the LSN just after the last record Next returned (the LSN passed to
// NewReader before the first call). After Next returned false because the log
// ended, it is the end of the valid log.
func (r *Reader) EndLSN() LSN {
	return r.next
}

// Close closes the file the reader holds, if any. It is safe to call it twice.
func (r *Reader) Close() error {
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}
