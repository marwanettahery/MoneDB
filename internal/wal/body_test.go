package wal

import (
	"bytes"
	"errors"
	"math/rand"
	"testing"
)

// sameBody compares two bodies by value (a nil tuple and an empty one are equal).
func sameBody(a, b Body) bool {
	switch x := a.(type) {
	case Insert:
		y, ok := b.(Insert)
		return ok && x.RelID == y.RelID && x.Page == y.Page && x.Slot == y.Slot && bytes.Equal(x.Tuple, y.Tuple)
	case Delete:
		y, ok := b.(Delete)
		return ok && x.RelID == y.RelID && x.Page == y.Page && x.Slot == y.Slot && bytes.Equal(x.Tuple, y.Tuple)
	case Commit:
		_, ok := b.(Commit)
		return ok
	case Abort:
		_, ok := b.(Abort)
		return ok
	case CreateTable:
		y, ok := b.(CreateTable)
		if !ok || x.RelID != y.RelID || x.FirstPage != y.FirstPage || x.Name != y.Name || len(x.Columns) != len(y.Columns) {
			return false
		}
		for i := range x.Columns {
			if x.Columns[i] != y.Columns[i] {
				return false
			}
		}
		return true
	case DropTable:
		y, ok := b.(DropTable)
		return ok && x == y
	case LinkPage:
		y, ok := b.(LinkPage)
		return ok && x == y
	case UndoInsert:
		y, ok := b.(UndoInsert)
		return ok && x.RelID == y.RelID && x.Page == y.Page && x.Slot == y.Slot && x.UndoNext == y.UndoNext && bytes.Equal(x.Tuple, y.Tuple)
	case UndoDelete:
		y, ok := b.(UndoDelete)
		return ok && x.RelID == y.RelID && x.Page == y.Page && x.Slot == y.Slot && x.UndoNext == y.UndoNext && bytes.Equal(x.Tuple, y.Tuple)
	case Checkpoint:
		y, ok := b.(Checkpoint)
		if !ok || x.RedoLSN != y.RedoLSN || x.NextTxID != y.NextTxID || len(x.Txs) != len(y.Txs) {
			return false
		}
		for i := range x.Txs {
			if x.Txs[i] != y.Txs[i] {
				return false
			}
		}
		return true
	}
	return false
}

// sampleBodies is one body of every type, plus the edge cases of each.
func sampleBodies() map[string]Body {
	return map[string]Body{
		"insert":              Insert{RelID: 1, Page: 2, Slot: 3, Tuple: []byte("alice")},
		"insert empty tuple":  Insert{RelID: 1, Page: 2, Slot: 3, Tuple: []byte{}},
		"insert max numbers":  Insert{RelID: 1<<32 - 1, Page: 1<<32 - 1, Slot: 1<<16 - 1, Tuple: []byte{0, 255, 0}},
		"insert big tuple":    Insert{RelID: 7, Page: 9, Slot: 1, Tuple: bytes.Repeat([]byte("x"), MaxDataSize-tupleBodyHeaderSize)},
		"delete":              Delete{RelID: 1, Page: 2, Slot: 3, Tuple: []byte("old row")},
		"delete empty tuple":  Delete{RelID: 4, Page: 5, Slot: 6, Tuple: []byte{}},
		"commit":              Commit{},
		"abort":               Abort{},
		"drop table":          DropTable{RelID: 42},
		"drop table max":      DropTable{RelID: 1<<32 - 1},
		"create table":        CreateTable{RelID: 3, FirstPage: 11, Name: "users", Columns: []Column{{"id", 1}, {"name", 2}, {"active", 3}}},
		"create table utf8":   CreateTable{RelID: 4, FirstPage: 12, Name: "clients_été", Columns: []Column{{"prénom", 2}}},
		"create table no col": CreateTable{RelID: 5, FirstPage: 13, Name: "t"},
		"create table empty":  CreateTable{},
		"create table many":   manyColumns(500),
		"link page":           LinkPage{RelID: 3, Page: 11, Next: 12},
		"link page max":       LinkPage{RelID: 1<<32 - 1, Page: 1<<32 - 1, Next: 1<<32 - 2},
		"undo insert":         UndoInsert{RelID: 1, Page: 2, Slot: 3, UndoNext: 4096, Tuple: []byte("alice")},
		"undo insert, last":   UndoInsert{RelID: 1, Page: 2, Slot: 3, UndoNext: InvalidLSN, Tuple: []byte("alice")},
		"undo insert max":     UndoInsert{RelID: 1<<32 - 1, Page: 1<<32 - 1, Slot: 1<<16 - 1, UndoNext: 1<<64 - 1, Tuple: []byte{0, 255, 0}},
		"undo insert empty":   UndoInsert{RelID: 1, Page: 2, Slot: 3, UndoNext: 8, Tuple: []byte{}},
		"undo insert big":     UndoInsert{RelID: 7, Page: 9, Slot: 1, UndoNext: 8, Tuple: bytes.Repeat([]byte("x"), MaxDataSize-undoBodyHeaderSize)},
		"undo delete":         UndoDelete{RelID: 1, Page: 2, Slot: 3, UndoNext: 4096, Tuple: []byte("old row")},
		"undo delete, last":   UndoDelete{RelID: 1, Page: 2, Slot: 3, UndoNext: InvalidLSN, Tuple: []byte("old row")},
		"undo delete max":     UndoDelete{RelID: 1<<32 - 1, Page: 1<<32 - 1, Slot: 1<<16 - 1, UndoNext: 1<<64 - 1, Tuple: []byte{255}},
		"undo delete empty":   UndoDelete{RelID: 4, Page: 5, Slot: 6, UndoNext: 8, Tuple: []byte{}},
		"checkpoint":          Checkpoint{RedoLSN: 4096, NextTxID: 12, Txs: []TxState{{TxID: 7, LastLSN: 900}, {TxID: 9, LastLSN: 3000}}},
		"checkpoint, no tx":   Checkpoint{RedoLSN: FirstLSN, NextTxID: 1},
		"checkpoint, one tx":  Checkpoint{RedoLSN: 100, NextTxID: 5, Txs: []TxState{{TxID: 4, LastLSN: 96}}},
		"checkpoint max":      Checkpoint{RedoLSN: 1<<64 - 1, NextTxID: 1<<64 - 1, Txs: []TxState{{TxID: 1<<64 - 1, LastLSN: 1<<64 - 1}}},
		"checkpoint empty":    Checkpoint{},
		"checkpoint many txs": manyTxs(1000),
	}
}

