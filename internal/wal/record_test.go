package wal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"testing"
)

var testCRC = crc32.MakeTable(crc32.Castagnoli)

// sameRecord reports whether a and b are the same record. Data is compared by
// content (nil and empty are the same).
func sameRecord(a, b Record) bool {
	return a.LSN == b.LSN && a.PrevLSN == b.PrevLSN && a.TxID == b.TxID &&
		a.Type == b.Type && bytes.Equal(a.Data, b.Data)
}

func TestMagicAndFirstLSN(t *testing.T) {
	if len(Magic) != 8 {
		t.Errorf("len(Magic) = %d, want 8", len(Magic))
	}
	if FirstLSN != 8 {
		t.Errorf("FirstLSN = %d, want 8 (right after the magic)", FirstLSN)
	}
	if InvalidLSN >= FirstLSN {
		t.Errorf("InvalidLSN = %d must be before FirstLSN", InvalidLSN)
	}
}

// TestEncodeLayout pins the exact bytes of a record: this is the format of the
// log, it must not change by accident.
func TestEncodeLayout(t *testing.T) {
	r := Record{LSN: 5, PrevLSN: 77, TxID: 0x0102030405060708, Type: 3, Data: []byte("hello")}
	b, err := encodeRecord(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != recordHeaderSize+5 {
		t.Fatalf("len = %d, want %d", len(b), recordHeaderSize+5)
	}
	if got := binary.LittleEndian.Uint32(b[0:4]); got != 30 {
		t.Errorf("total length = %d, want 30 (the header is included)", got)
	}
	if got, want := binary.LittleEndian.Uint32(b[4:8]), crc32.Checksum(b[8:], testCRC); got != want {
		t.Errorf("checksum = %#x, want the CRC-32C of bytes [8, total) = %#x", got, want)
	}
	if b[8] != 3 {
		t.Errorf("type = %d, want 3", b[8])
	}
	if got := binary.LittleEndian.Uint64(b[9:17]); got != 0x0102030405060708 {
		t.Errorf("TxID = %#x", got)
	}
	if got := binary.LittleEndian.Uint64(b[17:25]); got != 77 {
		t.Errorf("PrevLSN = %d, want 77", got)
	}
	if string(b[25:]) != "hello" {
		t.Errorf("data = %q, want hello", b[25:])
	}
}

func TestEncodeErrors(t *testing.T) {
	if _, err := encodeRecord(Record{Type: 0, Data: []byte("x")}); !errors.Is(err, ErrInvalidType) {
		t.Errorf("type 0: err = %v, want ErrInvalidType", err)
	}
	if _, err := encodeRecord(Record{Type: 1, Data: make([]byte, MaxDataSize+1)}); !errors.Is(err, ErrRecordTooLarge) {
		t.Errorf("data too large: err = %v, want ErrRecordTooLarge", err)
	}
	b, err := encodeRecord(Record{Type: 1, Data: make([]byte, MaxDataSize)})
	if err != nil {
		t.Fatalf("MaxDataSize bytes of data must be accepted: %v", err)
	}
	if len(b) != recordHeaderSize+MaxDataSize {
		t.Errorf("len = %d, want %d", len(b), recordHeaderSize+MaxDataSize)
	}
	b, err = encodeRecord(Record{Type: 1})
	if err != nil {
		t.Fatalf("a record with no data is valid: %v", err)
	}
	if len(b) != recordHeaderSize {
		t.Errorf("len = %d, want %d (header only)", len(b), recordHeaderSize)
	}
}

func TestRoundTrip(t *testing.T) {
	for name, r := range map[string]Record{
		"simple":     {Type: 1, TxID: 1, Data: []byte("abc")},
		"no data":    {Type: 2, TxID: 9},
		"empty data": {Type: 2, TxID: 9, Data: []byte{}},
		"prev lsn":   {Type: 200, TxID: 42, PrevLSN: 123456, Data: []byte{0, 1, 2, 255}},
		"big ids":    {Type: 255, TxID: ^uint64(0), PrevLSN: LSN(^uint64(0)), Data: []byte("x")},
		"binary":     {Type: 7, TxID: 3, Data: bytes.Repeat([]byte{0, 0xFF, 0x7F}, 500)},
		"lsn ignored": {LSN: 999, Type: 4, TxID: 5, Data: []byte("lsn is not stored"),
			PrevLSN: 8},
	} {
		b, err := encodeRecord(r)
		if err != nil {
			t.Errorf("%s: encode: %v", name, err)
			continue
		}
		got, n, err := decodeRecord(b)
		if err != nil {
			t.Errorf("%s: decode: %v", name, err)
			continue
		}
		if n != len(b) {
			t.Errorf("%s: decode used %d bytes, want %d", name, n, len(b))
		}
		want := r
		want.LSN = 0 // the LSN is not stored: decode leaves it to 0
		if !sameRecord(got, want) {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
}

// decodeRecord reads one record at the beginning of b and ignores what follows,
// so a buffer holding several records can be read one after the other.
func TestDecodeSeveralRecords(t *testing.T) {
	recs := []Record{
		{Type: 1, TxID: 1, Data: []byte("one")},
		{Type: 2, TxID: 2},
		{Type: 3, TxID: 3, Data: []byte("three!")},
	}
	var all []byte
	for _, r := range recs {
		b, err := encodeRecord(r)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, b...)
	}
	for i, want := range recs {
		got, n, err := decodeRecord(all)
		if err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
		if !sameRecord(got, want) {
			t.Errorf("record %d: got %+v, want %+v", i, got, want)
		}
		all = all[n:]
	}
	if len(all) != 0 {
		t.Errorf("%d bytes left over", len(all))
	}
}

func TestDecodeDoesNotAlias(t *testing.T) {
	b, err := encodeRecord(Record{Type: 1, TxID: 1, Data: []byte("abcdef")})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := decodeRecord(b)
	if err != nil {
		t.Fatal(err)
	}
	for i := range b {
		b[i] = 0xEE
	}
	if string(r.Data) != "abcdef" {
		t.Errorf("Data changed with the input buffer: %q", r.Data)
	}
}

// Every prefix of a valid record is a record that is not finished: ErrTruncated,
// never ErrCorrupt (a crash cuts a record anywhere).
func TestDecodeTruncated(t *testing.T) {
	b, err := encodeRecord(Record{Type: 5, TxID: 7, PrevLSN: 8, Data: []byte("some data")})
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(b); n++ {
		if _, _, err := decodeRecord(b[:n]); !errors.Is(err, ErrTruncated) {
			t.Errorf("prefix of %d/%d bytes: err = %v, want ErrTruncated", n, len(b), err)
		}
	}
	if _, _, err := decodeRecord(nil); !errors.Is(err, ErrTruncated) {
		t.Errorf("nil: err = %v, want ErrTruncated", err)
	}
}

func TestDecodeCorrupt(t *testing.T) {
	good, err := encodeRecord(Record{Type: 5, TxID: 7, PrevLSN: 8, Data: []byte("some data")})
	if err != nil {
		t.Fatal(err)
	}

	// A zero filled tail (a length of 0), a length smaller than the header, and a
	// length larger than any record: corrupt, even when the buffer is short.
	zeros := make([]byte, 64)
	if _, _, err := decodeRecord(zeros); !errors.Is(err, ErrCorrupt) {
		t.Errorf("zeros: err = %v, want ErrCorrupt", err)
	}
	for name, length := range map[string]uint32{
		"smaller than the header": recordHeaderSize - 1,
		"larger than any record":  recordHeaderSize + MaxDataSize + 1,
		"huge":                    0xFFFFFFFF,
	} {
		b := append([]byte(nil), good...)
		binary.LittleEndian.PutUint32(b[0:4], length)
		if _, _, err := decodeRecord(b); !errors.Is(err, ErrCorrupt) {
			t.Errorf("length %s: err = %v, want ErrCorrupt", name, err)
		}
	}

	// Any change after the length is caught by the checksum.
	for i := 4; i < len(good); i++ {
		b := append([]byte(nil), good...)
		b[i] ^= 0xFF
		if _, _, err := decodeRecord(b); !errors.Is(err, ErrCorrupt) {
			t.Errorf("byte %d flipped: err = %v, want ErrCorrupt", i, err)
		}
	}
	// A change of the length itself is an error too (which one depends on the value).
	for i := 0; i < 4; i++ {
		b := append([]byte(nil), good...)
		b[i] ^= 0xFF
		if _, _, err := decodeRecord(b); err == nil {
			t.Errorf("length byte %d flipped: no error", i)
		}
	}

	// Type 0 is invalid even with a good checksum.
	b := append([]byte(nil), good...)
	b[8] = 0
	binary.LittleEndian.PutUint32(b[4:8], crc32.Checksum(b[8:], testCRC))
	if _, _, err := decodeRecord(b); !errors.Is(err, ErrCorrupt) {
		t.Errorf("type 0: err = %v, want ErrCorrupt", err)
	}
}

func TestSegmentName(t *testing.T) {
	for n, want := range map[uint64]string{
		0:          "0000000000000000.wal",
		1:          "0000000000000001.wal",
		10:         "000000000000000a.wal",
		255:        "00000000000000ff.wal",
		1 << 32:    "0000000100000000.wal",
		^uint64(0): "ffffffffffffffff.wal",
	} {
		if got := segmentName(n); got != want {
			t.Errorf("segmentName(%d) = %q, want %q", n, got, want)
		}
		if got, ok := parseSegmentName(want); !ok || got != n {
			t.Errorf("parseSegmentName(%q) = %d, %v, want %d, true", want, got, ok, n)
		}
	}
	for _, name := range []string{
		"",
		"0.wal",
		"000000000000000.wal",   // 15 digits
		"00000000000000000.wal", // 17 digits
		"000000000000000A.wal",  // upper case
		"000000000000000g.wal",  // not hexadecimal
		"0000000000000000.log",
		"0000000000000000.wal.tmp",
		"0000000000000000",
		" 000000000000000.wal",
		"+000000000000000.wal",
		"0x00000000000000.wal",
		"README.md",
	} {
		if n, ok := parseSegmentName(name); ok {
			t.Errorf("parseSegmentName(%q) = %d, true, want false", name, n)
		}
	}
}

func TestLocate(t *testing.T) {
	for _, tc := range []struct {
		lsn     LSN
		segSize int64
		seg     uint64
		off     int64
	}{
		{0, 128, 0, 0},
		{8, 128, 0, 8}, // FirstLSN: right after the magic
		{127, 128, 0, 127},
		{128, 128, 1, 0},
		{129, 128, 1, 1},
		{1000, 128, 7, 104},
		{5<<30 + 3, DefaultSegmentSize, 320, 3},
		{64, 64, 1, 0},
	} {
		seg, off := locate(tc.lsn, tc.segSize)
		if seg != tc.seg || off != tc.off {
			t.Errorf("locate(%d, %d) = (%d, %d), want (%d, %d)", tc.lsn, tc.segSize, seg, off, tc.seg, tc.off)
		}
	}
}
