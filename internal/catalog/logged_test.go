package catalog

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/storage/buffer"
	"github.com/marwanettahery/MoneDB/internal/storage/disk"
	"github.com/marwanettahery/MoneDB/internal/storage/heap"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/types"
	"github.com/marwanettahery/MoneDB/internal/wal"
)

// logged is a catalog with a real write-ahead log and a transaction manager.
type logged struct {
	c   *Catalog
	log *wal.Log
	mgr *txn.Manager
}

func newLogged(t *testing.T) *logged {
	t.Helper()
	dm, err := disk.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	l, err := wal.Open(t.TempDir(), wal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	c, err := Open(buffer.New(dm, 16))
	if err != nil {
		t.Fatal(err)
	}
	return &logged{c: c, log: l, mgr: txn.NewManager(l, 1)}
}

// bodies flushes the log and returns the bodies of its records.
func (e *logged) bodies(t *testing.T) []wal.Body {
	t.Helper()
	if err := e.log.Flush(e.log.EndLSN()); err != nil {
		t.Fatal(err)
	}
	r, err := e.log.NewReader(wal.FirstLSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	var out []wal.Body
	for r.Next() {
		b, err := wal.DecodeBody(r.Record())
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// flaky is a Logger that fails at its failAt-th Append.
type flaky struct {
	inner  heap.Logger
	failAt int
	n      int
}

var errBoom = errors.New("boom")

func (l *flaky) Append(b wal.Body) (wal.LSN, error) {
	l.n++
	if l.n == l.failAt {
		return wal.InvalidLSN, errBoom
	}
	return l.inner.Append(b)
}

// TestCreateTableIsLogged : a CreateTable record for the table, then the insert
// of its description in the system heap.
func TestCreateTableIsLogged(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	tbl, err := e.c.CreateTable(tx, "users", usersCols)
	if err != nil {
		t.Fatal(err)
	}

	bodies := e.bodies(t)
	if len(bodies) != 2 {
		t.Fatalf("%d records, want 2: %+v", len(bodies), bodies)
	}
	create, ok := bodies[0].(wal.CreateTable)
	if !ok {
		t.Fatalf("first body = %+v, want a CreateTable", bodies[0])
	}
	if create.RelID != tbl.ID || create.FirstPage != uint32(tbl.FirstPage) || create.Name != "users" || len(create.Columns) != len(usersCols) {
		t.Errorf("CreateTable = %+v, want the table %+v", create, tbl)
	}
	for i, col := range create.Columns {
		if col.Name != usersCols[i].Name || col.Type != uint8(usersCols[i].Type) {
			t.Errorf("column %d = %+v, want %+v", i, col, usersCols[i])
		}
	}
	ins, ok := bodies[1].(wal.Insert)
	if !ok {
		t.Fatalf("second body = %+v, want an Insert", bodies[1])
	}
	if ins.RelID != SystemRelID || ins.Page != uint32(SystemPage) {
		t.Errorf("Insert = RelID %d page %d, want the system heap (RelID %d, page %d)", ins.RelID, ins.Page, SystemRelID, SystemPage)
	}
	if !bytes.Equal(ins.Tuple, encodeTable(tbl)) {
		t.Errorf("the tuple of the Insert is not the description of the table")
	}
}

// TestDropTableIsLogged : a DropTable record, and the delete of the description
// from the system heap, which carries the description that was there.
func TestDropTableIsLogged(t *testing.T) {
	e := newLogged(t)
	tbl, err := e.c.CreateTable(nil, "users", usersCols) // not logged: the test is about the drop
	if err != nil {
		t.Fatal(err)
	}
	tx := e.mgr.Begin()
	if err := e.c.DropTable(tx, "users"); err != nil {
		t.Fatal(err)
	}

	bodies := e.bodies(t)
	if len(bodies) != 2 {
		t.Fatalf("%d records, want 2: %+v", len(bodies), bodies)
	}
	if drop, ok := bodies[0].(wal.DropTable); !ok || drop.RelID != tbl.ID {
		t.Errorf("first body = %+v, want DropTable of the RelID %d", bodies[0], tbl.ID)
	}
	del, ok := bodies[1].(wal.Delete)
	if !ok {
		t.Fatalf("second body = %+v, want a Delete", bodies[1])
	}
	if del.RelID != SystemRelID || del.Page != uint32(SystemPage) {
		t.Errorf("Delete = RelID %d page %d, want the system heap", del.RelID, del.Page)
	}
	if !bytes.Equal(del.Tuple, encodeTable(tbl)) {
		t.Errorf("the tuple of the Delete is not the description of the table")
	}
}

// TestNoLoggerNoRecord : with a nil Logger, nothing is logged.
func TestNoLoggerNoRecord(t *testing.T) {
	e := newLogged(t)
	if _, err := e.c.CreateTable(nil, "users", usersCols); err != nil {
		t.Fatal(err)
	}
	if err := e.c.DropTable(nil, "users"); err != nil {
		t.Fatal(err)
	}
	if got := e.bodies(t); len(got) != 0 {
		t.Errorf("%d records, want none", len(got))
	}
}

// TestRejectedDDLIsNotLogged : a statement that fails because of its arguments
// writes nothing.
func TestRejectedDDLIsNotLogged(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	if _, err := e.c.CreateTable(nil, "users", usersCols); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.CreateTable(tx, "users", usersCols); !errors.Is(err, ErrTableExists) {
		t.Errorf("CreateTable twice: err = %v, want ErrTableExists", err)
	}
	if _, err := e.c.CreateTable(tx, "", usersCols); !errors.Is(err, ErrInvalidSchema) {
		t.Errorf("CreateTable with no name: err = %v, want ErrInvalidSchema", err)
	}
	if err := e.c.DropTable(tx, "nope"); !errors.Is(err, ErrTableNotFound) {
		t.Errorf("DropTable of an unknown table: err = %v, want ErrTableNotFound", err)
	}
	if got := e.bodies(t); len(got) != 0 {
		t.Errorf("%d records, want none: %+v", len(got), got)
	}
	if tx.LastLSN() != wal.InvalidLSN {
		t.Errorf("the transaction wrote something (LastLSN %d)", tx.LastLSN())
	}
}

// TestCreateTableLogFailure : if a record cannot be written, the table does not
// exist, and the name can be used again.
func TestCreateTableLogFailure(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		e := newLogged(t)
		tx := e.mgr.Begin()
		if _, err := e.c.CreateTable(&flaky{inner: tx, failAt: failAt}, "users", usersCols); !errors.Is(err, errBoom) {
			t.Fatalf("failAt %d: err = %v, want the error of the log", failAt, err)
		}
		if _, err := e.c.GetTable("users"); !errors.Is(err, ErrTableNotFound) {
			t.Errorf("failAt %d: GetTable: err = %v, want ErrTableNotFound", failAt, err)
		}
		if got := len(e.c.ListTables()); got != 0 {
			t.Errorf("failAt %d: %d tables, want 0", failAt, got)
		}
		tbl, err := e.c.CreateTable(tx, "users", usersCols)
		if err != nil {
			t.Fatalf("failAt %d: CreateTable again: %v", failAt, err)
		}
		if tbl.ID == 0 {
			t.Errorf("failAt %d: the table has the ID 0", failAt)
		}
	}
}

// TestDropTableLogFailure : if a record cannot be written, the table is still
// there, with its rows.
func TestDropTableLogFailure(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		e := newLogged(t)
		tbl, err := e.c.CreateTable(nil, "users", usersCols)
		if err != nil {
			t.Fatal(err)
		}
		rid, err := tbl.Heap().Insert(nil, []byte("alice"))
		if err != nil {
			t.Fatal(err)
		}
		tx := e.mgr.Begin()
		if err := e.c.DropTable(&flaky{inner: tx, failAt: failAt}, "users"); !errors.Is(err, errBoom) {
			t.Fatalf("failAt %d: err = %v, want the error of the log", failAt, err)
		}
		got, err := e.c.GetTable("users")
		if err != nil {
			t.Fatalf("failAt %d: GetTable: %v", failAt, err)
		}
		if v, err := got.Heap().Get(rid); err != nil || string(v) != "alice" {
			t.Errorf("failAt %d: Get = %q, %v", failAt, v, err)
		}
		if err := e.c.DropTable(tx, "users"); err != nil {
			t.Errorf("failAt %d: DropTable again: %v", failAt, err)
		}
	}
}

// TestColumnTypesAreLogged : the numeric value of the types is what is logged.
func TestColumnTypesAreLogged(t *testing.T) {
	e := newLogged(t)
	tx := e.mgr.Begin()
	cols := []Column{{Name: "a", Type: types.Int}, {Name: "b", Type: types.Text}, {Name: "c", Type: types.Bool}}
	if _, err := e.c.CreateTable(tx, "t", cols); err != nil {
		t.Fatal(err)
	}
	bodies := e.bodies(t)
	if len(bodies) == 0 {
		t.Fatal("no record")
	}
	create, ok := bodies[0].(wal.CreateTable)
	if !ok || len(create.Columns) != len(cols) {
		t.Fatalf("first body = %+v, want a CreateTable with %d columns", bodies[0], len(cols))
	}
	for i, col := range create.Columns {
		if col.Type != uint8(cols[i].Type) || col.Type == 0 {
			t.Errorf("column %d: logged type %d, want %d", i, col.Type, cols[i].Type)
		}
	}
}
