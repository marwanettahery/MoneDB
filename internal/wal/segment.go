package wal

import (
	"fmt"
	"strconv"
	"strings"
)

// segmentName returns the file name of segment n: n in hexadecimal, on 16
// digits (lower case, zero padded), then ".wal". Segment 10 is
// "000000000000000a.wal".
func segmentName(n uint64) string {

	return fmt.Sprintf("%016x", n) + ".wal"
}

// parseSegmentName is the opposite of segmentName: it returns the number of the
// segment and true, or 0 and false when name is not exactly what segmentName
// returns for some number (wrong length, upper case, other extension, not
// hexadecimal, a prefix or a suffix around it...). Open uses it to tell the
// segments from the other files of the directory.
func parseSegmentName(name string) (uint64, bool) {
	parts := strings.SplitN(name, ".", 2)
	n, err := strconv.ParseUint(parts[0], 16, 64)
	if err != nil {
		return 0, false
	}
	if segmentName(n) != name {
		return 0, false
	}
	return n, true

}

// locate says where the byte of the stream at lsn is stored: in which segment,
// and at which offset in that segment's file. Every segment holds segSize bytes
// of the stream: segment 0 holds the LSNs [0, segSize), segment 1 holds
// [segSize, 2*segSize), and so on. The magic is the first thing of segment 0,
// so there is no gap in this arithmetic: LSN FirstLSN is at offset 8 of segment 0.
func locate(lsn LSN, segSize int64) (segment uint64, offset int64) {
	size := uint64(segSize)
	segment = uint64(lsn) / size
	offset = int64(uint64(lsn) % uint64(segSize))
	return segment, offset
}
