package executor

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/storage/heap"
	"github.com/marwanettahery/MoneDB/internal/types"
)

// What withFiveUsers holds, as "name|active" by id.
func fiveUsers() map[int64]string {
	return map[int64]string{
		1: "alice|true",
		2: "bob|false",
		3: "carol|true",
		4: "dave|false",
		5: "NULL|NULL",
	}
}

// state returns the content of users as "name|active" by id. An UPDATE moves
// the rows it rewrites to the end of the table, so the tests compare contents,
// never the order of the rows.
func state(t *testing.T, e *Executor) map[int64]string {
	t.Helper()
	res := run(t, e, "SELECT id, name, active FROM users")
	out := make(map[int64]string, len(res.Rows))
	for _, r := range res.Rows {
		id := r[0].Int()
		if _, dup := out[id]; dup {
			t.Fatalf("id %d is in the table twice: an UPDATE must replace a row, not copy it", id)
		}
		out[id] = r[1].String() + "|" + r[2].String()
	}
	return out
}

// with returns a copy of base where the given ids hold the given content.
func with(base map[int64]string, changes map[int64]string) map[int64]string {
	out := make(map[int64]string, len(base))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range changes {
		out[k] = v
	}
	return out
}

func sortedIDs(t *testing.T, e *Executor) []int64 {
	t.Helper()
	got := remaining(t, e)
	slices.Sort(got)
	return got
}

func usersOf(t *testing.T, e *Executor) *catalog.Table {
	t.Helper()
	table, err := e.cat.GetTable("users")
	if err != nil {
		t.Fatal(err)
	}
	return table
}

// --- resolveSets and applySets ----------------------------------------------

func TestResolveSets(t *testing.T) {
	table := usersOf(t, withUsers(t)) // id INT, name TEXT, active BOOLEAN
	tests := []struct {
		name        string
		sets        []ast.Assignment
		wantIndexes []int
		wantValues  []types.Value
	}{
		{
			"one column",
			[]ast.Assignment{{Column: "name", Value: lit("zed")}},
			[]int{1}, vals(types.NewText("zed")),
		},
		{
			"the order of the statement is kept, not the order of the table",
			[]ast.Assignment{{Column: "active", Value: lit(false)}, {Column: "id", Value: lit(int64(7))}},
			[]int{2, 0}, vals(types.NewBool(false), types.NewInt(7)),
		},
		{
			"NULL fits a column of any type",
			[]ast.Assignment{{Column: "id", Value: lit(nil)}, {Column: "name", Value: lit(nil)}, {Column: "active", Value: lit(nil)}},
			[]int{0, 1, 2}, vals(types.Null(), types.Null(), types.Null()),
		},
	}
	for _, tt := range tests {
		indexes, values, err := resolveSets(table, tt.sets)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if !reflect.DeepEqual(indexes, tt.wantIndexes) {
			t.Errorf("%s: indexes = %v, want %v", tt.name, indexes, tt.wantIndexes)
		}
		if !reflect.DeepEqual(values, tt.wantValues) {
			t.Errorf("%s: values = %v, want %v", tt.name, values, tt.wantValues)
		}
	}
}

