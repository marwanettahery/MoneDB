package heap

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
)

// tupleSize : ~8 tuples par page (une page utile fait ~8 Ko), donc quelques
// dizaines d'insertions suffisent à remplir plusieurs pages.
const tupleSize = 1000

// testRelID is the RelID of the heap files of the tests.
const testRelID = 7

// newFile crée un heap file neuf sur un pool de poolSize frames.
func newFile(t *testing.T, poolSize int) (*File, *buffer.Pool) {
	t.Helper()
	dm, err := disk.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	pool := buffer.New(dm, poolSize)
	f, err := New(pool, testRelID)
	if err != nil {
		t.Fatal(err)
	}
	return f, pool
}

// makeTuple fabrique un tuple de tupleSize octets reconnaissable : "0007" suivi de 'x'.
func makeTuple(i int) []byte {
	return append([]byte(fmt.Sprintf("%04d", i)), bytes.Repeat([]byte("x"), tupleSize-4)...)
}

// insertN insère les tuples 0..n-1 et renvoie leurs RID, dans l'ordre.
func insertN(t *testing.T, f *File, n int) []RID {
	t.Helper()
	rids := make([]RID, n)
	for i := range n {
		rid, err := f.Insert(nil, makeTuple(i))
		if err != nil {
			t.Fatalf("Insert(%d): %v", i, err)
		}
		rids[i] = rid
	}
	return rids
}

// scanAll parcourt tout le fichier et renvoie les RID et les tuples dans l'ordre du scan.
func scanAll(t *testing.T, f *File) ([]RID, [][]byte) {
	t.Helper()
	var rids []RID
	var tuples [][]byte
	it := f.Scan()
	defer it.Close()
	for it.Next() {
		rid, tuple := it.Tuple()
		rids = append(rids, rid)
		tuples = append(tuples, tuple)
	}
	if err := it.Err(); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return rids, tuples
}

// assertNoPinLeak vérifie qu'aucune page n'est restée épinglée : si c'était le cas,
// le pool ne pourrait plus fournir poolSize pages neuves d'affilée (ErrNoFreeFrame).
func assertNoPinLeak(t *testing.T, pool *buffer.Pool, poolSize int) {
	t.Helper()
	for i := range poolSize {
		if _, err := pool.NewPage(); err != nil {
			t.Fatalf("NewPage %d/%d: %v (une page est restée épinglée ?)", i+1, poolSize, err)
		}
	}
}

// TestInsertGet : le cas de base.
//
//	Insert un tuple -> Get avec le RID renvoyé -> mêmes octets.
//	Le premier tuple d'un fichier neuf est dans la page firstPage, au slot 0.
func TestInsertGet(t *testing.T) {
	f, _ := newFile(t, 4)
	want := []byte("hello heap")
	rid, err := f.Insert(nil, want)
	if err != nil {
		t.Fatal(err)
	}
	if rid.Page != f.firstPage || rid.Slot != 0 {
		t.Errorf("rid = %+v, want {Page:%d Slot:0}", rid, f.firstPage)
	}
	got, err := f.Get(rid)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("Get = %q, want %q", got, want)
	}
}

// TestInsertTooLarge : un tuple plus grand que page.MaxTupleSize ne tiendra jamais
// dans une page -> ErrTupleTooLarge. Un tuple de exactement MaxTupleSize octets passe.
func TestInsertTooLarge(t *testing.T) {
	f, _ := newFile(t, 4)
	if _, err := f.Insert(nil, make([]byte, page.MaxTupleSize+1)); !errors.Is(err, ErrTupleTooLarge) {
		t.Errorf("err = %v, want ErrTupleTooLarge", err)
	}
	if _, err := f.Insert(nil, make([]byte, page.MaxTupleSize)); err != nil {
		t.Errorf("tuple de MaxTupleSize octets refusé : %v", err)
	}
}

// TestInsertChainsPages : quand la dernière page est pleine, Insert en alloue une
// nouvelle et la chaîne. 30 tuples de 1000 octets ne tiennent pas dans une page.
//
//	Vérifier que : les RID couvrent plusieurs pages, f.lastPage a avancé,
//	et que chaque tuple se relit avec Get (donc rien n'est perdu au changement de page).
func TestInsertChainsPages(t *testing.T) {
	f, _ := newFile(t, 4)
	rids := insertN(t, f, 30)

	pages := map[page.ID]bool{}
	for _, rid := range rids {
		pages[rid.Page] = true
	}
	if len(pages) < 2 {
		t.Fatalf("tous les tuples sont dans %d page(s), il en faut plusieurs", len(pages))
	}
	if f.lastPage == f.firstPage {
		t.Error("lastPage n'a pas avancé")
	}
	for i, rid := range rids {
		got, err := f.Get(rid)
		if err != nil {
			t.Fatalf("Get(%+v): %v", rid, err)
		}
		if !bytes.Equal(got, makeTuple(i)) {
			t.Errorf("tuple %d corrompu", i)
		}
	}
}

