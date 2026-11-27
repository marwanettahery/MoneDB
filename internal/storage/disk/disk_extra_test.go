package disk

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/page"
)

func openTemp(t *testing.T) (*Manager, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	m, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, path
}

func TestOpenNewFileIsEmpty(t *testing.T) {
	m, _ := openTemp(t)
	if got := m.NumPages(); got != 0 {
		t.Errorf("NumPages = %d, want 0", got)
	}
}

func TestOpenErrors(t *testing.T) {
	dir := t.TempDir()

	if _, err := Open(filepath.Join(dir, "missing", "test.db")); err == nil {
		t.Error("Open in a missing directory: expected an error")
	}
	if _, err := Open(dir); err == nil {
		t.Error("Open on a directory: expected an error")
	}

	bad := filepath.Join(dir, "bad.db")
	if err := os.WriteFile(bad, make([]byte, page.Size+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(bad); err == nil {
		t.Error("Open on a file whose size is not a multiple of the page size: expected an error")
	}
}

func TestAllocateSequentialIDs(t *testing.T) {
	m, path := openTemp(t)
	for want := page.ID(0); want < 3; want++ {
		p, err := m.Allocate()
		if err != nil {
			t.Fatal(err)
		}
		h, err := p.Header()
		if err != nil || h.ID != want {
			t.Errorf("Allocate #%d: header = %+v, %v", want, h, err)
		}
	}
	if got := m.NumPages(); got != 3 {
		t.Errorf("NumPages = %d, want 3", got)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() != 3*page.Size {
		t.Errorf("file size = %d, want %d", st.Size(), 3*page.Size)
	}
}

func TestWriteOverwritesPage(t *testing.T) {
	m, _ := openTemp(t)
	p, err := m.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Insert([]byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(p); err != nil {
		t.Fatal(err)
	}

	got, err := m.Read(0)
	if err != nil {
		t.Fatal(err)
	}
	if tuple, err := got.Get(0); err != nil || string(tuple) != "v1" {
		t.Fatalf("Get(0) = %q, %v; want %q", tuple, err, "v1")
	}
	if got.Data != p.Data {
		t.Error("page read back differs from the page written")
	}
	if m.NumPages() != 1 {
		t.Errorf("NumPages = %d, want 1 (Write must not add pages)", m.NumPages())
	}
}

func TestWriteCorruptPage(t *testing.T) {
	m, _ := openTemp(t)
	var p page.Page // all zeroes: invalid header
	if err := m.Write(&p); !errors.Is(err, page.ErrCorrupt) {
		t.Errorf("Write of a corrupt page: error = %v, want page.ErrCorrupt", err)
	}
}

func TestPagesPersistAcrossReopen(t *testing.T) {
	m, path := openTemp(t)
	for i := 0; i < 3; i++ {
		p, err := m.Allocate()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Insert([]byte{byte('a' + i)}); err != nil {
			t.Fatal(err)
		}
		if err := m.Write(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	m2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m2.Close() }()
	if m2.NumPages() != 3 {
		t.Fatalf("NumPages = %d, want 3", m2.NumPages())
	}
	for i := page.ID(0); i < 3; i++ {
		p, err := m2.Read(i)
		if err != nil {
			t.Fatal(err)
		}
		if tuple, err := p.Get(0); err != nil || string(tuple) != string(rune('a'+i)) {
			t.Errorf("page %d: Get(0) = %q, %v", i, tuple, err)
		}
	}
}

func TestOperationsOnClosedManager(t *testing.T) {
	m, _ := openTemp(t)
	p, err := m.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Read(0); err == nil {
		t.Error("Read after Close: expected an error")
	}
	if err := m.Write(p); err == nil {
		t.Error("Write after Close: expected an error")
	}
	if _, err := m.Allocate(); err == nil {
		t.Error("Allocate after Close: expected an error")
	}
	if err := m.Sync(); err == nil {
		t.Error("Sync after Close: expected an error")
	}
	if err := m.Close(); err == nil {
		t.Error("second Close: expected an error")
	}
}
