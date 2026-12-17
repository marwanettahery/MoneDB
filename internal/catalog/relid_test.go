package catalog

import (
	"path/filepath"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/types"
)

// TestTableIDs : every table gets a RelID, never 0, different from the others,
// and GetTable and ListTables report the same one.
func TestTableIDs(t *testing.T) {
	c := newCatalog(t)
	seen := map[uint32]string{}
	for _, name := range []string{"users", "orders", "items", "logs"} {
		tbl, err := c.CreateTable(nil, name, usersCols)
		if err != nil {
			t.Fatal(err)
		}
		if tbl.ID == 0 {
			t.Fatalf("%s: ID = 0", name)
		}
		if other, dup := seen[tbl.ID]; dup {
			t.Fatalf("%s and %s share the ID %d", name, other, tbl.ID)
		}
		seen[tbl.ID] = name

		got, err := c.GetTable(name)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != tbl.ID {
			t.Errorf("%s: GetTable ID = %d, CreateTable ID = %d", name, got.ID, tbl.ID)
		}
	}
	for _, tbl := range c.ListTables() {
		if seen[tbl.ID] != tbl.Name {
			t.Errorf("ListTables: %s has the ID %d, which is the ID of %q", tbl.Name, tbl.ID, seen[tbl.ID])
		}
	}
}

// TestTableIDNotReusedAfterDrop : a table created after another one was dropped
// does not get the ID of the dropped one (the log would confuse them).
func TestTableIDNotReusedAfterDrop(t *testing.T) {
	c := newCatalog(t)
	a, err := c.CreateTable(nil, "a", usersCols)
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.CreateTable(nil, "b", usersCols)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.DropTable(nil, "b"); err != nil {
		t.Fatal(err)
	}
	d, err := c.CreateTable(nil, "d", usersCols)
	if err != nil {
		t.Fatal(err)
	}
	if d.ID == 0 || d.ID == a.ID || d.ID == b.ID {
		t.Errorf("IDs: a = %d, dropped b = %d, new d = %d: d must be new", a.ID, b.ID, d.ID)
	}
	// The same name again is a new table.
	b2, err := c.CreateTable(nil, "b", usersCols)
	if err != nil {
		t.Fatal(err)
	}
	if b2.ID == 0 || b2.ID == a.ID || b2.ID == b.ID || b2.ID == d.ID {
		t.Errorf("IDs: a = %d, old b = %d, d = %d, new b = %d: the new b must be new", a.ID, b.ID, d.ID, b2.ID)
	}
}

// TestTableIDPersists : the IDs are the same after reopening the database, and
// a table created after that does not take one that is used.
func TestTableIDPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	c, closeDB := openDB(t, path)
	defer closeDB()
	ids := map[string]uint32{}
	for _, name := range []string{"users", "tmp", "orders"} {
		tbl, err := c.CreateTable(nil, name, usersCols)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = tbl.ID
	}
	if err := c.DropTable(nil, "tmp"); err != nil {
		t.Fatal(err)
	}
	delete(ids, "tmp")
	closeDB()

	c2, closeDB2 := openDB(t, path)
	defer closeDB2()
	for name, want := range ids {
		got, err := c2.GetTable(name)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != want || got.ID == 0 {
			t.Errorf("%s: ID after reopening = %d, want %d", name, got.ID, want)
		}
	}
	fresh, err := c2.CreateTable(nil, "fresh", []Column{{Name: "x", Type: types.Int}})
	if err != nil {
		t.Fatal(err)
	}
	if fresh.ID == 0 {
		t.Error("fresh: ID = 0")
	}
	for name, id := range ids {
		if fresh.ID == id {
			t.Errorf("fresh has the ID %d of %s", id, name)
		}
	}
}

// TestEncodeDecodeTableID : the ID is part of the stored description.
func TestEncodeDecodeTableID(t *testing.T) {
	in := &Table{ID: 0xCAFE0042, Name: "users", Columns: usersCols, FirstPage: 7}
	out, err := decodeTable(encodeTable(in))
	if err != nil {
		t.Fatal(err)
	}
	if out.ID != in.ID {
		t.Errorf("ID = %#x, want %#x", out.ID, in.ID)
	}
}
