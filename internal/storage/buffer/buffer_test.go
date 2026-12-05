package buffer

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
)

// --- Helpers ----------------------------------------------------------------

// newDisk ouvre un fichier neuf dans un dossier temporaire et y écrit n pages.
// La page i contient un tuple "page-i" au slot 0, pour reconnaître la page qu'on reçoit.
// Renvoie le disk manager et le chemin du fichier (pour pouvoir le rouvrir).
func newDisk(t *testing.T, n int) (*disk.Manager, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	dm, err := disk.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	for i := 0; i < n; i++ {
		pg, err := dm.Allocate()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pg.Insert([]byte(fmt.Sprintf("page-%d", i))); err != nil {
			t.Fatal(err)
		}
		if err := dm.Write(pg); err != nil {
			t.Fatal(err)
		}
	}
	return dm, path
}

// newPool crée un Pool de size frames. À la fin du test, vérifie automatiquement
// les invariants internes (voir checkInvariants).
func newPool(t *testing.T, dm *disk.Manager, size int) *Pool {
	t.Helper()
	p := New(dm, size)
	t.Cleanup(func() { checkInvariants(t, p) })
	return p
}

func mustFetch(t *testing.T, p *Pool, id page.ID) *page.Page {
	t.Helper()
	pg, err := p.FetchPage(id)
	if err != nil {
		t.Fatalf("FetchPage(%d): %v", id, err)
	}
	return pg
}

func mustUnpin(t *testing.T, p *Pool, id page.ID, dirty bool) {
	t.Helper()
	if err := p.Unpin(id, dirty); err != nil {
		t.Fatalf("Unpin(%d, %v): %v", id, dirty, err)
	}
}

// frameOf renvoie la frame qui contient la page id, ou nil si elle n'est pas en cache.
func frameOf(p *Pool, id page.ID) *frame {
	idx, ok := p.pageTable[id]
	if !ok {
		return nil
	}
	return &p.frames[idx]
}

// lruOrder renvoie les IDs de page de la LRU, de la plus récemment libérée (Front)
// à la moins récemment libérée (Back, la prochaine victime).
func lruOrder(p *Pool) []page.ID {
	var ids []page.ID
	for e := p.lru.Front(); e != nil; e = e.Next() {
		ids = append(ids, p.frames[e.Value.(int)].id)
	}
	return ids
}

// tupleAt relit le tuple d'un slot, directement sur le disque (sans passer par le pool).
func tupleAt(t *testing.T, dm *disk.Manager, id page.ID, slot uint16) (string, error) {
	t.Helper()
	pg, err := dm.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	b, err := pg.Get(slot)
	return string(b), err
}

// checkInvariants vérifie la cohérence interne du pool. Elle doit toujours être vraie :
//   - pageTable : chaque entrée pointe vers une frame qui contient bien cette page,
//     et deux pages ne partagent jamais la même frame ;
//   - chaque frame est soit dans pageTable, soit dans freeList (jamais les deux,
//     jamais aucune des deux : sinon la frame est « perdue ») ;
//   - une frame est dans la LRU si et seulement si elle est en cache avec pinCount == 0 ;
//   - pinCount n'est jamais négatif.
func checkInvariants(t *testing.T, p *Pool) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()

	used := map[int]bool{}
	unpinned := 0
	for id, idx := range p.pageTable {
		if idx < 0 || idx >= len(p.frames) {
			t.Errorf("pageTable[%d] = %d: out of range", id, idx)
			continue
		}
		if used[idx] {
			t.Errorf("frame %d is used by two pages", idx)
		}
		used[idx] = true
		f := &p.frames[idx]
		if f.id != id {
			t.Errorf("pageTable[%d] points to frame %d which holds page %d", id, idx, f.id)
		}
		if f.pinCount < 0 {
			t.Errorf("page %d: negative pinCount %d", id, f.pinCount)
		}
		if inLRU := f.lruElem != nil; inLRU != (f.pinCount == 0) {
			t.Errorf("page %d: pinCount=%d but in LRU=%v", id, f.pinCount, inLRU)
		}
		if f.lruElem != nil {
			unpinned++
			if f.lruElem.Value.(int) != idx {
				t.Errorf("page %d: its LRU element points to another frame", id)
			}
		}
	}
	for _, idx := range p.freeList {
		if used[idx] {
			t.Errorf("frame %d is both free and in use (or listed twice)", idx)
		}
		used[idx] = true
	}
	if len(used) != len(p.frames) {
		t.Errorf("%d frames accounted for, want %d: some frame was lost", len(used), len(p.frames))
	}
	if p.lru.Len() != unpinned {
		t.Errorf("LRU has %d elements, want %d (one per unpinned cached page)", p.lru.Len(), unpinned)
	}
}

