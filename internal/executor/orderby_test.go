package executor

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/types"
)

func n64(n int64) *int64 { return &n }

// --- compareForSort ------------------------------------------------------------

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

func TestCompareForSort(t *testing.T) {
	tests := []struct {
		name string
		a, b types.Value
		want int // -1, 0 or 1
	}{
		{"INT less", types.NewInt(1), types.NewInt(2), -1},
		{"INT greater", types.NewInt(2), types.NewInt(1), 1},
		{"INT equal", types.NewInt(7), types.NewInt(7), 0},
		{"INT negative", types.NewInt(-5), types.NewInt(3), -1},
		{"INT as numbers, not as text", types.NewInt(10), types.NewInt(9), 1},
		{"TEXT less", types.NewText("alice"), types.NewText("bob"), -1},
		{"TEXT greater", types.NewText("bob"), types.NewText("alice"), 1},
		{"TEXT equal", types.NewText("x"), types.NewText("x"), 0},
		{"TEXT byte by byte", types.NewText("B"), types.NewText("a"), -1},
		{"TEXT prefix", types.NewText("ab"), types.NewText("abc"), -1},
		{"TEXT empty first", types.NewText(""), types.NewText("a"), -1},
		{"BOOL false before true", types.NewBool(false), types.NewBool(true), -1},
		{"BOOL true after false", types.NewBool(true), types.NewBool(false), 1},
		{"BOOL equal", types.NewBool(true), types.NewBool(true), 0},
		{"NULL after an INT", types.Null(), types.NewInt(5), 1},
		{"INT before NULL", types.NewInt(5), types.Null(), -1},
		{"NULL after a TEXT", types.Null(), types.NewText("zzz"), 1},
		{"NULL after a BOOL", types.Null(), types.NewBool(true), 1},
		{"BOOL before NULL", types.NewBool(true), types.Null(), -1},
		{"NULL equals NULL", types.Null(), types.Null(), 0},
	}
	for _, tt := range tests {
		if got := sign(compareForSort(tt.a, tt.b)); got != tt.want {
			t.Errorf("%s: compareForSort(%v, %v) = %d, want %d", tt.name, tt.a, tt.b, got, tt.want)
		}
	}
}

// --- resolveOrderBy -------------------------------------------------------------

func TestResolveOrderBy(t *testing.T) {
	table := usersOf(t, withUsers(t)) // id INT, name TEXT, active BOOLEAN
	tests := []struct {
		name  string
		items []ast.OrderItem
		want  []sortKey
	}{
		{"none", nil, nil},
		{"one column", []ast.OrderItem{{Column: "name"}}, []sortKey{{index: 1}}},
		{"descending", []ast.OrderItem{{Column: "id", Desc: true}}, []sortKey{{index: 0, desc: true}}},
		{
			"the order of the statement is kept, not the order of the table",
			[]ast.OrderItem{{Column: "active", Desc: true}, {Column: "id"}, {Column: "name", Desc: true}},
			[]sortKey{{index: 2, desc: true}, {index: 0}, {index: 1, desc: true}},
		},
		{
			"the same column twice is harmless",
			[]ast.OrderItem{{Column: "id"}, {Column: "id", Desc: true}},
			[]sortKey{{index: 0}, {index: 0, desc: true}},
		},
	}
	for _, tt := range tests {
		got, err := resolveOrderBy(table, tt.items)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if len(got) != len(tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
			continue
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("%s: key %d = %v, want %v", tt.name, i, got[i], tt.want[i])
			}
		}
	}
}

func TestResolveOrderByErrors(t *testing.T) {
	table := usersOf(t, withUsers(t))
	for _, items := range [][]ast.OrderItem{
		{{Column: "zzz"}},
		{{Column: "id"}, {Column: "zzz", Desc: true}},
		{{Column: "ID"}}, // names are case-sensitive here, like in the WHERE
	} {
		if _, err := resolveOrderBy(table, items); !errors.Is(err, ErrUnknownColumn) {
			t.Errorf("%v: err = %v, want ErrUnknownColumn", items, err)
		}
	}
}

