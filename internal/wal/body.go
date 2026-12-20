package wal

import "encoding/binary"

// This file defines what the engine writes in the log: the types of records and
// the layout of their Data (the "body"). The log itself (Log, Reader) does not
// interpret Data; recovery (redo / undo) and logical replication do, with the
// functions of this file.
//
// All numbers are little endian. A relation (a table) is designated by its
// RelID, a stable number given by the catalog, never by its name: a name can be
// reused, a RelID identifies the table for as long as it exists.
//
// A tuple is the bytes stored in a heap page (a row encoded by package row). It
// is logged whole: redo puts it back, undo of a DELETE puts the old one back,
// and replication does not need to read the database to know what changed.

// The types of records written by the engine. The values are part of the format
// of the log: never change them, never reuse one.
const (
	// TypeInsert: a tuple was added to a table.
	TypeInsert Type = 1
	// TypeDelete: a tuple was removed from a table.
	TypeDelete Type = 2
	// TypeCommit: the transaction is committed. It is durable once flushed.
	TypeCommit Type = 3
	// TypeAbort: the transaction is rolled back.
	TypeAbort Type = 4
	// TypeCreateTable: a table was created.
	TypeCreateTable Type = 5
	// TypeDropTable: a table was dropped.
	TypeDropTable Type = 6
	// TypeLinkPage: a page was added to the heap file of a table.
	TypeLinkPage Type = 7
	// TypeUndoInsert: an Insert was undone (a compensation record).
	TypeUndoInsert Type = 8
	// TypeUndoDelete: a Delete was undone (a compensation record).
	TypeUndoDelete Type = 9
	// TypeCheckpoint: a checkpoint was taken (see Checkpoint).
	TypeCheckpoint Type = 10
)

// checkpointHeaderSize is the size of what comes before the transactions in the
// body of a Checkpoint: RedoLSN (8) + NextTxID (8) + number of transactions (4).
const checkpointHeaderSize = 20

// checkpointTxSize is the size of one transaction in the body of a Checkpoint:
// TxID (8) + LastLSN (8).
const checkpointTxSize = 16

// tupleBodyHeaderSize is the size of what comes before the tuple in the body of
// an Insert or a Delete: RelID (4) + Page (4) + Slot (2).
const tupleBodyHeaderSize = 10

// undoBodyHeaderSize is the size of what comes before the tuple in the body of
// an UndoInsert or an UndoDelete: RelID (4) + Page (4) + Slot (2) + UndoNext (8).
const undoBodyHeaderSize = 18

// Body is the content of a record, of one of the types above.
type Body interface {
	// Type is the type of the record that carries this body.
	Type() Type
	// Encode returns the Data of the record: a new slice, that does not share
	// memory with the body.
	Encode() []byte
}

// Insert says that Tuple was stored at (Page, Slot) of the table RelID.
//
// Layout of the Data (the tuple takes the rest of it):
//
//	0       4     RelID
//	4       4     Page
//	8       2     Slot
//	10      n     Tuple
type Insert struct {
	RelID uint32
	Page  uint32
	Slot  uint16
	Tuple []byte
}

// Delete says that the tuple at (Page, Slot) of the table RelID was removed.
// Tuple is the tuple that was there (the old one), which undo needs to put it
// back and replication needs to find the row. The layout is the same as Insert.
type Delete struct {
	RelID uint32
	Page  uint32
	Slot  uint16
	Tuple []byte
}

// Commit says that the transaction is committed. Its Data is empty: the
// transaction is the TxID of the record.
type Commit struct{}

// Abort says that the transaction is rolled back. Its Data is empty.
type Abort struct{}

// Column is one column of a table, as logged by CreateTable. Type is the
// numeric value of the column type (package types), which this package does not
// interpret.
type Column struct {
	Name string
	Type uint8
}

// CreateTable says that the table Name was created, with the id RelID, its
// heap starting at the page FirstPage.
//
// Layout of the Data:
//
//	0       4     RelID
//	4       4     FirstPage
//	8       2     length of Name
//	10      n     Name
//	...     2     number of columns
//	...           for each column: 2 length of the name, the name, 1 type
type CreateTable struct {
	RelID     uint32
	FirstPage uint32
	Name      string
	Columns   []Column
}

