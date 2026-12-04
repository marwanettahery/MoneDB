package page

import (
	"bytes"
	"errors"
	"testing"
)

// mustInsert inserts tuple and fails the test on error.
func mustInsert(t *testing.T, p *Page, tuple []byte) uint16 {
	t.Helper()
	slot, err := p.Insert(tuple)
	if err != nil {
		t.Fatalf("Insert(%q): %v", tuple, err)
	}
	return slot
}

// mustHeader decodes the header and fails the test on error.
func mustHeader(t *testing.T, p *Page) Header {
	t.Helper()
	h, err := p.Header()
	if err != nil {
		t.Fatalf("Header(): %v", err)
	}
	return h
}

// --- Header -----------------------------------------------------------------

func TestNew(t *testing.T) {
	p := New(7)
	want := Header{ID: 7, FreeLower: HeaderSize, FreeUpper: Size, NextPage: InvalidID}
	if got := mustHeader(t, p); got != want {
		t.Errorf("header = %+v, want %+v", got, want)
	}
	if len(p.Data) != Size {
		t.Errorf("len(Data) = %d, want %d", len(p.Data), Size)
	}
}

func TestHeaderRoundTrip(t *testing.T) {
	p := New(42)
	h := mustHeader(t, p)
	if h.ID != 42 || h.FreeUpper != Size || h.NumSlots != 0 {
		t.Fatalf("unexpected header: %+v", h)
	}

	h.LSN, h.Checksum, h.Flags, h.NextPage = 7, 0xDEADBEEF, 3, 9
	h.NumSlots, h.FreeLower, h.FreeUpper = 3, HeaderSize+3*slotSize, 4000
	p.SetHeader(h)
	if got := mustHeader(t, p); got != h {
		t.Errorf("got %+v, want %+v", got, h)
	}
}

// TestNewPageHasNoNextPage : une page neuve n'a pas de page suivante (InvalidID, et non 0,
// car la page 0 est une vraie page). C'est ce qui permet à un Scan de savoir où s'arrêter.
func TestNewPageHasNoNextPage(t *testing.T) {
	if got := mustHeader(t, New(3)).NextPage; got != InvalidID {
		t.Errorf("NextPage = %#x, want InvalidID", got)
	}
}

// TestHeaderNextPagePersisted : NextPage vit dans les octets de la page (Data), pas seulement
// dans la struct Header. Une page recopiée octet par octet (comme le fait le disque) garde
// son NextPage, et les champs voisins ne sont pas écrasés.
func TestHeaderNextPagePersisted(t *testing.T) {
	p := New(1)
	h := mustHeader(t, p)
	h.NextPage = 0xCAFE
	p.SetHeader(h)

	copied, err := FromBytes(p.Data[:]) // ce que fait un Write puis un Read
	if err != nil {
		t.Fatal(err)
	}
	got := mustHeader(t, copied)
	if got.NextPage != 0xCAFE {
		t.Errorf("NextPage = %#x after a byte copy, want 0xCAFE", got.NextPage)
	}
	if got.ID != 1 || got.FreeLower != HeaderSize || got.FreeUpper != Size {
		t.Errorf("neighbouring fields were altered: %+v", got)
	}
}

