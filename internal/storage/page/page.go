// Package page defines the fixed-size on-disk page, the unit of I/O.
//
// Layout (slotted page, like PostgreSQL's heap pages):
//
//	+--------+-----------------+--------------------->      <------------------+
//	| header | slot array -->  |     free space      |   <-- tuple data          |
//	+--------+-----------------+--------------------->      <------------------+
package page

import (
	"encoding/binary"
	"errors"
)

// Size is the size of a page in bytes (same default as PostgreSQL).
const Size = 8192

// HeaderSize is the number of bytes reserved for the page header.
const HeaderSize = 16

// ID identifies a page inside a file.
type ID uint32

// InvalidID marks the absence of a page.
const InvalidID ID = 0xFFFFFFFF

// Header is the page header.
type Header struct {
	ID        ID     // page number
	LSN       uint64 // log sequence number of the last WAL record that modified the page
	NumSlots  uint16 // number of entries in the slot array
	FreeUpper uint16 // offset where tuple data begins (grows downward)
}

// Page is a raw page buffer.
type Page struct {
	Data [Size]byte
}

// ErrCorrupt is returned when a page header is inconsistent.
var ErrCorrupt = errors.New("page: corrupt header")

// New returns an empty, initialized page with the given ID.
func New(id ID) *Page {
	p := &Page{}
	p.SetHeader(Header{ID: id, FreeUpper: Size})
	return p
}

// Header decodes the page header.
func (p *Page) Header() (Header, error) {
	h := Header{
		ID:        ID(binary.LittleEndian.Uint32(p.Data[0:4])),
		LSN:       binary.LittleEndian.Uint64(p.Data[4:12]),
		NumSlots:  binary.LittleEndian.Uint16(p.Data[12:14]),
		FreeUpper: binary.LittleEndian.Uint16(p.Data[14:16]),
	}
	if int(h.FreeUpper) < HeaderSize || int(h.FreeUpper) > Size {
		return h, ErrCorrupt
	}
	return h, nil
}

// SetHeader encodes h into the page.
func (p *Page) SetHeader(h Header) {
	binary.LittleEndian.PutUint32(p.Data[0:4], uint32(h.ID))
	binary.LittleEndian.PutUint64(p.Data[4:12], h.LSN)
	binary.LittleEndian.PutUint16(p.Data[12:14], h.NumSlots)
	binary.LittleEndian.PutUint16(p.Data[14:16], h.FreeUpper)
}
