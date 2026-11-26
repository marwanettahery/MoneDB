// Package disk reads and writes pages to a database file.
package disk

import (
	"fmt"
	"os"
	"sync"

	"github.com/marwanettahery/MoneDB/internal/storage/page"
)

// Manager performs page-granular I/O on a single file.
type Manager struct {
	mu       sync.Mutex
	f        *os.File
	numPages page.ID
}

// Open opens (or creates) the database file at path.
func Open(path string) (*Manager, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("disk: open %s: %w", path, err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("disk: stat %s: %w", path, err)
	}
	if st.Size()%page.Size != 0 {
		_ = f.Close()
		return nil, fmt.Errorf("disk: %s size %d is not a multiple of page size %d", path, st.Size(), page.Size)
	}
	return &Manager{f: f, numPages: page.ID(st.Size() / page.Size)}, nil
}

// NumPages returns the number of pages in the file.
func (m *Manager) NumPages() page.ID {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.numPages
}

// Allocate appends a new empty page to the file and returns it.
func (m *Manager) Allocate() (*page.Page, error) {
	m.mu.Lock()
	id := m.numPages
	m.numPages++
	m.mu.Unlock()

	p := page.New(id)
	if err := m.Write(p); err != nil {
		return nil, err
	}
	return p, nil
}

// Read loads page id from disk.
func (m *Manager) Read(id page.ID) (*page.Page, error) {
	if id >= m.NumPages() {
		return nil, fmt.Errorf("disk: page %d out of range", id)
	}
	p := &page.Page{}
	if _, err := m.f.ReadAt(p.Data[:], int64(id)*page.Size); err != nil {
		return nil, fmt.Errorf("disk: read page %d: %w", id, err)
	}
	return p, nil
}

// Write stores p at the offset given by its header ID.
func (m *Manager) Write(p *page.Page) error {
	h, err := p.Header()
	if err != nil {
		return err
	}
	if _, err := m.f.WriteAt(p.Data[:], int64(h.ID)*page.Size); err != nil {
		return fmt.Errorf("disk: write page %d: %w", h.ID, err)
	}
	return nil
}

// Sync flushes the file to stable storage (fsync).
func (m *Manager) Sync() error { return m.f.Sync() }

// Close syncs and closes the file.
func (m *Manager) Close() error {
	if err := m.f.Sync(); err != nil {
		_ = m.f.Close()
		return err
	}
	return m.f.Close()
}
