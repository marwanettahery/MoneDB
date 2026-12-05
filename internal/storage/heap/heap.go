package heap

import (
	"errors"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
)

// Errors returned by File methods.
var (
	// ErrTupleTooLarge is returned when a tuple can never fit in a single page.
	ErrTupleTooLarge = errors.New("heap: tuple too large for a page")
	// ErrNotFound is returned when a RID points to a missing or deleted tuple.
	ErrNotFound = errors.New("heap: tuple not found")
)

// RID (record ID) is the address of one tuple: the page that holds it and its slot in that page.
type RID struct {
	Page page.ID
	Slot uint16
}

// File is a heap file: the set of pages that store the tuples of one table.
// It reaches pages only through the buffer pool.
type File struct {
	pool      *buffer.Pool //nolint:unused // used once the methods are implemented
	firstPage page.ID
	lastPage  page.ID
}

// New creates a heap file on top of pool, or opens an existing one.
func New(pool *buffer.Pool) (*File, error) {
	p, err := pool.NewPage()
	if err != nil {
		return nil, err
	}
	pHeader, err := p.Header()
	if err != nil {
		return nil, err
	}
	fileheap := &File{pool: pool, firstPage: pHeader.ID, lastPage: pHeader.ID}
	defer func() { _ = pool.Unpin(pHeader.ID, false) }()
	return fileheap, nil
}

// FirstPage returns the first page of the heap file. It is what must be stored
// to reopen the file later with Open.
func (f *File) FirstPage() page.ID { return f.firstPage }

// Open reopens an existing heap file whose first page is firstPage.
// It walks the chain of pages (NextPage) to find the last one, which is where
// Insert appends; the file itself is not read, only the page headers.
func Open(pool *buffer.Pool, firstPage page.ID) (*File, error) {
	id := firstPage
	for {
		p, err := pool.FetchPage(id)
		if err != nil {
			return nil, err
		}
		h, err := p.Header()
		_ = pool.Unpin(id, false) // release right away: one page pinned at a time
		if err != nil {
			return nil, err
		}
		if h.NextPage == page.InvalidID {
			return &File{pool: pool, firstPage: firstPage, lastPage: id}, nil
		}
		id = h.NextPage
	}
}

// Insert stores tuple in a page with enough room (adding a page if needed)
// and returns its RID. It returns ErrTupleTooLarge if the tuple can never fit.
func (f *File) Insert(tuple []byte) (RID, error) {
	if len(tuple) > page.MaxTupleSize {
		return RID{}, ErrTupleTooLarge
	}
	lastID := f.lastPage // copy: f.lastPage changes below, the defer must unpin this page
	p, err := f.pool.FetchPage(lastID)
	if err != nil {
		return RID{}, err
	}
	dirty := false // becomes true only when p is really modified
	defer func() { _ = f.pool.Unpin(lastID, dirty) }()

	slot, err := p.Insert(tuple)
	if err != nil {
		if err == page.ErrPageFull {
			newPage, err := f.pool.NewPage()
			if err != nil {
				return RID{}, err
			}
			pageHeader, err := newPage.Header()
			if err != nil {
				// cannot happen on a fresh page; its ID is unknown so it cannot be unpinned
				return RID{}, err
			}
			newID := pageHeader.ID
			defer func() { _ = f.pool.Unpin(newID, true) }()

			slot, err = newPage.Insert(tuple)
			if err != nil {
				return RID{}, err
			}
			pHeader, err := p.Header()
			if err != nil {
				return RID{}, err
			}
			pHeader.NextPage = newID
			p.SetHeader(pHeader)
			dirty = true
			f.lastPage = newID
			return RID{Page: newID, Slot: slot}, nil
		}
		return RID{}, err
	}
	dirty = true
	return RID{Page: lastID, Slot: slot}, nil
}

// Get returns a copy of the tuple stored at rid, or ErrNotFound.
func (f *File) Get(rid RID) ([]byte, error) {
	p, err := f.pool.FetchPage(rid.Page)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.pool.Unpin(rid.Page, false) }()

	data, err := p.Get(rid.Slot)
	if errors.Is(err, page.ErrInvalidSlot) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// data points into the buffer frame: copy it before the page is unpinned.
	return append([]byte(nil), data...), nil
}