// within échoue si f ne se termine pas dans la durée d : détecte les deadlocks.
func within(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("still running after %v: probable deadlock", d)
	}
}

// --- FetchPage --------------------------------------------------------------

// TestFetchPageMiss : une page absente du cache est lue sur le disque.
//
//	Pool de 2 frames, pages 0 et 1 sur le disque.
//	FetchPage(0) -> la page contient "page-0", elle est dans la pageTable,
//	épinglée une fois (pinCount == 1), propre (dirty == false), hors de la LRU.
func TestFetchPageMiss(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 2)

	pg := mustFetch(t, p, 0)
	if got, err := pg.Get(0); err != nil || string(got) != "page-0" {
		t.Fatalf("Get(0) = %q, %v; want %q", got, err, "page-0")
	}
	f := frameOf(p, 0)
	if f == nil {
		t.Fatal("page 0 is not in the pageTable after FetchPage")
	}
	if f.pinCount != 1 || f.dirty || f.lruElem != nil {
		t.Errorf("frame = pin %d, dirty %v, inLRU %v; want pin 1, clean, not in LRU", f.pinCount, f.dirty, f.lruElem != nil)
	}
}

// TestFetchPageHit : une page déjà en cache est rendue sans nouvelle lecture.
//
//	FetchPage(0) deux fois -> le MÊME objet *page.Page, pinCount == 2.
//	(Si les deux appels rendaient des objets différents, deux appelants
//	modifieraient deux copies de la même page.)
func TestFetchPageHit(t *testing.T) {
	dm, _ := newDisk(t, 1)
	p := newPool(t, dm, 2)

	first := mustFetch(t, p, 0)
	second := mustFetch(t, p, 0)
	if first != second {
		t.Error("a hit must return the same *page.Page as the cached one")
	}
	if f := frameOf(p, 0); f.pinCount != 2 {
		t.Errorf("pinCount = %d, want 2", f.pinCount)
	}
}

// TestFetchPageReturnsCachedObject : la page rendue au premier FetchPage (miss) est
// bien celle qui est stockée dans la frame, donc les modifications de l'appelant sont
// vues par les appels suivants et par le flush.
func TestFetchPageReturnsCachedObject(t *testing.T) {
	dm, _ := newDisk(t, 1)
	p := newPool(t, dm, 2)

	pg := mustFetch(t, p, 0)
	if frameOf(p, 0).page != pg {
		t.Fatal("the page returned by a miss is not the page stored in the frame")
	}
	if _, err := pg.Insert([]byte("changed")); err != nil {
		t.Fatal(err)
	}
	again := mustFetch(t, p, 0)
	if got, err := again.Get(1); err != nil || string(got) != "changed" {
		t.Errorf("second FetchPage lost the modification: %q, %v", got, err)
	}
}

// TestFetchPageUnknown : une page qui n'existe pas sur le disque donne une erreur,
// et le pool reste intact (aucune frame consommée).
func TestFetchPageUnknown(t *testing.T) {
	dm, _ := newDisk(t, 1)
	p := newPool(t, dm, 2)

	if _, err := p.FetchPage(99); err == nil {
		t.Fatal("FetchPage(99): expected an error")
	}
	if len(p.freeList) != 2 || len(p.pageTable) != 0 {
		t.Errorf("a failed FetchPage changed the pool: %d free frames, %d cached pages", len(p.freeList), len(p.pageTable))
	}
}

// TestPoolWithoutFrames : un pool de taille 0 ne peut rien cacher : erreur propre,
// pas de panic.
func TestPoolWithoutFrames(t *testing.T) {
	dm, _ := newDisk(t, 1)
	p := newPool(t, dm, 0)
	if _, err := p.FetchPage(0); !errors.Is(err, ErrNoFreeFrame) {
		t.Errorf("error = %v, want ErrNoFreeFrame", err)
	}
}

// --- Unpin et LRU -----------------------------------------------------------