// TestScanEmpty : un fichier vide -> Next() == false tout de suite, sans erreur.
func TestScanEmpty(t *testing.T) {
	f, pool := newFile(t, 3)
	rids, _ := scanAll(t, f)
	if len(rids) != 0 {
		t.Errorf("scan d'un fichier vide a renvoyé %d tuples", len(rids))
	}
	assertNoPinLeak(t, pool, 3)
}

// TestScanReturnsAllInOrder : le scan renvoie TOUS les tuples (y compris le slot 0
// de la première page), dans l'ordre d'insertion, avec le bon RID.
func TestScanReturnsAllInOrder(t *testing.T) {
	f, _ := newFile(t, 4)
	want := insertN(t, f, 30)
	rids, tuples := scanAll(t, f)
	if len(rids) != len(want) {
		t.Fatalf("scan = %d tuples, want %d", len(rids), len(want))
	}
	for i := range want {
		if rids[i] != want[i] {
			t.Errorf("rid[%d] = %+v, want %+v", i, rids[i], want[i])
		}
		if !bytes.Equal(tuples[i], makeTuple(i)) {
			t.Errorf("tuple[%d] incorrect", i)
		}
	}
}

// TestScanSkipsDeleted : un tuple supprimé n'est pas renvoyé, et surtout il
// n'arrête PAS la lecture de la page : les tuples vivants qui suivent sortent.
//
//	On supprime le premier tuple (slot 0), un tuple au milieu, et le dernier.
func TestScanSkipsDeleted(t *testing.T) {
	f, _ := newFile(t, 4)
	rids := insertN(t, f, 30)
	deleted := map[int]bool{0: true, 12: true, 29: true}
	for i := range deleted {
		if err := f.Delete(nil, rids[i]); err != nil {
			t.Fatalf("Delete(%d): %v", i, err)
		}
	}
	got, tuples := scanAll(t, f)
	if len(got) != 30-len(deleted) {
		t.Fatalf("scan = %d tuples, want %d", len(got), 30-len(deleted))
	}
	j := 0
	for i := range 30 {
		if deleted[i] {
			continue
		}
		if got[j] != rids[i] || !bytes.Equal(tuples[j], makeTuple(i)) {
			t.Errorf("position %d : attendu le tuple %d", j, i)
		}
		j++
	}
}

