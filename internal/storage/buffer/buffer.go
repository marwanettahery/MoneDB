package buffer

import (
	"container/list"
	"errors"
	"fmt"
	"sync"

	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// ErrNoFreeFrame is returned when every frame is pinned, so no page can be evicted.
var ErrNoFreeFrame = errors.New("buffer: all frames are pinned")

// LogFlusher is what the pool needs from the write-ahead log: to make it durable
// up to a record. *wal.Log is one.
type LogFlusher interface {
	// Flush returns once every record whose LSN is at most upTo is on stable
	// storage.
	Flush(upTo wal.LSN) error
}

type frame struct {
	page     *page.Page
	id       page.ID
	pinCount int
	dirty    bool
	lruElem  *list.Element
}

// Pool is an in-memory cache of pages with pin counts, dirty flags and LRU eviction.
// It is safe for concurrent use.
type Pool struct {
	mu        sync.Mutex
	disk      *disk.Manager
	frames    []frame         // len == size
	pageTable map[page.ID]int // id de page -> indice de frame
	freeList  []int           // indices des frames vides (au départ : toutes)
	lru       *list.List      // frames non épinglées, de la moins à la plus récente
	log       LogFlusher
}

// New returns a Pool of size frames that reads and writes pages through dm.
func New(dm *disk.Manager, size int) *Pool {
	p := &Pool{disk: dm, frames: make([]frame, size), pageTable: make(map[page.ID]int, size), lru: list.New()}
	for i := 0; i < size; i++ {
		p.freeList = append(p.freeList, i)
	}
	return p
}

// SetLog connects the pool to the write-ahead log. From then on, the pool never
// writes a page to disk before the log is durable up to the LSN of the page (the
// LSN of the last record that changed it): this is the rule that lets recovery
// undo what a crash left on disk. SetLog(nil) disconnects the log, which is the
// state of a new pool.
func (p *Pool) SetLog(l LogFlusher) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = l
}

// FetchPage returns page id, reading it from disk if it is not cached.
// The page is pinned: the caller must call Unpin when done with it.
func (p *Pool) FetchPage(id page.ID) (*page.Page, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fetchPage(id)
}

// fetchPage does the work of FetchPage. The caller must hold p.mu.
func (p *Pool) fetchPage(id page.ID) (*page.Page, error) {
	pageIndice, ok := p.pageTable[id]
	if ok {
		frame := &p.frames[pageIndice]
		frame.pinCount++
		if frame.lruElem != nil {
			p.lru.Remove(frame.lruElem)
			frame.lruElem = nil
		}

		return frame.page, nil
	}

	page, err := p.disk.Read(id)
	if err != nil {
		return nil, err
	}
	if len(p.freeList) != 0 {
		pageIndice := p.freeList[len(p.freeList)-1]
		p.freeList = p.freeList[:len(p.freeList)-1]
		p.pageTable[id] = pageIndice
		p.frames[pageIndice] = frame{page: page, id: id, pinCount: 1}

	} else {
		pageIndice, err := p.victim()
		if err != nil {
			return nil, err
		}
		oldFrame := &p.frames[pageIndice]
		if oldFrame.dirty {
			err := p.flushPage(oldFrame.id)
			if err != nil {
				oldFrame.lruElem = p.lru.PushBack(pageIndice)
				return nil, err
			}
		}
		delete(p.pageTable, oldFrame.id)

		p.pageTable[id] = pageIndice
		p.frames[pageIndice] = frame{page: page, id: id, pinCount: 1}
	}
	return page, nil

}

// NewPage allocates a new page on disk and returns it pinned.
func (p *Pool) NewPage() (*page.Page, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	page, err := p.disk.Allocate()
	if err != nil {
		return nil, err
	}
	pageHeader, err := page.Header()
	if err != nil {
		return nil, err
	}
	return p.fetchPage(pageHeader.ID)
}

// NumPages returns the number of pages in the underlying file. A new database
// file has none.
func (p *Pool) NumPages() page.ID {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.disk.NumPages()
}

// Unpin releases one pin on page id. dirty reports whether the caller modified the page.
func (p *Pool) Unpin(id page.ID, dirty bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pageIndice, ok := p.pageTable[id]
	if !ok {
		return fmt.Errorf("buffer: page %d is not in the pool", id)
	}
	frame := &p.frames[pageIndice]

	if frame.pinCount == 0 { // Faut avoir une var ici car trop de referece et donc un programme plus lent
		return fmt.Errorf("buffer: page %d is not pinned", id)
	}

	frame.pinCount--
	if frame.pinCount == 0 { // Faut avoir une var ici car trop de referece et donc un programme plus lent
		frame.lruElem = p.lru.PushFront(pageIndice)
	}

	if dirty {
		frame.dirty = dirty
	}
	return nil
}

// FlushPage writes page id to disk if it is dirty.
func (p *Pool) FlushPage(id page.ID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.flushPage(id)
}

// flushPage does the work of FlushPage. The caller must hold p.mu. Every write
// of a page goes through it (FlushPage, FlushAll, eviction), so this is where
// the log must be made durable before the page.
func (p *Pool) flushPage(id page.ID) error {
	pageIndice, ok := p.pageTable[id]
	if !ok {
		return fmt.Errorf("buffer: page %d is not in the pool", id)
	}
	frame := &p.frames[pageIndice]
	if frameIsDirty := frame.dirty; !frameIsDirty {
		return nil
	}
	page := frame.page
	if p.log != nil {
		lsn := page.LSN()
		if lsn != 0 {
			if err := p.log.Flush(wal.LSN(lsn)); err != nil {
				return err
			}
		}

	}
	err := p.disk.Write(page)
	if err != nil {
		return err
	}
	frame.dirty = false
	return nil
}

// FlushAll writes every dirty page to disk, then syncs the file.
func (p *Pool) FlushAll() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for pageID := range p.pageTable {
		err := p.flushPage(pageID)
		if err != nil {
			return err
		}
	}

	return p.disk.Sync()
}
func (p *Pool) victim() (int, error) {
	listLRU := p.lru
	if listLRU.Len() == 0 {
		return -1, ErrNoFreeFrame
	}
	listLruBack := listLRU.Back()
	if listLruBack != nil {

		p.lru.Remove(listLruBack)
	}
	return listLruBack.Value.(int), nil
}
