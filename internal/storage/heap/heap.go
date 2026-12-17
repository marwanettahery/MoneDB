package heap

import (
	"errors"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/wal"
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

// Logger is where a heap file writes the records of its changes: a transaction
// (*txn.Tx is one). Insert and Delete take one, or nil for a change that is not
// logged (a change that nothing needs to recover or to replicate).
type Logger interface {
	// Append writes a record to the log and returns its LSN.
	Append(b wal.Body) (wal.LSN, error)
}

// File is a heap file: the set of pages that store the tuples of one table.
// It reaches pages only through the buffer pool.
type File struct {
	pool      *buffer.Pool
	relID     uint32
	firstPage page.ID
	lastPage  page.ID
}

// New creates a heap file on top of pool. relID is the RelID of the table that
// owns the file: the records of its changes carry it.
func New(pool *buffer.Pool, relID uint32) (*File, error) {
	p, err := pool.NewPage()
	if err != nil {
		return nil, err
	}
	pHeader, err := p.Header()
	if err != nil {
		return nil, err
	}
	fileheap := &File{pool: pool, relID: relID, firstPage: pHeader.ID, lastPage: pHeader.ID}
	defer func() { _ = pool.Unpin(pHeader.ID, false) }()
	return fileheap, nil
}

// FirstPage returns the first page of the heap file. It is what must be stored
// to reopen the file later with Open.
func (f *File) FirstPage() page.ID { return f.firstPage }

// Open reopens an existing heap file whose first page is firstPage, and that
// belongs to the table relID.
// It walks the chain of pages (NextPage) to find the last one, which is where
// Insert appends; the file itself is not read, only the page headers.
func Open(pool *buffer.Pool, firstPage page.ID, relID uint32) (*File, error) {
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
			return &File{pool: pool, relID: relID, firstPage: firstPage, lastPage: id}, nil
		}
		id = h.NextPage
	}
}

// Insert stores tuple in a page with enough room (adding a page if needed)
// and returns its RID. It returns ErrTupleTooLarge if the tuple can never fit.
//
// With a Logger, the change is written ahead: the record is appended to the log
// first, and the page is changed only if that succeeded, so a failure leaves the
// file as it was. The page then gets the LSN of the record. Adding a page to the
// file is a change of its own, with its own record (LinkPage), before the one of
// the tuple. With a nil Logger, nothing is logged and the LSN of the pages is
// left alone.
func (f *File) Insert(tx Logger, tuple []byte) (RID, error) {
	if len(tuple) > page.MaxTupleSize {
		return RID{}, ErrTupleTooLarge
	}
	if len(tuple) == 0 {
		return RID{}, page.ErrEmptyTuple
	}
	lastID := f.lastPage // copy: f.lastPage changes below, the defer must unpin this page
	p, err := f.pool.FetchPage(lastID)
	if err != nil {
		return RID{}, err
	}
	dirty := false // becomes true only when p is really modified
	defer func() { _ = f.pool.Unpin(lastID, dirty) }()
	var lastLsn wal.LSN
	if len(tuple) <= p.FreeSpace() {
		if tx != nil {
			insertLog := wal.Insert{}
			insertLog.RelID = f.relID
			insertLog.Tuple = tuple
			header, err := p.Header()
			if err != nil {
				return RID{}, err
			}
			insertLog.Slot = header.NumSlots
			insertLog.Page = uint32(header.ID)
			lastLsn, err = tx.Append(insertLog)
			if err != nil {
				return RID{}, err
			}
		}
	}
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
			pHeader, err := p.Header()
			if err != nil {
				return RID{}, err
			}
			newID := pageHeader.ID
			defer func() { _ = f.pool.Unpin(newID, true) }()
			var linkLsn wal.LSN
			if tx != nil {
				linkPage := wal.LinkPage{}
				linkPage.Page = uint32(pHeader.ID)
				linkPage.Next = uint32(newID)
				linkPage.RelID = f.relID
				linkLsn, err = tx.Append(linkPage)
				if err != nil {
					return RID{}, err
				}
				insertLog := wal.Insert{}
				insertLog.RelID = f.relID
				insertLog.Tuple = tuple
				insertLog.Slot = pageHeader.NumSlots
				insertLog.Page = uint32(pageHeader.ID)
				lastLsn, err = tx.Append(insertLog)
				if err != nil {
					return RID{}, err
				}
			}
			slot, err = newPage.Insert(tuple)
			if err != nil {
				return RID{}, err
			}
			if tx != nil {
				newPage.SetLSN(uint64(lastLsn))
			}

			pHeader.NextPage = newID
			p.SetHeader(pHeader)
			if tx != nil {
				p.SetLSN(uint64(linkLsn))
			}
			dirty = true
			f.lastPage = newID
			return RID{Page: newID, Slot: slot}, nil
		}
		return RID{}, err
	}
	if tx != nil {
		p.SetLSN(uint64(lastLsn))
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

// Delete removes the tuple stored at rid, or returns ErrNotFound. With a Logger,
// the change is written ahead like the one of Insert, and the record carries the
// tuple that is removed. Nothing is logged for a delete that fails.
func (f *File) Delete(tx Logger, rid RID) error {
	p, err := f.pool.FetchPage(rid.Page)
	if err != nil {
		return err
	}
	dirty := false // becomes true only when a tuple was really deleted
	defer func() { _ = f.pool.Unpin(rid.Page, dirty) }()
	data, err := p.Get(rid.Slot)
	// page.Delete does not report an already deleted slot: check it exists first.
	if err != nil {
		if errors.Is(err, page.ErrInvalidSlot) {
			return ErrNotFound
		}
		return err
	}
	var lastLsn wal.LSN
	if tx != nil {
		deleteLog := wal.Delete{}
		deleteLog.Slot = rid.Slot
		deleteLog.Page = uint32(rid.Page)
		deleteLog.Tuple = data
		deleteLog.RelID = f.relID
		lastLsn, err = tx.Append(deleteLog)
		if err != nil {
			return err
		}
	}
	if err := p.Delete(rid.Slot); err != nil {
		if errors.Is(err, page.ErrInvalidSlot) {
			return ErrNotFound
		}
		return err
	}
	if tx != nil {
		p.SetLSN(uint64(lastLsn))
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