func TestHeaderCorrupt(t *testing.T) {
	tests := []struct {
		name   string
		header Header
	}{
		{"FreeLower before the end of the header", Header{FreeLower: HeaderSize - 1, FreeUpper: Size}},
		{"FreeLower after FreeUpper", Header{FreeLower: 5000, FreeUpper: 4000}},
		{"FreeUpper after the end of the page", Header{FreeLower: HeaderSize, FreeUpper: Size + 1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := New(1)
			p.SetHeader(tc.header)
			if _, err := p.Header(); !errors.Is(err, ErrCorrupt) {
				t.Errorf("Header() error = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestCorruptHeader(t *testing.T) {
	var p Page // all zeroes: FreeUpper = 0 < HeaderSize
	if _, err := p.Header(); !errors.Is(err, ErrCorrupt) {
		t.Errorf("got %v, want ErrCorrupt", err)
	}
}

// --- FromBytes --------------------------------------------------------------

func TestFromBytes(t *testing.T) {
	src := New(3)
	mustInsert(t, src, []byte("persisted"))

	got, err := FromBytes(src.Data[:])
	if err != nil {
		t.Fatal(err)
	}
	if got.Data != src.Data {
		t.Error("FromBytes did not copy the data as-is")
	}
	if tuple, err := got.Get(0); err != nil || string(tuple) != "persisted" {
		t.Errorf("Get(0) = %q, %v; want %q", tuple, err, "persisted")
	}

	// The page owns its copy: changing the source must not change the page.
	src.Data[Size-1] ^= 0xFF
	if got.Data == src.Data {
		t.Error("FromBytes shares memory with its input")
	}
}

func TestFromBytesWrongSize(t *testing.T) {
	for _, n := range []int{0, 100, Size - 1, Size + 1} {
		if _, err := FromBytes(make([]byte, n)); err == nil {
			t.Errorf("FromBytes(%d bytes): expected an error", n)
		}
	}
}

// --- FreeSpace --------------------------------------------------------------

func TestFreeSpace(t *testing.T) {
	p := New(1)
	if got, want := p.FreeSpace(), Size-HeaderSize-slotSize; got != want { // 8164
		t.Fatalf("empty page: FreeSpace = %d, want %d", got, want)
	}

	// Each tuple consumes its bytes plus one slot.
	mustInsert(t, p, make([]byte, 10))
	if got, want := p.FreeSpace(), Size-HeaderSize-(10+slotSize)-slotSize; got != want {
		t.Errorf("after 1 tuple: FreeSpace = %d, want %d", got, want)
	}
	mustInsert(t, p, make([]byte, 20))
	if got, want := p.FreeSpace(), Size-HeaderSize-(10+slotSize)-(20+slotSize)-slotSize; got != want {
		t.Errorf("after 2 tuples: FreeSpace = %d, want %d", got, want)
	}
}

func TestFreeSpaceNeverNegative(t *testing.T) {
	p := New(1)
	mustInsert(t, p, make([]byte, p.FreeSpace())) // page now completely full
	if got := p.FreeSpace(); got != 0 {
		t.Errorf("full page: FreeSpace = %d, want 0", got)
	}
}

func TestFreeSpaceCorruptPage(t *testing.T) {
	var p Page
	if got := p.FreeSpace(); got != 0 {
		t.Errorf("corrupt page: FreeSpace = %d, want 0", got)
	}
}

// --- slot / setSlot ---------------------------------------------------------

func TestSlotOutOfRange(t *testing.T) {
	p := New(1)
	if _, err := p.slot(0); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("slot(0) on empty page: error = %v, want ErrInvalidSlot", err)
	}
	mustInsert(t, p, []byte("a"))
	if _, err := p.slot(1); !errors.Is(err, ErrInvalidSlot) { // 1 == NumSlots
		t.Errorf("slot(1) with 1 slot: error = %v, want ErrInvalidSlot", err)
	}
	if err := p.setSlot(1, Slot{}); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("setSlot(1) with 1 slot: error = %v, want ErrInvalidSlot", err)
	}
}

func TestSlotCorruptPage(t *testing.T) {
	var p Page
	if _, err := p.slot(0); !errors.Is(err, ErrCorrupt) {
		t.Errorf("slot on corrupt page: error = %v, want ErrCorrupt", err)
	}
	if err := p.setSlot(0, Slot{}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("setSlot on corrupt page: error = %v, want ErrCorrupt", err)
	}
}

func TestSetSlotRoundTrip(t *testing.T) {
	p := New(1)
	mustInsert(t, p, []byte("a"))
	mustInsert(t, p, []byte("b"))

	want := Slot{Offset: 1234, Length: 56}
	if err := p.setSlot(1, want); err != nil {
		t.Fatal(err)
	}
	got, err := p.slot(1)
	if err != nil || got != want {
		t.Errorf("slot(1) = %+v, %v; want %+v", got, err, want)
	}

	// The neighbouring slot must not be touched.
	if s0, err := p.slot(0); err != nil || s0.Length != 1 {
		t.Errorf("slot(0) = %+v, %v; want Length 1", s0, err)
	}
}

// --- Insert -----------------------------------------------------------------

func TestInsertGet(t *testing.T) {
	p := New(1)
	tuples := [][]byte{[]byte("hello"), []byte("monedb"), {0x00, 0xFF, 0x00}}

	for i, tuple := range tuples {
		if slot := mustInsert(t, p, tuple); int(slot) != i {
			t.Errorf("Insert #%d returned slot %d, want %d", i, slot, i)
		}
	}
	for i, want := range tuples {
		got, err := p.Get(uint16(i))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("Get(%d) = %q, %v; want %q", i, got, err, want)
		}
	}
}

func TestInsertUpdatesHeader(t *testing.T) {
	p := New(1)
	mustInsert(t, p, make([]byte, 10))
	mustInsert(t, p, make([]byte, 30))

	want := Header{
		ID:        1,
		NumSlots:  2,
		FreeLower: HeaderSize + 2*slotSize,
		FreeUpper: Size - 10 - 30,
		NextPage:  InvalidID, // Insert must not touch the chain field
	}
	if got := mustHeader(t, p); got != want {
		t.Errorf("header = %+v, want %+v", got, want)
	}
}

func TestInsertSlotsPointToDistinctAreas(t *testing.T) {
	p := New(1)
	sizes := []uint16{5, 17, 1, 100}
	next := uint16(Size) // tuples are stored from the end of the page, backwards
	for i, n := range sizes {
		mustInsert(t, p, bytes.Repeat([]byte{byte('a' + i)}, int(n)))
		next -= n
		s, err := p.slot(uint16(i))
		if err != nil {
			t.Fatal(err)
		}
		if want := (Slot{Offset: next, Length: n}); s != want {
			t.Errorf("slot(%d) = %+v, want %+v", i, s, want)
		}
	}
	// No tuple overwrote another one.
	for i, n := range sizes {
		want := bytes.Repeat([]byte{byte('a' + i)}, int(n))
		if got, err := p.Get(uint16(i)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("Get(%d) = %q, %v; want %q", i, got, err, want)
		}
	}
}

func TestInsertEmptyTuple(t *testing.T) {
	p := New(1)
	for _, tuple := range [][]byte{nil, {}} {
		if _, err := p.Insert(tuple); !errors.Is(err, ErrEmptyTuple) {
			t.Errorf("Insert(%v): error = %v, want ErrEmptyTuple", tuple, err)
		}
	}
	if h := mustHeader(t, p); h.NumSlots != 0 {
		t.Errorf("a refused insert changed the page: %+v", h)
	}
}

func TestInsertExactFit(t *testing.T) {
	p := New(1)
	capacity := p.FreeSpace() // 8164
	tuple := bytes.Repeat([]byte{0xAB}, capacity)

	slot, err := p.Insert(tuple)
	if err != nil {
		t.Fatalf("a tuple that fits exactly was refused: %v", err)
	}
	if got, err := p.Get(slot); err != nil || !bytes.Equal(got, tuple) {
		t.Errorf("Get(%d): err = %v, content equal = %v", slot, err, bytes.Equal(got, tuple))
	}
	if _, err := p.Insert([]byte("x")); !errors.Is(err, ErrPageFull) {
		t.Errorf("insert in a full page: error = %v, want ErrPageFull", err)
	}
}

func TestInsertTooLarge(t *testing.T) {
	p := New(1)
	before := p.Data
	if _, err := p.Insert(make([]byte, p.FreeSpace()+1)); !errors.Is(err, ErrPageFull) {
		t.Errorf("error = %v, want ErrPageFull", err)
	}
	if _, err := p.Insert(make([]byte, Size*2)); !errors.Is(err, ErrPageFull) {
		t.Errorf("huge tuple: error = %v, want ErrPageFull", err)
	}
	if p.Data != before {
		t.Error("a refused insert modified the page")
	}
}

func TestInsertUntilFull(t *testing.T) {
	p := New(1)
	tuple := make([]byte, 100)
	n := 0
	for {
		if _, err := p.Insert(tuple); err != nil {
			if !errors.Is(err, ErrPageFull) {
				t.Fatal(err)
			}
			break
		}
		n++
	}
	// Each tuple needs 100 bytes + one slot; the last slot must also fit.
	if want := (Size - HeaderSize) / (100 + slotSize); n != want {
		t.Errorf("inserted %d tuples, want %d", n, want)
	}
	if h := mustHeader(t, p); int(h.NumSlots) != n {
		t.Errorf("NumSlots = %d, want %d", h.NumSlots, n)
	}
}

func TestInsertCorruptPage(t *testing.T) {
	var p Page
	if _, err := p.Insert([]byte("x")); err == nil {
		t.Error("Insert on a corrupt page: expected an error")
	}
}

// --- Get --------------------------------------------------------------------

func TestGetInvalidSlot(t *testing.T) {
	p := New(1)
	if _, err := p.Get(0); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("Get(0) on empty page: error = %v, want ErrInvalidSlot", err)
	}
	mustInsert(t, p, []byte("a"))
	for _, slot := range []uint16{1, 2, 65535} {
		if _, err := p.Get(slot); !errors.Is(err, ErrInvalidSlot) {
			t.Errorf("Get(%d): error = %v, want ErrInvalidSlot", slot, err)
		}
	}
}

func TestGetDeletedSlot(t *testing.T) {
	p := New(1)
	slot := mustInsert(t, p, []byte("to delete"))
	if err := p.setSlot(slot, Slot{Offset: Size - 9, Length: 0}); err != nil { // Length 0 = deleted
		t.Fatal(err)
	}
	if _, err := p.Get(slot); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("Get on a deleted slot: error = %v, want ErrInvalidSlot", err)
	}
}

