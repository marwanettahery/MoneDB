package buffer

import (
	"os"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
)

// mustRecover is RecoverPage that fails the test on an error.
func mustRecover(t *testing.T, p *Pool, id page.ID) *page.Page {
	t.Helper()
	pg, err := p.RecoverPage(id)
	if err != nil {
		t.Fatalf("RecoverPage(%d): %v", id, err)
	}
	return pg
}

// checkEmptyPage fails the test unless page id of the file is a valid, empty
// page that knows its ID.
func checkEmptyPage(t *testing.T, dm *disk.Manager, id page.ID) {
	t.Helper()
	pg, err := dm.Read(id)
	if err != nil {
		t.Fatalf("page %d: %v", id, err)
	}
	h, err := pg.Header()
	if err != nil {
		t.Fatalf("page %d has no valid header: %v", id, err)
	}
	if h.ID != id || h.NumSlots != 0 || h.NextPage != page.InvalidID || h.LSN != 0 {
		t.Errorf("page %d is not an empty page: %+v", id, h)
	}
}

// TestRecoverPageReturnsAnExistingPageAsItIs : for a page that the file has,
// RecoverPage is FetchPage. Nothing is created and nothing is dirty.
func TestRecoverPageReturnsAnExistingPageAsItIs(t *testing.T) {
	dm, _ := newDisk(t, 3)
	p := newPool(t, dm, 4)
	pg := mustRecover(t, p, 1)
	got, err := pg.Get(0)
	if err != nil || string(got) != "page-1" {
		t.Fatalf("slot 0 = %q, %v, want page-1", got, err)
	}
	if dm.NumPages() != 3 {
		t.Errorf("NumPages = %d, want 3", dm.NumPages())
	}
	if f := frameOf(p, 1); f == nil || f.dirty || f.pinCount != 1 {
		t.Errorf("frame = %+v, want pinned once and clean", f)
	}
	mustUnpin(t, p, 1, false)
}

// TestRecoverPageExtendsTheFile : the pages that the file lacks are created,
// the ones in between included, and they are all valid empty pages.
func TestRecoverPageExtendsTheFile(t *testing.T) {
	dm, path := newDisk(t, 1)
	p := newPool(t, dm, 4)
	mustRecover(t, p, 4)
	mustUnpin(t, p, 4, false)
	if dm.NumPages() != 5 {
		t.Fatalf("NumPages = %d, want 5", dm.NumPages())
	}
	for id := page.ID(1); id <= 4; id++ {
		checkEmptyPage(t, dm, id)
	}
	if got, err := dm.Read(0); err != nil {
		t.Fatal(err)
	} else if data, _ := got.Get(0); string(data) != "page-0" {
		t.Errorf("page 0 changed: %q", data)
	}
	// the growth is in the file, not only in memory
	if err := dm.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := disk.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if again.NumPages() != 5 {
		t.Errorf("after reopening, NumPages = %d, want 5", again.NumPages())
	}
}

// TestRecoverPageOnAnEmptyFile : the database file of a database that was
// lost, or never written, has no page at all.
func TestRecoverPageOnAnEmptyFile(t *testing.T) {
	dm, _ := newDisk(t, 0)
	p := newPool(t, dm, 2)
	mustRecover(t, p, 0)
	mustUnpin(t, p, 0, false)
	if dm.NumPages() != 1 {
		t.Fatalf("NumPages = %d, want 1", dm.NumPages())
	}
	checkEmptyPage(t, dm, 0)
}

// TestRecoverPageFormatsABlankPage : a hole in the file (the file was extended,
// the page was never written) is a page of zeros, which has no valid header. It
// becomes an empty page, and the pool knows it has to be written.
func TestRecoverPageFormatsABlankPage(t *testing.T) {
	dm, path := newDisk(t, 3)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, page.Size), 1*page.Size); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	p := newPool(t, dm, 4)
	pg := mustRecover(t, p, 1)
	h, err := pg.Header()
	if err != nil {
		t.Fatalf("the blank page was not formatted: %v", err)
	}
	if h.ID != 1 || h.NumSlots != 0 || h.NextPage != page.InvalidID {
		t.Errorf("header = %+v, want an empty page 1", h)
	}
	if fr := frameOf(p, 1); fr == nil || !fr.dirty {
		t.Error("the formatted page must be dirty, or it would stay blank on the disk")
	}
	mustUnpin(t, p, 1, false)
	if err := p.FlushPage(1); err != nil {
		t.Fatal(err)
	}
	checkEmptyPage(t, dm, 1)
	// its neighbours are not touched
	for _, id := range []page.ID{0, 2} {
		pg, err := dm.Read(id)
		if err != nil {
			t.Fatal(err)
		}
		if data, _ := pg.Get(0); len(data) == 0 {
			t.Errorf("page %d lost its tuple", id)
		}
	}
}

// TestRecoverPageKeepsWhatIsInTheCache : a page that was changed in memory and is
// not on the disk yet is returned as it is, not formatted again.
func TestRecoverPageKeepsWhatIsInTheCache(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 4)
	pg := mustFetch(t, p, 1)
	if _, err := pg.Insert([]byte("changed")); err != nil {
		t.Fatal(err)
	}
	pg.SetLSN(77)
	mustUnpin(t, p, 1, true)

	got := mustRecover(t, p, 1)
	if got.LSN() != 77 {
		t.Errorf("LSN = %d, want 77: the page was reset", got.LSN())
	}
	if data, err := got.Get(1); err != nil || string(data) != "changed" {
		t.Errorf("slot 1 = %q, %v, want changed", data, err)
	}
	mustUnpin(t, p, 1, false)
	if f := frameOf(p, 1); f == nil || !f.dirty {
		t.Error("the page lost its dirty flag")
	}
}

// TestRecoverPagePinsThePage : the page stays in the pool until Unpin: with a
// pool of one frame, nothing else can be loaded in the meantime.
func TestRecoverPagePinsThePage(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 1)
	mustRecover(t, p, 0)
	if _, err := p.FetchPage(1); err != ErrNoFreeFrame {
		t.Errorf("FetchPage while the only frame is pinned: err = %v, want ErrNoFreeFrame", err)
	}
	mustUnpin(t, p, 0, false)
	if err := p.Unpin(0, false); err == nil {
		t.Error("a second Unpin succeeded: the page was pinned more than once")
	}
	mustFetch(t, p, 1)
	mustUnpin(t, p, 1, false)
}

// TestRecoverPageSeveralTimes : asking again for a page that the first call
// created gives the same page, not a second formatting.
func TestRecoverPageSeveralTimes(t *testing.T) {
	dm, _ := newDisk(t, 0)
	p := newPool(t, dm, 4)
	pg := mustRecover(t, p, 2)
	if _, err := pg.Insert([]byte("x")); err != nil {
		t.Fatal(err)
	}
	pg.SetLSN(9)
	mustUnpin(t, p, 2, true)
	again := mustRecover(t, p, 2)
	if again.LSN() != 9 {
		t.Errorf("LSN = %d, want 9", again.LSN())
	}
	mustUnpin(t, p, 2, false)
	if dm.NumPages() != 3 {
		t.Errorf("NumPages = %d, want 3", dm.NumPages())
	}
}
