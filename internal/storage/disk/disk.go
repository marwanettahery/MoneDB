// Package disk reads and writes pages to a database file.
package disk

import (
	"fmt"
	"os"

	"github.com/marwanettahery/MoneDB/internal/storage/page"
)

// Manager performs page-granular I/O on a single file.
type Manager struct {
	fileHandler *os.File
	numberPages page.ID
}

// Open opens (or creates) the database file at path.
func Open(path string) (*Manager, error) {
	diskManger := &Manager{}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)

	if err != nil {
		return nil, err
	}
	// defer f.Close() I think we still using the file here so we should not close it yet ! see the function in the end
	fileInfo, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	fileSize := fileInfo.Size()
	if fileSize%page.Size != 0 {
		_ = f.Close()
		return nil, fmt.Errorf("disk: %s: size %d is not a multiple of the page size %d", path, fileSize, page.Size)
	}
	diskManger.fileHandler = f
	diskManger.numberPages = page.ID(fileSize / page.Size)
	return diskManger, nil

}

// NumPages returns the number of pages in the file.
func (m *Manager) NumPages() page.ID {
	return m.numberPages
}

// Allocate appends a new empty page to the file and returns it.
func (m *Manager) Allocate() (*page.Page, error) {
	err := m.fileHandler.Truncate(int64(m.numberPages+1) * page.Size)
	if err != nil {
		return nil, err
	}
	id := m.numberPages
	newPage := page.New(id)
	m.numberPages++
	err = m.Write(newPage)
	if err != nil {
		m.numberPages--
		return nil, err

	}

	return newPage, nil
}

// Read loads page id from disk.
func (m *Manager) Read(id page.ID) (*page.Page, error) {
	if id >= m.numberPages {
		return nil, fmt.Errorf("disk: page %d out of range (%d pages)", id, m.numberPages)
	}
	buffer := make([]byte, page.Size)
	_, err := m.fileHandler.ReadAt(buffer, int64(id)*page.Size)
	if err != nil {
		return nil, err
	}
	res, err := page.FromBytes(buffer)
	if err != nil {
		return nil, err
	}
	return res, nil

}

// Write stores p at the offset given by its header ID.
func (m *Manager) Write(p *page.Page) error {
	pageHeader, err := p.Header()

	if err != nil {
		return err
	}
	pageID := pageHeader.ID
	if pageID >= m.numberPages {
		return fmt.Errorf("disk: page %d out of range (%d pages)", pageID, m.numberPages)
	}
	_, err = m.fileHandler.WriteAt(p.Data[:], int64(pageID)*page.Size)
	if err != nil {
		return err
	}
	return nil
}

// Sync flushes the file to stable storage (fsync).
func (m *Manager) Sync() error {
	return m.fileHandler.Sync()
}

// Close syncs and closes the file.
func (m *Manager) Close() error {
	syncErr := m.Sync()
	if err := m.fileHandler.Close(); err != nil {
		return err
	}
	return syncErr

}
