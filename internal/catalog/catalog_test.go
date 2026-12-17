package catalog

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/types"
)

var usersCols = []Column{
	{Name: "id", Type: types.Int},
	{Name: "name", Type: types.Text},
	{Name: "active", Type: types.Bool},
}

// openDB ouvre (ou rouvre) la base stockée dans path avec un pool de 16 frames,
// et renvoie un catalogue prêt à l'emploi. La fonction close simule un arrêt
// propre : elle vide le pool sur disque puis ferme le fichier.
func openDB(t *testing.T, path string) (*Catalog, func()) {
	t.Helper()
	dm, err := disk.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	pool := buffer.New(dm, 16)
	c, err := Open(pool)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	closed := false
	closeDB := func() {
		if closed { // idempotent: called explicitly by the test and by defer
			return
		}
		closed = true
		if err := pool.FlushAll(); err != nil {
			t.Fatalf("FlushAll: %v", err)
		}
		if err := dm.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	return c, closeDB
}

// newCatalog : une base neuve dans un dossier temporaire.
func newCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, closeDB := openDB(t, filepath.Join(t.TempDir(), "test.db"))
	t.Cleanup(closeDB)
	return c
}

// TestCreateAndGetTable : le cas de base.
//
//	CreateTable("users", colonnes) puis GetTable("users") rendent une table avec
//	le même nom, les mêmes colonnes dans le même ordre, et un heap utilisable.
func TestCreateAndGetTable(t *testing.T) {
	c := newCatalog(t)
	created, err := c.CreateTable(nil, "users", usersCols)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.GetTable("users")
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []*Table{created, got} {
		if tbl.Name != "users" {
			t.Errorf("Name = %q", tbl.Name)
		}
		if !reflect.DeepEqual(tbl.Columns, usersCols) {
			t.Errorf("Columns = %+v, want %+v", tbl.Columns, usersCols)
		}
		if tbl.Heap() == nil {
			t.Error("Heap() = nil")
		}
	}
	if created.FirstPage != got.FirstPage {
		t.Errorf("FirstPage diffère : %d et %d", created.FirstPage, got.FirstPage)
	}
}

// TestCreateTableDuplicate : le nom d'une table est unique -> ErrTableExists.
// Le nom est sensible à la casse : "Users" et "users" sont deux tables.
func TestCreateTableDuplicate(t *testing.T) {
	c := newCatalog(t)
	if _, err := c.CreateTable(nil, "users", usersCols); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateTable(nil, "users", usersCols); !errors.Is(err, ErrTableExists) {
		t.Errorf("err = %v, want ErrTableExists", err)
	}
	if _, err := c.CreateTable(nil, "Users", usersCols); err != nil {
		t.Errorf("Users et users doivent être distinctes : %v", err)
	}
}

// TestCreateTableInvalidSchema : tout schéma invalide -> ErrInvalidSchema,
// et rien ne doit être créé (GetTable ne trouve pas la table ensuite).
func TestCreateTableInvalidSchema(t *testing.T) {
	cases := []struct {
		name  string
		table string
		cols  []Column
	}{
		{"nom de table vide", "", usersCols},
		{"aucune colonne", "t", nil},
		{"nom de colonne vide", "t", []Column{{Name: "", Type: types.Int}}},
		{"colonnes en double", "t", []Column{{"a", types.Int}, {"a", types.Text}}},
		{"type invalide", "t", []Column{{Name: "a", Type: types.Invalid}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newCatalog(t)
			if _, err := c.CreateTable(nil, tc.table, tc.cols); !errors.Is(err, ErrInvalidSchema) {
				t.Fatalf("err = %v, want ErrInvalidSchema", err)
			}
			if _, err := c.GetTable(tc.table); !errors.Is(err, ErrTableNotFound) {
				t.Errorf("la table a été créée malgré l'erreur : %v", err)
			}
		})
	}
}