// DropTable says that the table RelID was dropped. After it, the RelID is no
// longer the table that was created with it.
//
// Layout of the Data: RelID (4 bytes).
type DropTable struct {
	RelID uint32
}

// LinkPage says that the page Next was added to the heap file of the table
// RelID, after the page Page: the NextPage of Page is now Next. The tuples of a
// heap file are reached by following these links, so a page that is not linked
// is lost, and redo needs to know about the link as it needs to know about the
// tuples.
//
// Layout of the Data:
//
//	0       4     RelID
//	4       4     Page
//	8       4     Next
type LinkPage struct {
	RelID uint32
	Page  uint32
	Next  uint32
}

// UndoInsert is a compensation record (CLR): it says that the Insert at (Page,
// Slot) of the table RelID was undone, which removed Tuple from that slot. It is
// written by recovery when it rolls back a transaction, under the TxID of that
// transaction, and it is redone like any change of a page: if the server crashes
// during the undo, the next recovery repeats it and does not undo again what was
// undone.
//
// UndoNext is the PrevLSN of the record that was undone: the next record of the
// transaction to undo, or InvalidLSN when the transaction is rolled back. A
// compensation record is never undone itself, the undo jumps over it.
//
// Layout of the Data (the tuple takes the rest of it):
//
//	0       4     RelID
//	4       4     Page
//	8       2     Slot
//	10      8     UndoNext
//	18      n     Tuple
type UndoInsert struct {
	RelID    uint32
	Page     uint32
	Slot     uint16
	UndoNext LSN
	Tuple    []byte
}

// UndoDelete is a compensation record (CLR): it says that the Delete at (Page,
// Slot) of the table RelID was undone, which put Tuple back in that slot. The
// layout and UndoNext are those of UndoInsert.
type UndoDelete struct {
	RelID    uint32
	Page     uint32
	Slot     uint16
	UndoNext LSN
	Tuple    []byte
}

// Checkpoint says that, when it was taken, the pages of the database on disk had
// every change of the log before RedoLSN, so that a recovery that starts at the
// checkpoint does not need to read what is before. It is written by the
// checkpoint, under the TxID 0 (it belongs to no transaction), and it is the
// only record that is not about a change.
//
// RedoLSN is the LSN where the redo starts: the end of the log when the
// checkpoint began. Every change before it is in the pages on disk.
//
// NextTxID is the id the next transaction will have: the ids that the records
// before RedoLSN used are not read again by recovery, which must not give them
// twice.
//
// Txs are the transactions that have no Commit record at that moment: the ones
// that are running, and the ones that aborted (an Abort does not undo anything,
// recovery does). For each one, LastLSN is the LSN of its last record, where the
// undo starts: the records of a transaction before RedoLSN are not read by the
// analysis, so this is the only place that tells it the transaction exists.
// Their order is not meaningful, but the encoding keeps the one of the slice.
//
// Layout of the Data (little endian):
//
//	0       8     RedoLSN
//	8       8     NextTxID
//	16      4     number of transactions
//	20      16*n  for every transaction: TxID (8), LastLSN (8)
type Checkpoint struct {
	RedoLSN  LSN
	NextTxID uint64
	Txs      []TxState
}

// TxState is a transaction without a Commit record, as a Checkpoint holds it.
type TxState struct {
	TxID    uint64
	LastLSN LSN
}

// Type implements Body.
func (Checkpoint) Type() Type { return TypeCheckpoint }

// Type implements Body.
func (Insert) Type() Type { return TypeInsert }

// Type implements Body.
func (Delete) Type() Type { return TypeDelete }

// Type implements Body.
func (Commit) Type() Type { return TypeCommit }

// Type implements Body.
func (Abort) Type() Type { return TypeAbort }

// Type implements Body.
func (CreateTable) Type() Type { return TypeCreateTable }

// Type implements Body.
func (DropTable) Type() Type { return TypeDropTable }

// Type implements Body.
func (LinkPage) Type() Type { return TypeLinkPage }

// Type implements Body.
func (UndoInsert) Type() Type { return TypeUndoInsert }

// Type implements Body.
func (UndoDelete) Type() Type { return TypeUndoDelete }

// Encode implements Body.
func (r Insert) Encode() []byte {
	return encodeTuple(r.RelID, r.Page, r.Slot, r.Tuple)
}

