package wal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// Log is the write side of the write-ahead log: it appends records, and makes
// them durable. It is safe for concurrent use.
//
// Append adds the encoded record to a buffer in memory and gives it its LSN:
// nothing is written to a file yet. Flush writes the buffer to the segment
// files (cutting it at the end of a segment, and moving on to the next one),
// then syncs. A segment is synced before the next one is started, and the
// directory is synced when a segment file is created, so that a file never
// disappears after a crash.
type Log struct {
	mu      sync.Mutex // protects every field below
	dir     string     // directory of the segment files
	segSize int64      // size of a segment (every one but the last)

	file    *os.File // the segment being written (opened by Flush), nil until then
	fileSeg uint64   // number of the segment held by file

	buf        []byte // encoded records appended but not written to a file yet
	endLSN     LSN    // LSN of the next record: end of buf
	writtenLSN LSN    // everything before is written to the files (maybe not synced)
	flushedLSN LSN    // everything before is synced: durable
	closed     bool
	notify     chan struct{}
}

// wake wakes the goroutines that wait in WaitFlushed: l.mu must be held.
func (l *Log) wake() {
	if l.notify != nil {
		close(l.notify)
	}
	l.notify = nil
}
func listSegments(dir string) ([]uint64, error) {
	segmLists := make([]uint64, 0)
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		segNum, ok := parseSegmentName(file.Name())
		if !ok {
			continue
		}
		segmLists = append(segmLists, segNum)
	}
	slices.Sort(segmLists)
	return segmLists, nil
}
func verifySegments(segments []uint64, dir string, segSize int64) error {
	if len(segments) == 0 {
		return fmt.Errorf("wal: no segment to verify")
	}
	if segments[0] != 0 {
		return ErrCorrupt
	}
	f, err := os.Open(filepath.Join(dir, segmentName(0)))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	buffer := make([]byte, len(Magic))
	n, err := f.Read(buffer)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	// A first segment shorter than the magic is a log that crashed while it was
	// being created: not an error (Open writes the magic again).
	if n == len(Magic) && string(buffer) != Magic {
		return ErrCorrupt
	}
	fInfo, err := f.Stat()
	if err != nil {
		return err
	}
	// Every segment but the last is exactly segSize bytes, the last one is not longer.
	if (len(segments) > 1 && fInfo.Size() != segSize) || fInfo.Size() > segSize {
		return ErrCorrupt
	}
	previous := segments[0]
	for i := 1; i < len(segments); i++ {
		if segments[i]-previous != 1 {
			return ErrCorrupt
		}
		fInfo, err := os.Stat(filepath.Join(dir, segmentName(segments[i])))
		if err != nil {
			return err
		}
		if (i < len(segments)-1 && fInfo.Size() != segSize) || fInfo.Size() > segSize {
			return ErrCorrupt
		}
		previous = segments[i]
	}
	return nil
}

// findEnd reads the log of dir from its beginning (FirstLSN) and returns the LSN
// where it ends: just after the last valid record. The log ends at the first
// incomplete or corrupt record, which is not an error. Only an I/O error is
// returned as an error.
func findEnd(dir string, segSize int64) (LSN, error) {
	r, err := newReader(dir, segSize, FirstLSN)

	if err != nil {
		return LSN(0), err
	}
	defer func() { _ = r.Close() }()
	for r.Next() {

	}
	if r.Err() != nil {
		return LSN(0), r.err
	}
	return r.EndLSN(), nil

}

// truncateTail removes what comes after the end of the log, so that the next
// record is appended right after the last valid one: the segments numbered after
// the one that holds end are deleted, and that one is cut at end. segments are
// the numbers of the segment files of dir, and end is the LSN found by findEnd.
//
// When end is the very beginning of a segment, the previous segment is full:
// nothing is cut, and that segment is removed too.
func truncateTail(dir string, segments []uint64, segSize int64, end LSN) error {
	seg, offset := locate(end, segSize)

	if offset != 0 {
		f, err := os.OpenFile(filepath.Join(dir, segmentName(seg)), os.O_RDWR, 0)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if err := f.Truncate(offset); err != nil {
			return err
		}
	}

	for _, n := range segments {
		if (offset == 0 && n >= seg) || (offset != 0 && n > seg) {
			if err := os.Remove(filepath.Join(dir, segmentName(n))); err != nil {
				return err
			}
		}
	}
	return syncDir(dir)

}