// TestGetTableNotFound : table inconnue -> ErrTableNotFound.
func TestGetTableNotFound(t *testing.T) {
	c := newCatalog(t)
	if _, err := c.GetTable("nope"); !errors.Is(err, ErrTableNotFound) {
		t.Errorf("err = %v, want ErrTableNotFound", err)
	}
}

// TestListTables : toutes les tables, triées par nom (ordre déterministe,
// peu importe l'ordre de création). Une base vide -> liste vide.
func TestListTables(t *testing.T) {
	c := newCatalog(t)
	if got := c.ListTables(); len(got) != 0 {
		t.Fatalf("base neuve : %d tables", len(got))
	}
	for _, name := range []string{"orders", "users", "accounts"} {
		if _, err := c.CreateTable(nil, name, usersCols); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for _, tbl := range c.ListTables() {
		names = append(names, tbl.Name)
	}
	want := []string{"accounts", "orders", "users"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("ListTables = %v, want %v", names, want)
	}
}

// TestDropTable : après DropTable la table n'existe plus, un 2e DropTable
// renvoie ErrTableNotFound, et le nom peut être réutilisé avec un autre schéma.
func TestDropTable(t *testing.T) {
	c := newCatalog(t)
	if _, err := c.CreateTable(nil, "users", usersCols); err != nil {
		t.Fatal(err)
	}
	if err := c.DropTable(nil, "users"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetTable("users"); !errors.Is(err, ErrTableNotFound) {
		t.Errorf("GetTable après Drop : err = %v", err)
	}
	if err := c.DropTable(nil, "users"); !errors.Is(err, ErrTableNotFound) {
		t.Errorf("2e DropTable : err = %v, want ErrTableNotFound", err)
	}
	other := []Column{{Name: "x", Type: types.Int}}
	tbl, err := c.CreateTable(nil, "users", other)
	if err != nil {
		t.Fatalf("recréation : %v", err)
	}
	if !reflect.DeepEqual(tbl.Columns, other) {
		t.Errorf("la nouvelle table a gardé l'ancien schéma : %+v", tbl.Columns)
	}
}

// TestTablesHaveSeparateHeaps : chaque table a son propre heap file.
// Une ligne insérée dans "a" ne doit pas apparaître dans le scan de "b".
func TestTablesHaveSeparateHeaps(t *testing.T) {
	c := newCatalog(t)
	a, err := c.CreateTable(nil, "a", usersCols)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.CreateTable(nil, "b", usersCols)
	if err != nil {
		t.Fatal(err)
	}
	if a.FirstPage == b.FirstPage {
		t.Fatal("a et b partagent la même première page")
	}
	if _, err := a.Heap().Insert(nil, []byte("row of a")); err != nil {
		t.Fatal(err)
	}
	it := b.Heap().Scan()
	defer it.Close()
	if it.Next() {
		t.Error("la table b contient une ligne de a")
	}
}

// TestPersistAcrossReopen : le catalogue survit à une réouverture.
//
//	Créer deux tables, insérer une ligne dans l'une, fermer la base proprement,
//	la rouvrir : les tables, leurs schémas et leurs lignes sont toujours là, et
//	une table supprimée avant l'arrêt ne revient pas.
func TestPersistAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	c, closeDB := openDB(t, path)
	defer closeDB()
	users, err := c.CreateTable(nil, "users", usersCols)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateTable(nil, "tmp", usersCols); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateTable(nil, "orders", []Column{{Name: "total", Type: types.Int}}); err != nil {
		t.Fatal(err)
	}
	if err := c.DropTable(nil, "tmp"); err != nil {
		t.Fatal(err)
	}
	if _, err := users.Heap().Insert(nil, []byte("alice")); err != nil {
		t.Fatal(err)
	}
	closeDB()

	c2, closeDB2 := openDB(t, path)
	defer closeDB2()
	got, err := c2.GetTable("users")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Columns, usersCols) || got.FirstPage != users.FirstPage {
		t.Errorf("schéma ou première page différents après réouverture : %+v", got)
	}
	it := got.Heap().Scan()
	defer it.Close()
	if !it.Next() {
		t.Fatal("la ligne insérée a disparu")
	}
	if _, tuple := it.Tuple(); string(tuple) != "alice" {
		t.Errorf("tuple = %q", tuple)
	}
	if _, err := c2.GetTable("tmp"); !errors.Is(err, ErrTableNotFound) {
		t.Errorf("la table supprimée est revenue : %v", err)
	}
	var names []string
	for _, tbl := range c2.ListTables() {
		names = append(names, tbl.Name)
	}
	if want := []string{"orders", "users"}; !reflect.DeepEqual(names, want) {
		t.Errorf("ListTables = %v, want %v", names, want)
	}
}

