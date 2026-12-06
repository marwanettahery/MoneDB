package executor

import (
	"errors"
	"reflect"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/sql/parser"
	"github.com/marwanettahery/MoneDB/internal/types"
)

var (
	vNull  = types.Null()
	vTrue  = types.NewBool(true)
	vFalse = types.NewBool(false)
)

func TestCompareValues(t *testing.T) {
	i := types.NewInt
	s := types.NewText

	tests := []struct {
		name string
		op   string
		l, r types.Value
		want types.Value
	}{
		{"int =", "=", i(3), i(3), vTrue},
		{"int = false", "=", i(3), i(4), vFalse},
		{"int <>", "<>", i(3), i(4), vTrue},
		{"int <", "<", i(3), i(4), vTrue},
		{"int < equal", "<", i(3), i(3), vFalse},
		{"int <=", "<=", i(3), i(3), vTrue},
		{"int >", ">", i(4), i(3), vTrue},
		{"int >=", ">=", i(3), i(4), vFalse},
		{"negative ints", "<", i(-5), i(-2), vTrue},
		{"text =", "=", s("bob"), s("bob"), vTrue},
		{"text <>", "<>", s("bob"), s("Bob"), vTrue},
		{"text <", "<", s("alice"), s("bob"), vTrue},
		{"text is compared byte by byte", "<", s("B"), s("a"), vTrue},
		{"empty text", "<", s(""), s("a"), vTrue},
		{"bool =", "=", vTrue, vTrue, vTrue},
		{"bool = false", "=", vTrue, vFalse, vFalse},
		{"bool <>", "<>", vTrue, vFalse, vTrue},

		// NULL on either side gives NULL, with every operator
		{"null = int", "=", vNull, i(1), vNull},
		{"int = null", "=", i(1), vNull, vNull},
		{"null = null", "=", vNull, vNull, vNull},
		{"null <> null", "<>", vNull, vNull, vNull},
		{"null < text", "<", vNull, s("a"), vNull},
		{"bool >= null", ">=", vTrue, vNull, vNull},
		// the NULL rule comes before the type check
		{"null = text", "=", vNull, s("x"), vNull},
	}
	for _, tt := range tests {
		got, err := compareValues(tt.op, tt.l, tt.r)
		if err != nil {
			t.Errorf("%s: unexpected error %v", tt.name, err)
			continue
		}
		if got != tt.want {
			t.Errorf("%s: compareValues(%q, %v, %v) = %v, want %v", tt.name, tt.op, tt.l, tt.r, got, tt.want)
		}
	}
}