// TestUnpinAddsToLRU : une page rendue (pinCount == 0) entre dans la LRU, en tête.
//
//	FetchPage(0), FetchPage(1), Unpin(0), Unpin(1)
//	-> LRU de Front à Back : [1, 0]  (1 est la plus récemment libérée)
func TestUnpinAddsToLRU(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 2)
	mustFetch(t, p, 0)
	mustFetch(t, p, 1)
	if len(lruOrder(p)) != 0 {
		t.Fatal("pinned pages must not be in the LRU")
	}

	mustUnpin(t, p, 0, false)
	mustUnpin(t, p, 1, false)
	if got := lruOrder(p); len(got) != 2 || got[0] != 1 || got[1] != 0 {
		t.Errorf("LRU = %v, want [1 0]", got)
	}
}

// TestHitRemovesFromLRU : redemander une page libérée la retire de la LRU
// (elle est de nouveau épinglée, donc plus évinçable).
func TestHitRemovesFromLRU(t *testing.T) {
	dm, _ := newDisk(t, 1)
	p := newPool(t, dm, 2)
	mustFetch(t, p, 0)
	mustUnpin(t, p, 0, false)
	if got := lruOrder(p); len(got) != 1 {
		t.Fatalf("LRU = %v, want [0]", got)
	}

	mustFetch(t, p, 0)
	f := frameOf(p, 0)
	if got := lruOrder(p); len(got) != 0 || f.lruElem != nil || f.pinCount != 1 {
		t.Errorf("after the hit: LRU %v, inLRU %v, pin %d; want empty LRU, not in LRU, pin 1", got, f.lruElem != nil, f.pinCount)
	}
}

// TestUnpinOnlyWhenLastPinReleased : avec 2 appelants (pinCount == 2), la page n'entre
// dans la LRU qu'au SECOND Unpin.
func TestUnpinOnlyWhenLastPinReleased(t *testing.T) {
	dm, _ := newDisk(t, 1)
	p := newPool(t, dm, 1)
	mustFetch(t, p, 0)
	mustFetch(t, p, 0)

	mustUnpin(t, p, 0, false)
	if f := frameOf(p, 0); f.pinCount != 1 || f.lruElem != nil {
		t.Errorf("after the 1st Unpin: pin %d, inLRU %v; want pin 1, not in LRU", f.pinCount, f.lruElem != nil)
	}
	mustUnpin(t, p, 0, false)
	if f := frameOf(p, 0); f.pinCount != 0 || f.lruElem == nil {
		t.Errorf("after the 2nd Unpin: pin %d, inLRU %v; want pin 0, in LRU", f.pinCount, f.lruElem != nil)
	}
}

// TestUnpinErrors : un Unpin invalide renvoie une erreur et ne modifie RIEN.
//
//   - page absente du pool -> erreur
//   - Unpin de trop (pinCount déjà à 0) -> erreur ; la frame ne doit apparaître
//     qu'UNE fois dans la LRU, et Unpin(dirty=true) refusé ne doit pas la marquer sale.
func TestUnpinErrors(t *testing.T) {
	dm, _ := newDisk(t, 1)
	p := newPool(t, dm, 2)

	if err := p.Unpin(0, false); err == nil {
		t.Error("Unpin of a page that is not in the pool: expected an error")
	}

	mustFetch(t, p, 0)
	mustUnpin(t, p, 0, false)
	if err := p.Unpin(0, true); err == nil {
		t.Error("second Unpin: expected an error")
	}
	if got := lruOrder(p); len(got) != 1 {
		t.Errorf("LRU = %v, want exactly one entry for page 0", got)
	}
	if frameOf(p, 0).dirty {
		t.Error("a refused Unpin(dirty=true) marked the page dirty")
	}
}

// TestDirtyIsCumulative : dirty ne redevient jamais false à cause d'un Unpin.
//
//	A modifie la page (Unpin dirty=true), B la lit seulement (Unpin dirty=false)
//	-> la page reste sale, sinon la modification de A serait perdue à l'éviction.
func TestDirtyIsCumulative(t *testing.T) {
	dm, _ := newDisk(t, 1)
	p := newPool(t, dm, 1)
	mustFetch(t, p, 0)
	mustFetch(t, p, 0)

	mustUnpin(t, p, 0, true)
	mustUnpin(t, p, 0, false)
	if !frameOf(p, 0).dirty {
		t.Error("Unpin(dirty=false) cleared the dirty flag")
	}
}

// --- Éviction ---------------------------------------------------------------

