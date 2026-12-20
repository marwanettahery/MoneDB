// Package page implements slotted pages: fixed-size blocks of bytes that are
// the unit of I/O between memory and disk.
//
// A page is laid out as [header | slot array -> ... free space ... <- tuples]:
// the slot array grows forward from the header and tuple data grows backward
// from the end of the page. A slot stores the offset and length of one tuple,
// so a tuple is addressed by its slot number.
package page

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/marwanettahery/MoneDB/internal/types"
)

// Size is the size of a page in bytes.
const Size = 8 * 1024

// InvalidID marks "no page": for example the NextPage of the last page of a heap file.
// It cannot be a real page ID, because page 0 is a real page.
const InvalidID ID = 0xFFFFFFFF

// slotSize is the size in bytes of one slot: offset (2) + length (2).
const slotSize = 4

// HeaderSize is the number of bytes used by the header at the start of a page.
const HeaderSize = 28

// MaxTupleSize is the largest tuple a page can hold (page size minus header and one slot).
const MaxTupleSize = Size - slotSize - HeaderSize

// Errors returned by Page methods.
var (
	// ErrCorrupt is returned when the page header or a slot is inconsistent.
	ErrCorrupt = errors.New("page: corrupt header")
	// ErrInvalidSlot is returned when a slot does not exist or was deleted.
	ErrInvalidSlot = errors.New("page: invalid slot")
	// ErrPageFull is returned when a tuple does not fit in the free space.
	ErrPageFull = errors.New("page: not enough free space")
	// ErrEmptyTuple is returned when trying to insert a tuple with no bytes.
	ErrEmptyTuple = errors.New("page: empty tuple")
	// ErrTupleMismatch is returned by Restore when the slot does not hold the
	// tuple it is asked to restore.
	ErrTupleMismatch = errors.New("page: the slot does not hold this tuple")
)

// ID identifies a page inside a file.
type ID uint32

// tupleHeader holds per-row metadata.
//
//nolint:unused // used by the upcoming tuple Encode/Decode.
type tupleHeader struct {
	isNull bool
}

// Slot locates one tuple inside a page.
type Slot struct {
	Offset uint16 // start of the tuple, from the beginning of the page
	Length uint16 // size of the tuple in bytes (0 = deleted)
}

// Field is one column value of a row, in memory.
//
//nolint:unused // used by the upcoming tuple Encode/Decode.
type Field struct {
	fieldType types.Type
	value     any
	isNull    bool
}

// Tuple is a row in memory; it is serialized to bytes before Insert.
//
//nolint:unused // used by the upcoming tuple Encode/Decode.
type Tuple struct {
	header tupleHeader
	fields []Field
}

// Header is the decoded view of the first HeaderSize bytes of a page.
type Header struct {
	ID        ID     // octets [0:4)
	LSN       uint64 // [4:12)
	Checksum  uint32 // [12:16)
	NumSlots  uint16 // [16:18)
	FreeLower uint16 // [18:20)  fin du slot array
	FreeUpper uint16 // [20:22)  début des tuples
	Flags     uint16 // [22:24)
	NextPage  ID     // [24:28) next page of the same table (heap file chain)
}

// Page is a raw page; Data is written to and read from disk as-is.
type Page struct {
	Data [Size]byte
}

// New returns an empty page whose whole body is free space.
func New(id ID) *Page {
	page := &Page{}
	page.SetHeader(Header{ID: id, FreeLower: HeaderSize, FreeUpper: Size, NextPage: InvalidID})
	return page
}

// SetHeader encodes header into the first HeaderSize bytes of the page.
func (page *Page) SetHeader(header Header) {
	d := page.Data[:]
	binary.LittleEndian.PutUint32(d[0:4], uint32(header.ID))
	binary.LittleEndian.PutUint64(d[4:12], header.LSN)
	binary.LittleEndian.PutUint32(d[12:16], header.Checksum)
	binary.LittleEndian.PutUint16(d[16:18], header.NumSlots)
	binary.LittleEndian.PutUint16(d[18:20], header.FreeLower)
	binary.LittleEndian.PutUint16(d[20:22], header.FreeUpper)
	binary.LittleEndian.PutUint16(d[22:24], header.Flags)
	binary.LittleEndian.PutUint32(d[24:28], uint32(header.NextPage))
}

// Header decodes the page header and checks that it is consistent.
func (page *Page) Header() (Header, error) {
	header := Header{}
	d := page.Data[:]
	header.ID = ID(binary.LittleEndian.Uint32(d[0:4]))
	header.LSN = binary.LittleEndian.Uint64(d[4:12])
	header.Checksum = binary.LittleEndian.Uint32(d[12:16])
	header.NumSlots = binary.LittleEndian.Uint16(d[16:18])
	header.FreeLower = binary.LittleEndian.Uint16(d[18:20])
	header.FreeUpper = binary.LittleEndian.Uint16(d[20:22])
	header.Flags = binary.LittleEndian.Uint16(d[22:24])
	header.NextPage = ID(binary.LittleEndian.Uint32(d[24:28]))
	if header.FreeLower < HeaderSize || header.FreeLower > header.FreeUpper || header.FreeUpper > Size {
		return header, ErrCorrupt
	}
	return header, nil
}

// LSN returns the LSN stored in the header: the LSN of the last record of the
// write-ahead log that changed this page, or 0 if no record did. It is read
// from the page without checking the rest of the header.
func (page *Page) LSN() uint64 {
	return binary.LittleEndian.Uint64(page.Data[4:12])
}

