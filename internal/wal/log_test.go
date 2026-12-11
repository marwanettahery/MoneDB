package wal

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
)

// ---- helpers ---------------------------------------------------------------

func mustOpen(t *testing.T, dir string, segSize int64) *Log {
	t.Helper()
	l, err := Open(dir, Options{SegmentSize: segSize})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// sample returns the i-th record of a deterministic series: types 1..5, three
// transactions, data of 0..48 bytes. PrevLSN is left to 0 (see appendSamples).
func sample(i int) Record {
	data := bytes.Repeat([]byte{byte(i)}, (i*7)%49)
	return Record{Type: Type(1 + i%5), TxID: uint64(100 + i%3), Data: data}
}

// appendSamples appends n sample records, chaining PrevLSN per transaction like
// the transaction manager will, and returns them with their LSN set.
func appendSamples(t *testing.T, l *Log, n int) []Record {
	t.Helper()
	last := map[uint64]LSN{}
	var recs []Record
	for i := 0; i < n; i++ {
		r := sample(i)
		r.PrevLSN = last[r.TxID]
		lsn, err := l.Append(r)
		if err != nil {
			t.Fatalf("Append(%d): %v", i, err)
		}
		r.LSN = lsn
		last[r.TxID] = lsn
		recs = append(recs, r)
	}
	return recs
}

// drain reads every record of r, and checks that the reading ended without error.
func drain(t *testing.T, r *Reader) []Record {
	t.Helper()
	var recs []Record
	for r.Next() {
		recs = append(recs, r.Record())
	}
	if err := r.Err(); err != nil {
		t.Fatalf("Reader.Err() = %v, want nil (the end of the log is not an error)", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Reader.Close() = %v", err)
	}
	return recs
}

// readLog reads the records of an open Log from lsn.
func readLog(t *testing.T, l *Log, from LSN) []Record {
	t.Helper()
	r, err := l.NewReader(from)
	if err != nil {
		t.Fatal(err)
	}
	return drain(t, r)
}

func checkRecords(t *testing.T, what string, got, want []Record) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d records, want %d", what, len(got), len(want))
	}
	for i := range want {
		if !sameRecord(got[i], want[i]) {
			t.Fatalf("%s: record %d = %+v, want %+v", what, i, got[i], want[i])
		}
	}
}

// segments returns the names of the segment files of dir, in order.
func segments(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if _, ok := parseSegmentName(e.Name()); ok {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// stream returns the whole log of dir: the segment files one after the other.
func stream(t *testing.T, dir string) []byte {
	t.Helper()
	var all []byte
	for _, name := range segments(t, dir) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, b...)
	}
	return all
}

// writeStream stores data as a log in dir: cut in files of segSize bytes, the
// last one shorter. No data, no file.
func writeStream(t *testing.T, dir string, segSize int64, data []byte) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for n := uint64(0); len(data) > 0; n++ {
		size := min(int64(len(data)), segSize)
		if err := os.WriteFile(filepath.Join(dir, segmentName(n)), data[:size], 0o644); err != nil {
			t.Fatal(err)
		}
		data = data[size:]
	}
}

// copyLog copies the segment files of dir to a new directory: what a crash
// leaves on the disk, while the Log on dir is still running.
func copyLog(t *testing.T, dir string, segSize int64) string {
	t.Helper()
	dst := t.TempDir()
	writeStream(t, dst, segSize, stream(t, dir))
	return dst
}

// buildLog writes n sample records in a new log of segSize, closes it, and
// returns the directory, the records and the stream.
func buildLog(t *testing.T, segSize int64, n int) (string, []Record, []byte) {
	t.Helper()
	dir := t.TempDir()
	l, err := Open(dir, Options{SegmentSize: segSize})
	if err != nil {
		t.Fatal(err)
	}
	recs := appendSamples(t, l, n)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return dir, recs, stream(t, dir)
}

// recordEnd is the LSN just after r.
func recordEnd(r Record) LSN { return r.LSN + LSN(recordHeaderSize+len(r.Data)) }