// TestEvictsLeastRecentlyUnpinned : quand le pool est plein, la victime est la page
// libérée LE PLUS ANCIENNEMENT (Back de la LRU).
//
//	Pool de 2 frames. Fetch 0, Fetch 1, Unpin 0, Unpin 1 -> LRU [1, 0].
//	FetchPage(2) évince la page 0. Les pages 1 et 2 sont en cache, pas la 0.
func TestEvictsLeastRecentlyUnpinned(t *testing.T) {
	dm, _ := newDisk(t, 3)
	p := newPool(t, dm, 2)
	mustFetch(t, p, 0)
	mustFetch(t, p, 1)
	mustUnpin(t, p, 0, false)
	mustUnpin(t, p, 1, false)

	mustFetch(t, p, 2)
	if frameOf(p, 0) != nil {
		t.Error("page 0 (least recently unpinned) should have been evicted")
	}
	if frameOf(p, 1) == nil || frameOf(p, 2) == nil {
		t.Error("pages 1 and 2 should be cached")
	}
}

// TestEvictionOrderFollowsUnpinOrder : l'ordre d'éviction suit l'ordre des Unpin,
// pas l'ordre des Fetch.
//
//	Fetch 0, Fetch 1, mais Unpin 1 d'abord puis Unpin 0 -> LRU [0, 1].
//	FetchPage(2) évince la page 1 (libérée en premier), pas la page 0.
func TestEvictionOrderFollowsUnpinOrder(t *testing.T) {
	dm, _ := newDisk(t, 3)
	p := newPool(t, dm, 2)
	mustFetch(t, p, 0)
	mustFetch(t, p, 1)
	mustUnpin(t, p, 1, false)
	mustUnpin(t, p, 0, false)

	mustFetch(t, p, 2)
	if frameOf(p, 1) != nil {
		t.Error("page 1 (unpinned first) should have been evicted")
	}
	if frameOf(p, 0) == nil {
		t.Error("page 0 should still be cached")
	}
}

// TestEvictedPageCanBeFetchedAgain : une page évincée n'est plus « trouvée » dans le
// cache (la pageTable est nettoyée), et la redemander la recharge correctement.
func TestEvictedPageCanBeFetchedAgain(t *testing.T) {
	dm, _ := newDisk(t, 3)
	p := newPool(t, dm, 1)
	mustFetch(t, p, 0)
	mustUnpin(t, p, 0, false)
	mustFetch(t, p, 1) // évince la page 0
	if frameOf(p, 0) != nil {
		t.Fatal("evicted page 0 is still in the pageTable")
	}
	mustUnpin(t, p, 1, false)

	pg := mustFetch(t, p, 0) // recharge la page 0, évince la page 1
	if got, err := pg.Get(0); err != nil || string(got) != "page-0" {
		t.Errorf("reloaded page: Get(0) = %q, %v; want %q", got, err, "page-0")
	}
}

// TestAllFramesPinned : si toutes les frames sont épinglées, FetchPage échoue avec
// ErrNoFreeFrame, sans rien casser (les pages épinglées restent en place).
func TestAllFramesPinned(t *testing.T) {
	dm, _ := newDisk(t, 3)
	p := newPool(t, dm, 2)
	mustFetch(t, p, 0)
	mustFetch(t, p, 1)

	if _, err := p.FetchPage(2); !errors.Is(err, ErrNoFreeFrame) {
		t.Fatalf("error = %v, want ErrNoFreeFrame", err)
	}
	for _, id := range []page.ID{0, 1} {
		if f := frameOf(p, id); f == nil || f.pinCount != 1 {
			t.Errorf("page %d was disturbed by the failed FetchPage", id)
		}
	}
	// Après avoir libéré une page, la même demande réussit.
	mustUnpin(t, p, 0, false)
	mustFetch(t, p, 2)
}

// TestDirtyPageWrittenBeforeEviction : une page modifiée (dirty) est écrite sur le disque
// AVANT d'être évincée, sinon la modification est perdue.
//
//	Pool de 1 frame. Fetch 0, on y ajoute un tuple, Unpin(dirty=true),
//	FetchPage(1) évince la page 0 -> relue directement sur le disque, elle contient le tuple.
func TestDirtyPageWrittenBeforeEviction(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 1)
	pg := mustFetch(t, p, 0)
	if _, err := pg.Insert([]byte("changed")); err != nil {
		t.Fatal(err)
	}
	mustUnpin(t, p, 0, true)

	mustFetch(t, p, 1) // évince la page 0
	if got, err := tupleAt(t, dm, 0, 1); err != nil || got != "changed" {
		t.Errorf("page 0 on disk, slot 1 = %q, %v; want %q", got, err, "changed")
	}
}