func TestResolveSetsErrors(t *testing.T) {
	table := usersOf(t, withUsers(t))
	tests := []struct {
		name string
		sets []ast.Assignment
		want error
	}{
		{"unknown column", []ast.Assignment{{Column: "zzz", Value: lit(int64(1))}}, ErrUnknownColumn},
		{"unknown column after a good one", []ast.Assignment{
			{Column: "id", Value: lit(int64(1))}, {Column: "zzz", Value: lit(int64(1))}}, ErrUnknownColumn},
		{"column set twice", []ast.Assignment{
			{Column: "id", Value: lit(int64(1))}, {Column: "id", Value: lit(int64(2))}}, ErrDuplicateColumn},
		{"TEXT into an INT column", []ast.Assignment{{Column: "id", Value: lit("x")}}, ErrTypeMismatch},
		{"INT into a TEXT column", []ast.Assignment{{Column: "name", Value: lit(int64(1))}}, ErrTypeMismatch},
		{"INT into a BOOLEAN column", []ast.Assignment{{Column: "active", Value: lit(int64(1))}}, ErrTypeMismatch},
		{"float", []ast.Assignment{{Column: "id", Value: lit(1.5)}}, ErrTypeMismatch},
		{"a column is not a value (yet)", []ast.Assignment{{Column: "name", Value: col("name")}}, ErrUnsupported},
		{"nil expression", []ast.Assignment{{Column: "name"}}, ErrUnsupported},
	}
	for _, tt := range tests {
		if _, _, err := resolveSets(table, tt.sets); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
}

func TestApplySets(t *testing.T) {
	old := vals(types.NewInt(1), types.NewText("alice"), types.NewBool(true))
	tests := []struct {
		name    string
		indexes []int
		values  []types.Value
		want    []types.Value
	}{
		{"one column", []int{1}, vals(types.NewText("zed")),
			vals(types.NewInt(1), types.NewText("zed"), types.NewBool(true))},
		{"two columns", []int{2, 0}, vals(types.NewBool(false), types.NewInt(9)),
			vals(types.NewInt(9), types.NewText("alice"), types.NewBool(false))},
		{"NULL", []int{1}, vals(types.Null()),
			vals(types.NewInt(1), types.Null(), types.NewBool(true))},
		{"nothing to set", nil, nil,
			vals(types.NewInt(1), types.NewText("alice"), types.NewBool(true))},
	}
	for _, tt := range tests {
		row := slices.Clone(old)
		got := applySets(row, tt.indexes, tt.values)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
		// the old version is untouched, and the new one is a different slice
		if !reflect.DeepEqual(row, old) {
			t.Errorf("%s: applySets modified its input: %v", tt.name, row)
		}
		if len(got) > 0 && &got[0] == &row[0] {
			t.Errorf("%s: applySets returned the slice it was given", tt.name)
		}
	}
}

// --- UPDATE ------------------------------------------------------------------

func TestUpdate(t *testing.T) {
	base := fiveUsers()
	tests := []struct {
		query        string
		wantAffected int
		want         map[int64]string
	}{
		{"UPDATE users SET name = 'zed' WHERE id = 2", 1, with(base, map[int64]string{2: "zed|false"})},
		{"UPDATE users SET name = 'zed', active = TRUE WHERE id = 2", 1, with(base, map[int64]string{2: "zed|true"})},
		{"UPDATE users SET active = FALSE WHERE active", 2,
			with(base, map[int64]string{1: "alice|false", 3: "carol|false"})},
		{"UPDATE users SET name = NULL WHERE id = 1", 1, with(base, map[int64]string{1: "NULL|true"})},
		// a NULL can be replaced by a value
		{"UPDATE users SET name = 'x', active = TRUE WHERE id = 5", 1, with(base, map[int64]string{5: "x|true"})},
		// the row whose active is NULL is neither active nor not active
		{"UPDATE users SET name = 'off' WHERE NOT active", 2,
			with(base, map[int64]string{2: "off|false", 4: "off|false"})},
		{"UPDATE users SET name = 'x' WHERE id = 1 OR id = 5", 2,
			with(base, map[int64]string{1: "x|true", 5: "x|NULL"})},
		{"UPDATE users SET name = 'x' WHERE (id = 2 OR id = 3) AND active", 1,
			with(base, map[int64]string{3: "x|true"})},
		{"UPDATE users SET active = TRUE WHERE id > 3", 2,
			with(base, map[int64]string{4: "dave|true", 5: "NULL|true"})},
		// the SET list is applied as a whole
		{"UPDATE users SET name = 'a', active = FALSE WHERE id = 1", 1, with(base, map[int64]string{1: "a|false"})},
		// no condition: every row
		{"UPDATE users SET name = 'same'", 5,
			map[int64]string{1: "same|true", 2: "same|false", 3: "same|true", 4: "same|false", 5: "same|NULL"}},
		// a value that does not change still counts as an updated row
		{"UPDATE users SET name = 'alice' WHERE id = 1", 1, base},
		// a condition that matches nothing is not an error
		{"UPDATE users SET name = 'x' WHERE id = 99", 0, base},
		{"UPDATE users SET name = 'x' WHERE name = NULL", 0, base},
		{"UPDATE users SET name = 'x' WHERE FALSE", 0, base},
		{"UPDATE users SET name = 'x' WHERE TRUE", 5,
			map[int64]string{1: "x|true", 2: "x|false", 3: "x|true", 4: "x|false", 5: "x|NULL"}},
	}
	for _, tt := range tests {
		e := withFiveUsers(t)
		res := run(t, e, tt.query)
		if res.Affected != tt.wantAffected {
			t.Errorf("%s: Affected = %d, want %d", tt.query, res.Affected, tt.wantAffected)
		}
		if len(res.Rows) != 0 || len(res.Columns) != 0 {
			t.Errorf("%s: an UPDATE returns no rows, got columns %v rows %v", tt.query, res.Columns, res.Rows)
		}
		if got := state(t, e); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s:\n got  %v\n want %v", tt.query, got, tt.want)
		}
	}
}

