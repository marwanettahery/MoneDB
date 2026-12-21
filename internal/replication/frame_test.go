package replication

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/wal"
)

const (
	wantHeaderSize   = 29 // see the package documentation
	wantTypeOffset   = 8
	wantLengthOffset = 25
)

func frameOf(t *testing.T, r wal.Record) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteRecord(&buf, r); err != nil {
		t.Fatalf("WriteRecord: %v", err)
	}
	return buf.Bytes()
}

// TestRecordRoundTrip : every field comes back, for an empty Data and for the
// largest one, and the stream ends with io.EOF.
func TestRecordRoundTrip(t *testing.T) {
	recs := []wal.Record{
		{LSN: 8, Type: 1, TxID: 1, PrevLSN: 0},
		sample(3),
		{LSN: 1 << 40, Type: 255, TxID: 1<<64 - 1, PrevLSN: 1 << 33, Data: bytes.Repeat([]byte{7}, wal.MaxDataSize)},
	}
	recs[1].LSN = 99
	var buf bytes.Buffer
	for _, r := range recs {
		if err := WriteRecord(&buf, r); err != nil {
			t.Fatalf("WriteRecord: %v", err)
		}
	}
	var got []wal.Record
	for {
		r, err := ReadRecord(&buf)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("ReadRecord: %v", err)
		}
		got = append(got, r)
	}
	checkRecords(t, "round trip", got, recs)
}

// TestFrameLayout : what the package documentation promises.
func TestFrameLayout(t *testing.T) {
	r := wal.Record{LSN: 0x0102, Type: 5, TxID: 0x0304, PrevLSN: 0x0506, Data: []byte{9, 8, 7}}
	b := frameOf(t, r)
	if len(b) != wantHeaderSize+3 {
		t.Fatalf("a frame of 3 bytes of data is %d bytes, want %d", len(b), wantHeaderSize+3)
	}
	le := binary.LittleEndian
	if le.Uint64(b[0:]) != 0x0102 || b[wantTypeOffset] != 5 || le.Uint64(b[9:]) != 0x0304 ||
		le.Uint64(b[17:]) != 0x0506 || le.Uint32(b[wantLengthOffset:]) != 3 || !bytes.Equal(b[29:], []byte{9, 8, 7}) {
		t.Errorf("unexpected frame % x", b)
	}
}

// TestWriteRecordIsOneWrite : a frame is one call to Write.
func TestWriteRecordIsOneWrite(t *testing.T) {
	w := &countingWriter{}
	if err := WriteRecord(w, sample(5)); err != nil {
		t.Fatal(err)
	}
	if w.calls != 1 {
		t.Errorf("WriteRecord called Write %d times, want 1", w.calls)
	}
}

type countingWriter struct{ calls int }

func (w *countingWriter) Write(p []byte) (int, error) { w.calls++; return len(p), nil }

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// TestWriteErrors : the error of the writer is returned.
func TestWriteErrors(t *testing.T) {
	boom := errors.New("boom")
	if err := WriteRecord(failingWriter{boom}, sample(1)); !errors.Is(err, boom) {
		t.Errorf("WriteRecord = %v, want the error of the writer", err)
	}
	if err := WriteStart(failingWriter{boom}, wal.FirstLSN); !errors.Is(err, boom) {
		t.Errorf("WriteStart = %v, want the error of the writer", err)
	}
}

// TestReadRecordTruncated : a stream that stops before a frame is io.EOF, inside
// a frame io.ErrUnexpectedEOF, wherever it stops.
func TestReadRecordTruncated(t *testing.T) {
	b := frameOf(t, sample(6))
	if _, err := ReadRecord(bytes.NewReader(nil)); err != io.EOF { //nolint:errorlint // the contract is io.EOF itself
		t.Errorf("ReadRecord on an empty stream = %v, want io.EOF", err)
	}
	for cut := 1; cut < len(b); cut++ {
		if _, err := ReadRecord(bytes.NewReader(b[:cut])); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("ReadRecord on %d bytes of %d = %v, want io.ErrUnexpectedEOF", cut, len(b), err)
		}
	}
}

// TestReadRecordBadFrame : a frame that cannot be one is refused, and a huge
// length is refused before the data is read.
func TestReadRecordBadFrame(t *testing.T) {
	cases := map[string]func(b []byte){
		"type 0":         func(b []byte) { b[wantTypeOffset] = 0 },
		"data too large": func(b []byte) { binary.LittleEndian.PutUint32(b[wantLengthOffset:], wal.MaxDataSize+1) },
		"huge length":    func(b []byte) { binary.LittleEndian.PutUint32(b[wantLengthOffset:], 1<<31) },
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			b := frameOf(t, sample(6))
			corrupt(b)
			if _, err := ReadRecord(bytes.NewReader(b)); !errors.Is(err, ErrBadFrame) {
				t.Errorf("ReadRecord = %v, want ErrBadFrame", err)
			}
		})
	}
}

// TestStartRoundTrip : the start of a replica.
func TestStartRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteStart(&buf, 123456789); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 8 {
		t.Errorf("the start is %d bytes, want 8", buf.Len())
	}
	b := buf.Bytes()
	if got, err := ReadStart(&buf); err != nil || got != 123456789 {
		t.Errorf("ReadStart = (%d, %v), want (123456789, nil)", got, err)
	}
	if _, err := ReadStart(bytes.NewReader(nil)); err != io.EOF { //nolint:errorlint // the contract is io.EOF itself
		t.Errorf("ReadStart on an empty stream = %v, want io.EOF", err)
	}
	if _, err := ReadStart(bytes.NewReader(b[:5])); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("ReadStart on 5 bytes = %v, want io.ErrUnexpectedEOF", err)
	}
}
