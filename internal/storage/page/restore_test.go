package page

import (
	"bytes"
	"errors"
	"testing"
)

// restoreFixture is a page with three tuples.
func restoreFixture(t *testing.T) *Page {
	t.Helper()
	p := New(1)
	for _, s := range []string{"alice", "bob", "carol"} {
		mustInsert(t, p, []byte(s))
	}
	return p
}

// TestRestoreIsTheInverseOfDelete : after Delete then Restore the page is the
// same, byte for byte (header, slots, tuples).
func TestRestoreIsTheInverseOfDelete(t *testing.T) {
	for slot, tuple := range map[uint16]string{0: "alice", 1: "bob", 2: "carol"} {
		p := restoreFixture(t)
		before := *p
		if err := p.Delete(slot); err != nil {
			t.Fatal(err)
		}
		if err := p.Restore(slot, []byte(tuple)); err != nil {
			t.Fatalf("Restore(%d): %v", slot, err)
		}
		if p.Data != before.Data {
			t.Errorf("slot %d: the page after Delete and Restore is not the page before", slot)
		}
		if got, err := p.Get(slot); err != nil || string(got) != tuple {
			t.Errorf("Get(%d) = %q, %v; want %q", slot, got, err, tuple)
		}
	}
}

// TestRestoreLeavesTheOthersAlone : the neighbours are not touched, and the
// slots that stay deleted stay deleted.
func TestRestoreLeavesTheOthersAlone(t *testing.T) {
	p := restoreFixture(t)
	for _, s := range []uint16{0, 1} {
		if err := p.Delete(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Restore(1, []byte("bob")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Get(0); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("slot 0 was restored too: error = %v", err)
	}
	for slot, want := range map[uint16]string{1: "bob", 2: "carol"} {
		if got, err := p.Get(slot); err != nil || string(got) != want {
			t.Errorf("Get(%d) = %q, %v; want %q", slot, got, err, want)
		}
	}
}

// TestRestoreTwice : a live slot with this tuple is left as it is.
func TestRestoreTwice(t *testing.T) {
	p := restoreFixture(t)
	if err := p.Delete(1); err != nil {
		t.Fatal(err)
	}
	if err := p.Restore(1, []byte("bob")); err != nil {
		t.Fatal(err)
	}
	after := *p
	if err := p.Restore(1, []byte("bob")); err != nil {
		t.Errorf("second Restore: %v", err)
	}
	if p.Data != after.Data {
		t.Error("the second Restore changed the page")
	}
	// the same on a slot that was never deleted
	if err := p.Restore(0, []byte("alice")); err != nil {
		t.Errorf("Restore of a live slot: %v", err)
	}
	if p.Data != after.Data {
		t.Error("Restore of a live slot changed the page")
	}
}

// TestRestoreLiveSlotWithOtherTuple : a live slot is not overwritten.
func TestRestoreLiveSlotWithOtherTuple(t *testing.T) {
	p := restoreFixture(t)
	before := *p
	for _, tuple := range []string{"alicf", "alic", "alice!", "bob"} {
		if err := p.Restore(0, []byte(tuple)); !errors.Is(err, ErrTupleMismatch) {
			t.Errorf("Restore(0, %q) on a live slot: error = %v, want ErrTupleMismatch", tuple, err)
		}
	}
	if p.Data != before.Data {
		t.Error("a refused Restore changed the page")
	}
}

// TestRestoreOtherBytes : the bytes where the deleted slot points must be the
// tuple, the page is left deleted otherwise.
func TestRestoreOtherBytes(t *testing.T) {
	p := restoreFixture(t)
	if err := p.Delete(2); err != nil { // carol, the last one: bob and alice follow it in memory
		t.Fatal(err)
	}
	before := *p
	if err := p.Restore(2, []byte("caroX")); !errors.Is(err, ErrTupleMismatch) {
		t.Errorf("Restore with other bytes: error = %v, want ErrTupleMismatch", err)
	}
	if err := p.Restore(2, []byte("carol-and-m")); !errors.Is(err, ErrTupleMismatch) {
		t.Errorf("Restore with a longer tuple: error = %v, want ErrTupleMismatch", err)
	}
	if p.Data != before.Data {
		t.Error("a refused Restore changed the page")
	}
	if _, err := p.Get(2); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("the slot is not deleted any more: error = %v", err)
	}
}

// TestRestoreInvalidSlot : no such slot.
func TestRestoreInvalidSlot(t *testing.T) {
	p := New(1)
	if err := p.Restore(0, []byte("a")); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("Restore(0) on an empty page: error = %v, want ErrInvalidSlot", err)
	}
	mustInsert(t, p, []byte("a"))
	if err := p.Restore(1, []byte("a")); !errors.Is(err, ErrInvalidSlot) {
		t.Errorf("Restore(1) with 1 slot: error = %v, want ErrInvalidSlot", err)
	}
}

// TestRestoreEmptyTuple : there is nothing to restore.
func TestRestoreEmptyTuple(t *testing.T) {
	p := restoreFixture(t)
	if err := p.Delete(0); err != nil {
		t.Fatal(err)
	}
	for _, tuple := range [][]byte{nil, {}} {
		if err := p.Restore(0, tuple); !errors.Is(err, ErrEmptyTuple) {
			t.Errorf("Restore(0, %q): error = %v, want ErrEmptyTuple", tuple, err)
		}
	}
}

// TestRestoreCorruptPage : a page without a header.
func TestRestoreCorruptPage(t *testing.T) {
	var p Page
	if err := p.Restore(0, []byte("a")); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Restore on a corrupt page: error = %v, want ErrCorrupt", err)
	}
}

// TestRestoreSlotOutsideThePage : the slot of a deleted tuple that points
// outside of the page, or into the header, is corruption, not a panic.
func TestRestoreSlotOutsideThePage(t *testing.T) {
	for name, slot := range map[string]Slot{
		"past the end":    {Offset: Size - 2, Length: 0},
		"into the header": {Offset: 4, Length: 0},
		"at the end":      {Offset: Size, Length: 0},
	} {
		p := restoreFixture(t)
		if err := p.setSlot(1, slot); err != nil {
			t.Fatal(err)
		}
		if err := p.Restore(1, bytes.Repeat([]byte("x"), 10)); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: error = %v, want ErrCorrupt", name, err)
		}
	}
}