func TestUpdateTheKey(t *testing.T) {
	// the column of the WHERE can be the column that is set
	e := withFiveUsers(t)
	if res := run(t, e, "UPDATE users SET id = 10 WHERE id = 1"); res.Affected != 1 {
		t.Fatalf("Affected = %d, want 1", res.Affected)
	}
	if got := sortedIDs(t, e); !reflect.DeepEqual(got, []int64{2, 3, 4, 5, 10}) {
		t.Errorf("ids = %v, want [2 3 4 5 10]", got)
	}
	// the row moved with its other columns
	if got := state(t, e)[10]; got != "alice|true" {
		t.Errorf("row 10 = %q, want %q", got, "alice|true")
	}
}

func TestUpdateTwiceGivesTheSameResult(t *testing.T) {
	e := withFiveUsers(t)
	for range 2 {
		if res := run(t, e, "UPDATE users SET name = 'x' WHERE id <= 2"); res.Affected != 2 {
			t.Errorf("Affected = %d, want 2", res.Affected)
		}
	}
	want := with(fiveUsers(), map[int64]string{1: "x|true", 2: "x|false"})
	if got := state(t, e); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestUpdateOnlyTouchesItsTable(t *testing.T) {
	e := withFiveUsers(t)
	run(t, e, "CREATE TABLE logs (id INT, name TEXT)")
	run(t, e, "INSERT INTO logs VALUES (1, 'a'), (2, 'b')")

	if res := run(t, e, "UPDATE logs SET name = 'z' WHERE id = 2"); res.Affected != 1 {
		t.Errorf("Affected = %d, want 1", res.Affected)
	}
	if got := state(t, e); !reflect.DeepEqual(got, fiveUsers()) {
		t.Errorf("users changed: %v", got)
	}
	res := run(t, e, "SELECT name FROM logs WHERE id = 2")
	if len(res.Rows) != 1 || res.Rows[0][0].String() != "z" {
		t.Errorf("logs row 2 = %v, want z", res.Rows)
	}
}

func TestUpdateThenInsertAndDelete(t *testing.T) {
	e := withFiveUsers(t)
	run(t, e, "UPDATE users SET name = 'zed' WHERE id = 1")
	run(t, e, "INSERT INTO users VALUES (6, 'frank', true)")
	run(t, e, "DELETE FROM users WHERE id = 2")
	want := with(fiveUsers(), map[int64]string{1: "zed|true", 6: "frank|true"})
	delete(want, 2)
	if got := state(t, e); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestUpdateWithALongerValue(t *testing.T) {
	// the new tuple is bigger than the old one: it cannot be written in place
	e := withFiveUsers(t)
	long := strings.Repeat("x", 500)
	run(t, e, fmt.Sprintf("UPDATE users SET name = '%s' WHERE id = 3", long))
	want := with(fiveUsers(), map[int64]string{3: long + "|true"})
	if got := state(t, e); !reflect.DeepEqual(got, want) {
		t.Errorf("the long value was not stored: %d rows", len(got))
	}
	run(t, e, "UPDATE users SET name = 'a' WHERE id = 3")
	want = with(fiveUsers(), map[int64]string{3: "a|true"})
	if got := state(t, e); !reflect.DeepEqual(got, want) {
		t.Errorf("after shortening it again: %v", got)
	}
}

func TestUpdateErrors(t *testing.T) {
	tests := []struct {
		query string
		want  error
	}{
		{"UPDATE nope SET a = 1", catalog.ErrTableNotFound},
		{"UPDATE nope SET a = 1 WHERE id = 1", catalog.ErrTableNotFound},
		// the SET list
		{"UPDATE users SET zzz = 1", ErrUnknownColumn},
		{"UPDATE users SET name = 'x', zzz = 1 WHERE id = 1", ErrUnknownColumn},
		{"UPDATE users SET name = 'x', name = 'y'", ErrDuplicateColumn},
		{"UPDATE users SET id = 'x' WHERE id = 1", ErrTypeMismatch},
		{"UPDATE users SET name = 5 WHERE id = 1", ErrTypeMismatch},
		{"UPDATE users SET name = 'ok', active = 1 WHERE id = 1", ErrTypeMismatch},
		{"UPDATE users SET name = id WHERE id = 1", ErrUnsupported},
		// the condition
		{"UPDATE users SET name = 'x' WHERE zzz = 1", ErrUnknownColumn},
		{"UPDATE users SET name = 'x' WHERE id = 'x'", ErrTypeMismatch},
		{"UPDATE users SET name = 'x' WHERE id", ErrTypeMismatch},
		{"UPDATE users SET name = 'x' WHERE id = 1.5", ErrUnsupported},
		{"UPDATE users SET name = 'x' WHERE id = 1 OR zzz = 1", ErrUnknownColumn},
	}
	for _, tt := range tests {
		e := withFiveUsers(t)
		stmt := parseSelect(t, tt.query)
		if _, err := e.Execute(stmt); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.query, err, tt.want)
		}
		// a statement that fails updates nothing
		if got := state(t, e); !reflect.DeepEqual(got, fiveUsers()) {
			t.Errorf("%s: failed but the table changed: %v", tt.query, got)
		}
	}
}