// SetLSN stores lsn in the header, and changes nothing else in the page. The
// caller sets it after logging a change, to the LSN of the record of the change:
// the buffer pool will not write the page to disk before the log is durable up to
// this LSN, and recovery skips the records that the page already has.
func (page *Page) SetLSN(lsn uint64) {
	binary.LittleEndian.PutUint64(page.Data[4:12], lsn)
}

// FromBytes builds a page from exactly Size bytes (e.g. read from disk).
func FromBytes(data []byte) (*Page, error) {
	if len(data) != Size {
		return nil, fmt.Errorf("data can't fit in one page")
	}
	page := &Page{}
	copy(page.Data[:], data)
	return page, nil
}

// FreeSpace returns the largest tuple (in bytes) that Insert can still store,
// i.e. the free space minus the slot the tuple will need.
func (page *Page) FreeSpace() int {
	header, err := page.Header()
	if err != nil {
		return 0
	}
	free := int(header.FreeUpper) - int(header.FreeLower) - slotSize
	if free < 0 {
		return 0
	}
	return free
}
func (page *Page) slot(i uint16) (Slot, error) {
	header, err := page.Header()
	if err != nil {
		return Slot{}, ErrCorrupt
	}
	NumberOffSlots := header.NumSlots
	if i >= NumberOffSlots {
		return Slot{}, ErrInvalidSlot
	}
	slotsArray := page.Data[HeaderSize:] // We dont' care about the rest
	desiredSlot := slotsArray[slotSize*i : slotSize*(i+1)]
	offset := binary.LittleEndian.Uint16(desiredSlot[0:2]) // Noob maths but it works
	length := binary.LittleEndian.Uint16(desiredSlot[2:4])
	return Slot{Offset: offset, Length: length}, nil
}
func (page *Page) setSlot(i uint16, slot Slot) error {
	header, err := page.Header()
	if err != nil {
		return ErrCorrupt
	}
	NumberOffSlots := header.NumSlots
	if i >= NumberOffSlots {
		return ErrInvalidSlot
	}
	slotsArray := page.Data[HeaderSize:]
	desiredSlot := slotsArray[slotSize*i : slotSize*(i+1)]
	binary.LittleEndian.PutUint16(desiredSlot[:2], slot.Offset)
	binary.LittleEndian.PutUint16(desiredSlot[2:4], slot.Length)
	return nil
}

// Insert copies tuple into the page and returns its slot number.
func (page *Page) Insert(tuple []byte) (uint16, error) {
	if len(tuple) == 0 {
		return 0, ErrEmptyTuple
	}
	if len(tuple) > page.FreeSpace() {
		return 0, ErrPageFull
	}
	header, err := page.Header()
	if err != nil {
		return 0, ErrCorrupt
	}
	slotID := header.NumSlots
	header.NumSlots++
	copy(page.Data[int(header.FreeUpper)-len(tuple):header.FreeUpper], tuple)
	header.FreeUpper -= uint16(len(tuple))
	header.FreeLower += slotSize
	page.SetHeader(header)

	if err := page.setSlot(slotID, Slot{Offset: header.FreeUpper, Length: uint16(len(tuple))}); err != nil {
		return 0, err
	}
	return slotID, nil
}

// Get returns the bytes of the tuple stored in slotID. The returned slice
// aliases the page: copy it to keep it after the page changes.
func (page *Page) Get(slotID uint16) ([]byte, error) {
	s, err := page.slot(slotID)
	if err != nil {
		return nil, err
	}
	start, end := int(s.Offset), int(s.Offset)+int(s.Length)
	if s.Length == 0 {
		return nil, ErrInvalidSlot
	}
	if start < HeaderSize || end > Size {
		return nil, ErrCorrupt
	}
	return page.Data[start:end], nil
}

// Delete marks the tuple in slotID as deleted by setting its length to 0.
// The space is not reclaimed.
func (page *Page) Delete(slotID uint16) error {
	s, err := page.slot(slotID)
	if err != nil {
		return err
	}
	s.Length = 0
	return page.setSlot(slotID, s)
}

// Restore is the inverse of Delete: it makes the tuple of slotID live again. Delete
// only sets the length of the slot to 0 and does not reclaim the space, so the
// bytes of the tuple are still where the slot points. Restore checks that they
// are the bytes of tuple, and gives the slot its length back. Nothing else
// changes: the page is what it was before the Delete, byte for byte. It is what
// the undo of a Delete does.
//
// A slot that is live already with this very tuple is left as it is (restoring
// twice is the same as restoring once). It returns:
//   - ErrInvalidSlot when the page has no such slot;
//   - ErrEmptyTuple when tuple is empty;
//   - ErrTupleMismatch when the slot is live with another tuple, or when the
//     bytes where a deleted slot points are not tuple;
//   - ErrCorrupt when the header is corrupt, or when the slot of a deleted tuple
//     points outside of the page or into its header.
func (page *Page) Restore(slotID uint16, tuple []byte) error {
	if len(tuple) == 0 {
		return ErrEmptyTuple
	}
	s, err := page.slot(slotID)
	if err != nil {
		return err
	}
	// A live slot holds another tuple if its length is not the one we restore.
	if s.Length != 0 && int(s.Length) != len(tuple) {
		return ErrTupleMismatch
	}
	// Where the tuple is, or was before the Delete: Delete keeps the offset.
	start, end := int(s.Offset), int(s.Offset)+len(tuple)
	if start < HeaderSize || end > Size {
		return ErrCorrupt
	}
	if !bytes.Equal(page.Data[start:end], tuple) {
		return ErrTupleMismatch
	}
	if s.Length != 0 {
		return nil // live already with this tuple
	}
	s.Length = uint16(len(tuple))
	return page.setSlot(slotID, s)
}