func manyTxs(n int) Checkpoint {
	c := Checkpoint{RedoLSN: 5000, NextTxID: uint64(n) + 1}
	for i := range n {
		c.Txs = append(c.Txs, TxState{TxID: uint64(i) + 1, LastLSN: LSN(8 + 10*i)})
	}
	return c
}

func manyColumns(n int) CreateTable {
	t := CreateTable{RelID: 9, FirstPage: 99, Name: "wide"}
	for i := range n {
		t.Columns = append(t.Columns, Column{Name: string(rune('a'+i%26)) + string(rune('a'+i/26%26)), Type: uint8(i)})
	}
	return t
}

// TestBodyTypes : the numbers of the types are part of the format of the log.
func TestBodyTypes(t *testing.T) {
	tests := []struct {
		body Body
		want Type
	}{
		{Insert{}, 1},
		{Delete{}, 2},
		{Commit{}, 3},
		{Abort{}, 4},
		{CreateTable{}, 5},
		{DropTable{}, 6},
		{LinkPage{}, 7},
		{UndoInsert{}, 8},
		{UndoDelete{}, 9},
		{Checkpoint{}, 10},
	}
	for _, tc := range tests {
		if got := tc.body.Type(); got != tc.want {
			t.Errorf("%T.Type() = %d, want %d", tc.body, got, tc.want)
		}
	}
}

// TestEncodeTupleLayout : the exact bytes of an Insert and of a Delete.
func TestEncodeTupleLayout(t *testing.T) {
	want := []byte{
		0x04, 0x03, 0x02, 0x01, // RelID 0x01020304
		0x0D, 0x0C, 0x0B, 0x0A, // Page 0x0A0B0C0D
		0x06, 0x05, // Slot 0x0506
		'a', 'b', 'c', // Tuple
	}
	if got := (Insert{RelID: 0x01020304, Page: 0x0A0B0C0D, Slot: 0x0506, Tuple: []byte("abc")}).Encode(); !bytes.Equal(got, want) {
		t.Errorf("Insert.Encode() = % x, want % x", got, want)
	}
	if got := (Delete{RelID: 0x01020304, Page: 0x0A0B0C0D, Slot: 0x0506, Tuple: []byte("abc")}).Encode(); !bytes.Equal(got, want) {
		t.Errorf("Delete.Encode() = % x, want % x", got, want)
	}
}