// TestScanTupleIsACopy : le tuple renvoyé par le scan est une copie. Le modifier
// ne doit pas changer ce qui est stocké dans la page.
func TestScanTupleIsACopy(t *testing.T) {
	f, _ := newFile(t, 4)
	rids := insertN(t, f, 3)
	it := f.Scan()
	for it.Next() {
		_, tuple := it.Tuple()
		for i := range tuple {
			tuple[i] = 'Z'
		}
	}
	it.Close()
	got, err := f.Get(rids[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, makeTuple(0)) {
		t.Error("modifier le tuple du scan a modifié la page")
	}
}

// TestScanNoPinLeak : pool minuscule (3 frames), beaucoup de pages (> 3).
//
//	Le scan ne garde qu'une page épinglée à la fois, donc il passe. On le refait
//	plusieurs fois, et on arrête un scan en cours de route avec Close :
//	à la fin, plus aucune page ne doit être épinglée.
func TestScanNoPinLeak(t *testing.T) {
	const poolSize = 3
	f, pool := newFile(t, poolSize)
	insertN(t, f, 60) // ~8 pages

	for range 3 {
		scanAll(t, f)
	}

	it := f.Scan() // scan arrêté après 2 tuples
	for range 2 {
		if !it.Next() {
			t.Fatal("Next a renvoyé false trop tôt")
		}
	}
	it.Close()

	assertNoPinLeak(t, pool, poolSize)
}

// TestInsertNoPinLeak : insérer sur plusieurs pages avec un petit pool ne doit
// laisser aucune page épinglée (Insert désépingle ce qu'il épingle).
func TestInsertNoPinLeak(t *testing.T) {
	const poolSize = 3
	f, pool := newFile(t, poolSize)
	insertN(t, f, 60)
	assertNoPinLeak(t, pool, poolSize)
}

// TestIteratorClose : Close peut être appelé deux fois, et après Close
// Next renvoie false sans erreur.
func TestIteratorClose(t *testing.T) {
	f, pool := newFile(t, 3)
	insertN(t, f, 5)
	it := f.Scan()
	if !it.Next() {
		t.Fatal("Next = false")
	}
	it.Close()
	it.Close()
	if it.Next() {
		t.Error("Next = true après Close")
	}
	if it.Err() != nil {
		t.Errorf("Err = %v", it.Err())
	}
	assertNoPinLeak(t, pool, 3)
}

// TestDeleteThenGet : après Delete, Get sur le même RID renvoie ErrNotFound
// (et pas page.ErrInvalidSlot : l'appelant du heap ne connaît pas le package page).
func TestDeleteThenGet(t *testing.T) {
	f, _ := newFile(t, 4)
	rids := insertN(t, f, 3)
	if err := f.Delete(nil, rids[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Get(rids[1]); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get d'un tuple supprimé : err = %v, want ErrNotFound", err)
	}
	if _, err := f.Get(rids[0]); err != nil {
		t.Errorf("les autres tuples doivent rester lisibles : %v", err)
	}
}

// TestGetUnknownSlot : un slot qui n'existe pas dans la page -> ErrNotFound.
func TestGetUnknownSlot(t *testing.T) {
	f, _ := newFile(t, 4)
	rids := insertN(t, f, 1)
	bad := RID{Page: rids[0].Page, Slot: 500}
	if _, err := f.Get(bad); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// TestDeleteTwice : supprimer deux fois le même tuple -> la 2e fois ErrNotFound.
func TestDeleteTwice(t *testing.T) {
	f, _ := newFile(t, 4)
	rids := insertN(t, f, 1)
	if err := f.Delete(nil, rids[0]); err != nil {
		t.Fatal(err)
	}
	if err := f.Delete(nil, rids[0]); !errors.Is(err, ErrNotFound) {
		t.Errorf("2e Delete : err = %v, want ErrNotFound", err)
	}
}

// TestGetReturnsACopy : Get renvoie une copie (la doc le promet). Modifier le
// résultat ne doit pas changer le tuple stocké.
func TestGetReturnsACopy(t *testing.T) {
	f, _ := newFile(t, 4)
	rids := insertN(t, f, 1)
	got, err := f.Get(rids[0])
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		got[i] = 'Z'
	}
	again, err := f.Get(rids[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, makeTuple(0)) {
		t.Error("modifier le résultat de Get a modifié la page")
	}
}

// TestOpenEmptyHeapThenInsert : rouvrir un heap qui ne contient aucun tuple.
//
//	Open doit trouver lastPage == firstPage (la seule page de la chaîne), pas
//	page.InvalidID : sinon le premier Insert échoue en cherchant la page InvalidID.
func TestOpenEmptyHeapThenInsert(t *testing.T) {
	f, pool := newFile(t, 3)
	g, err := Open(pool, f.firstPage, testRelID)
	if err != nil {
		t.Fatal(err)
	}
	if g.firstPage != f.firstPage || g.lastPage != f.firstPage {
		t.Errorf("first/last = %d/%d, want %d/%d", g.firstPage, g.lastPage, f.firstPage, f.firstPage)
	}
	rid, err := g.Insert(nil, []byte("x"))
	if err != nil {
		t.Fatalf("Insert après Open : %v", err)
	}
	if got, err := g.Get(rid); err != nil || string(got) != "x" {
		t.Errorf("Get = %q, %v", got, err)
	}
}

// TestOpenFindsLastPage : sur un heap de plusieurs pages, Open retrouve la
// dernière page de la chaîne (celle où NextPage == InvalidID).
//
//	Après Open, un Insert supplémentaire s'ajoute à la fin : le scan rend les 30
//	anciens tuples puis le nouveau, dans l'ordre.
func TestOpenFindsLastPage(t *testing.T) {
	f, pool := newFile(t, 4)
	insertN(t, f, 30)
	g, err := Open(pool, f.firstPage, testRelID)
	if err != nil {
		t.Fatal(err)
	}
	if g.lastPage != f.lastPage {
		t.Fatalf("lastPage = %d, want %d", g.lastPage, f.lastPage)
	}
	for i := 30; i < 40; i++ {
		if _, err := g.Insert(nil, makeTuple(i)); err != nil {
			t.Fatalf("Insert(%d) : %v", i, err)
		}
	}
	_, tuples := scanAll(t, g)
	if len(tuples) != 40 {
		t.Fatalf("scan = %d tuples, want 40", len(tuples))
	}
	for i, tuple := range tuples {
		if !bytes.Equal(tuple, makeTuple(i)) {
			t.Errorf("tuple %d incorrect", i)
		}
	}
}

// TestOpenLastPageWithoutLiveTuples : la dernière page de la chaîne ne contient
// plus aucun tuple vivant (tous supprimés). Open doit quand même la désigner
// comme lastPage : si on prenait la dernière page "qui a des tuples", le prochain
// débordement écraserait son NextPage et casserait la chaîne.
func TestOpenLastPageWithoutLiveTuples(t *testing.T) {
	f, pool := newFile(t, 4)
	rids := insertN(t, f, 30)
	last := f.lastPage
	kept := 0
	for i, rid := range rids {
		if rid.Page == last {
			if err := f.Delete(nil, rid); err != nil {
				t.Fatal(err)
			}
			continue
		}
		kept = i + 1 // les tuples gardés sont les premiers, dans l'ordre
	}
	if kept == 0 || kept == 30 {
		t.Fatalf("le scénario suppose plusieurs pages (kept = %d)", kept)
	}

	g, err := Open(pool, f.firstPage, testRelID)
	if err != nil {
		t.Fatal(err)
	}
	if g.lastPage != last {
		t.Fatalf("lastPage = %d, want %d (page vide mais bien dernière)", g.lastPage, last)
	}
	// On remplit au-delà de la page vide pour forcer un nouveau chaînage.
	for i := 100; i < 130; i++ {
		if _, err := g.Insert(nil, makeTuple(i)); err != nil {
			t.Fatalf("Insert(%d) : %v", i, err)
		}
	}
	_, tuples := scanAll(t, g)
	if len(tuples) != kept+30 {
		t.Fatalf("scan = %d tuples, want %d (chaîne cassée ?)", len(tuples), kept+30)
	}
	for i, tuple := range tuples {
		want := makeTuple(i)
		if i >= kept {
			want = makeTuple(100 + i - kept)
		}
		if !bytes.Equal(tuple, want) {
			t.Errorf("tuple %d incorrect", i)
		}
	}
}

// TestOpenAfterRestart : vraie réouverture. On écrit, on vide le pool sur disque,
// on ferme le fichier, puis on le rouvre avec un NOUVEAU disk manager et un NOUVEAU
// pool : Open(pool, firstPage) retrouve toutes les lignes.
func TestOpenAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	dm, err := disk.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	pool := buffer.New(dm, 4)
	f, err := New(pool, testRelID)
	if err != nil {
		t.Fatal(err)
	}
	insertN(t, f, 30)
	if err := pool.FlushAll(); err != nil {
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
	g, err := Open(buffer.New(dm2, 4), f.firstPage, testRelID)
	if err != nil {
		t.Fatal(err)
	}
	_, tuples := scanAll(t, g)
	if len(tuples) != 30 {
		t.Fatalf("scan = %d tuples, want 30", len(tuples))
	}
	for i, tuple := range tuples {
		if !bytes.Equal(tuple, makeTuple(i)) {
			t.Errorf("tuple %d incorrect", i)
		}
	}
}

// TestOpenNoPinLeak : Open lit les headers d'une table plus grande que le pool
// (3 frames, ~8 pages) en n'épinglant qu'une page à la fois, et n'en laisse
// aucune épinglée.
func TestOpenNoPinLeak(t *testing.T) {
	const poolSize = 3
	f, pool := newFile(t, poolSize)
	insertN(t, f, 60)
	if _, err := Open(pool, f.firstPage, testRelID); err != nil {
		t.Fatal(err)
	}
	assertNoPinLeak(t, pool, poolSize)
}

// TestOpenUnknownPage : une première page qui n'existe pas -> erreur, et aucune
// page n'est restée épinglée.
func TestOpenUnknownPage(t *testing.T) {
	const poolSize = 3
	_, pool := newFile(t, poolSize)
	if _, err := Open(pool, 9999, testRelID); err == nil {
		t.Error("Open d'une page inexistante doit renvoyer une erreur")
	}
	assertNoPinLeak(t, pool, poolSize)
}
