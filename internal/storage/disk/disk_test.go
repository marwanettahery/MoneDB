package disk

import (
	"path/filepath"
	"testing"
)

func TestAllocateWriteRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	m, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	p, err := m.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	copy(p.Data[100:], "hello monedb")
	if err := m.Write(p); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen and check persistence.
	m, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if m.NumPages() != 1 {
		t.Fatalf("NumPages = %d, want 1", m.NumPages())
	}
	got, err := m.Read(0)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(got.Data[100:112]); s != "hello monedb" {
		t.Errorf("read %q", s)
	}
	if _, err := m.Read(5); err == nil {
		t.Error("expected out-of-range error")
	}
}