// --- sortRows -------------------------------------------------------------------

// pair builds a row (a INT, tag TEXT): a is what is sorted, tag tells the rows apart.
func pair(a int64, tag string) []types.Value {
	return []types.Value{types.NewInt(a), types.NewText(tag)}
}

func tags(rows [][]types.Value) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r[1].String())
	}
	return out
}

func TestSortRows(t *testing.T) {
	mk := func() [][]types.Value {
		return [][]types.Value{
			pair(2, "a"), pair(1, "b"), pair(2, "c"), pair(3, "d"), pair(1, "e"), pair(2, "f"),
		}
	}
	tests := []struct {
		name string
		keys []sortKey
		want []string
	}{
		{"no key leaves the order", nil, []string{"a", "b", "c", "d", "e", "f"}},
		{"ascending, stable on the ties", []sortKey{{index: 0}}, []string{"b", "e", "a", "c", "f", "d"}},
		{"descending, still stable on the ties", []sortKey{{index: 0, desc: true}}, []string{"d", "a", "c", "f", "b", "e"}},
		{"second key breaks the ties", []sortKey{{index: 0}, {index: 1, desc: true}}, []string{"e", "b", "f", "c", "a", "d"}},
		{"both descending", []sortKey{{index: 0, desc: true}, {index: 1, desc: true}}, []string{"d", "f", "c", "a", "e", "b"}},
		{"sort on the text first", []sortKey{{index: 1, desc: true}}, []string{"f", "e", "d", "c", "b", "a"}},
	}
	for _, tt := range tests {
		rows := mk()
		sortRows(rows, tt.keys)
		if got := tags(rows); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestSortRowsNulls(t *testing.T) {
	null := func(tag string) []types.Value { return []types.Value{types.Null(), types.NewText(tag)} }
	mk := func() [][]types.Value {
		return [][]types.Value{pair(2, "a"), null("n1"), pair(1, "b"), null("n2"), pair(3, "c")}
	}
	rows := mk()
	sortRows(rows, []sortKey{{index: 0}})
	if got, want := tags(rows), []string{"b", "a", "c", "n1", "n2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ascending: NULL must come last: got %v, want %v", got, want)
	}
	rows = mk()
	sortRows(rows, []sortKey{{index: 0, desc: true}})
	if got, want := tags(rows), []string{"n1", "n2", "c", "a", "b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("descending: NULL must come first: got %v, want %v", got, want)
	}
}

func TestSortRowsEdgeCases(t *testing.T) {
	sortRows(nil, []sortKey{{index: 0}}) // no row: nothing to do, no panic
	one := [][]types.Value{pair(1, "x")}
	sortRows(one, []sortKey{{index: 0}})
	if len(one) != 1 || one[0][1].String() != "x" {
		t.Errorf("one row: %v", one)
	}
	// a big input: sorted, and nothing lost
	var rows [][]types.Value
	for i := range 1000 {
		rows = append(rows, pair(int64((i*7919)%1000), fmt.Sprint(i)))
	}
	sortRows(rows, []sortKey{{index: 0}})
	if len(rows) != 1000 || !sort.SliceIsSorted(rows, func(i, j int) bool { return rows[i][0].Int() < rows[j][0].Int() }) {
		t.Errorf("1000 rows: not sorted")
	}
}

// --- limitRows ------------------------------------------------------------------

func TestLimitRows(t *testing.T) {
	mk := func() [][]types.Value {
		var rows [][]types.Value
		for i := range 5 {
			rows = append(rows, pair(int64(i), fmt.Sprint(i)))
		}
		return rows // tags 0 1 2 3 4
	}
	tests := []struct {
		name          string
		limit, offset *int64
		want          []string
	}{
		{"nothing", nil, nil, []string{"0", "1", "2", "3", "4"}},
		{"limit", n64(2), nil, []string{"0", "1"}},
		{"limit 0", n64(0), nil, []string{}},
		{"limit as big as the table", n64(5), nil, []string{"0", "1", "2", "3", "4"}},
		{"limit bigger than the table", n64(100), nil, []string{"0", "1", "2", "3", "4"}},
		{"limit with the biggest int64", n64(9223372036854775807), nil, []string{"0", "1", "2", "3", "4"}},
		{"offset", nil, n64(3), []string{"3", "4"}},
		{"offset 0", nil, n64(0), []string{"0", "1", "2", "3", "4"}},
		{"offset as big as the table", nil, n64(5), []string{}},
		{"offset past the end", nil, n64(100), []string{}},
		{"limit and offset", n64(2), n64(1), []string{"1", "2"}},
		{"limit and offset, cut by the end", n64(10), n64(3), []string{"3", "4"}},
		{"limit and offset past the end", n64(2), n64(9), []string{}},
		{"limit 0 and offset", n64(0), n64(2), []string{}},
		{"offset and the biggest limit", n64(9223372036854775807), n64(4), []string{"4"}},
	}
	for _, tt := range tests {
		got := tags(limitRows(mk(), tt.limit, tt.offset))
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
	if got := limitRows(nil, n64(3), n64(1)); len(got) != 0 {
		t.Errorf("no rows: got %v", got)
	}
}

// --- SELECT ... ORDER BY ... LIMIT ----------------------------------------------

// withShuffled: users whose ids are not in order in the storage, with two
// "alice" and a row whose name and active are NULL.
//
//	storage order  id  name   active
//	               3   carol  true
//	               1   alice  true
//	               5   NULL   NULL
//	               2   bob    false
//	               4   dave   false
//	               6   alice  false
func withShuffled(t *testing.T) *Executor {
	t.Helper()
	e := withUsers(t)
	run(t, e, "INSERT INTO users VALUES (3, 'carol', true), (1, 'alice', true)")
	run(t, e, "INSERT INTO users (id) VALUES (5)")
	run(t, e, "INSERT INTO users VALUES (2, 'bob', false), (4, 'dave', false), (6, 'alice', false)")
	return e
}

func TestSelectOrderBy(t *testing.T) {
	tests := []struct {
		query string
		want  []int64
	}{
		// the storage order, as a reference
		{"SELECT id FROM users", []int64{3, 1, 5, 2, 4, 6}},

		// one key
		{"SELECT id FROM users ORDER BY id", []int64{1, 2, 3, 4, 5, 6}},
		{"SELECT id FROM users ORDER BY id ASC", []int64{1, 2, 3, 4, 5, 6}},
		{"SELECT id FROM users ORDER BY id DESC", []int64{6, 5, 4, 3, 2, 1}},
		// NULL last in ascending order, first in descending order; ties in storage order
		{"SELECT id FROM users ORDER BY name", []int64{1, 6, 2, 3, 4, 5}},
		{"SELECT id FROM users ORDER BY name DESC", []int64{5, 4, 3, 2, 1, 6}},
		{"SELECT id FROM users ORDER BY active", []int64{2, 4, 6, 3, 1, 5}},
		{"SELECT id FROM users ORDER BY active DESC", []int64{5, 3, 1, 2, 4, 6}},

		// several keys
		{"SELECT id FROM users ORDER BY name, id DESC", []int64{6, 1, 2, 3, 4, 5}},
		{"SELECT id FROM users ORDER BY name DESC, id DESC", []int64{5, 4, 3, 2, 6, 1}},
		{"SELECT id FROM users ORDER BY active, id", []int64{2, 4, 6, 1, 3, 5}},
		{"SELECT id FROM users ORDER BY active DESC, id", []int64{5, 1, 3, 2, 4, 6}},
		{"SELECT id FROM users ORDER BY active, name DESC, id", []int64{4, 2, 6, 3, 1, 5}},

		// with a WHERE
		{"SELECT id FROM users WHERE id > 2 ORDER BY id DESC", []int64{6, 5, 4, 3}},
		{"SELECT id FROM users WHERE active ORDER BY id DESC", []int64{3, 1}},
		{"SELECT id FROM users WHERE name = 'zed' ORDER BY id", []int64{}},

		// LIMIT and OFFSET
		{"SELECT id FROM users ORDER BY id LIMIT 3", []int64{1, 2, 3}},
		{"SELECT id FROM users ORDER BY id DESC LIMIT 2", []int64{6, 5}},
		{"SELECT id FROM users ORDER BY id LIMIT 0", []int64{}},
		{"SELECT id FROM users ORDER BY id LIMIT 100", []int64{1, 2, 3, 4, 5, 6}},
		{"SELECT id FROM users ORDER BY id LIMIT 2 OFFSET 2", []int64{3, 4}},
		{"SELECT id FROM users ORDER BY id LIMIT 10 OFFSET 4", []int64{5, 6}},
		{"SELECT id FROM users ORDER BY id LIMIT 2 OFFSET 10", []int64{}},
		{"SELECT id FROM users WHERE id > 1 ORDER BY id DESC LIMIT 1 OFFSET 1", []int64{5}},
		{"SELECT id FROM users WHERE active ORDER BY id DESC LIMIT 1", []int64{3}},
		// LIMIT without ORDER BY: the first rows in storage order
		{"SELECT id FROM users LIMIT 2", []int64{3, 1}},
		{"SELECT id FROM users LIMIT 2 OFFSET 1", []int64{1, 5}},
		{"SELECT id FROM users WHERE id > 3 LIMIT 5", []int64{5, 4, 6}},
	}
	e := withShuffled(t)
	for _, tt := range tests {
		got := ids(run(t, e, tt.query))
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s:\n got  %v\n want %v", tt.query, got, tt.want)
		}
	}
}

func TestSelectOrderByNeedsNoSelectedColumn(t *testing.T) {
	// like the WHERE, the ORDER BY sees the whole row: sort on a column that is not selected
	e := withShuffled(t)
	res := run(t, e, "SELECT name FROM users WHERE id < 5 ORDER BY id DESC LIMIT 3")
	var got []string
	for _, r := range res.Rows {
		got = append(got, r[0].String())
	}
	if want := []string{"dave", "carol", "bob"}; !reflect.DeepEqual(got, want) {
		t.Errorf("names = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(res.Columns, []string{"name"}) {
		t.Errorf("Columns = %v, want [name]", res.Columns)
	}
}

func TestSelectOrderByKeepsTheProjection(t *testing.T) {
	e := withShuffled(t)
	res := run(t, e, "SELECT name, id FROM users ORDER BY name DESC, id LIMIT 2")
	want := [][]types.Value{
		vals(types.Null(), types.NewInt(5)),
		vals(types.NewText("dave"), types.NewInt(4)),
	}
	if !reflect.DeepEqual(res.Columns, []string{"name", "id"}) || !reflect.DeepEqual(res.Rows, want) {
		t.Errorf("got columns %v rows %v, want rows %v", res.Columns, res.Rows, want)
	}
}

func TestSelectOrderByDoesNotChangeTheTable(t *testing.T) {
	e := withShuffled(t)
	run(t, e, "SELECT id FROM users ORDER BY id DESC")
	run(t, e, "SELECT id FROM users ORDER BY name LIMIT 1")
	if got := ids(run(t, e, "SELECT id FROM users")); !reflect.DeepEqual(got, []int64{3, 1, 5, 2, 4, 6}) {
		t.Errorf("the storage order changed: %v", got)
	}
}

func TestSelectOrderByErrors(t *testing.T) {
	tests := []struct {
		query string
		want  error
	}{
		{"SELECT id FROM users ORDER BY zzz", ErrUnknownColumn},
		{"SELECT id FROM users ORDER BY id, zzz DESC", ErrUnknownColumn},
		{"SELECT id FROM users ORDER BY zzz LIMIT 1", ErrUnknownColumn},
		{"SELECT id FROM nope ORDER BY id", catalog.ErrTableNotFound},
		{"SELECT id FROM nope LIMIT 1", catalog.ErrTableNotFound},
		// the other errors of the statement are still reported
		{"SELECT zzz FROM users ORDER BY id", ErrUnknownColumn},
		{"SELECT id FROM users WHERE zzz = 1 ORDER BY id", ErrUnknownColumn},
		{"SELECT id FROM users WHERE id = 'x' ORDER BY id LIMIT 1", ErrTypeMismatch},
	}
	e := withShuffled(t)
	for _, tt := range tests {
		if _, err := e.Execute(parseSelect(t, tt.query)); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.query, err, tt.want)
		}
	}
	// ORDER BY on an empty table is not an error either
	e = withUsers(t)
	if got := ids(run(t, e, "SELECT id FROM users ORDER BY id DESC LIMIT 5")); len(got) != 0 {
		t.Errorf("empty table: %v", got)
	}
}