// Encode implements Body.
func (r Delete) Encode() []byte {
	return encodeTuple(r.RelID, r.Page, r.Slot, r.Tuple)
}

// encodeTuple is the layout shared by Insert and Delete: RelID, Page, Slot, then
// the tuple. It returns a new slice.
func encodeTuple(relID, page uint32, slot uint16, tuple []byte) []byte {
	var buffer []byte
	buffer = binary.LittleEndian.AppendUint32(buffer, relID)
	buffer = binary.LittleEndian.AppendUint32(buffer, page)
	buffer = binary.LittleEndian.AppendUint16(buffer, slot)
	buffer = append(buffer, tuple...)
	return buffer
}

// encodeUndo is the layout shared by UndoInsert and UndoDelete: RelID, Page,
// Slot, UndoNext, then the tuple. UndoNext is always written, even when it is
// InvalidLSN (the transaction is rolled back): the length of the header must not
// depend on the value. It returns a new slice.
func encodeUndo(relID, page uint32, slot uint16, undoNext LSN, tuple []byte) []byte {
	var buffer []byte
	buffer = binary.LittleEndian.AppendUint32(buffer, relID)
	buffer = binary.LittleEndian.AppendUint32(buffer, page)
	buffer = binary.LittleEndian.AppendUint16(buffer, slot)
	buffer = binary.LittleEndian.AppendUint64(buffer, uint64(undoNext))
	buffer = append(buffer, tuple...)
	return buffer
}

// Encode implements Body: a Commit has no data.
func (Commit) Encode() []byte { return nil }

// Encode implements Body: an Abort has no data.
func (Abort) Encode() []byte { return nil }

// Encode implements Body.
func (r CreateTable) Encode() []byte {
	var buffer []byte
	buffer = binary.LittleEndian.AppendUint32(buffer, r.RelID)
	buffer = binary.LittleEndian.AppendUint32(buffer, r.FirstPage)
	buffer = binary.LittleEndian.AppendUint16(buffer, uint16(len(r.Name)))
	buffer = append(buffer, []byte(r.Name)...)
	buffer = binary.LittleEndian.AppendUint16(buffer, uint16(len(r.Columns)))
	for _, col := range r.Columns {
		buffer = binary.LittleEndian.AppendUint16(buffer, uint16(len(col.Name)))
		buffer = append(buffer, []byte(col.Name)...)
		buffer = append(buffer, col.Type)
	}
	return buffer
}

// Encode implements Body.
func (r DropTable) Encode() []byte {
	var buffer []byte
	buffer = binary.LittleEndian.AppendUint32(buffer, r.RelID)
	return buffer
}

// NewRecord builds the record that carries b, for the transaction txID, whose
// previous record is prev (InvalidLSN for the first one). Type and Data come
// from b. The LSN is left to 0: Append gives it.
func NewRecord(txID uint64, prev LSN, b Body) Record {
	return Record{Type: b.Type(), Data: b.Encode(), PrevLSN: prev, TxID: txID}
}

// DecodeBody is the inverse of NewRecord: it returns the body held by r, chosen
// by r.Type. The result is one of Insert, Delete, Commit, Abort, CreateTable,
// DropTable, LinkPage, UndoInsert, UndoDelete or Checkpoint (values, not pointers).
//
// It returns ErrUnknownType when r.Type is not one of the types of this package,
// and ErrBadBody when r.Data is not exactly the encoding of a body of that type:
// too short, or with bytes left over (except the tuple of an Insert and a
// Delete, which takes the rest of the data). It never panics, whatever r.Data
// holds, and the result does not share memory with r.Data.
func DecodeBody(r Record) (Body, error) {
	switch r.Type {
	case TypeInsert:
		insert, err := decodeInsert(r.Data)
		if err != nil {
			return nil, err
		}
		return insert, nil
	case TypeDelete:
		del, err := decodeDelete(r.Data)
		if err != nil {
			return nil, err
		}
		return del, nil
	case TypeCreateTable:
		create, err := decodeCreateTable(r.Data)
		if err != nil {
			return nil, err
		}
		return create, nil
	case TypeDropTable:
		drop, err := decodeDropTable(r.Data)
		if err != nil {
			return nil, err
		}
		return drop, nil
	case TypeCommit:
		if len(r.Data) != 0 {
			return nil, ErrBadBody
		}
		return Commit{}, nil
	case TypeLinkPage:
		link, err := decodeLinkPage(r.Data)
		if err != nil {
			return nil, err
		}
		return link, nil
	case TypeAbort:
		if len(r.Data) != 0 {
			return nil, ErrBadBody
		}
		return Abort{}, nil
	case TypeUndoInsert:
		undo, err := decodeUndoInsert(r.Data)
		if err != nil {
			return nil, err
		}
		return undo, nil
	case TypeUndoDelete:
		undo, err := decodeUndoDelete(r.Data)
		if err != nil {
			return nil, err
		}
		return undo, nil
	case TypeCheckpoint:
		checkpoint, err := decodeCheckpoint(r.Data)
		if err != nil {
			return nil, err
		}
		return checkpoint, nil
	default:
		return nil, ErrUnknownType
	}
}