func TestGetCorruptSlot(t *testing.T) {
	tests := []struct {
		name string
		slot Slot
	}{
		{"offset inside the header", Slot{Offset: HeaderSize - 1, Length: 5}},
		{"tuple ends after the page", Slot{Offset: Size - 1, Length: 10}},
		{"offset + length overflows uint16", Slot{Offset: 65000, Length: 1000}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := New(1)
			slot := mustInsert(t, p, []byte("hello"))
			if err := p.setSlot(slot, tc.slot); err != nil {
				t.Fatal(err)
			}
			if _, err := p.Get(slot); !errors.Is(err, ErrCorrupt) {
				t.Errorf("Get: error = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestGetAliasesPage(t *testing.T) {
	// Documents the current behaviour: Get returns a slice of the page, not a copy.
	p := New(1)
	slot := mustInsert(t, p, []byte("abc"))
	got, err := p.Get(slot)
	if err != nil {
		t.Fatal(err)
	}
	got[0] = 'X'
	again, _ := p.Get(slot)
	if string(again) != "Xbc" {
		t.Errorf("Get returns a copy (%q); update this test if that is intended", again)
	}
}

// --- Delete -----------------------------------------------------------------

func TestDelete(t *testing.T) {
	p := New(1)
	for _, s := range []string{"first", "second", "third"} {
		mustInsert(t, p, []byte(s))
	}
	before := mustHeader(t, p)

	if err := p.Delete(1); err != nil {
		t.Fatal(err)
	}

	if _, err := p.Get(1); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("Get on a deleted slot: error = %v, want ErrInvalidSlot", err)
	}
	// Neighbours are untouched.
	for slot, want := range map[uint16]string{0: "first", 2: "third"} {
		if got, err := p.Get(slot); err != nil || string(got) != want {
			t.Errorf("Get(%d) = %q, %v; want %q", slot, got, err, want)
		}
	}
	// The slot stays in the array and its space is not reclaimed.
	if after := mustHeader(t, p); after != before {
		t.Errorf("Delete changed the header: before %+v, after %+v", before, after)
	}
	if s, err := p.slot(1); err != nil || s.Length != 0 {
		t.Errorf("slot(1) = %+v, %v; want Length 0", s, err)
	}
}

func TestDeleteInvalidSlot(t *testing.T) {
	p := New(1)
	if err := p.Delete(0); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("Delete(0) on empty page: error = %v, want ErrInvalidSlot", err)
	}
	mustInsert(t, p, []byte("a"))
	if err := p.Delete(1); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("Delete(1) with 1 slot: error = %v, want ErrInvalidSlot", err)
	}
	if got, err := p.Get(0); err != nil || string(got) != "a" {
		t.Errorf("a refused Delete altered slot 0: %q, %v", got, err)
	}
}

func TestDeleteCorruptPage(t *testing.T) {
	var p Page
	if err := p.Delete(0); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Delete on corrupt page: error = %v, want ErrCorrupt", err)
	}
}

func TestInsertAfterDeleteUsesNewSlot(t *testing.T) {
	p := New(1)
	mustInsert(t, p, []byte("a"))
	mustInsert(t, p, []byte("b"))
	if err := p.Delete(0); err != nil {
		t.Fatal(err)
	}

	// Slot numbers are never reused, so existing references stay valid.
	slot := mustInsert(t, p, []byte("c"))
	if slot != 2 {
		t.Errorf("Insert after Delete returned slot %d, want 2", slot)
	}
	if got, err := p.Get(slot); err != nil || string(got) != "c" {
		t.Errorf("Get(%d) = %q, %v; want %q", slot, got, err, "c")
	}
	if got, err := p.Get(1); err != nil || string(got) != "b" {
		t.Errorf("Get(1) = %q, %v; want %q", got, err, "b")
	}
}