func TestSelectOrderByIsRepeatable(t *testing.T) {
	// Every SELECT must release the pages it pins: the test pool has 16 frames.
	e := withShuffled(t)
	for range 100 {
		if got := ids(run(t, e, "SELECT id FROM users ORDER BY id DESC LIMIT 1")); !reflect.DeepEqual(got, []int64{6}) {
			t.Fatalf("got %v, want [6]", got)
		}
	}
}

func TestSelectOrderByOnManyRows(t *testing.T) {
	// 500 rows span several pages, inserted from the biggest id to the smallest
	e := withUsers(t)
	var rows [][]ast.Expr
	for i := 499; i >= 0; i-- {
		rows = append(rows, userRow(int64(i), fmt.Sprintf("user%03d", i), i%2 == 0))
	}
	mustExec(t, e, insertUsers(rows...))

	all := ids(run(t, e, "SELECT id FROM users ORDER BY id"))
	if len(all) != 500 {
		t.Fatalf("%d rows, want 500", len(all))
	}
	for i, id := range all {
		if id != int64(i) {
			t.Fatalf("ids[%d] = %d: not sorted, or a row is missing", i, id)
		}
	}
	if got := ids(run(t, e, "SELECT id FROM users ORDER BY id LIMIT 5")); !reflect.DeepEqual(got, []int64{0, 1, 2, 3, 4}) {
		t.Errorf("LIMIT 5: %v", got)
	}
	if got := ids(run(t, e, "SELECT id FROM users ORDER BY id DESC LIMIT 3 OFFSET 10")); !reflect.DeepEqual(got, []int64{489, 488, 487}) {
		t.Errorf("DESC LIMIT 3 OFFSET 10: %v", got)
	}
	// the names sort as text (the zeros make "user099" < "user100")
	if got := ids(run(t, e, "SELECT id FROM users ORDER BY name DESC LIMIT 2")); !reflect.DeepEqual(got, []int64{499, 498}) {
		t.Errorf("ORDER BY name DESC LIMIT 2: %v", got)
	}
	// active first (false < true), then the biggest id
	if got := ids(run(t, e, "SELECT id FROM users ORDER BY active, id DESC LIMIT 2")); !reflect.DeepEqual(got, []int64{499, 497}) {
		t.Errorf("ORDER BY active, id DESC LIMIT 2: %v", got)
	}
}

func TestSelectOrderByAfterUpdateAndDelete(t *testing.T) {
	// an UPDATE moves rows to the end of the table: ORDER BY puts them back in order
	e := withShuffled(t)
	run(t, e, "UPDATE users SET name = 'zed' WHERE id = 1")
	run(t, e, "DELETE FROM users WHERE id = 6")
	if got := ids(run(t, e, "SELECT id FROM users ORDER BY id")); !reflect.DeepEqual(got, []int64{1, 2, 3, 4, 5}) {
		t.Errorf("ORDER BY id = %v", got)
	}
	if got := ids(run(t, e, "SELECT id FROM users ORDER BY name DESC LIMIT 2")); !reflect.DeepEqual(got, []int64{5, 1}) {
		t.Errorf("ORDER BY name DESC LIMIT 2 = %v, want [5 1]", got)
	}
}