// prefixEnd returns how many records of recs are complete in the first cut
// bytes of the stream, and the LSN where the log then ends.
func prefixEnd(recs []Record, cut int) (int, LSN) {
	n, end := 0, FirstLSN
	for _, r := range recs {
		if int(recordEnd(r)) > cut {
			break
		}
		n++
		end = recordEnd(r)
	}
	return n, end
}

// ---- a new log -------------------------------------------------------------

func TestOpenEmpty(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "wal", "nested") // does not exist yet
	l := mustOpen(t, dir, 0)
	if got := l.EndLSN(); got != FirstLSN {
		t.Errorf("EndLSN = %d, want FirstLSN (%d)", got, FirstLSN)
	}
	if got := l.FlushedLSN(); got != FirstLSN {
		t.Errorf("FlushedLSN = %d, want FirstLSN (%d)", got, FirstLSN)
	}
	names := segments(t, dir)
	if len(names) != 1 || names[0] != "0000000000000000.wal" {
		t.Fatalf("segments = %v, want only 0000000000000000.wal", names)
	}
	if got := stream(t, dir); string(got) != Magic {
		t.Errorf("first segment = %q, want only the magic %q", got, Magic)
	}
	if got := readLog(t, l, FirstLSN); len(got) != 0 {
		t.Errorf("an empty log has %d records", len(got))
	}
}

func TestAppendAssignsLSNs(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 0)
	want := FirstLSN
	for i := 0; i < 30; i++ {
		r := sample(i)
		r.LSN = 999999 // ignored by Append
		lsn, err := l.Append(r)
		if err != nil {
			t.Fatal(err)
		}
		if lsn != want {
			t.Fatalf("record %d: LSN = %d, want %d", i, lsn, want)
		}
		want += LSN(recordHeaderSize + len(r.Data))
		if got := l.EndLSN(); got != want {
			t.Fatalf("record %d: EndLSN = %d, want %d", i, got, want)
		}
	}
	if got := l.FlushedLSN(); got != FirstLSN {
		t.Errorf("FlushedLSN = %d: nothing was flushed, want %d", got, FirstLSN)
	}
}

func TestAppendFlushRead(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir, 0)
	recs := appendSamples(t, l, 30)
	if err := l.Flush(l.EndLSN()); err != nil {
		t.Fatal(err)
	}
	if got, want := l.FlushedLSN(), l.EndLSN(); got != want {
		t.Errorf("FlushedLSN = %d, want EndLSN (%d)", got, want)
	}
	checkRecords(t, "read", readLog(t, l, FirstLSN), recs)

	// One segment, which is exactly the stream: LSN = offset in the file.
	if names := segments(t, dir); len(names) != 1 {
		t.Fatalf("segments = %v, want one", names)
	}
	data := stream(t, dir)
	if LSN(len(data)) != l.EndLSN() {
		t.Errorf("the file is %d bytes, want EndLSN = %d", len(data), l.EndLSN())
	}
	if string(data[:len(Magic)]) != Magic {
		t.Errorf("the file starts with %q, want the magic", data[:len(Magic)])
	}
	for i, r := range recs {
		got, n, err := decodeRecord(data[r.LSN:])
		if err != nil {
			t.Fatalf("record %d: the bytes at its LSN do not decode: %v", i, err)
		}
		want := r
		want.LSN = 0
		if !sameRecord(got, want) || LSN(n) != recordEnd(r)-r.LSN {
			t.Fatalf("record %d: file holds %+v (%d bytes), want %+v", i, got, n, want)
		}
	}
}

