// Package row converts a table row (a list of typed values) to and from the
// bytes stored as one tuple of a heap file.
//
// The package knows nothing about tables or pages. Both functions receive the
// schema of the row, the list of its column types, as it is stored in the
// catalog. The types are therefore not repeated in every stored row.
//
// # Encoding
//
// All integers are little-endian, like the rest of the storage layer. For a
// schema of n columns, a row is encoded as:
//
//	null bitmap | value of column 0 | value of column 1 | ...
//
// The pieces are the following.
//
// The null bitmap takes ceil(n/8) bytes. Bit (i%8) of byte (i/8) is 1 when
// column i is NULL. The unused bits of the last byte must be 0.
//
// A NULL column has no value bytes at all. Only the non-NULL columns are
// written, in column order. The value of a column is:
//
//	Int:  8 bytes, two's complement
//	Bool: 1 byte, 0 for false and 1 for true (any other byte is corrupt)
//	Text: a 4-byte length, then that many bytes of UTF-8
//
// A schema without columns encodes to zero bytes.
package row

import (
	"encoding/binary"
	"errors"

	"github.com/marwanettahery/MoneDB/internal/types"
)

// Errors returned by Encode and Decode.
var (
	// ErrSchemaMismatch is returned when the values do not fit the schema: wrong
	// number of values, a value whose type differs from its column, or a schema
	// that contains types.Invalid.
	ErrSchemaMismatch = errors.New("row: values do not match the schema")
	// ErrCorrupt is returned by Decode when the bytes are not a valid encoding of
	// a row of that schema: truncated or too long input, a length that goes past
	// the end, a Bool byte other than 0 or 1, or non-zero padding bits in the
	// null bitmap.
	ErrCorrupt = errors.New("row: corrupt tuple")
)

// Encode serializes values, a row of the given schema, into the bytes of one
// tuple. A NULL value is accepted for a column of any type.
//
// It returns ErrSchemaMismatch if len(values) != len(schema), if a non-NULL
// value does not have the type of its column, or if the schema contains
// types.Invalid. It never keeps a reference to values.
func Encode(schema []types.Type, values []types.Value) ([]byte, error) {
	if len(schema) != len(values) {
		return nil, ErrSchemaMismatch
	}
	// The null bitmap comes first, all bits at 0. The values are appended after it.
	buffer := make([]byte, (len(schema)+7)/8)
	for i, v := range values {
		if schema[i] == types.Invalid { // refused even for a NULL value
			return nil, ErrSchemaMismatch
		}
		if v.IsNull() {
			buffer[i/8] |= 1 << (i % 8)
			continue // a NULL column has no value bytes
		}
		if v.Type() != schema[i] {
			return nil, ErrSchemaMismatch
		}
		switch schema[i] {
		case types.Int:
			buffer = binary.LittleEndian.AppendUint64(buffer, uint64(v.Int()))
		case types.Bool:
			if v.Bool() {
				buffer = append(buffer, 1)
			} else {
				buffer = append(buffer, 0)
			}
		case types.Text:
			buffer = binary.LittleEndian.AppendUint32(buffer, uint32(len(v.Text())))
			buffer = append(buffer, v.Text()...)
		default: // types.Invalid, or an unknown type, in the schema
			return nil, ErrSchemaMismatch
		}
	}
	return buffer, nil
}

// Decode is the inverse of Encode: it reads one row of the given schema from b
// and returns one value per column, with types.Null() for the NULL columns.
//
// It returns ErrCorrupt if b is not exactly the encoding of a row of that
// schema (see ErrCorrupt), and must never panic on truncated, empty or
// arbitrary input. It returns ErrSchemaMismatch if the schema contains
// types.Invalid. The returned values never share memory with b.
func Decode(schema []types.Type, b []byte) ([]types.Value, error) {
	for _, t := range schema {
		if t == types.Invalid {
			return nil, ErrSchemaMismatch
		}
	}
	// The null bitmap comes first.
	bitmapLen := (len(schema) + 7) / 8
	if len(b) < bitmapLen {
		return nil, ErrCorrupt
	}
	bitmap, rest := b[:bitmapLen], b[bitmapLen:]
	// The unused bits of the last byte must be 0.
	if used := len(schema) % 8; used != 0 && bitmap[bitmapLen-1]>>used != 0 {
		return nil, ErrCorrupt
	}

	values := make([]types.Value, len(schema))
	for i, t := range schema {
		if bitmap[i/8]>>(i%8)&1 == 1 {
			values[i] = types.Null() // a NULL column has no value bytes
			continue
		}
		switch t {
		case types.Int:
			if len(rest) < 8 {
				return nil, ErrCorrupt
			}
			values[i] = types.NewInt(int64(binary.LittleEndian.Uint64(rest)))
			rest = rest[8:]
		case types.Bool:
			if len(rest) < 1 || rest[0] > 1 {
				return nil, ErrCorrupt
			}
			values[i] = types.NewBool(rest[0] == 1)
			rest = rest[1:]
		case types.Text:
			if len(rest) < 4 {
				return nil, ErrCorrupt
			}
			n := uint64(binary.LittleEndian.Uint32(rest))
			rest = rest[4:]
			if uint64(len(rest)) < n {
				return nil, ErrCorrupt
			}
			values[i] = types.NewText(string(rest[:n])) // string() copies the bytes
			rest = rest[n:]
		default: // an unknown type in the schema
			return nil, ErrSchemaMismatch
		}
	}
	if len(rest) != 0 { // bytes left after the last column
		return nil, ErrCorrupt
	}
	return values, nil
}