// TestUnmarkedChangesAreNotWritten : le contrat de Unpin(dirty=false) — une page
// modifiée mais rendue avec dirty=false n'est PAS écrite à l'éviction (le pool fait
// confiance à l'appelant). Ce test documente ce comportement.
func TestUnmarkedChangesAreNotWritten(t *testing.T) {
	dm, _ := newDisk(t, 2)
	p := newPool(t, dm, 1)
	pg := mustFetch(t, p, 0)
	if _, err := pg.Insert([]byte("lost")); err != nil {
		t.Fatal(err)
	}
	mustUnpin(t, p, 0, false)

	mustFetch(t, p, 1) // évince la page 0
	if _, err := tupleAt(t, dm, 0, 1); !errors.Is(err, page.ErrInvalidSlot) {
		t.Errorf("slot 1 of page 0 on disk: error = %v, want ErrInvalidSlot (nothing written)", err)
	}
}

// --- FlushPage / FlushAll ---------------------------------------------------

// TestFlushPage : FlushPage écrit une page sale sur le disque et remet dirty à false.
// FlushPage d'une page absente du pool renvoie une erreur.
func TestFlushPage(t *testing.T) {
	dm, _ := newDisk(t, 1)
	p := newPool(t, dm, 2)
	pg := mustFetch(t, p, 0)
	if _, err := pg.Insert([]byte("changed")); err != nil {
		t.Fatal(err)
	}
	mustUnpin(t, p, 0, true)

	if err := p.FlushPage(0); err != nil {
		t.Fatal(err)
	}
	if frameOf(p, 0).dirty {
		t.Error("FlushPage did not clear the dirty flag")
	}
	if got, err := tupleAt(t, dm, 0, 1); err != nil || got != "changed" {
		t.Errorf("page 0 on disk, slot 1 = %q, %v; want %q", got, err, "changed")
	}
	if err := p.FlushPage(99); err == nil {
		t.Error("FlushPage of a page not in the pool: expected an error")
	}
}

// TestFlushAllPersistsAcrossReopen : FlushAll écrit toutes les pages sales et fait un Sync :
// après fermeture et réouverture du fichier, les modifications sont toujours là,
// et les pages non modifiées n'ont pas changé.
func TestFlushAllPersistsAcrossReopen(t *testing.T) {
	dm, path := newDisk(t, 3)
	p := newPool(t, dm, 3)
	for _, id := range []page.ID{0, 2} {
		pg := mustFetch(t, p, id)
		if _, err := pg.Insert([]byte(fmt.Sprintf("changed-%d", id))); err != nil {
			t.Fatal(err)
		}
		mustUnpin(t, p, id, true)
	}
	if err := p.FlushAll(); err != nil {
		t.Fatal(err)
	}
	if err := dm.Close(); err != nil {
		t.Fatal(err)
	}

	dm2, err := disk.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dm2.Close() }()
	for _, id := range []page.ID{0, 2} {
		want := fmt.Sprintf("changed-%d", id)
		if got, err := tupleAt(t, dm2, id, 1); err != nil || got != want {
			t.Errorf("page %d slot 1 = %q, %v; want %q", id, got, err, want)
		}
	}
	if _, err := tupleAt(t, dm2, 1, 1); !errors.Is(err, page.ErrInvalidSlot) {
		t.Errorf("untouched page 1 has a slot 1: error = %v", err)
	}
}

// --- NewPage ----------------------------------------------------------------

