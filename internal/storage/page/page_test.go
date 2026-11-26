package page

import "testing"

func TestHeaderRoundTrip(t *testing.T) {
	p := New(42)
	h, err := p.Header()
	if err != nil {
		t.Fatal(err)
	}
	if h.ID != 42 || h.FreeUpper != Size || h.NumSlots != 0 {
		t.Fatalf("unexpected header: %+v", h)
	}

	h.LSN, h.NumSlots, h.FreeUpper = 7, 3, 4000
	p.SetHeader(h)
	got, err := p.Header()
	if err != nil {
		t.Fatal(err)
	}
	if got != h {
		t.Errorf("got %+v, want %+v", got, h)
	}
}

func TestCorruptHeader(t *testing.T) {
	var p Page // all zeroes: FreeUpper = 0 < HeaderSize
	if _, err := p.Header(); err != ErrCorrupt {
		t.Errorf("got %v, want ErrCorrupt", err)
	}
}
