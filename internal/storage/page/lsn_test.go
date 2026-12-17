package page

import (
	"bytes"
	"testing"
)

// TestLSNOfNewPage : a page that no record changed has the LSN 0.
func TestLSNOfNewPage(t *testing.T) {
	if got := New(3).LSN(); got != 0 {
		t.Errorf("LSN() of a new page = %d, want 0", got)
	}
}

// TestSetLSN : what SetLSN stores, LSN returns, whatever the value.
func TestSetLSN(t *testing.T) {
	for _, lsn := range []uint64{1, 8, 4096, 1 << 32, 1<<63 + 5, 1<<64 - 1, 0} {
		p := New(1)
		p.SetLSN(lsn)
		if got := p.LSN(); got != lsn {
			t.Errorf("SetLSN(%d): LSN() = %d", lsn, got)
		}
	}
}

// TestSetLSNLayout : the LSN is the 8 bytes [4:12) of the header, little endian,
// and the header reports it too.
func TestSetLSNLayout(t *testing.T) {
	p := New(1)
	p.SetLSN(0x0807060504030201)
	if want := []byte{1, 2, 3, 4, 5, 6, 7, 8}; !bytes.Equal(p.Data[4:12], want) {
		t.Errorf("bytes [4:12) = % x, want % x", p.Data[4:12], want)
	}
	if h := mustHeader(t, p); h.LSN != 0x0807060504030201 {
		t.Errorf("Header().LSN = %#x, want 0x0807060504030201", h.LSN)
	}
}

// TestSetLSNChangesNothingElse : only the 8 bytes of the LSN move.
func TestSetLSNChangesNothingElse(t *testing.T) {
	p := New(7)
	mustInsert(t, p, []byte("alice"))
	mustInsert(t, p, []byte("bob"))
	before := p.Data
	p.SetLSN(1<<64 - 1)
	for i := range p.Data {
		inLSN := i >= 4 && i < 12
		if !inLSN && p.Data[i] != before[i] {
			t.Fatalf("byte %d changed: %#x -> %#x", i, before[i], p.Data[i])
		}
	}
	if got, err := p.Get(0); err != nil || string(got) != "alice" {
		t.Errorf("Get(0) = %q, %v", got, err)
	}
}

// TestLSNSurvivesChanges : inserting or deleting a tuple does not reset the LSN
// (the caller sets it after the change, but Insert and Delete must not lose it).
func TestLSNSurvivesChanges(t *testing.T) {
	p := New(1)
	p.SetLSN(500)
	slot := mustInsert(t, p, []byte("alice"))
	if got := p.LSN(); got != 500 {
		t.Errorf("LSN() after Insert = %d, want 500", got)
	}
	if err := p.Delete(slot); err != nil {
		t.Fatal(err)
	}
	if got := p.LSN(); got != 500 {
		t.Errorf("LSN() after Delete = %d, want 500", got)
	}
	h := mustHeader(t, p)
	h.NextPage = 9
	p.SetHeader(h)
	if got := p.LSN(); got != 500 {
		t.Errorf("LSN() after SetHeader = %d, want 500", got)
	}
}

// TestLSNSurvivesDisk : a page rebuilt from its bytes has the same LSN.
func TestLSNSurvivesDisk(t *testing.T) {
	p := New(2)
	p.SetLSN(123456789)
	q, err := FromBytes(p.Data[:])
	if err != nil {
		t.Fatal(err)
	}
	if got := q.LSN(); got != 123456789 {
		t.Errorf("LSN() after FromBytes = %d, want 123456789", got)
	}
}

// TestLSNOfCorruptPage : LSN and SetLSN do not look at the rest of the header, so
// they work even where Header() reports a corrupt page.
func TestLSNOfCorruptPage(t *testing.T) {
	p := New(1)
	p.SetLSN(77)
	p.Data[18], p.Data[19] = 0, 0 // FreeLower below HeaderSize: Header() fails
	if _, err := p.Header(); err == nil {
		t.Fatal("the page should be corrupt")
	}
	if got := p.LSN(); got != 77 {
		t.Errorf("LSN() = %d, want 77", got)
	}
	p.SetLSN(78)
	if got := p.LSN(); got != 78 {
		t.Errorf("LSN() after SetLSN = %d, want 78", got)
	}
}
