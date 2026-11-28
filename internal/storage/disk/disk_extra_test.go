package disk

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/page"
)

// openTemp ouvre un Manager sur un fichier "test.db" neuf dans un dossier temporaire
// (supprimé à la fin du test) et le ferme automatiquement via t.Cleanup.
// Renvoie aussi le chemin, pour pouvoir inspecter ou rouvrir le fichier.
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

// TestOpenNewFileIsEmpty : un fichier qui n'existe pas encore est créé vide.
//
//	Attendu : Open réussit et NumPages() == 0.
//
// Il faut : os.O_CREATE dans Open, et NumPages = taille du fichier / page.Size.
func TestOpenNewFileIsEmpty(t *testing.T) {
	m, _ := openTemp(t)
	if got := m.NumPages(); got != 0 {
		t.Errorf("NumPages = %d, want 0", got)
	}
}

// TestOpenErrors : Open refuse les chemins et fichiers invalides (3 cas).
//
//  1. dossier parent absent ("missing/test.db")    -> erreur
//  2. le chemin est un dossier, pas un fichier          -> erreur
//  3. fichier déjà présent, de taille page.Size+1 (pas un multiple de la taille de page,
//     donc fichier corrompu/tronqué)                    -> erreur
//
// Il faut : vérifier `taille % page.Size == 0` dans Open (cas 3), sinon NumPages()
// serait faux.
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

// TestAllocateSequentialIDs : chaque Allocate ajoute une page à la fin du fichier.
//
//	3 appels à Allocate -> les pages ont les IDs 0, 1, 2 (dans leur header),
//	NumPages() == 3 et le fichier fait exactement 3 * page.Size octets.
//
// Il faut : le nouvel ID = nombre de pages AVANT l'ajout, le compteur doit être
// initialisé dans Open, et le fichier est étendu d'une page (Truncate ou écriture).
// Si tu réserves la page 0 aux métadonnées, adapte ce test (IDs à partir de 1).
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

// TestWriteOverwritesPage : Write écrit la page à SA place dans le fichier, et Read la relit à
// l'identique.
//
//	Allocate -> Insert "v1" dans la page -> Write -> Read(0)
//	Attendu : la page relue est identique octet par octet (Data) et Get(0) == "v1".
//	NumPages() reste 1 : Write ne doit pas ajouter de page.
//
// Il faut : offset = id * page.Size dans Write ET dans Read (un offset = id seul
// écrase le début de la page 0 et donne un header corrompu à la lecture).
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

// TestWriteCorruptPage : Write refuse une page dont le header est invalide.
//
//	Une page toute à zéro (var p page.Page) -> Write renvoie page.ErrCorrupt
//	(on reconnaît l'erreur avec errors.Is).
//
// Il faut : lire p.Header() au début de Write et renvoyer son erreur telle quelle.
func TestWriteCorruptPage(t *testing.T) {
	m, _ := openTemp(t)
	var p page.Page // all zeroes: invalid header
	if err := m.Write(&p); !errors.Is(err, page.ErrCorrupt) {
		t.Errorf("Write of a corrupt page: error = %v, want page.ErrCorrupt", err)
	}
}

// TestPagesPersistAcrossReopen : les données survivent à Close + Open.
//
//	3 pages, chacune avec un tuple 'a', 'b', 'c' -> Write, Sync, Close
//	puis Open sur le même fichier :
//	  - NumPages() == 3 (le compteur est recalculé depuis la taille du fichier)
//	  - chaque page relue contient son tuple ('a' en page 0, 'b' en page 1, ...)
//
// Il faut : Open initialise le compteur depuis le fichier, Close/Sync ne perdent rien,
// et le fichier est créé avec les droits 0o644.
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

// TestOperationsOnClosedManager : après Close, plus aucune opération ne marche.
//
//	Read, Write, Allocate, Sync et un 2e Close renvoient tous une erreur
//	(ils ne doivent ni paniquer ni réussir).
//
// Il faut : propager les erreurs de *os.File ("file already closed") au lieu de les
// ignorer. Attention : NumPages() ne peut pas renvoyer d'erreur, donc elle ne doit pas
// être appelée par Read/Write (un panic ferait planter le test).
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