// TestEncodeUndoLayout : the exact bytes of an UndoInsert and of an UndoDelete:
// the same as an Insert, with the UndoNext between the slot and the tuple.
func TestEncodeUndoLayout(t *testing.T) {
	want := []byte{
		0x04, 0x03, 0x02, 0x01, // RelID 0x01020304
		0x0D, 0x0C, 0x0B, 0x0A, // Page 0x0A0B0C0D
		0x06, 0x05, // Slot 0x0506
		0x88, 0x77, 0x66, 0x55, 0x44, 0x33, 0x22, 0x11, // UndoNext 0x1122334455667788
		'a', 'b', 'c', // Tuple
	}
	if got := (UndoInsert{RelID: 0x01020304, Page: 0x0A0B0C0D, Slot: 0x0506, UndoNext: 0x1122334455667788, Tuple: []byte("abc")}).Encode(); !bytes.Equal(got, want) {
		t.Errorf("UndoInsert.Encode() = % x, want % x", got, want)
	}
	if got := (UndoDelete{RelID: 0x01020304, Page: 0x0A0B0C0D, Slot: 0x0506, UndoNext: 0x1122334455667788, Tuple: []byte("abc")}).Encode(); !bytes.Equal(got, want) {
		t.Errorf("UndoDelete.Encode() = % x, want % x", got, want)
	}
}

// TestEncodeCreateTableLayout : the exact bytes of a CreateTable.
func TestEncodeCreateTableLayout(t *testing.T) {
	got := CreateTable{RelID: 1, FirstPage: 2, Name: "ab", Columns: []Column{{"x", 3}, {"yz", 4}}}.Encode()
	want := []byte{
		1, 0, 0, 0, // RelID
		2, 0, 0, 0, // FirstPage
		2, 0, 'a', 'b', // Name
		2, 0, // two columns
		1, 0, 'x', 3, // x, type 3
		2, 0, 'y', 'z', 4, // yz, type 4
	}
	if !bytes.Equal(got, want) {
		t.Errorf("CreateTable.Encode() = % x, want % x", got, want)
	}
}

// TestEncodeOtherLayouts : DropTable is its RelID, Commit and Abort are empty.
func TestEncodeOtherLayouts(t *testing.T) {
	if got, want := (DropTable{RelID: 0x01020304}).Encode(), []byte{4, 3, 2, 1}; !bytes.Equal(got, want) {
		t.Errorf("DropTable.Encode() = % x, want % x", got, want)
	}
	want := []byte{
		0x04, 0x03, 0x02, 0x01, // RelID 0x01020304
		0x0d, 0x0c, 0x0b, 0x0a, // Page 0x0a0b0c0d
		0x08, 0x07, 0x06, 0x05, // Next 0x05060708
	}
	if got := (LinkPage{RelID: 0x01020304, Page: 0x0a0b0c0d, Next: 0x05060708}).Encode(); !bytes.Equal(got, want) {
		t.Errorf("LinkPage.Encode() = % x, want % x", got, want)
	}
	if got := (Commit{}).Encode(); len(got) != 0 {
		t.Errorf("Commit.Encode() = % x, want nothing", got)
	}
	if got := (Abort{}).Encode(); len(got) != 0 {
		t.Errorf("Abort.Encode() = % x, want nothing", got)
	}
}

// TestEncodeDoesNotAlias : the encoded bytes are a copy.
func TestEncodeDoesNotAlias(t *testing.T) {
	tuple := []byte("hello")
	data := Insert{RelID: 1, Page: 2, Slot: 3, Tuple: tuple}.Encode()
	if len(data) != tupleBodyHeaderSize+len(tuple) {
		t.Fatalf("Insert.Encode() = % x, want %d bytes", data, tupleBodyHeaderSize+len(tuple))
	}
	tuple[0] = 'J'
	if data[tupleBodyHeaderSize] != 'h' {
		t.Error("Insert.Encode shares memory with its tuple")
	}
}

// TestNewRecord : the record carries the type and the data of the body.
func TestNewRecord(t *testing.T) {
	for name, body := range sampleBodies() {
		rec := NewRecord(77, 1234, body)
		if rec.Type != body.Type() {
			t.Errorf("%s: Type = %d, want %d", name, rec.Type, body.Type())
		}
		if rec.TxID != 77 || rec.PrevLSN != 1234 {
			t.Errorf("%s: TxID, PrevLSN = %d, %d, want 77, 1234", name, rec.TxID, rec.PrevLSN)
		}
		if rec.LSN != InvalidLSN {
			t.Errorf("%s: LSN = %d, want it left to Append (0)", name, rec.LSN)
		}
		if !bytes.Equal(rec.Data, body.Encode()) {
			t.Errorf("%s: Data = % x, want the encoding of the body % x", name, rec.Data, body.Encode())
		}
	}
}