func TestSegments(t *testing.T) {
	const segSize = 128
	dir := t.TempDir()
	l := mustOpen(t, dir, segSize)
	recs := appendSamples(t, l, 40)
	if err := l.Flush(l.EndLSN()); err != nil {
		t.Fatal(err)
	}

	names := segments(t, dir)
	if len(names) < 3 {
		t.Fatalf("%d segments, want at least 3: %v", len(names), names)
	}
	var total int64
	for i, name := range names {
		if name != segmentName(uint64(i)) {
			t.Errorf("segment %d is named %q, want %q", i, name, segmentName(uint64(i)))
		}
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if i < len(names)-1 && info.Size() != segSize {
			t.Errorf("segment %d is %d bytes, want %d (only the last one may be shorter)", i, info.Size(), segSize)
		}
		total += info.Size()
	}
	if LSN(total) != l.EndLSN() {
		t.Errorf("the segments hold %d bytes, want EndLSN = %d", total, l.EndLSN())
	}

	spanning := 0
	for _, r := range recs {
		first, _ := locate(r.LSN, segSize)
		last, _ := locate(recordEnd(r)-1, segSize)
		if first != last {
			spanning++
		}
	}
	if spanning == 0 {
		t.Fatal("the test does not cover a record that spans two segments")
	}
	checkRecords(t, "read", readLog(t, l, FirstLSN), recs)
}

func TestRecordSpanningManySegments(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir, 64)
	big := Record{Type: 9, TxID: 1, Data: bytes.Repeat([]byte("0123456789"), 100)} // 1000 bytes
	small := Record{Type: 1, TxID: 2, Data: []byte("after")}
	lsn1, err := l.Append(big)
	if err != nil {
		t.Fatal(err)
	}
	lsn2, err := l.Append(small)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Flush(lsn2); err != nil {
		t.Fatal(err)
	}
	big.LSN, small.LSN = lsn1, lsn2
	checkRecords(t, "read", readLog(t, l, FirstLSN), []Record{big, small})
	if got := len(segments(t, dir)); got < 16 {
		t.Errorf("%d segments, a record of 1000 bytes needs at least 16 segments of 64 bytes", got)
	}
}

func TestMaxSizeRecord(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 0)
	r := Record{Type: 1, TxID: 1, Data: bytes.Repeat([]byte{0xAB}, MaxDataSize)}
	lsn, err := l.Append(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Flush(lsn); err != nil {
		t.Fatal(err)
	}
	r.LSN = lsn
	checkRecords(t, "read", readLog(t, l, FirstLSN), []Record{r})
}

// ---- reopening ---------------------------------------------------------------

func TestReopen(t *testing.T) {
	const segSize = 128
	dir := t.TempDir()
	l1 := mustOpen(t, dir, segSize)
	first := appendSamples(t, l1, 15)
	end1 := l1.EndLSN()
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}

	l2 := mustOpen(t, dir, segSize)
	if got := l2.EndLSN(); got != end1 {
		t.Fatalf("after reopening: EndLSN = %d, want %d", got, end1)
	}
	if got := l2.FlushedLSN(); got != end1 {
		t.Errorf("after reopening: FlushedLSN = %d, want %d", got, end1)
	}
	checkRecords(t, "after reopening", readLog(t, l2, FirstLSN), first)

	more := make([]Record, 0, 10)
	for i := 15; i < 25; i++ {
		r := sample(i)
		lsn, err := l2.Append(r)
		if err != nil {
			t.Fatal(err)
		}
		r.LSN = lsn
		more = append(more, r)
	}
	if more[0].LSN != end1 {
		t.Errorf("the first record after reopening has LSN %d, want %d", more[0].LSN, end1)
	}
	if err := l2.Close(); err != nil {
		t.Fatal(err)
	}

	l3 := mustOpen(t, dir, segSize)
	checkRecords(t, "after the second reopening", readLog(t, l3, FirstLSN), append(first, more...))
}

func TestReopenEmpty(t *testing.T) {
	dir := t.TempDir()
	l1 := mustOpen(t, dir, 0)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := mustOpen(t, dir, 0)
	if got := l2.EndLSN(); got != FirstLSN {
		t.Errorf("EndLSN = %d, want %d", got, FirstLSN)
	}
	if got := stream(t, dir); string(got) != Magic {
		t.Errorf("the log is %q, want only the magic", got)
	}
}