// rewriteMagic empties the first segment of dir and writes the magic in it
// again, then syncs. It is used on a log that crashed while it was being created.
func rewriteMagic(dir string) error {
	f, err := os.OpenFile(filepath.Join(dir, segmentName(0)), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte(Magic), 0); err != nil {
		return err
	}
	return f.Sync()
}

// Open opens the log stored in directory dir, which is created if it does not
// exist. An empty directory is a new log: Open creates the first segment, which
// holds only the magic.
//
// On an existing log, Open checks the files, then reads the log from its
// beginning to find where it ends (see the package documentation: the first
// incomplete or corrupt record), and removes what comes after, so that the next
// record is appended right after the last valid one: the tail of the last
// segment is truncated and the segments after it are deleted. The checks are:
//   - the segments are numbered 0, 1, 2... with no gap (other files of the
//     directory are ignored);
//   - every segment but the last one is exactly SegmentSize bytes long, and the
//     last one is not longer;
//   - the first segment starts with Magic. A first segment shorter than the
//     magic is not an error: it is a log that crashed while it was being
//     created, and is an empty log (the magic is written again).
//
// A failed check is an ErrCorrupt. Options that cannot work (a SegmentSize
// that is negative or smaller than MinSegmentSize) are an ErrInvalidOptions.
//
// Opening the same directory twice at the same time is not supported.
func Open(dir string, opts Options) (*Log, error) {
	segSize := opts.SegmentSize
	if segSize == 0 {
		segSize = DefaultSegmentSize
	}
	if segSize < MinSegmentSize {
		return nil, ErrInvalidOptions
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l, err := listSegments(dir)
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {

		f, err := os.OpenFile(filepath.Join(dir, segmentName(0)), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()

		if _, err := f.Write([]byte(Magic)); err != nil {
			return nil, err
		}
		if err := f.Sync(); err != nil {
			return nil, err
		}
		if err := syncDir(dir); err != nil {
			return nil, err
		}

		return &Log{
			dir:        dir,
			segSize:    segSize,
			endLSN:     FirstLSN,
			writtenLSN: FirstLSN,
			flushedLSN: FirstLSN,
		}, nil
	}
	if err := verifySegments(l, dir, segSize); err != nil {
		return nil, err
	}
	// A first segment shorter than the magic: the log crashed while it was being
	// created. It is an empty log: the magic is written again.
	first, err := os.Stat(filepath.Join(dir, segmentName(0)))
	if err != nil {
		return nil, err
	}
	if first.Size() < int64(len(Magic)) {
		if err := rewriteMagic(dir); err != nil {
			return nil, err
		}
		return &Log{
			dir:        dir,
			segSize:    segSize,
			endLSN:     FirstLSN,
			writtenLSN: FirstLSN,
			flushedLSN: FirstLSN,
		}, nil
	}
	flushedLSN, err := findEnd(dir, segSize)
	if err != nil {
		return nil, err
	}
	if err := truncateTail(dir, l, segSize, flushedLSN); err != nil {
		return nil, err
	}
	return &Log{
		dir:        dir,
		segSize:    segSize,
		endLSN:     flushedLSN,
		writtenLSN: flushedLSN,
		flushedLSN: flushedLSN,
	}, nil

}

// syncDir syncs the directory itself, so that a file just created in it is not
// lost after a crash.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// Append adds r to the log and returns the LSN it was given: the first record
// of a new log gets FirstLSN, the following ones the LSN of the previous record
// plus its encoded size. The LSN field of r is ignored. Concurrent calls get
// distinct LSNs, in the order in which they entered the log.
//
// The record is only in memory until Flush. When Append fails (ErrInvalidType,
// ErrRecordTooLarge, ErrClosed) nothing is added and EndLSN does not change.
func (l *Log) Append(r Record) (LSN, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed {
		return 0, ErrClosed
	}
	encodedRecord, err := encodeRecord(r)
	if err != nil {
		return 0, err
	}
	l.buf = append(l.buf, encodedRecord...)
	lsn := l.endLSN

	l.endLSN = LSN(uint64(l.endLSN) + uint64(len(encodedRecord)))
	return lsn, nil

}

// Flush returns once every record whose LSN is at most upTo is on stable
// storage. It may make more records durable than asked (it writes the whole
// buffer). A call for a record that is already durable does nothing and does
// not sync again.
func (l *Log) Flush(upTo LSN) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return ErrClosed
	}
	return l.flushLocked(upTo)
}