// decodeInsert is the inverse of Insert.Encode.
func decodeInsert(b []byte) (Insert, error) {
	relID, page, slot, tuple, err := decodeTuple(b)
	if err != nil {
		return Insert{}, err
	}
	return Insert{RelID: relID, Page: page, Slot: slot, Tuple: tuple}, nil
}

// decodeDelete is the inverse of Delete.Encode.
func decodeDelete(b []byte) (Delete, error) {
	relID, page, slot, tuple, err := decodeTuple(b)
	if err != nil {
		return Delete{}, err
	}
	return Delete{RelID: relID, Page: page, Slot: slot, Tuple: tuple}, nil
}

// decodeTuple is the inverse of encodeTuple. The tuple it returns is a copy.
func decodeTuple(b []byte) (relID, page uint32, slot uint16, tuple []byte, err error) {
	if len(b) < tupleBodyHeaderSize {
		return 0, 0, 0, nil, ErrBadBody
	}
	relID = binary.LittleEndian.Uint32(b[0:4])
	page = binary.LittleEndian.Uint32(b[4:8])
	slot = binary.LittleEndian.Uint16(b[8:10])
	tuple = append([]byte{}, b[tupleBodyHeaderSize:]...)
	return relID, page, slot, tuple, nil
}

// decodeCreateTable is the inverse of CreateTable.Encode. It checks that enough
// bytes are left before every read, and that none is left at the end.
func decodeCreateTable(b []byte) (CreateTable, error) {
	var t CreateTable
	if len(b) < 10 {
		return CreateTable{}, ErrBadBody
	}
	t.RelID = binary.LittleEndian.Uint32(b[0:4])
	t.FirstPage = binary.LittleEndian.Uint32(b[4:8])
	nameLen := int(binary.LittleEndian.Uint16(b[8:10]))
	b = b[10:]
	if len(b) < nameLen+2 { // the name, then the number of columns
		return CreateTable{}, ErrBadBody
	}
	t.Name = string(b[:nameLen])
	numCols := int(binary.LittleEndian.Uint16(b[nameLen : nameLen+2]))
	b = b[nameLen+2:]
	for range numCols {
		if len(b) < 2 {
			return CreateTable{}, ErrBadBody
		}
		colLen := int(binary.LittleEndian.Uint16(b[0:2]))
		b = b[2:]
		if len(b) < colLen+1 { // the name, then the type
			return CreateTable{}, ErrBadBody
		}
		t.Columns = append(t.Columns, Column{Name: string(b[:colLen]), Type: b[colLen]})
		b = b[colLen+1:]
	}
	if len(b) != 0 {
		return CreateTable{}, ErrBadBody
	}
	return t, nil
}

// decodeDropTable is the inverse of DropTable.Encode.
func decodeDropTable(b []byte) (DropTable, error) {
	if len(b) != 4 {
		return DropTable{}, ErrBadBody
	}
	return DropTable{RelID: binary.LittleEndian.Uint32(b)}, nil
}

// Encode implements Body.
func (r LinkPage) Encode() []byte {
	var buffer []byte
	buffer = binary.LittleEndian.AppendUint32(buffer, r.RelID)
	buffer = binary.LittleEndian.AppendUint32(buffer, r.Page)
	buffer = binary.LittleEndian.AppendUint32(buffer, r.Next)
	return buffer
}