// TestBodyRoundTrip : DecodeBody(NewRecord(body)) gives the body back.
func TestBodyRoundTrip(t *testing.T) {
	for name, body := range sampleBodies() {
		got, err := DecodeBody(NewRecord(1, InvalidLSN, body))
		if err != nil {
			t.Errorf("%s: DecodeBody: %v", name, err)
			continue
		}
		if !sameBody(got, body) {
			t.Errorf("%s: DecodeBody = %+v, want %+v", name, got, body)
		}
	}
}

// TestDecodeBodyDoesNotAlias : the decoded body is a copy of the data.
func TestDecodeBodyDoesNotAlias(t *testing.T) {
	rec := NewRecord(1, InvalidLSN, Insert{RelID: 1, Page: 2, Slot: 3, Tuple: []byte("hello")})
	got, err := DecodeBody(rec)
	if err != nil {
		t.Fatal(err)
	}
	ins, ok := got.(Insert)
	if !ok || len(rec.Data) != tupleBodyHeaderSize+len("hello") {
		t.Fatalf("DecodeBody = %+v, data % x: want an Insert and its 15 bytes", got, rec.Data)
	}
	rec.Data[tupleBodyHeaderSize] = 'J'
	if string(ins.Tuple) != "hello" {
		t.Errorf("Tuple = %q: it shares memory with the data of the record", ins.Tuple)
	}
	ins.Tuple[1] = 'A'
	if string(rec.Data[tupleBodyHeaderSize:]) != "Jello" {
		t.Errorf("the data of the record = %q: changing the tuple changed it", rec.Data[tupleBodyHeaderSize:])
	}
}

// TestDecodeBodyMalformed : data that is not the encoding of the type is
// ErrBadBody, never a panic.
func TestDecodeBodyMalformed(t *testing.T) {
	create := CreateTable{RelID: 1, FirstPage: 2, Name: "users", Columns: []Column{{"id", 1}, {"name", 2}}}.Encode()
	type tc struct {
		typ  Type
		data []byte
	}
	cases := map[string]tc{
		"insert, 9 bytes":         {TypeInsert, make([]byte, 9)},
		"insert, empty":           {TypeInsert, nil},
		"delete, 9 bytes":         {TypeDelete, make([]byte, 9)},
		"delete, empty":           {TypeDelete, nil},
		"commit with data":        {TypeCommit, []byte{0}},
		"abort with data":         {TypeAbort, []byte{0}},
		"drop table, 3 bytes":     {TypeDropTable, make([]byte, 3)},
		"drop table, 5 bytes":     {TypeDropTable, make([]byte, 5)},
		"drop table, empty":       {TypeDropTable, nil},
		"link page, 11 bytes":     {TypeLinkPage, make([]byte, 11)},
		"link page, 13 bytes":     {TypeLinkPage, make([]byte, 13)},
		"link page, empty":        {TypeLinkPage, nil},
		"undo insert, 17 bytes":   {TypeUndoInsert, make([]byte, 17)},
		"undo insert, empty":      {TypeUndoInsert, nil},
		"undo insert, an Insert":  {TypeUndoInsert, Insert{RelID: 1, Page: 2, Slot: 3, Tuple: []byte("abc")}.Encode()}, // 13 bytes: no UndoNext
		"undo delete, 17 bytes":   {TypeUndoDelete, make([]byte, 17)},
		"undo delete, empty":      {TypeUndoDelete, nil},
		"checkpoint, empty":       {TypeCheckpoint, nil},
		"checkpoint, 19 bytes":    {TypeCheckpoint, make([]byte, 19)},
		"checkpoint, a byte left": {TypeCheckpoint, append(Checkpoint{RedoLSN: 8, NextTxID: 2}.Encode(), 0)},
		"checkpoint, tx missing":  {TypeCheckpoint, []byte{8, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0}}, // announces 1, holds 0
		"checkpoint, half a tx": {TypeCheckpoint, []byte{
			8, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, // announces 1
			1, 2, 3, 4, 5, 6, 7, 8, // 8 bytes of the 16
		}},
		"checkpoint, 2 txs, holds 1": {TypeCheckpoint, []byte{
			8, 0, 0, 0, 0, 0, 0, 0, 5, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, // announces 2
			1, 0, 0, 0, 0, 0, 0, 0, 8, 0, 0, 0, 0, 0, 0, 0, // holds 1
		}},
		"checkpoint, 4 billion txs announced": {TypeCheckpoint, []byte{8, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFF}},
		"create table, a byte left":           {TypeCreateTable, append(append([]byte{}, create...), 0)},
		"create table, 65535 columns announced": {TypeCreateTable, []byte{
			1, 0, 0, 0, 2, 0, 0, 0, 0, 0, // RelID, FirstPage, empty name
			0xFF, 0xFF, // 65535 columns, and nothing after
		}},
		"create table, name longer than the data": {TypeCreateTable, []byte{1, 0, 0, 0, 2, 0, 0, 0, 0xFF, 0xFF, 'a'}},
	}
	for cut := 0; cut < len(create); cut++ {
		cases["create table, cut at "+string(rune('0'+cut/10))+string(rune('0'+cut%10))] = tc{TypeCreateTable, create[:cut]}
	}
	for name, c := range cases {
		_, err := DecodeBody(Record{Type: c.typ, Data: c.data})
		if !errors.Is(err, ErrBadBody) {
			t.Errorf("%s: err = %v, want ErrBadBody", name, err)
		}
	}
}