// flushLocked is Flush without the lock and the closed check: l.mu must be held.
func (l *Log) flushLocked(upTo LSN) error {
	before := l.flushedLSN
	if upTo < l.flushedLSN {
		return nil
	}

	for len(l.buf) != 0 {
		segment, offset := locate(l.writtenLSN, l.segSize)
		if segment != l.fileSeg || l.file == nil {
			f, err := os.OpenFile(filepath.Join(l.dir, segmentName(segment)), (os.O_RDWR | os.O_CREATE), 0o600)
			if err != nil {
				return err
			}
			if err := syncDir(l.dir); err != nil {
				return err
			}
			l.file = f
			l.fileSeg = segment
		}
		toWrite := min(len(l.buf), int(l.segSize-offset))
		n, err := l.file.WriteAt(l.buf[:toWrite], offset)
		if err != nil {
			return err
		}
		l.writtenLSN += LSN(int64(n))
		l.buf = l.buf[n:]
		if err := l.file.Sync(); err != nil {

			return err
		}
		if err := l.file.Close(); err != nil {
			return err
		}
		l.file = nil

	}

	l.flushedLSN = l.writtenLSN
	if l.flushedLSN > before {
		l.wake()
	}
	return nil
}

// Dir is the directory of the log: where the segments are, and where the control
// file of the checkpoints is (WriteControl, ReadControl).
func (l *Log) Dir() string {
	return l.dir
}

// EndLSN is the LSN the next record will get: just after the last record
// appended, flushed or not.
func (l *Log) EndLSN() LSN {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.endLSN
}

// FlushedLSN is the LSN up to which the log is durable: every record whose LSN
// is below it is on stable storage. It is never greater than EndLSN, and equal
// to it when everything was flushed.
func (l *Log) FlushedLSN() LSN {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.flushedLSN
}

// NewReader returns a Reader positioned on the record at LSN from, which must
// be the LSN of a record (FirstLSN to read from the beginning). It returns
// ErrBadLSN for an LSN before FirstLSN. The Reader reads the files: it sees the
// records that were written by Flush, not the ones that are still in memory.
func (l *Log) NewReader(from LSN) (*Reader, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, ErrClosed
	}
	return newReader(l.dir, l.segSize, from)
}

// WaitFlushed blocks until the log is durable beyond after (FlushedLSN() > after),
// and returns FlushedLSN. It is how a reader follows the log as it grows (the
// replication): read what is durable, then wait for more.
//
//   - If FlushedLSN is already greater than after, it returns at once, whatever
//     the state of ctx.
//   - Only a Flush (or Close) that makes more records durable wakes it: an Append
//     alone does not, and a Flush that has nothing to write does not either.
//     One Flush wakes every goroutine that waits.
//   - If ctx ends first, it returns ctx.Err() (context.Canceled or
//     context.DeadlineExceeded). The log is not changed.
//   - It returns ErrClosed if the log is closed, before the call or while it waits.
//   - It does not hold the lock of the log while it waits: Append, Flush and the
//     other methods work meanwhile. It is safe for concurrent use.
//
// FlushedLSN is always the end of a record, so what is durable below it is made
// of whole records.
func (l *Log) WaitFlushed(ctx context.Context, after LSN) (LSN, error) {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return InvalidLSN, ErrClosed
		}
		if flushed := l.flushedLSN; flushed > after {
			l.mu.Unlock()
			return flushed, nil
		}
		if l.notify == nil {
			l.notify = make(chan struct{})
		}
		notify := l.notify
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return InvalidLSN, ctx.Err()
		case <-notify: // woken: check again, under the lock
		}
	}
}

// Close flushes the log and closes the files. After Close, the other methods
// return ErrClosed (EndLSN and FlushedLSN still answer). Closing twice is not
// an error.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	err := l.flushLocked(l.endLSN)
	l.wake()
	if l.file != nil {
		if cerr := l.file.Close(); err == nil {
			err = cerr
		}
		l.file = nil
	}
	return err
}
