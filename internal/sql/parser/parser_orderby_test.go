package parser

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/sql/ast"
)

func i64(n int64) *int64 { return &n }

func asc(col string) ast.OrderItem  { return ast.OrderItem{Column: col} }
func desc(col string) ast.OrderItem { return ast.OrderItem{Column: col, Desc: true} }

func TestParseOrderByLimit(t *testing.T) {
	star := []ast.Expr{&ast.Star{}}
	tests := []struct {
		sql  string
		want *ast.SelectStmt
	}{
		// nothing: the new fields stay at their zero value
		{"SELECT * FROM t", &ast.SelectStmt{Columns: star, Table: "t"}},

		// ORDER BY
		{"SELECT * FROM t ORDER BY a", &ast.SelectStmt{Columns: star, Table: "t", OrderBy: []ast.OrderItem{asc("a")}}},
		{"SELECT * FROM t ORDER BY a ASC", &ast.SelectStmt{Columns: star, Table: "t", OrderBy: []ast.OrderItem{asc("a")}}},
		{"SELECT * FROM t ORDER BY a DESC", &ast.SelectStmt{Columns: star, Table: "t", OrderBy: []ast.OrderItem{desc("a")}}},
		{"select * from t order by a desc", &ast.SelectStmt{Columns: star, Table: "t", OrderBy: []ast.OrderItem{desc("a")}}},
		{
			"SELECT * FROM t ORDER BY a DESC, b, c ASC",
			&ast.SelectStmt{Columns: star, Table: "t", OrderBy: []ast.OrderItem{desc("a"), asc("b"), asc("c")}},
		},
		{
			"SELECT * FROM t ORDER BY b, a DESC",
			&ast.SelectStmt{Columns: star, Table: "t", OrderBy: []ast.OrderItem{asc("b"), desc("a")}},
		},
		{"SELECT * FROM t ORDER BY a;", &ast.SelectStmt{Columns: star, Table: "t", OrderBy: []ast.OrderItem{asc("a")}}},

		// LIMIT and OFFSET
		{"SELECT * FROM t LIMIT 5", &ast.SelectStmt{Columns: star, Table: "t", Limit: i64(5)}},
		{"SELECT * FROM t LIMIT 0", &ast.SelectStmt{Columns: star, Table: "t", Limit: i64(0)}},
		{"select * from t limit 5;", &ast.SelectStmt{Columns: star, Table: "t", Limit: i64(5)}},
		{"SELECT * FROM t LIMIT 5 OFFSET 2", &ast.SelectStmt{Columns: star, Table: "t", Limit: i64(5), Offset: i64(2)}},
		{"SELECT * FROM t LIMIT 5 OFFSET 0", &ast.SelectStmt{Columns: star, Table: "t", Limit: i64(5), Offset: i64(0)}},
		{
			"SELECT * FROM t LIMIT 9223372036854775807",
			&ast.SelectStmt{Columns: star, Table: "t", Limit: i64(9223372036854775807)},
		},

		// the three clauses, after a WHERE
		{
			"SELECT a, b FROM t WHERE x = 1 ORDER BY a DESC LIMIT 10 OFFSET 20;",
			&ast.SelectStmt{
				Columns: []ast.Expr{colx("a"), colx("b")},
				Table:   "t",
				Where:   binx("=", colx("x"), lit(int64(1))),
				OrderBy: []ast.OrderItem{desc("a")},
				Limit:   i64(10),
				Offset:  i64(20),
			},
		},
		{
			"SELECT * FROM t WHERE x = 1 OR y = 2 ORDER BY a LIMIT 3",
			&ast.SelectStmt{
				Columns: star,
				Table:   "t",
				Where:   binx("OR", binx("=", colx("x"), lit(int64(1))), binx("=", colx("y"), lit(int64(2)))),
				OrderBy: []ast.OrderItem{asc("a")},
				Limit:   i64(3),
			},
		},
	}
	for _, tt := range tests {
		got, err := Parse(tt.sql)
		if err != nil {
			t.Errorf("Parse(%q): %v", tt.sql, err)
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Parse(%q) =\n%s\nwant\n%s", tt.sql, dumpSelect(got), dumpSelect(tt.want))
		}
	}
}

// dumpSelect renders the ORDER BY, LIMIT and OFFSET of a SELECT on one line, to
// read the failures of the test above.
func dumpSelect(s ast.Statement) string {
	sel, ok := s.(*ast.SelectStmt)
	if !ok {
		return fmt.Sprintf("%T", s)
	}
	var items []string
	for _, it := range sel.OrderBy {
		dir := "ASC"
		if it.Desc {
			dir = "DESC"
		}
		items = append(items, it.Column+" "+dir)
	}
	count := func(p *int64) string {
		if p == nil {
			return "none"
		}
		return fmt.Sprint(*p)
	}
	return fmt.Sprintf("  FROM %s WHERE %s ORDER BY [%s] LIMIT %s OFFSET %s",
		sel.Table, dump(sel.Where), strings.Join(items, ", "), count(sel.Limit), count(sel.Offset))
}