// TestNewPage : NewPage alloue une page sur le disque et la rend épinglée.
//
//	Disque vide, pool de 2 : NewPage -> page d'ID 0, pinCount 1, le disque a 1 page ;
//	deuxième NewPage -> ID 1. Quand les 2 frames sont épinglées, un 3e NewPage
//	renvoie ErrNoFreeFrame ; après un Unpin, il réussit en évinçant une page.
func TestNewPage(t *testing.T) {
	dm, _ := newDisk(t, 0)
	p := newPool(t, dm, 2)

	for want := page.ID(0); want < 2; want++ {
		pg, err := p.NewPage()
		if err != nil {
			t.Fatal(err)
		}
		h, err := pg.Header()
		if err != nil || h.ID != want {
			t.Fatalf("NewPage #%d: header %+v, %v", want, h, err)
		}
		if f := frameOf(p, want); f == nil || f.pinCount != 1 {
			t.Errorf("new page %d should be cached and pinned once", want)
		}
	}
	if dm.NumPages() != 2 {
		t.Errorf("disk has %d pages, want 2", dm.NumPages())
	}

	if _, err := p.NewPage(); !errors.Is(err, ErrNoFreeFrame) {
		t.Errorf("NewPage with all frames pinned: error = %v, want ErrNoFreeFrame", err)
	}
	mustUnpin(t, p, 0, false)
	if _, err := p.NewPage(); err != nil {
		t.Errorf("NewPage after an Unpin: %v", err)
	}
}

// --- Concurrence ------------------------------------------------------------

// TestNoDeadlock : les chemins qui appellent d'autres méthodes du pool (NewPage,
// FlushAll, éviction d'une page sale) ne se bloquent pas. Le mutex de Go n'est pas
// réentrant : un appel public depuis une méthode qui tient déjà le verrou se bloquerait.
func TestNoDeadlock(t *testing.T) {
	dm, _ := newDisk(t, 3)
	p := newPool(t, dm, 1)
	within(t, 5*time.Second, func() {
		pg, err := p.NewPage()
		if err != nil {
			t.Error(err)
			return
		}
		h, _ := pg.Header()
		_ = p.Unpin(h.ID, true)
		_ = p.FlushAll()
		// éviction d'une page sale : FetchPage -> flush interne
		if _, err := p.FetchPage(0); err != nil {
			t.Error(err)
			return
		}
		_ = p.Unpin(0, true)
		if _, err := p.FetchPage(1); err != nil {
			t.Error(err)
		}
	})
}

// TestConcurrentFetchUnpin : plusieurs goroutines utilisent le pool en même temps.
//
//	4 goroutines, 6 pages, 4 frames : il y a des évictions en permanence, mais jamais
//	plus de 4 pages épinglées en même temps, donc aucun FetchPage ne doit échouer.
//	Chaque goroutine ajoute un tuple à une page, la rend dirty, puis la libère.
//	À lancer avec -race (c'est ce que fait make test) : détecte les accès non protégés.
//	À la fin : plus aucune page épinglée et invariants vérifiés (checkInvariants).
func TestConcurrentFetchUnpin(t *testing.T) {
	const pages, workers, iterations = 6, 4, 200
	dm, _ := newDisk(t, pages)
	p := newPool(t, dm, 4)

	within(t, 30*time.Second, func() {
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < iterations; i++ {
					id := page.ID((w + i) % pages)
					if _, err := p.FetchPage(id); err != nil {
						t.Errorf("worker %d: FetchPage(%d): %v", w, id, err)
						return
					}
					if err := p.Unpin(id, i%2 == 0); err != nil {
						t.Errorf("worker %d: Unpin(%d): %v", w, id, err)
						return
					}
				}
			}(w)
		}
		wg.Wait()
	})

	p.mu.Lock()
	for id, idx := range p.pageTable {
		if p.frames[idx].pinCount != 0 {
			t.Errorf("page %d is still pinned after all workers finished", id)
		}
	}
	p.mu.Unlock()
}

// --- NumPages ---------------------------------------------------------------

// TestNumPages : NumPages reflète le nombre de pages du fichier : 0 sur un
// fichier neuf, +1 à chaque NewPage, et le nombre de pages déjà présentes
// quand le fichier existe.
func TestNumPages(t *testing.T) {
	dm, _ := newDisk(t, 0)
	p := newPool(t, dm, 2)
	if got := p.NumPages(); got != 0 {
		t.Fatalf("NumPages() on an empty file = %d; want 0", got)
	}
	for i := 1; i <= 3; i++ {
		pg, err := p.NewPage()
		if err != nil {
			t.Fatal(err)
		}
		h, err := pg.Header()
		if err != nil {
			t.Fatal(err)
		}
		mustUnpin(t, p, h.ID, false)
		if got := p.NumPages(); got != page.ID(i) {
			t.Errorf("NumPages() after %d NewPage = %d; want %d", i, got, i)
		}
	}

	dm2, _ := newDisk(t, 5)
	if got := newPool(t, dm2, 2).NumPages(); got != 5 {
		t.Errorf("NumPages() on a 5-page file = %d; want 5", got)
	}
}
