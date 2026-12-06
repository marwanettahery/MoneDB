package parser

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/sql/ast"
)

func colx(name string) ast.Expr { return &ast.ColumnRef{Name: name} }

func binx(op string, l, r ast.Expr) ast.Expr { return &ast.BinaryExpr{Op: op, Left: l, Right: r} }

func notx(e ast.Expr) ast.Expr { return &ast.NotExpr{Expr: e} }

func whereOf(t *testing.T, sql string) ast.Expr {
	t.Helper()
	return mustParse(t, sql).(*ast.SelectStmt).Where
}

func TestParseWhereLogic(t *testing.T) {
	a1 := binx("=", colx("a"), lit(int64(1)))
	b2 := binx("=", colx("b"), lit(int64(2)))
	c3 := binx("=", colx("c"), lit(int64(3)))

	tests := []struct {
		where string
		want  ast.Expr
	}{
		// the operators
		{"a = 1 AND b = 2", binx("AND", a1, b2)},
		{"a = 1 OR b = 2", binx("OR", a1, b2)},
		{"NOT a = 1", notx(a1)},

		// priority: AND binds tighter than OR, NOT tighter than AND
		{"a = 1 OR b = 2 AND c = 3", binx("OR", a1, binx("AND", b2, c3))},
		{"a = 1 AND b = 2 OR c = 3", binx("OR", binx("AND", a1, b2), c3)},
		{"NOT a = 1 AND b = 2", binx("AND", notx(a1), b2)},
		{"a = 1 AND NOT b = 2", binx("AND", a1, notx(b2))},
		{"NOT a = 1 OR b = 2", binx("OR", notx(a1), b2)},

		// AND and OR are left-associative
		{"a = 1 AND b = 2 AND c = 3", binx("AND", binx("AND", a1, b2), c3)},
		{"a = 1 OR b = 2 OR c = 3", binx("OR", binx("OR", a1, b2), c3)},

		// NOT can be repeated
		{"NOT NOT a = 1", notx(notx(a1))},

		// parentheses change the grouping, and add no node
		{"(a = 1 OR b = 2) AND c = 3", binx("AND", binx("OR", a1, b2), c3)},
		{"a = 1 AND (b = 2 OR c = 3)", binx("AND", a1, binx("OR", b2, c3))},
		{"NOT (a = 1 OR b = 2)", notx(binx("OR", a1, b2))},
		{"(a = 1)", a1},
		{"((a = 1))", a1},
		{"(a = 1 AND b = 2) OR c = 3", binx("OR", binx("AND", a1, b2), c3)},
		{"((a = 1 OR b = 2) AND (c = 3))", binx("AND", binx("OR", a1, b2), c3)},

		// an operand can be a bare column or a literal
		{"active AND NOT vip", binx("AND", colx("active"), notx(colx("vip")))},
		{"TRUE OR FALSE", binx("OR", lit(true), lit(false))},
		{"NOT active", notx(colx("active"))},

		// keywords are not case sensitive
		{"a = 1 and b = 2 Or NoT c = 3", binx("OR", binx("AND", a1, b2), notx(c3))},

		// a plain comparison still works
		{"a = 1", a1},
		{"a >= -5", binx(">=", colx("a"), lit(int64(-5)))},
	}
	for _, tt := range tests {
		got := whereOf(t, "SELECT x FROM t WHERE "+tt.where)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("WHERE %s\n got %s\nwant %s", tt.where, dump(got), dump(tt.want))
		}
	}
}

func TestParseWhereLogicWithSemicolonAndColumns(t *testing.T) {
	got := mustParse(t, "SELECT id, name FROM users WHERE id > 1 AND NOT (name = 'bob' OR id = 5);")
	s := got.(*ast.SelectStmt)
	want := binx("AND",
		binx(">", colx("id"), lit(int64(1))),
		notx(binx("OR", binx("=", colx("name"), lit("bob")), binx("=", colx("id"), lit(int64(5))))))
	if !reflect.DeepEqual(s.Where, want) {
		t.Errorf("got %s\nwant %s", dump(s.Where), dump(want))
	}
	if len(s.Columns) != 2 || s.Table != "users" {
		t.Errorf("columns or table were damaged: %#v", s)
	}
}

func TestParseWhereLogicErrors(t *testing.T) {
	for _, where := range []string{
		"a = 1 AND", // nothing after AND
		"a = 1 OR",  // nothing after OR
		"AND a = 1", // nothing before AND
		"OR a = 1",  // nothing before OR
		"a = 1 AND OR b = 2",
		"a = 1 OR OR b = 2",
		"a = 1 AND AND b = 2",
		"NOT", // nothing after NOT
		"NOT NOT",
		"a = 1 NOT b = 2", // NOT is not an infix operator
		"(a = 1",          // missing )
		"((a = 1)",
		"a = 1)", // extra )
		"()",     // empty parenthesis
		"( )",
		"(a = 1 AND)",
		"(AND a = 1)",
		"a = 1 b = 2",       // two conditions without operator
		"a = 1 AND b = 2 c", // trailing garbage
		"(a = 1) (b = 2)",
	} {
		sql := "SELECT x FROM t WHERE " + where
		_, err := Parse(sql)
		if err == nil {
			t.Errorf("Parse(%q): expected a syntax error", sql)
		} else if errors.Is(err, ErrNotImplemented) {
			t.Errorf("Parse(%q) = %v: a syntax error was expected", sql, err)
		}
	}
}

func TestParseWhereLogicDoesNotChangeInsert(t *testing.T) {
	// A parenthesis is a grouping in a condition only: a VALUES tuple is still a list of values.
	got := mustParse(t, "INSERT INTO t VALUES (1, 'a')")
	want := &ast.InsertStmt{Table: "t", Rows: [][]ast.Expr{{lit(int64(1)), lit("a")}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
	if _, err := Parse("INSERT INTO t VALUES ((1))"); err == nil {
		t.Error("INSERT INTO t VALUES ((1)) should stay a syntax error")
	}
}

// dump renders an expression on one line, to read the failures of the tests above.
func dump(e ast.Expr) string {
	switch x := e.(type) {
	case nil:
		return "<nil>"
	case *ast.BinaryExpr:
		return "(" + dump(x.Left) + " " + x.Op + " " + dump(x.Right) + ")"
	case *ast.NotExpr:
		return "NOT " + dump(x.Expr)
	case *ast.ColumnRef:
		return x.Name
	case *ast.Literal:
		return reflectString(x.Value)
	}
	return "?"
}

func reflectString(v any) string {
	switch x := v.(type) {
	case string:
		return "'" + x + "'"
	case nil:
		return "NULL"
	}
	return fmt.Sprint(v)
}