// TestDecodeBodyUnknownType : a type that is not one of ours.
func TestDecodeBodyUnknownType(t *testing.T) {
	for _, typ := range []Type{0, 11, 100, 255} {
		if _, err := DecodeBody(Record{Type: typ, Data: []byte{1, 2, 3, 4}}); !errors.Is(err, ErrUnknownType) {
			t.Errorf("type %d: err = %v, want ErrUnknownType", typ, err)
		}
	}
}

// TestDecodeBodyAnyBytes : on random data, DecodeBody never panics, and when it
// accepts the data, encoding the body gives exactly the same bytes (there is
// one way to write a body).
func TestDecodeBodyAnyBytes(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	accepted := 0
	for i := 0; i < 20000; i++ {
		data := make([]byte, rng.Intn(40))
		for j := range data {
			// Small values make the lengths plausible, so that some data is accepted.
			if rng.Intn(3) == 0 {
				data[j] = byte(rng.Intn(256))
			} else {
				data[j] = byte(rng.Intn(4))
			}
		}
		typ := Type(1 + rng.Intn(10))
		body, err := DecodeBody(Record{Type: typ, Data: data})
		if err != nil {
			if !errors.Is(err, ErrBadBody) {
				t.Fatalf("type %d, data % x: err = %v, want nil or ErrBadBody", typ, data, err)
			}
			continue
		}
		accepted++
		if body.Type() != typ {
			t.Fatalf("type %d, data % x: the body is a %T", typ, data, body)
		}
		if got := body.Encode(); !bytes.Equal(got, data) {
			t.Fatalf("type %d: decoded then encoded gives % x, want the data % x", typ, got, data)
		}
	}
	if accepted < 1000 {
		t.Errorf("only %d of 20000 random bodies were accepted: the test does not exercise the decoders", accepted)
	}
}

// TestBodiesThroughTheLog : the bodies survive Append, Flush and the Reader.
func TestBodiesThroughTheLog(t *testing.T) {
	l := mustOpen(t, t.TempDir(), 256)
	bodies := []Body{
		CreateTable{RelID: 1, FirstPage: 5, Name: "users", Columns: []Column{{"id", 1}, {"name", 2}}},
		Insert{RelID: 1, Page: 5, Slot: 0, Tuple: []byte("alice")},
		Insert{RelID: 1, Page: 5, Slot: 1, Tuple: bytes.Repeat([]byte("b"), 600)}, // spans segments
		Delete{RelID: 1, Page: 5, Slot: 0, Tuple: []byte("alice")},
		Commit{},
		LinkPage{RelID: 1, Page: 5, Next: 6},
		DropTable{RelID: 1},
		Abort{},
		UndoInsert{RelID: 1, Page: 5, Slot: 1, UndoNext: FirstLSN, Tuple: bytes.Repeat([]byte("b"), 600)},
		UndoDelete{RelID: 1, Page: 5, Slot: 0, UndoNext: InvalidLSN, Tuple: []byte("alice")},
	}
	var prev LSN
	for i, b := range bodies {
		lsn, err := l.Append(NewRecord(uint64(10+i), prev, b))
		if err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
		prev = lsn
	}
	if err := l.Flush(l.EndLSN()); err != nil {
		t.Fatal(err)
	}
	recs := readLog(t, l, FirstLSN)
	if len(recs) != len(bodies) {
		t.Fatalf("%d records, want %d", len(recs), len(bodies))
	}
	for i, rec := range recs {
		got, err := DecodeBody(rec)
		if err != nil {
			t.Fatalf("record %d: DecodeBody: %v", i, err)
		}
		if !sameBody(got, bodies[i]) {
			t.Errorf("record %d: body = %+v, want %+v", i, got, bodies[i])
		}
		if rec.TxID != uint64(10+i) {
			t.Errorf("record %d: TxID = %d, want %d", i, rec.TxID, 10+i)
		}
	}
}