// Delete removes the tuple stored at rid, or returns ErrNotFound.
func (f *File) Delete(rid RID) error {
	p, err := f.pool.FetchPage(rid.Page)
	if err != nil {
		return err
	}
	dirty := false // becomes true only when a tuple was really deleted
	defer func() { _ = f.pool.Unpin(rid.Page, dirty) }()

	// page.Delete does not report an already deleted slot: check it exists first.
	if _, err := p.Get(rid.Slot); err != nil {
		if errors.Is(err, page.ErrInvalidSlot) {
			return ErrNotFound
		}
		return err
	}
	if err := p.Delete(rid.Slot); err != nil {
		if errors.Is(err, page.ErrInvalidSlot) {
			return ErrNotFound
		}
		return err
	}
	dirty = true
	return nil
}

// Scan returns an iterator over every live tuple of the file, page by page.
// It does no I/O until the first call to Next.
func (f *File) Scan() *Iterator {
	return &Iterator{file: f, nextPage: f.firstPage}
}

// Iterator walks over the tuples of a heap file.
// It keeps at most one page pinned at a time; Close releases it.
//
// Usage:
//
//	it := file.Scan()
//	defer it.Close()
//	for it.Next() {
//		rid, tuple := it.Tuple()
//		...
//	}
//	if err := it.Err(); err != nil { ... }
type Iterator struct {
	file     *File
	pageID   page.ID    // page actuellement épinglée
	page     *page.Page // nil si aucune page épinglée
	nextPage page.ID    // page suivante dans la chaîne
	slot     uint16     // prochain slot à examiner
	numSlots uint16     // nombre de slots de la page courante (du header)
	rid      RID        // tuple courant
	tuple    []byte     // copie du tuple courant
	err      error
}

// fetchNextPage pins the page it.nextPage and reads its header.
// On success the iterator is positioned before the first slot of that page.
func (it *Iterator) fetchNextPage() bool {
	id := it.nextPage
	p, err := it.file.pool.FetchPage(id)
	if err != nil {
		it.err = err
		return false
	}
	pageHeader, err := p.Header()
	if err != nil {
		_ = it.file.pool.Unpin(id, false) // do not leak the pin
		it.err = err
		return false
	}
	it.page = p
	it.pageID = id
	it.slot = 0
	it.numSlots = pageHeader.NumSlots
	it.nextPage = pageHeader.NextPage
	return true
}

// releasePage unpins the current page, if any.
func (it *Iterator) releasePage() {
	if it.page == nil {
		return
	}
	_ = it.file.pool.Unpin(it.pageID, false)
	it.page = nil
}

// Next moves to the next live tuple. It returns false when there are no more
// tuples or when an error occurred (see Err).
func (it *Iterator) Next() bool {
	if it.err != nil {
		return false
	}
	for {
		if it.page == nil {
			if it.nextPage == page.InvalidID {
				return false
			}
			if !it.fetchNextPage() {
				return false
			}
		}
		for it.slot < it.numSlots {
			slot := it.slot
			it.slot++
			data, err := it.page.Get(slot)
			if err == nil {
				it.rid = RID{Page: it.pageID, Slot: slot}
				it.tuple = append([]byte(nil), data...) // copy: data points into the frame
				return true
			}
			if errors.Is(err, page.ErrInvalidSlot) {
				continue // deleted tuple
			}
			it.err = err
			return false
		}
		it.releasePage() // page exhausted
	}
}

// Tuple returns the RID and the bytes of the current tuple. Valid after Next returned true.
func (it *Iterator) Tuple() (RID, []byte) {
	return it.rid, it.tuple
}

// Err returns the error that stopped the iteration, if any.
func (it *Iterator) Err() error {
	return it.err
}

// Close releases what the iterator holds (the pinned page). It is safe to call it twice.
func (it *Iterator) Close() {
	it.releasePage()
	it.nextPage = page.InvalidID // a closed iterator yields nothing
	it.tuple = nil
}