// decodeLinkPage is the inverse of LinkPage.Encode.
func decodeLinkPage(b []byte) (LinkPage, error) {
	if len(b) != 12 {
		return LinkPage{}, ErrBadBody
	}
	return LinkPage{
		RelID: binary.LittleEndian.Uint32(b[0:4]),
		Page:  binary.LittleEndian.Uint32(b[4:8]),
		Next:  binary.LittleEndian.Uint32(b[8:12]),
	}, nil
}

// Encode implements Body.
func (r UndoInsert) Encode() []byte {
	return encodeUndo(r.RelID, r.Page, r.Slot, r.UndoNext, r.Tuple)
}

// Encode implements Body.
func (r UndoDelete) Encode() []byte {
	return encodeUndo(r.RelID, r.Page, r.Slot, r.UndoNext, r.Tuple)
}

// decodeUndoInsert is the inverse of UndoInsert.Encode.
func decodeUndoInsert(b []byte) (UndoInsert, error) {
	if len(b) < undoBodyHeaderSize {
		return UndoInsert{}, ErrBadBody
	}
	relID := binary.LittleEndian.Uint32(b[0:4])
	page := binary.LittleEndian.Uint32(b[4:8])
	slot := binary.LittleEndian.Uint16(b[8:10])
	undoNext := LSN(binary.LittleEndian.Uint64(b[10:18]))
	tuple := append([]byte{}, b[undoBodyHeaderSize:]...)
	return UndoInsert{RelID: relID, Page: page, Slot: slot, UndoNext: undoNext, Tuple: tuple}, nil
}

// decodeUndoDelete is the inverse of UndoDelete.Encode.
func decodeUndoDelete(b []byte) (UndoDelete, error) {
	if len(b) < undoBodyHeaderSize {
		return UndoDelete{}, ErrBadBody
	}
	relID := binary.LittleEndian.Uint32(b[0:4])
	page := binary.LittleEndian.Uint32(b[4:8])
	slot := binary.LittleEndian.Uint16(b[8:10])
	undoNext := LSN(binary.LittleEndian.Uint64(b[10:18]))
	tuple := append([]byte{}, b[undoBodyHeaderSize:]...)
	return UndoDelete{RelID: relID, Page: page, Slot: slot, UndoNext: undoNext, Tuple: tuple}, nil
}

// Encode implements Body.
func (r Checkpoint) Encode() []byte {
	data := make([]byte, checkpointHeaderSize+len(r.Txs)*checkpointTxSize)
	binary.LittleEndian.PutUint64(data[0:8], uint64(r.RedoLSN))
	binary.LittleEndian.PutUint64(data[8:16], r.NextTxID)
	binary.LittleEndian.PutUint32(data[16:20], uint32(len(r.Txs)))

	for i, tx := range r.Txs {
		offset := checkpointHeaderSize + i*checkpointTxSize
		binary.LittleEndian.PutUint64(data[offset:offset+8], tx.TxID)
		binary.LittleEndian.PutUint64(data[offset+8:offset+16], uint64(tx.LastLSN))
	}

	return data

}

// decodeCheckpoint is the inverse of Checkpoint.Encode. It checks the length
// before it reads, and that no byte is left at the end: the number of
// transactions comes from the data, so it must not be trusted to allocate.
func decodeCheckpoint(b []byte) (Checkpoint, error) {
	checkpoint := Checkpoint{}
	if len(b) < checkpointHeaderSize {
		return checkpoint, ErrBadBody
	}

	checkpoint.RedoLSN = LSN(binary.LittleEndian.Uint64(b[0:8]))
	checkpoint.NextTxID = binary.LittleEndian.Uint64(b[8:16])
	numTxs := int(binary.LittleEndian.Uint32(b[16:20]))

	expectedLength := checkpointHeaderSize + numTxs*checkpointTxSize
	if len(b) != expectedLength {
		return checkpoint, ErrBadBody
	}

	checkpoint.Txs = make([]TxState, numTxs)
	for i := 0; i < numTxs; i++ {
		offset := checkpointHeaderSize + i*checkpointTxSize
		checkpoint.Txs[i].TxID = binary.LittleEndian.Uint64(b[offset : offset+8])
		checkpoint.Txs[i].LastLSN = LSN(binary.LittleEndian.Uint64(b[offset+8 : offset+16]))
	}

	return checkpoint, nil
}