func TestUpdateTupleTooLargeUpdatesNothing(t *testing.T) {
	// the new tuple can never fit in a page: the statement fails, and every old
	// row is still there
	e := withFiveUsers(t)
	stmt := &ast.UpdateStmt{
		Table: "users",
		Sets:  []ast.Assignment{{Column: "name", Value: lit(strings.Repeat("x", 100000))}},
	}
	if _, err := e.Execute(stmt); !errors.Is(err, heap.ErrTupleTooLarge) {
		t.Fatalf("err = %v, want heap.ErrTupleTooLarge", err)
	}
	if got := state(t, e); !reflect.DeepEqual(got, fiveUsers()) {
		t.Errorf("the table changed: %v", got)
	}
}

func TestUpdateIsRepeatable(t *testing.T) {
	// Every UPDATE must release the pages it pins: the test pool has 16 frames.
	// Each round also writes a new tuple at the end of the table.
	e := withFiveUsers(t)
	for i := range 100 {
		if res := run(t, e, "UPDATE users SET name = 'n' WHERE id = 1"); res.Affected != 1 {
			t.Fatalf("round %d: Affected = %d, want 1", i, res.Affected)
		}
	}
	want := with(fiveUsers(), map[int64]string{1: "n|true"})
	if got := state(t, e); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestUpdateOnManyRows(t *testing.T) {
	// 500 rows span several pages, and the new versions are written after them.
	e := withUsers(t)
	var rows [][]ast.Expr
	for i := range 500 {
		rows = append(rows, userRow(int64(i), "user", i%2 == 0))
	}
	mustExec(t, e, insertUsers(rows...))

	if res := run(t, e, "UPDATE users SET name = 'renamed' WHERE id >= 250"); res.Affected != 250 {
		t.Errorf("Affected = %d, want 250", res.Affected)
	}
	ids := sortedIDs(t, e)
	if len(ids) != 500 {
		t.Fatalf("%d rows, want 500", len(ids))
	}
	for i, id := range ids {
		if id != int64(i) {
			t.Fatalf("ids[%d] = %d: a row was lost or copied", i, id)
		}
	}
	if res := run(t, e, "SELECT id FROM users WHERE name = 'renamed'"); len(res.Rows) != 250 {
		t.Errorf("%d renamed rows, want 250", len(res.Rows))
	}
	if res := run(t, e, "UPDATE users SET active = TRUE"); res.Affected != 500 {
		t.Errorf("Affected = %d, want 500", res.Affected)
	}
	if res := run(t, e, "SELECT id FROM users WHERE active"); len(res.Rows) != 500 {
		t.Errorf("%d active rows, want 500", len(res.Rows))
	}
}

func TestUpdatePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	e, closeDB := openDB(t, path)
	run(t, e, "CREATE TABLE users (id INT, name TEXT, active BOOLEAN)")
	run(t, e, "INSERT INTO users VALUES (1, 'alice', true), (2, 'bob', false), (3, 'carol', true)")
	run(t, e, "UPDATE users SET name = 'zed', active = FALSE WHERE id = 2")
	closeDB()

	e2, closeDB2 := openDB(t, path)
	defer closeDB2()
	want := map[int64]string{1: "alice|true", 2: "zed|false", 3: "carol|true"}
	if got := state(t, e2); !reflect.DeepEqual(got, want) {
		t.Errorf("after reopen: %v, want %v", got, want)
	}
}
