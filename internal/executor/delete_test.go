package executor

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/row"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
)

// remaining returns the ids that are still in users, in storage order.
func remaining(t *testing.T, e *Executor) []int64 {
	t.Helper()
	return ids(run(t, e, "SELECT id FROM users"))
}

func TestMatchingRIDs(t *testing.T) {
	e := withFiveUsers(t)
	table, err := e.cat.GetTable("users")
	if err != nil {
		t.Fatal(err)
	}
	schema := schemaTypes(table)

	where := func(sql string) ast.Expr {
		return parseSelect(t, "SELECT id FROM users WHERE "+sql).(*ast.SelectStmt).Where
	}
	tests := []struct {
		name  string
		where ast.Expr
		want  []int64 // the ids of the rows the RIDs point to
	}{
		{"nil matches every row", nil, []int64{1, 2, 3, 4, 5}},
		{"comparison", where("id > 2"), []int64{3, 4, 5}},
		{"boolean column", where("active"), []int64{1, 3}},
		{"NULL condition is not a match", where("NOT active"), []int64{2, 4}},
		{"AND / OR", where("id = 1 OR id = 5"), []int64{1, 5}},
		{"nothing matches", where("id > 100"), []int64{}},
	}
	for _, tt := range tests {
		rids, err := matchingRIDs(table, tt.where)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		got := make([]int64, 0, len(rids))
		for _, rid := range rids {
			tuple, err := table.Heap().Get(rid)
			if err != nil {
				t.Fatalf("%s: Get(%v): %v", tt.name, rid, err)
			}
			values, err := row.Decode(schema, tuple)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, values[0].Int())
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: ids = %v, want %v", tt.name, got, tt.want)
		}
	}

	// it only reads: all five rows are still there
	if got := remaining(t, e); len(got) != 5 {
		t.Errorf("matchingRIDs deleted rows: %v left", got)
	}
}

func TestMatchingRIDsErrors(t *testing.T) {
	e := withFiveUsers(t)
	table, err := e.cat.GetTable("users")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		where string
		want  error
	}{
		{"unknown column", "zzz = 1", ErrUnknownColumn},
		{"type mismatch", "id = 'x'", ErrTypeMismatch},
		{"not a boolean", "id", ErrTypeMismatch},
		{"float", "id = 1.5", ErrUnsupported},
	}
	for _, tt := range tests {
		w := parseSelect(t, "SELECT id FROM users WHERE "+tt.where).(*ast.SelectStmt).Where
		if _, err := matchingRIDs(table, w); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
}

func TestDelete(t *testing.T) {
	tests := []struct {
		query        string
		wantAffected int
		wantLeft     []int64
	}{
		{"DELETE FROM users WHERE id = 2", 1, []int64{1, 3, 4, 5}},
		{"DELETE FROM users WHERE id > 2", 3, []int64{1, 2}},
		{"DELETE FROM users WHERE id >= 1", 5, []int64{}},
		{"DELETE FROM users WHERE name = 'carol'", 1, []int64{1, 2, 4, 5}},
		{"DELETE FROM users WHERE active", 2, []int64{2, 4, 5}},
		// the row whose active is NULL is neither active nor not active
		{"DELETE FROM users WHERE NOT active", 2, []int64{1, 3, 5}},
		{"DELETE FROM users WHERE id = 1 OR id = 5", 2, []int64{2, 3, 4}},
		{"DELETE FROM users WHERE id > 1 AND NOT (name = 'bob')", 2, []int64{1, 2, 5}},
		{"DELETE FROM users WHERE (id = 2 OR id = 3) AND active", 1, []int64{1, 2, 4, 5}},
		{"DELETE FROM users WHERE name = NULL", 0, []int64{1, 2, 3, 4, 5}},
		{"DELETE FROM users WHERE TRUE", 5, []int64{}},
		{"DELETE FROM users WHERE FALSE", 0, []int64{1, 2, 3, 4, 5}},
		// no condition: every row
		{"DELETE FROM users", 5, []int64{}},
		// a condition that matches nothing is not an error
		{"DELETE FROM users WHERE id = 99", 0, []int64{1, 2, 3, 4, 5}},
	}
	for _, tt := range tests {
		e := withFiveUsers(t)
		res := run(t, e, tt.query)
		if res.Affected != tt.wantAffected {
			t.Errorf("%s: Affected = %d, want %d", tt.query, res.Affected, tt.wantAffected)
		}
		if len(res.Rows) != 0 || len(res.Columns) != 0 {
			t.Errorf("%s: a DELETE returns no rows, got columns %v rows %v", tt.query, res.Columns, res.Rows)
		}
		if got := remaining(t, e); !reflect.DeepEqual(got, tt.wantLeft) {
			t.Errorf("%s: left %v, want %v", tt.query, got, tt.wantLeft)
		}
	}
}