// A log whose last segment is exactly full: the next segment does not exist yet.
func TestReopenAtTheEndOfASegment(t *testing.T) {
	const segSize = 64
	dir := t.TempDir()
	l1 := mustOpen(t, dir, segSize)
	// 8 bytes of magic + 31 + 25 = exactly 64.
	if _, err := l1.Append(Record{Type: 1, TxID: 1, Data: bytes.Repeat([]byte("x"), 6)}); err != nil {
		t.Fatal(err)
	}
	lsn2, err := l1.Append(Record{Type: 1, TxID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if lsn2+recordHeaderSize != segSize {
		t.Fatalf("the test is wrong: the log ends at %d, want %d", lsn2+recordHeaderSize, segSize)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	if names := segments(t, dir); len(names) != 1 {
		t.Fatalf("segments = %v, want one full segment", names)
	}

	l2 := mustOpen(t, dir, segSize)
	if got := l2.EndLSN(); got != segSize {
		t.Fatalf("EndLSN = %d, want %d", got, segSize)
	}
	lsn3, err := l2.Append(Record{Type: 2, TxID: 2, Data: []byte("next segment")})
	if err != nil {
		t.Fatal(err)
	}
	if lsn3 != segSize {
		t.Errorf("LSN = %d, want %d", lsn3, segSize)
	}
	if err := l2.Close(); err != nil {
		t.Fatal(err)
	}
	if names := segments(t, dir); len(names) != 2 {
		t.Errorf("segments = %v, want two", names)
	}
	l3 := mustOpen(t, dir, segSize)
	if got := readLog(t, l3, FirstLSN); len(got) != 3 {
		t.Errorf("%d records, want 3", len(got))
	}
}

// ---- Flush: what is durable ----------------------------------------------------

func TestFlushMakesRecordsDurable(t *testing.T) {
	const segSize = 128
	dir := t.TempDir()
	l := mustOpen(t, dir, segSize)
	recs := appendSamples(t, l, 3)

	// Nothing flushed: a crash now loses everything. The copy of the files is
	// what a crash would have left.
	crashed := mustOpen(t, copyLog(t, dir, segSize), segSize)
	if got := readLog(t, crashed, FirstLSN); len(got) != 0 {
		t.Fatalf("before Flush: %d records on disk, want 0 (Append only writes to memory)", len(got))
	}
	if got := readLog(t, l, FirstLSN); len(got) != 0 {
		t.Fatalf("before Flush: a Reader sees %d records, want 0", len(got))
	}

	if err := l.Flush(recs[1].LSN); err != nil {
		t.Fatal(err)
	}
	if got := l.FlushedLSN(); got <= recs[1].LSN {
		t.Fatalf("after Flush(%d): FlushedLSN = %d, want more than that", recs[1].LSN, got)
	}
	if got := l.FlushedLSN(); got > l.EndLSN() {
		t.Fatalf("FlushedLSN = %d is after EndLSN = %d", got, l.EndLSN())
	}
	crashed = mustOpen(t, copyLog(t, dir, segSize), segSize)
	got := readLog(t, crashed, FirstLSN)
	if len(got) < 2 || len(got) > 3 {
		t.Fatalf("after Flush of the 2nd record: %d records on disk, want 2 or 3", len(got))
	}
	checkRecords(t, "after Flush", got, recs[:len(got)])

	// Flushing what is already durable is a no-op.
	flushed := l.FlushedLSN()
	if err := l.Flush(recs[0].LSN); err != nil {
		t.Fatal(err)
	}
	if got := l.FlushedLSN(); got != flushed {
		t.Errorf("Flush of a durable record changed FlushedLSN: %d -> %d", flushed, got)
	}

	if err := l.Flush(l.EndLSN()); err != nil {
		t.Fatal(err)
	}
	if got, want := l.FlushedLSN(), l.EndLSN(); got != want {
		t.Errorf("FlushedLSN = %d, want EndLSN %d", got, want)
	}
	crashed = mustOpen(t, copyLog(t, dir, segSize), segSize)
	checkRecords(t, "after Flush of everything", readLog(t, crashed, FirstLSN), recs)
}

// The LSN of the first record that is not durable yet is FlushedLSN itself:
// Flush of that LSN must write it (a "<" that should have been "<=" is easy).
func TestFlushTheFirstUndurableRecord(t *testing.T) {
	const segSize = 128
	dir := t.TempDir()
	l := mustOpen(t, dir, segSize)
	rec := appendSamples(t, l, 1)[0]
	if rec.LSN != l.FlushedLSN() {
		t.Fatalf("the test is wrong: LSN %d, FlushedLSN %d", rec.LSN, l.FlushedLSN())
	}
	if err := l.Flush(rec.LSN); err != nil {
		t.Fatal(err)
	}
	crashed := mustOpen(t, copyLog(t, dir, segSize), segSize)
	checkRecords(t, "after Flush", readLog(t, crashed, FirstLSN), []Record{rec})

	rec2 := Record{Type: 3, TxID: 1, Data: []byte("second")}
	lsn2, err := l.Append(rec2)
	if err != nil {
		t.Fatal(err)
	}
	if lsn2 != l.FlushedLSN() {
		t.Fatalf("the test is wrong: LSN %d, FlushedLSN %d", lsn2, l.FlushedLSN())
	}
	if err := l.Flush(lsn2); err != nil {
		t.Fatal(err)
	}
	rec2.LSN = lsn2
	crashed = mustOpen(t, copyLog(t, dir, segSize), segSize)
	checkRecords(t, "after the second Flush", readLog(t, crashed, FirstLSN), []Record{rec, rec2})
}

func TestCloseFlushes(t *testing.T) {
	dir := t.TempDir()
	l := mustOpen(t, dir, 0)
	recs := appendSamples(t, l, 5)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if got := l.FlushedLSN(); got != l.EndLSN() {
		t.Errorf("FlushedLSN = %d, want EndLSN %d", got, l.EndLSN())
	}
	l2 := mustOpen(t, dir, 0)
	checkRecords(t, "after Close", readLog(t, l2, FirstLSN), recs)
}

// ---- the Reader ------------------------------------------------------------------

func TestReaderFrom(t *testing.T) {
	const segSize = 128
	dir, recs, _ := buildLog(t, segSize, 20)
	l := mustOpen(t, dir, segSize)

	for k := range recs {
		checkRecords(t, fmt.Sprintf("from record %d", k), readLog(t, l, recs[k].LSN), recs[k:])
	}
	if got := readLog(t, l, l.EndLSN()); len(got) != 0 {
		t.Errorf("from EndLSN: %d records, want 0", len(got))
	}
	if got := readLog(t, l, l.EndLSN()+1000); len(got) != 0 {
		t.Errorf("from after the end: %d records, want 0", len(got))
	}

	r, err := l.NewReader(recs[5].LSN)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.EndLSN(); got != recs[5].LSN {
		t.Errorf("EndLSN before reading = %d, want the LSN it started from %d", got, recs[5].LSN)
	}
	r.Next()
	if got := r.EndLSN(); got != recordEnd(recs[5]) {
		t.Errorf("EndLSN after one record = %d, want %d", got, recordEnd(recs[5]))
	}
	for r.Next() {
	}
	if got := r.EndLSN(); got != l.EndLSN() {
		t.Errorf("EndLSN at the end of the log = %d, want %d", got, l.EndLSN())
	}
	if r.Next() {
		t.Error("Next returned true after the end")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestReaderBadLSN(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 0)
	for _, lsn := range []LSN{InvalidLSN, 1, FirstLSN - 1} {
		if _, err := l.NewReader(lsn); !errors.Is(err, ErrBadLSN) {
			t.Errorf("NewReader(%d): err = %v, want ErrBadLSN", lsn, err)
		}
	}
	if r, err := l.NewReader(FirstLSN); err != nil {
		t.Errorf("NewReader(FirstLSN): %v", err)
	} else {
		_ = r.Close()
	}
}

// ---- the end of the log: crashes ----------------------------------------------------

// TestTornTail cuts a log at every possible byte, as a crash can: the log must
// open, keep the records that are complete and nothing else, and accept new records.
func TestTornTail(t *testing.T) {
	const segSize = 100
	_, recs, data := buildLog(t, segSize, 10)
	work := t.TempDir()

	for cut := 0; cut <= len(data); cut++ {
		dir := filepath.Join(work, fmt.Sprint(cut))
		writeStream(t, dir, segSize, data[:cut])
		n, end := prefixEnd(recs, cut)

		l, err := Open(dir, Options{SegmentSize: segSize})
		if err != nil {
			t.Fatalf("cut at %d: Open: %v", cut, err)
		}
		if got := l.EndLSN(); got != end {
			t.Fatalf("cut at %d: EndLSN = %d, want %d", cut, got, end)
		}
		checkRecords(t, fmt.Sprintf("cut at %d", cut), readLog(t, l, FirstLSN), recs[:n])
		if got := stream(t, dir); !bytes.Equal(got, data[:end]) {
			t.Fatalf("cut at %d: the files hold %d bytes, want the %d bytes of the valid log (the tail must be removed)", cut, len(got), end)
		}

		if cut%5 != 0 { // appending after a reopening, on a sample of the cuts
			_ = l.Close()
			continue
		}
		next := Record{Type: 7, TxID: 55, Data: []byte("after the crash")}
		lsn, err := l.Append(next)
		if err != nil {
			t.Fatal(err)
		}
		if lsn != end {
			t.Fatalf("cut at %d: the new record has LSN %d, want %d", cut, lsn, end)
		}
		next.LSN = lsn
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		l2, err := Open(dir, Options{SegmentSize: segSize})
		if err != nil {
			t.Fatalf("cut at %d: second Open: %v", cut, err)
		}
		checkRecords(t, fmt.Sprintf("cut at %d, then a record", cut), readLog(t, l2, FirstLSN), append(append([]Record{}, recs[:n]...), next))
		_ = l2.Close()
	}
}

// TestCorruptRecord changes one byte of the log, in every position of every
// record: the log ends at that record, and what is after it is dropped.
func TestCorruptRecord(t *testing.T) {
	const segSize = 100
	_, recs, data := buildLog(t, segSize, 10)
	work := t.TempDir()

	for k, r := range recs {
		for pos := int(r.LSN); pos < int(recordEnd(r)); pos++ {
			bad := append([]byte(nil), data...)
			bad[pos] ^= 0xFF
			dir := filepath.Join(work, fmt.Sprintf("%d-%d", k, pos))
			writeStream(t, dir, segSize, bad)

			l, err := Open(dir, Options{SegmentSize: segSize})
			if err != nil {
				t.Fatalf("record %d, byte %d: Open: %v", k, pos, err)
			}
			if got := l.EndLSN(); got != r.LSN {
				t.Fatalf("record %d, byte %d changed: EndLSN = %d, want %d (the log ends before the bad record)", k, pos, got, r.LSN)
			}
			checkRecords(t, fmt.Sprintf("record %d, byte %d", k, pos), readLog(t, l, FirstLSN), recs[:k])
			if got := stream(t, dir); !bytes.Equal(got, data[:r.LSN]) {
				t.Fatalf("record %d, byte %d: the files hold %d bytes, want %d", k, pos, len(got), r.LSN)
			}
			_ = l.Close()
		}
	}
}

func TestGarbageAfterTheEnd(t *testing.T) {
	const segSize = 100
	rnd := rand.New(rand.NewSource(1))
	random := make([]byte, 250)
	rnd.Read(random)
	for name, garbage := range map[string][]byte{
		"zeros":     make([]byte, 250), // e.g. a preallocated file
		"ones":      bytes.Repeat([]byte{0xFF}, 250),
		"random":    random,
		"one zero":  {0},
		"two bytes": {0x20, 0x00},
	} {
		_, recs, data := buildLog(t, segSize, 8)
		dir := t.TempDir()
		writeStream(t, dir, segSize, append(append([]byte(nil), data...), garbage...))

		l, err := Open(dir, Options{SegmentSize: segSize})
		if err != nil {
			t.Fatalf("%s: Open: %v", name, err)
		}
		if got, want := l.EndLSN(), LSN(len(data)); got != want {
			t.Errorf("%s: EndLSN = %d, want %d", name, got, want)
		}
		checkRecords(t, name, readLog(t, l, FirstLSN), recs)
		if got := stream(t, dir); !bytes.Equal(got, data) {
			t.Errorf("%s: the garbage was not removed: %d bytes, want %d", name, len(got), len(data))
		}
		_ = l.Close()
	}
}

// ---- errors ------------------------------------------------------------------------------

func TestOpenInvalidOptions(t *testing.T) {
	for _, size := range []int64{-1, 1, MinSegmentSize - 1} {
		if _, err := Open(t.TempDir(), Options{SegmentSize: size}); !errors.Is(err, ErrInvalidOptions) {
			t.Errorf("SegmentSize %d: err = %v, want ErrInvalidOptions", size, err)
		}
	}
	l, err := Open(t.TempDir(), Options{SegmentSize: MinSegmentSize})
	if err != nil {
		t.Fatalf("MinSegmentSize is valid: %v", err)
	}
	_ = l.Close()
}

func TestOpenNotADirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Open(path, Options{})
	if err == nil {
		t.Fatal("Open on a regular file: no error")
	}
}

func TestOpenCorruptFiles(t *testing.T) {
	const segSize = 128
	tests := map[string]func(t *testing.T, dir string, data []byte){
		"bad magic": func(t *testing.T, dir string, data []byte) {
			bad := append([]byte(nil), data...)
			copy(bad, "NOTAWAL!")
			writeStream(t, dir, segSize, bad)
		},
		"missing segment": func(t *testing.T, dir string, data []byte) {
			writeStream(t, dir, segSize, data)
			if err := os.Remove(filepath.Join(dir, segmentName(1))); err != nil {
				t.Fatal(err)
			}
		},
		"missing first segment": func(t *testing.T, dir string, data []byte) {
			writeStream(t, dir, segSize, data)
			if err := os.Remove(filepath.Join(dir, segmentName(0))); err != nil {
				t.Fatal(err)
			}
		},
		"short segment in the middle": func(t *testing.T, dir string, data []byte) {
			writeStream(t, dir, segSize, data)
			if err := os.Truncate(filepath.Join(dir, segmentName(0)), segSize-1); err != nil {
				t.Fatal(err)
			}
		},
		"last segment too long": func(t *testing.T, dir string, data []byte) {
			writeStream(t, dir, segSize, data)
			names := segments(t, dir)
			f, err := os.OpenFile(filepath.Join(dir, names[len(names)-1]), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write(make([]byte, segSize+1)); err != nil {
				t.Fatal(err)
			}
			_ = f.Close()
		},
		"first segment too short with others after it": func(t *testing.T, dir string, data []byte) {
			writeStream(t, dir, segSize, data)
			if err := os.Truncate(filepath.Join(dir, segmentName(0)), 3); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, corrupt := range tests {
		_, _, data := buildLog(t, segSize, 40)
		dir := t.TempDir()
		corrupt(t, dir, data)
		if _, err := Open(dir, Options{SegmentSize: segSize}); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: err = %v, want ErrCorrupt", name, err)
		}
	}

	// A log opened with another segment size: the sizes of the segments tell.
	dir, _, _ := buildLog(t, segSize, 40)
	if _, err := Open(dir, Options{SegmentSize: 2 * segSize}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("another segment size: err = %v, want ErrCorrupt", err)
	}
}

func TestOpenCrashedWhileCreating(t *testing.T) {
	for _, content := range []string{"", "MON", "MONEWAL"} { // less than the magic
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, segmentName(0)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		l, err := Open(dir, Options{})
		if err != nil {
			t.Fatalf("first segment %q: %v", content, err)
		}
		if got := l.EndLSN(); got != FirstLSN {
			t.Errorf("first segment %q: EndLSN = %d, want %d", content, got, FirstLSN)
		}
		lsn, err := l.Append(Record{Type: 1, TxID: 1, Data: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if lsn != FirstLSN {
			t.Errorf("first segment %q: LSN = %d, want %d", content, lsn, FirstLSN)
		}
		if got := stream(t, dir); string(got[:len(Magic)]) != Magic {
			t.Errorf("first segment %q: the magic was not written again: %q", content, got[:len(Magic)])
		}
	}
}

func TestOpenIgnoresOtherFiles(t *testing.T) {
	const segSize = 128
	dir, recs, data := buildLog(t, segSize, 20)
	for _, name := range []string{"notes.txt", "0000000000000000.wal.bak", "0000000000000000.wal.tmp", "wal.lock", "000000000000000z.wal"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("not a segment"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l := mustOpen(t, dir, segSize)
	checkRecords(t, "read", readLog(t, l, FirstLSN), recs)
	if got := stream(t, dir); !bytes.Equal(got, data) {
		t.Error("the segments changed")
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Errorf("Open removed a file that is not a segment: %v", err)
	}
}

func TestAppendErrors(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 0)
	end := l.EndLSN()
	if _, err := l.Append(Record{Type: 0, TxID: 1}); !errors.Is(err, ErrInvalidType) {
		t.Errorf("type 0: err = %v, want ErrInvalidType", err)
	}
	if _, err := l.Append(Record{Type: 1, TxID: 1, Data: make([]byte, MaxDataSize+1)}); !errors.Is(err, ErrRecordTooLarge) {
		t.Errorf("too large: err = %v, want ErrRecordTooLarge", err)
	}
	if got := l.EndLSN(); got != end {
		t.Errorf("a failed Append moved EndLSN: %d -> %d", end, got)
	}
	if lsn, err := l.Append(Record{Type: 1, TxID: 1}); err != nil || lsn != end {
		t.Errorf("Append after failures = %d, %v, want %d, nil", lsn, err, end)
	}
}

func TestClosedLog(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 0)
	recs := appendSamples(t, l, 3)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := l.Append(sample(1)); !errors.Is(err, ErrClosed) {
		t.Errorf("Append: err = %v, want ErrClosed", err)
	}
	if err := l.Flush(l.EndLSN()); !errors.Is(err, ErrClosed) {
		t.Errorf("Flush: err = %v, want ErrClosed", err)
	}
	if _, err := l.NewReader(FirstLSN); !errors.Is(err, ErrClosed) {
		t.Errorf("NewReader: err = %v, want ErrClosed", err)
	}
	if got, want := l.EndLSN(), recordEnd(recs[2]); got != want {
		t.Errorf("EndLSN = %d, want %d", got, want)
	}
}

// ---- concurrency (run with -race) ---------------------------------------------------------

func TestConcurrentAppend(t *testing.T) {
	const goroutines, each = 8, 100
	l := mustOpen(t, t.TempDir(), 256)

	var wg sync.WaitGroup
	lsns := make([][]LSN, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				lsn, err := l.Append(Record{Type: 1, TxID: uint64(g), Data: []byte{byte(i), byte(g)}})
				if err != nil {
					t.Error(err)
					return
				}
				lsns[g] = append(lsns[g], lsn)
				if i%20 == 0 {
					if err := l.Flush(lsn); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	if err := l.Flush(l.EndLSN()); err != nil {
		t.Fatal(err)
	}

	recs := readLog(t, l, FirstLSN)
	if len(recs) != goroutines*each {
		t.Fatalf("%d records, want %d", len(recs), goroutines*each)
	}
	want := FirstLSN
	for i, r := range recs {
		if r.LSN != want {
			t.Fatalf("record %d has LSN %d, want %d (the LSNs have no gap)", i, r.LSN, want)
		}
		want = recordEnd(r)
	}
	// Each goroutine got the LSN of its own records, in the order it appended them.
	for g := 0; g < goroutines; g++ {
		var mine []Record
		for _, r := range recs {
			if r.TxID == uint64(g) {
				mine = append(mine, r)
			}
		}
		if len(mine) != each {
			t.Fatalf("goroutine %d: %d records, want %d", g, len(mine), each)
		}
		for i, r := range mine {
			if r.LSN != lsns[g][i] || r.Data[0] != byte(i) {
				t.Fatalf("goroutine %d, record %d: LSN %d data %v, Append returned LSN %d", g, i, r.LSN, r.Data, lsns[g][i])
			}
		}
	}
}