func TestParseOrderByLimitErrors(t *testing.T) {
	for _, sql := range []string{
		// ORDER BY
		"SELECT * FROM t ORDER",                  // no BY
		"SELECT * FROM t ORDER a",                // no BY
		"SELECT * FROM t ORDER BY",               // no item
		"SELECT * FROM t ORDER BY ,",             // an empty item
		"SELECT * FROM t ORDER BY a,",            // trailing comma
		"SELECT * FROM t ORDER BY , a",           // leading comma
		"SELECT * FROM t ORDER BY 1",             // a number is not a column
		"SELECT * FROM t ORDER BY 'a'",           // neither is a string
		"SELECT * FROM t ORDER BY (a)",           // no parenthesis
		"SELECT * FROM t ORDER BY a b",           // two columns without a comma
		"SELECT * FROM t ORDER BY a DESC ASC",    // two directions
		"SELECT * FROM t ORDER BY a DESC DESC",   // twice the same one
		"SELECT * FROM t ORDER BY DESC",          // a direction alone
		"SELECT * FROM t ORDER BY a = 1",         // an expression is not a column
		"SELECT * FROM t ORDER BY a DESCENDING",  // not a keyword
		"SELECT * FROM t BY a",                   // BY alone
		"SELECT * FROM t ORDER BY a ORDER BY b",  // twice
		"SELECT * FROM t ORDER BY a WHERE x = 1", // in the wrong order
		"SELECT * FROM t ORDER BY a LIMIT",       // the LIMIT has no count
		"SELECT * FROM t ORDER BY a LIMIT 5 x",   // trailing garbage
		"SELECT * FROM t LIMIT 5 ORDER BY a",     // in the wrong order
		"SELECT * FROM t LIMIT 5 WHERE x = 1",    // in the wrong order
		// LIMIT and OFFSET
		"SELECT * FROM t LIMIT",                      // no count
		"SELECT * FROM t LIMIT x",                    // not a number
		"SELECT * FROM t LIMIT 'a'",                  // not a number
		"SELECT * FROM t LIMIT -1",                   // negative
		"SELECT * FROM t LIMIT 1.5",                  // not an integer
		"SELECT * FROM t LIMIT 99999999999999999999", // too large for an int64
		"SELECT * FROM t LIMIT TRUE",                 // not a number
		"SELECT * FROM t LIMIT 5 6",                  // two counts
		"SELECT * FROM t LIMIT 5,",                   // a comma
		"SELECT * FROM t LIMIT 5 OFFSET",             // OFFSET without a count
		"SELECT * FROM t LIMIT 5 OFFSET x",           // not a number
		"SELECT * FROM t LIMIT 5 OFFSET -1",          // negative
		"SELECT * FROM t LIMIT 5 OFFSET 1.5",         // not an integer
		"SELECT * FROM t LIMIT 5 OFFSET 1 OFFSET 2",  // twice
		"SELECT * FROM t OFFSET 5",                   // OFFSET without a LIMIT
		"SELECT * FROM t OFFSET 5 LIMIT 5",           // in the wrong order
		"SELECT * FROM t LIMIT 5 LIMIT 6",            // twice
	} {
		_, err := Parse(sql)
		if err == nil {
			t.Errorf("Parse(%q): expected a syntax error", sql)
		} else if errors.Is(err, ErrNotImplemented) {
			t.Errorf("Parse(%q) = %v: a syntax error was expected", sql, err)
		}
	}
}

func TestParseOrderByLimitKeepsTheWhere(t *testing.T) {
	// the condition is read up to ORDER or LIMIT: those words end it
	sel := mustParse(t, "SELECT * FROM t WHERE a = 1 AND b = 2 ORDER BY a LIMIT 1").(*ast.SelectStmt)
	want := binx("AND", binx("=", colx("a"), lit(int64(1))), binx("=", colx("b"), lit(int64(2))))
	if !reflect.DeepEqual(sel.Where, want) {
		t.Errorf("Where = %s, want %s", dump(sel.Where), dump(want))
	}
	sel = mustParse(t, "SELECT * FROM t WHERE (a = 1) LIMIT 1").(*ast.SelectStmt)
	if !reflect.DeepEqual(sel.Where, binx("=", colx("a"), lit(int64(1)))) || sel.Limit == nil || *sel.Limit != 1 {
		t.Errorf("unexpected AST: Where %s, Limit %v", dump(sel.Where), sel.Limit)
	}
}
