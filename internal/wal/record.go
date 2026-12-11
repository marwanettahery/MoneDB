package wal

import (
	"encoding/binary"
	"hash/crc32"
)

// encodeRecord returns the bytes of r as they are stored in the log: the
// header and the data (see the package documentation for the layout). The LSN
// of r is not part of the encoding. The CRC-32C covers every byte after the
// checksum itself, that is [8, total).
//
// It returns ErrInvalidType for the type 0, and ErrRecordTooLarge when the data
// is larger than MaxDataSize. A record with no data is valid.
func encodeRecord(r Record) ([]byte, error) {
	if r.Type == 0 {
		return nil, ErrInvalidType
	}
	if len(r.Data) > MaxDataSize {
		return nil, ErrRecordTooLarge
	}
	length := recordHeaderSize + len(r.Data) // en octets
	b := make([]byte, length)
	binary.LittleEndian.PutUint32(b[0:4], uint32(length))
	b[8] = byte(r.Type)
	binary.LittleEndian.PutUint64(b[9:17], r.TxID)
	binary.LittleEndian.PutUint64(b[17:25], uint64(r.PrevLSN))
	copy(b[recordHeaderSize:], r.Data)
	// the checksum covers [8, total): it is computed last, once they are filled
	binary.LittleEndian.PutUint32(b[4:8], crc32.Checksum(b[8:], castagnoli))
	return b, nil
}

// castagnoli is the table of the CRC-32C, built once.
var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// decodeRecord decodes the record at the beginning of b, and returns it with
// the number of bytes it takes. b may be longer than the record (the following
// bytes are not looked at). The LSN of the record is not known here: it is
// left to 0. The Data of the record is a copy: it does not alias b.
//
// It returns:
//   - ErrTruncated when b is the beginning of a record, but ends before it:
//     fewer than 4 bytes, or fewer than the length the header announces (a
//     length that is itself valid, see below);
//   - ErrCorrupt when the announced length is smaller than the header or larger
//     than the header plus MaxDataSize (a length of 0 is the typical case: a
//     zero filled tail), when the checksum does not match, or when the type is 0.
//
// The length is checked before anything else, so that a corrupt length is
// never mistaken for a record that is not finished.
func decodeRecord(b []byte) (Record, int, error) {
	if len(b) < 4 {
		return Record{}, 0, ErrTruncated
	}
	length := int(binary.LittleEndian.Uint32(b[0:4]))
	// the length first: a corrupt length must not look like an unfinished record
	if length < recordHeaderSize || length > recordHeaderSize+MaxDataSize {
		return Record{}, 0, ErrCorrupt
	}
	if len(b) < length {
		return Record{}, 0, ErrTruncated
	}
	if binary.LittleEndian.Uint32(b[4:8]) != crc32.Checksum(b[8:length], castagnoli) {
		return Record{}, 0, ErrCorrupt
	}
	if b[8] == 0 {
		return Record{}, 0, ErrCorrupt
	}
	r := Record{
		Type:    Type(b[8]),
		TxID:    binary.LittleEndian.Uint64(b[9:17]),
		PrevLSN: LSN(binary.LittleEndian.Uint64(b[17:25])),
		Data:    append([]byte{}, b[recordHeaderSize:length]...), // a copy: it must not alias b
	}
	return r, length, nil
}