func TestCompareValuesErrors(t *testing.T) {
	tests := []struct {
		name string
		op   string
		l, r types.Value
		want error
	}{
		{"int with text", "=", types.NewInt(1), types.NewText("1"), ErrTypeMismatch},
		{"text with int", "<", types.NewText("a"), types.NewInt(1), ErrTypeMismatch},
		{"int with bool", "=", types.NewInt(1), vTrue, ErrTypeMismatch},
		{"bool <", "<", vFalse, vTrue, ErrUnsupported},
		{"bool <=", "<=", vFalse, vTrue, ErrUnsupported},
		{"bool >", ">", vTrue, vFalse, ErrUnsupported},
		{"bool >=", ">=", vTrue, vFalse, ErrUnsupported},
		{"AND", "AND", vTrue, vTrue, ErrUnsupported},
		{"unknown operator on ints", "+", types.NewInt(1), types.NewInt(2), ErrUnsupported},
		{"unknown operator on texts", "LIKE", types.NewText("a"), types.NewText("a"), ErrUnsupported},
	}
	for _, tt := range tests {
		if _, err := compareValues(tt.op, tt.l, tt.r); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
}

// usersTable returns the schema (id INT, name TEXT, active BOOLEAN) from a real catalog.
func usersTable(t *testing.T) *catalog.Table {
	t.Helper()
	e := withUsers(t)
	table, err := e.cat.GetTable("users")
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func bin(op string, l, r ast.Expr) ast.Expr { return &ast.BinaryExpr{Op: op, Left: l, Right: r} }

func TestEvalExpr(t *testing.T) {
	table := usersTable(t)
	row := vals(types.NewInt(5), types.NewText("bob"), vTrue)
	nullRow := vals(types.NewInt(6), vNull, vNull)

	tests := []struct {
		name string
		expr ast.Expr
		row  []types.Value
		want types.Value
	}{
		{"int literal", lit(int64(7)), row, types.NewInt(7)},
		{"text literal", lit("x"), row, types.NewText("x")},
		{"bool literal", lit(false), row, vFalse},
		{"null literal", lit(nil), row, vNull},
		{"column id", col("id"), row, types.NewInt(5)},
		{"column name", col("name"), row, types.NewText("bob")},
		{"column active", col("active"), row, vTrue},
		{"null column", col("name"), nullRow, vNull},
		{"id > 3", bin(">", col("id"), lit(int64(3))), row, vTrue},
		{"id > 5", bin(">", col("id"), lit(int64(5))), row, vFalse},
		{"literal on the left", bin("<", lit(int64(3)), col("id")), row, vTrue},
		{"name = 'bob'", bin("=", col("name"), lit("bob")), row, vTrue},
		{"column with column", bin("=", col("id"), col("id")), row, vTrue},
		{"two literals", bin("<>", lit(int64(1)), lit(int64(2))), row, vTrue},
		{"comparison with NULL literal", bin("=", col("id"), lit(nil)), row, vNull},
		{"comparison on a NULL column", bin("=", col("name"), lit("bob")), nullRow, vNull},
		{"a comparison is an operand too", bin("=", bin(">", col("id"), lit(int64(3))), lit(true)), row, vTrue},
	}
	for _, tt := range tests {
		got, err := evalExpr(table, tt.expr, tt.row)
		if err != nil {
			t.Errorf("%s: unexpected error %v", tt.name, err)
			continue
		}
		if got != tt.want {
			t.Errorf("%s: = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestEvalExprErrors(t *testing.T) {
	table := usersTable(t)
	row := vals(types.NewInt(5), types.NewText("bob"), vTrue)

	tests := []struct {
		name string
		expr ast.Expr
		want error
	}{
		{"unknown column", col("zzz"), ErrUnknownColumn},
		{"unknown column in a comparison", bin("=", col("zzz"), lit(int64(1))), ErrUnknownColumn},
		{"unknown column on the right", bin("=", lit(int64(1)), col("zzz")), ErrUnknownColumn},
		{"float literal", lit(1.5), ErrUnsupported},
		{"float literal in a comparison", bin("=", col("id"), lit(1.5)), ErrUnsupported},
		{"star", &ast.Star{}, ErrUnsupported},
		{"nil expression", nil, ErrUnsupported},
		{"int with text", bin("=", col("id"), lit("5")), ErrTypeMismatch},
		{"ordering on booleans", bin("<", col("active"), lit(true)), ErrUnsupported},
		{"unknown operator", bin("+", lit(int64(1)), lit(int64(2))), ErrUnsupported},
	}
	for _, tt := range tests {
		if _, err := evalExpr(table, tt.expr, row); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
}

func TestMatches(t *testing.T) {
	table := usersTable(t)
	row := vals(types.NewInt(5), types.NewText("bob"), vTrue)
	nullRow := vals(types.NewInt(6), vNull, vNull)

	tests := []struct {
		name  string
		where ast.Expr
		row   []types.Value
		want  bool
	}{
		{"true literal", lit(true), row, true},
		{"false literal", lit(false), row, false},
		{"NULL literal drops the row", lit(nil), row, false},
		{"boolean column, true", col("active"), row, true},
		{"boolean column, NULL", col("active"), nullRow, false},
		{"true comparison", bin(">=", col("id"), lit(int64(5))), row, true},
		{"false comparison", bin(">", col("id"), lit(int64(5))), row, false},
		{"comparison with a NULL column", bin("=", col("name"), lit("bob")), nullRow, false},
		{"<> with a NULL column is not true either", bin("<>", col("name"), lit("bob")), nullRow, false},
	}
	for _, tt := range tests {
		got, err := matches(table, tt.where, tt.row)
		if err != nil {
			t.Errorf("%s: unexpected error %v", tt.name, err)
			continue
		}
		if got != tt.want {
			t.Errorf("%s: = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestMatchesErrors(t *testing.T) {
	table := usersTable(t)
	row := vals(types.NewInt(5), types.NewText("bob"), vTrue)

	tests := []struct {
		name  string
		where ast.Expr
		want  error
	}{
		{"INT column as a condition", col("id"), ErrTypeMismatch},
		{"TEXT column as a condition", col("name"), ErrTypeMismatch},
		{"INT literal as a condition", lit(int64(1)), ErrTypeMismatch},
		{"unknown column", bin("=", col("zzz"), lit(int64(1))), ErrUnknownColumn},
		{"type mismatch inside", bin("=", col("id"), lit("x")), ErrTypeMismatch},
	}
	for _, tt := range tests {
		if _, err := matches(table, tt.where, row); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
}

// withFiveUsers: users 1..4 plus a fifth row whose name and active are NULL.
func withFiveUsers(t *testing.T) *Executor {
	t.Helper()
	e := withUsers(t)
	run(t, e, "INSERT INTO users VALUES (1, 'alice', true), (2, 'bob', false), (3, 'carol', true), (4, 'dave', false)")
	run(t, e, "INSERT INTO users (id) VALUES (5)")
	return e
}

func ids(res *Result) []int64 {
	out := make([]int64, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, r[0].Int())
	}
	return out
}

func TestSelectWhere(t *testing.T) {
	e := withFiveUsers(t)

	tests := []struct {
		sql  string
		want []int64
	}{
		{"SELECT id FROM users WHERE id = 3", []int64{3}},
		{"SELECT id FROM users WHERE id > 2", []int64{3, 4, 5}},
		{"SELECT id FROM users WHERE id >= 2", []int64{2, 3, 4, 5}},
		{"SELECT id FROM users WHERE id < 2", []int64{1}},
		{"SELECT id FROM users WHERE id <= 2", []int64{1, 2}},
		{"SELECT id FROM users WHERE id <> 3", []int64{1, 2, 4, 5}},
		{"SELECT id FROM users WHERE id != 3", []int64{1, 2, 4, 5}},
		{"SELECT id FROM users WHERE 3 < id", []int64{4, 5}},
		{"SELECT id FROM users WHERE id > -1", []int64{1, 2, 3, 4, 5}},
		{"SELECT id FROM users WHERE name = 'bob'", []int64{2}},
		{"SELECT id FROM users WHERE name < 'c'", []int64{1, 2}},
		{"SELECT id FROM users WHERE name <> 'bob'", []int64{1, 3, 4}}, // not 5: its name is NULL
		{"SELECT id FROM users WHERE active", []int64{1, 3}},
		{"SELECT id FROM users WHERE active = false", []int64{2, 4}}, // not 5: active is NULL
		{"SELECT id FROM users WHERE active = true", []int64{1, 3}},
		{"SELECT id FROM users WHERE name = NULL", nil}, // = NULL is never true
		{"SELECT id FROM users WHERE id = 99", nil},
		{"SELECT id FROM users WHERE TRUE", []int64{1, 2, 3, 4, 5}},
		{"SELECT id FROM users WHERE FALSE", nil},
		{"SELECT id FROM users WHERE NULL", nil},
	}
	for _, tt := range tests {
		res := run(t, e, tt.sql)
		got := ids(res)
		if len(got) == 0 && len(tt.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: ids = %v, want %v", tt.sql, got, tt.want)
		}
	}
}

func TestSelectWhereSeesColumnsThatAreNotSelected(t *testing.T) {
	e := withFiveUsers(t)

	res := run(t, e, "SELECT name FROM users WHERE id = 2")
	want := [][]types.Value{vals(types.NewText("bob"))}
	if !reflect.DeepEqual(res.Rows, want) {
		t.Errorf("Rows = %v, want %v", res.Rows, want)
	}
	if !reflect.DeepEqual(res.Columns, []string{"name"}) {
		t.Errorf("Columns = %v, want [name]", res.Columns)
	}

	res = run(t, e, "SELECT * FROM users WHERE name = 'carol'")
	want = [][]types.Value{vals(types.NewInt(3), types.NewText("carol"), vTrue)}
	if !reflect.DeepEqual(res.Rows, want) {
		t.Errorf("SELECT * Rows = %v, want %v", res.Rows, want)
	}
}

func TestSelectWhereNoMatchIsNotAnError(t *testing.T) {
	e := withFiveUsers(t)
	res := run(t, e, "SELECT id, name FROM users WHERE id > 100")
	if res.Rows == nil || len(res.Rows) != 0 {
		t.Errorf("Rows = %#v, want an empty non-nil slice", res.Rows)
	}
	if !reflect.DeepEqual(res.Columns, []string{"id", "name"}) {
		t.Errorf("Columns = %v, want [id name]", res.Columns)
	}
}

func TestSelectWhereErrors(t *testing.T) {
	e := withFiveUsers(t)
	tests := []struct {
		sql  string
		want error
	}{
		{"SELECT id FROM users WHERE zzz = 1", ErrUnknownColumn},
		{"SELECT id FROM users WHERE id = 'x'", ErrTypeMismatch},
		{"SELECT id FROM users WHERE name = 1", ErrTypeMismatch},
		{"SELECT id FROM users WHERE id", ErrTypeMismatch},
		{"SELECT id FROM users WHERE name", ErrTypeMismatch},
		{"SELECT id FROM users WHERE active < true", ErrUnsupported},
		{"SELECT id FROM users WHERE id = 1.5", ErrUnsupported},
		{"SELECT zzz FROM users WHERE id = 1", ErrUnknownColumn},
		{"SELECT id FROM nope WHERE id = 1", catalog.ErrTableNotFound},
	}
	for _, tt := range tests {
		stmt := parseSelect(t, tt.sql)
		if _, err := e.Execute(stmt); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.sql, err, tt.want)
		}
	}
}

func TestSelectWhereIsRepeatable(t *testing.T) {
	// A filtered SELECT must release every page it pins, as the other SELECTs do:
	// the test pool has only 16 frames.
	e := withFiveUsers(t)
	for range 100 {
		res := run(t, e, "SELECT id FROM users WHERE id > 2")
		if len(res.Rows) != 3 {
			t.Fatalf("got %d rows, want 3", len(res.Rows))
		}
	}
}

func TestSelectWhereOnManyRows(t *testing.T) {
	e := withUsers(t)
	var rows [][]ast.Expr
	for i := range 500 {
		rows = append(rows, userRow(int64(i), "user", i%2 == 0))
	}
	mustExec(t, e, insertUsers(rows...))

	res := run(t, e, "SELECT id FROM users WHERE id >= 490")
	if len(res.Rows) != 10 {
		t.Errorf("got %d rows, want 10", len(res.Rows))
	}
	res = run(t, e, "SELECT id FROM users WHERE active")
	if len(res.Rows) != 250 {
		t.Errorf("got %d rows, want 250", len(res.Rows))
	}
}

// parseSelect parses sql, which must be valid, and returns its statement.
func parseSelect(t *testing.T, sql string) ast.Statement {
	t.Helper()
	stmt, err := parser.Parse(sql)
	if err != nil {
		t.Fatalf("Parse(%q): %v", sql, err)
	}
	return stmt
}

// --- AND / OR / NOT ----------------------------------------------------------

func TestLogicValues(t *testing.T) {
	vals3 := []types.Value{vTrue, vFalse, vNull}
	names := []string{"true", "false", "NULL"}
	// rows: left operand; columns: right operand, in the order true, false, NULL
	and := [3][3]types.Value{
		{vTrue, vFalse, vNull},
		{vFalse, vFalse, vFalse},
		{vNull, vFalse, vNull},
	}
	or := [3][3]types.Value{
		{vTrue, vTrue, vTrue},
		{vTrue, vFalse, vNull},
		{vTrue, vNull, vNull},
	}
	for i, l := range vals3 {
		for j, r := range vals3 {
			got, err := logicValues("AND", l, r)
			if err != nil || got != and[i][j] {
				t.Errorf("%s AND %s = %v, %v; want %v", names[i], names[j], got, err, and[i][j])
			}
			got, err = logicValues("OR", l, r)
			if err != nil || got != or[i][j] {
				t.Errorf("%s OR %s = %v, %v; want %v", names[i], names[j], got, err, or[i][j])
			}
		}
	}
}

func TestLogicValuesErrors(t *testing.T) {
	i := types.NewInt(1)
	s := types.NewText("x")
	tests := []struct {
		name string
		op   string
		l, r types.Value
		want error
	}{
		{"INT AND bool", "AND", i, vTrue, ErrTypeMismatch},
		{"bool AND INT", "AND", vTrue, i, ErrTypeMismatch},
		{"TEXT OR bool", "OR", s, vTrue, ErrTypeMismatch},
		{"NULL OR INT", "OR", vNull, i, ErrTypeMismatch},
		// the types are checked before the truth table: false AND 1 is not false
		{"false AND INT", "AND", vFalse, i, ErrTypeMismatch},
		{"true OR TEXT", "OR", vTrue, s, ErrTypeMismatch},
		{"unknown operator", "XOR", vTrue, vTrue, ErrUnsupported},
		{"comparison operator", "=", vTrue, vTrue, ErrUnsupported},
	}
	for _, tt := range tests {
		if _, err := logicValues(tt.op, tt.l, tt.r); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
}

func TestNotValue(t *testing.T) {
	tests := []struct{ in, want types.Value }{
		{vTrue, vFalse},
		{vFalse, vTrue},
		{vNull, vNull},
	}
	for _, tt := range tests {
		if got, err := notValue(tt.in); err != nil || got != tt.want {
			t.Errorf("NOT %v = %v, %v; want %v", tt.in, got, err, tt.want)
		}
	}
	for _, v := range []types.Value{types.NewInt(1), types.NewText("x")} {
		if _, err := notValue(v); !errors.Is(err, ErrTypeMismatch) {
			t.Errorf("NOT %v: err = %v, want ErrTypeMismatch", v, err)
		}
	}
}

func not(e ast.Expr) ast.Expr { return &ast.NotExpr{Expr: e} }

func TestEvalExprLogic(t *testing.T) {
	table := usersTable(t)
	row := vals(types.NewInt(5), types.NewText("bob"), vTrue)
	nullRow := vals(types.NewInt(6), vNull, vNull)

	idGt3 := bin(">", col("id"), lit(int64(3)))
	idGt9 := bin(">", col("id"), lit(int64(9)))
	nameBob := bin("=", col("name"), lit("bob"))

	tests := []struct {
		name string
		expr ast.Expr
		row  []types.Value
		want types.Value
	}{
		{"true AND true", bin("AND", idGt3, nameBob), row, vTrue},
		{"true AND false", bin("AND", idGt3, idGt9), row, vFalse},
		{"false OR true", bin("OR", idGt9, nameBob), row, vTrue},
		{"false OR false", bin("OR", idGt9, idGt9), row, vFalse},
		{"NOT true", not(idGt3), row, vFalse},
		{"NOT false", not(idGt9), row, vTrue},
		{"NOT NOT", not(not(idGt3)), row, vTrue},
		{"a boolean column is a condition", bin("AND", col("active"), idGt3), row, vTrue},
		{"NOT on a boolean column", not(col("active")), row, vFalse},
		{"nested", bin("OR", idGt9, bin("AND", nameBob, not(idGt9))), row, vTrue},
		// NULL: name is NULL in nullRow, so name = 'bob' is NULL
		{"NULL AND true", bin("AND", nameBob, idGt3), nullRow, vNull},
		{"NULL AND false", bin("AND", nameBob, idGt9), nullRow, vFalse},
		{"NULL OR true", bin("OR", nameBob, idGt3), nullRow, vTrue},
		{"NULL OR false", bin("OR", nameBob, idGt9), nullRow, vNull},
		{"NOT NULL", not(nameBob), nullRow, vNull},
	}
	for _, tt := range tests {
		got, err := evalExpr(table, tt.expr, tt.row)
		if err != nil {
			t.Errorf("%s: unexpected error %v", tt.name, err)
			continue
		}
		if got != tt.want {
			t.Errorf("%s: = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestEvalExprLogicErrors(t *testing.T) {
	table := usersTable(t)
	row := vals(types.NewInt(5), types.NewText("bob"), vTrue)
	unknown := bin("=", col("zzz"), lit(int64(1)))

	tests := []struct {
		name string
		expr ast.Expr
		want error
	}{
		// both sides are always evaluated: the left side does not hide an error on the right
		{"false AND unknown column", bin("AND", lit(false), unknown), ErrUnknownColumn},
		{"true OR unknown column", bin("OR", lit(true), unknown), ErrUnknownColumn},
		{"unknown column on the left", bin("AND", unknown, lit(true)), ErrUnknownColumn},
		{"unknown column under NOT", not(unknown), ErrUnknownColumn},
		{"INT operand", bin("AND", col("id"), lit(true)), ErrTypeMismatch},
		{"INT under NOT", not(col("id")), ErrTypeMismatch},
		{"TEXT operand", bin("OR", lit(true), col("name")), ErrTypeMismatch},
		{"unknown operator", bin("+", lit(int64(1)), lit(int64(2))), ErrUnsupported},
	}
	for _, tt := range tests {
		if _, err := evalExpr(table, tt.expr, row); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.name, err, tt.want)
		}
	}
}

func TestSelectWhereLogic(t *testing.T) {
	e := withFiveUsers(t)
	// users: 1 alice true, 2 bob false, 3 carol true, 4 dave false, 5 NULL NULL

	tests := []struct {
		sql  string
		want []int64
	}{
		{"SELECT id FROM users WHERE id > 1 AND id < 4", []int64{2, 3}},
		{"SELECT id FROM users WHERE id = 1 OR id = 5", []int64{1, 5}},
		{"SELECT id FROM users WHERE id = 1 and id = 5", nil},
		{"SELECT id FROM users WHERE id = 1 or id = 5", []int64{1, 5}},
		// priority: AND before OR. Read as (id = 2 OR id = 3) AND active, it would give [3]
		{"SELECT id FROM users WHERE id = 2 OR id = 3 AND active", []int64{2, 3}},
		{"SELECT id FROM users WHERE id = 3 AND active OR id = 2", []int64{2, 3}},
		{"SELECT id FROM users WHERE (id = 2 OR id = 3) AND active", []int64{3}},
		{"SELECT id FROM users WHERE NOT active", []int64{2, 4}}, // not 5: NOT NULL is NULL
		{"SELECT id FROM users WHERE NOT id = 3", []int64{1, 2, 4, 5}},
		{"SELECT id FROM users WHERE NOT (id = 1 OR id = 2)", []int64{3, 4, 5}},
		{"SELECT id FROM users WHERE NOT NOT active", []int64{1, 3}},
		{"SELECT id FROM users WHERE NOT active AND id > 2", []int64{4}},
		{"SELECT id FROM users WHERE active OR id = 5", []int64{1, 3, 5}}, // NULL OR true is true
		{"SELECT id FROM users WHERE active AND id = 5", nil},             // NULL AND true is NULL
		{"SELECT id FROM users WHERE name = 'bob' OR name <> 'bob'", []int64{1, 2, 3, 4}},
		{"SELECT id FROM users WHERE NOT (name = 'bob')", []int64{1, 3, 4}},
		{"SELECT id FROM users WHERE id > 0 AND (name = 'bob' OR (name = 'dave' AND NOT active))", []int64{2, 4}},
		{"SELECT id FROM users WHERE ((id = 1))", []int64{1}},
		{"SELECT id FROM users WHERE FALSE AND active", nil},
		{"SELECT id FROM users WHERE TRUE OR active", []int64{1, 2, 3, 4, 5}},
	}
	for _, tt := range tests {
		got := ids(run(t, e, tt.sql))
		if len(got) == 0 && len(tt.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: ids = %v, want %v", tt.sql, got, tt.want)
		}
	}
}

func TestSelectWhereLogicErrors(t *testing.T) {
	e := withFiveUsers(t)
	tests := []struct {
		sql  string
		want error
	}{
		{"SELECT id FROM users WHERE id AND active", ErrTypeMismatch},
		{"SELECT id FROM users WHERE NOT id", ErrTypeMismatch},
		{"SELECT id FROM users WHERE 1 AND TRUE", ErrTypeMismatch},
		{"SELECT id FROM users WHERE id = 1 AND zzz = 2", ErrUnknownColumn},
		{"SELECT id FROM users WHERE TRUE OR zzz = 2", ErrUnknownColumn},
		{"SELECT id FROM users WHERE NOT zzz", ErrUnknownColumn},
	}
	for _, tt := range tests {
		stmt := parseSelect(t, tt.sql)
		if _, err := e.Execute(stmt); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.sql, err, tt.want)
		}
	}
}