func TestDeleteTwiceDeletesNothingTheSecondTime(t *testing.T) {
	e := withFiveUsers(t)
	if res := run(t, e, "DELETE FROM users WHERE id < 3"); res.Affected != 2 {
		t.Fatalf("first DELETE: Affected = %d, want 2", res.Affected)
	}
	if res := run(t, e, "DELETE FROM users WHERE id < 3"); res.Affected != 0 {
		t.Errorf("second DELETE: Affected = %d, want 0", res.Affected)
	}
}

func TestDeleteOnlyTouchesItsTable(t *testing.T) {
	e := withFiveUsers(t)
	run(t, e, "CREATE TABLE logs (id INT)")
	run(t, e, "INSERT INTO logs VALUES (1), (2), (3)")

	if res := run(t, e, "DELETE FROM logs WHERE id = 2"); res.Affected != 1 {
		t.Errorf("Affected = %d, want 1", res.Affected)
	}
	if got := remaining(t, e); len(got) != 5 {
		t.Errorf("users lost rows: %v", got)
	}
	if got := ids(run(t, e, "SELECT id FROM logs")); !reflect.DeepEqual(got, []int64{1, 3}) {
		t.Errorf("logs = %v, want [1 3]", got)
	}
}

func TestDeleteThenInsert(t *testing.T) {
	e := withFiveUsers(t)
	run(t, e, "DELETE FROM users")
	if got := remaining(t, e); len(got) != 0 {
		t.Fatalf("after DELETE: %v", got)
	}
	run(t, e, "INSERT INTO users VALUES (10, 'zed', true)")
	if got := remaining(t, e); !reflect.DeepEqual(got, []int64{10}) {
		t.Errorf("after DELETE then INSERT: %v, want [10]", got)
	}
}

func TestDeleteErrors(t *testing.T) {
	tests := []struct {
		query string
		want  error
	}{
		{"DELETE FROM nope", catalog.ErrTableNotFound},
		{"DELETE FROM nope WHERE id = 1", catalog.ErrTableNotFound},
		{"DELETE FROM users WHERE zzz = 1", ErrUnknownColumn},
		{"DELETE FROM users WHERE id = 'x'", ErrTypeMismatch},
		{"DELETE FROM users WHERE id", ErrTypeMismatch},
		{"DELETE FROM users WHERE id = 1.5", ErrUnsupported},
		// both sides are always evaluated: the unknown column is found on the first row
		{"DELETE FROM users WHERE id = 1 OR zzz = 1", ErrUnknownColumn},
	}
	for _, tt := range tests {
		e := withFiveUsers(t)
		stmt := parseSelect(t, tt.query)
		if _, err := e.Execute(stmt); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.query, err, tt.want)
		}
		// a statement that fails deletes nothing
		if got := remaining(t, e); len(got) != 5 {
			t.Errorf("%s: failed but %d rows are left, want 5", tt.query, len(got))
		}
	}
}

func TestDeleteIsRepeatable(t *testing.T) {
	// Every DELETE must release the pages it pins: the test pool has 16 frames.
	e := withUsers(t)
	for i := range 100 {
		mustExec(t, e, insertUsers(userRow(int64(i), "x", true)))
		if res := run(t, e, "DELETE FROM users WHERE active"); res.Affected != 1 {
			t.Fatalf("round %d: Affected = %d, want 1", i, res.Affected)
		}
	}
	if got := remaining(t, e); len(got) != 0 {
		t.Errorf("rows left: %v", got)
	}
}

func TestDeleteOnManyRows(t *testing.T) {
	// 500 rows span several pages, and the delete crosses page boundaries.
	e := withUsers(t)
	var rows [][]ast.Expr
	for i := range 500 {
		rows = append(rows, userRow(int64(i), "user", i%2 == 0))
	}
	mustExec(t, e, insertUsers(rows...))

	if res := run(t, e, "DELETE FROM users WHERE id < 250"); res.Affected != 250 {
		t.Errorf("Affected = %d, want 250", res.Affected)
	}
	if got := remaining(t, e); len(got) != 250 || got[0] != 250 || got[len(got)-1] != 499 {
		t.Errorf("after the first DELETE: %d rows, want ids 250..499", len(got))
	}
	if res := run(t, e, "DELETE FROM users WHERE active"); res.Affected != 125 {
		t.Errorf("Affected = %d, want 125", res.Affected)
	}
	if res := run(t, e, "DELETE FROM users"); res.Affected != 125 {
		t.Errorf("Affected = %d, want 125", res.Affected)
	}
	if got := remaining(t, e); len(got) != 0 {
		t.Errorf("%d rows left, want 0", len(got))
	}
}

func TestDeletePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	e, closeDB := openDB(t, path)
	run(t, e, "CREATE TABLE users (id INT, name TEXT, active BOOLEAN)")
	run(t, e, "INSERT INTO users VALUES (1, 'alice', true), (2, 'bob', false), (3, 'carol', true)")
	run(t, e, "DELETE FROM users WHERE id = 2")
	closeDB()

	e2, closeDB2 := openDB(t, path)
	defer closeDB2()
	if got := remaining(t, e2); !reflect.DeepEqual(got, []int64{1, 3}) {
		t.Errorf("after reopen: %v, want [1 3]", got)
	}
}