// TestManyTables : 200 tables font déborder la première page du heap système
// (le catalogue lui-même occupe plusieurs pages). Elles doivent toutes être
// retrouvées après réouverture.
func TestManyTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	c, closeDB := openDB(t, path)
	defer closeDB()
	const n = 200
	for i := range n {
		cols := []Column{{Name: fmt.Sprintf("col_%0300d", i), Type: types.Int}}
		if _, err := c.CreateTable(nil, fmt.Sprintf("table_%03d", i), cols); err != nil {
			t.Fatalf("CreateTable %d: %v", i, err)
		}
	}
	closeDB()

	c2, closeDB2 := openDB(t, path)
	defer closeDB2()
	if got := len(c2.ListTables()); got != n {
		t.Fatalf("%d tables après réouverture, want %d", got, n)
	}
	if _, err := c2.GetTable("table_199"); err != nil {
		t.Errorf("table_199 introuvable : %v", err)
	}
}

// TestColumnIndex : position (à partir de 0) d'une colonne par son nom.
func TestColumnIndex(t *testing.T) {
	c := newCatalog(t)
	tbl, err := c.CreateTable(nil, "users", usersCols)
	if err != nil {
		t.Fatal(err)
	}
	for i, col := range usersCols {
		if got, ok := tbl.ColumnIndex(col.Name); !ok || got != i {
			t.Errorf("ColumnIndex(%q) = %d, %v ; want %d, true", col.Name, got, ok, i)
		}
	}
	if _, ok := tbl.ColumnIndex("missing"); ok {
		t.Error("ColumnIndex d'une colonne inconnue doit renvoyer false")
	}
}

// TestEncodeDecodeTable : encodeTable puis decodeTable redonnent la même
// description (nom, colonnes dans l'ordre, première page). Les noms peuvent
// contenir des caractères non ASCII et être vides côté colonnes n'est pas permis
// (déjà refusé par CreateTable) : on teste donc un nom accentué.
func TestEncodeDecodeTable(t *testing.T) {
	in := &Table{
		Name:      "clients_été",
		Columns:   []Column{{"id", types.Int}, {"prénom", types.Text}, {"ok", types.Bool}},
		FirstPage: 42,
	}
	out, err := decodeTable(encodeTable(in))
	if err != nil {
		t.Fatal(err)
	}
	if out.Name != in.Name || out.FirstPage != in.FirstPage || !reflect.DeepEqual(out.Columns, in.Columns) {
		t.Errorf("décodé = %+v, want %+v", out, in)
	}
}

// TestDecodeTableCorrupt : des octets tronqués ou vides ne doivent jamais faire
// paniquer decodeTable : ils renvoient ErrCorrupt.
func TestDecodeTableCorrupt(t *testing.T) {
	full := encodeTable(&Table{Name: "users", Columns: usersCols, FirstPage: 7})
	if _, err := decodeTable(nil); !errors.Is(err, ErrCorrupt) {
		t.Errorf("decodeTable(nil) : err = %v, want ErrCorrupt", err)
	}
	for cut := 1; cut < len(full); cut++ {
		if _, err := decodeTable(full[:cut]); !errors.Is(err, ErrCorrupt) {
			t.Errorf("tronqué à %d/%d octets : err = %v, want ErrCorrupt", cut, len(full), err)
		}
	}
}
