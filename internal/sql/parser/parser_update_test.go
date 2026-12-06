package parser

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/sql/ast"
)

func set(col string, v ast.Expr) ast.Assignment { return ast.Assignment{Column: col, Value: v} }

func TestParseUpdate(t *testing.T) {
	tests := []struct {
		sql  string
		want *ast.UpdateStmt
	}{
		// one assignment, without WHERE: every row, Where stays nil
		{
			"UPDATE users SET name = 'bob'",
			&ast.UpdateStmt{Table: "users", Sets: []ast.Assignment{set("name", lit("bob"))}},
		},
		{
			"UPDATE users SET name = 'bob';",
			&ast.UpdateStmt{Table: "users", Sets: []ast.Assignment{set("name", lit("bob"))}},
		},
		{
			"update users set name = 'bob'",
			&ast.UpdateStmt{Table: "users", Sets: []ast.Assignment{set("name", lit("bob"))}},
		},

		// the kinds of values
		{"UPDATE t SET n = 5", &ast.UpdateStmt{Table: "t", Sets: []ast.Assignment{set("n", lit(int64(5)))}}},
		{"UPDATE t SET n = -5", &ast.UpdateStmt{Table: "t", Sets: []ast.Assignment{set("n", lit(int64(-5)))}}},
		{"UPDATE t SET ok = TRUE", &ast.UpdateStmt{Table: "t", Sets: []ast.Assignment{set("ok", lit(true))}}},
		{"UPDATE t SET ok = false", &ast.UpdateStmt{Table: "t", Sets: []ast.Assignment{set("ok", lit(false))}}},
		{"UPDATE t SET a = NULL", &ast.UpdateStmt{Table: "t", Sets: []ast.Assignment{set("a", lit(nil))}}},
		// a column as a value is the parser's business to accept, the executor's to refuse
		{"UPDATE t SET a = b", &ast.UpdateStmt{Table: "t", Sets: []ast.Assignment{set("a", colx("b"))}}},

		// several assignments, kept in the order of the statement
		{
			"UPDATE t SET a = 1, b = 'x', c = NULL",
			&ast.UpdateStmt{Table: "t", Sets: []ast.Assignment{
				set("a", lit(int64(1))), set("b", lit("x")), set("c", lit(nil)),
			}},
		},
		{
			"UPDATE t SET b = 1, a = 2",
			&ast.UpdateStmt{Table: "t", Sets: []ast.Assignment{set("b", lit(int64(1))), set("a", lit(int64(2)))}},
		},

		// with a condition
		{
			"UPDATE users SET name = 'bob' WHERE id = 2",
			&ast.UpdateStmt{
				Table: "users",
				Sets:  []ast.Assignment{set("name", lit("bob"))},
				Where: binx("=", colx("id"), lit(int64(2))),
			},
		},
		{
			"update users set a = 1, b = 2 where active;",
			&ast.UpdateStmt{
				Table: "users",
				Sets:  []ast.Assignment{set("a", lit(int64(1))), set("b", lit(int64(2)))},
				Where: colx("active"),
			},
		},
		// the whole condition grammar is available
		{
			"UPDATE t SET a = 1 WHERE b = 2 OR NOT (c = 3 AND d = 4)",
			&ast.UpdateStmt{
				Table: "t",
				Sets:  []ast.Assignment{set("a", lit(int64(1)))},
				Where: binx("OR",
					binx("=", colx("b"), lit(int64(2))),
					notx(binx("AND",
						binx("=", colx("c"), lit(int64(3))),
						binx("=", colx("d"), lit(int64(4)))))),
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
			t.Errorf("Parse(%q) = %s, want %s", tt.sql, dumpUpdate(got), dumpUpdate(tt.want))
		}
	}
}

// dumpUpdate renders an UPDATE on one line, to read the failures of the test above.
func dumpUpdate(s ast.Statement) string {
	u, ok := s.(*ast.UpdateStmt)
	if !ok {
		return fmt.Sprintf("%T", s)
	}
	var sets []string
	for _, a := range u.Sets {
		sets = append(sets, a.Column+" = "+dump(a.Value))
	}
	return "UPDATE " + u.Table + " SET " + strings.Join(sets, ", ") + " WHERE " + dump(u.Where)
}

func TestParseUpdateReturnsAnUpdateStmt(t *testing.T) {
	// not a *SelectStmt, not nil: the executor dispatches on the type
	stmt := mustParse(t, "UPDATE users SET name = 'x' WHERE id = 1")
	u, ok := stmt.(*ast.UpdateStmt)
	if !ok {
		t.Fatalf("Parse returned a %T, want *ast.UpdateStmt", stmt)
	}
	if len(u.Sets) != 1 {
		t.Errorf("got %d assignments, want 1", len(u.Sets))
	}
}

func TestParseUpdateErrors(t *testing.T) {
	for _, sql := range []string{
		"UPDATE",                                       // nothing after UPDATE
		"UPDATE users",                                 // SET is missing
		"UPDATE users SET",                             // empty list
		"UPDATE users SET a",                           // no "="
		"UPDATE users SET a =",                         // no value
		"UPDATE users SET = 1",                         // no column
		"UPDATE users SET 1 = a",                       // the column is not a name
		"UPDATE users SET a = = 1",                     // two "="
		"UPDATE users SET a = 1,",                      // trailing comma
		"UPDATE users SET , a = 1",                     // leading comma
		"UPDATE users SET a = 1 b = 2",                 // two assignments without a comma
		"UPDATE users SET a, b = 1",                    // a column without value
		"UPDATE users SET (a) = 1",                     // no parenthesis around the column
		"UPDATE users SET a = (1)",                     // nor around the value
		"UPDATE users SET a = 1 WHERE",                 // WHERE without a condition
		"UPDATE users SET a = 1 WHERE (b = 2",          // unclosed parenthesis
		"UPDATE users SET a = 1 WHERE b = 2 x",         // trailing garbage
		"UPDATE users SET a = 1 AND b = 2",             // AND is not a separator of assignments
		"UPDATE SET a = 1",                             // the table is missing
		"UPDATE 5 SET a = 1",                           // the table is not a name
		"UPDATE users a = 1",                           // SET is missing
		"UPDATE users, orders SET a = 1",               // one table only
		"UPDATE users SET a = 1 WHERE b = 2 SET c = 3", // SET twice
	} {
		_, err := Parse(sql)
		if err == nil {
			t.Errorf("Parse(%q): expected a syntax error", sql)
		} else if errors.Is(err, ErrNotImplemented) || errors.Is(err, errTODO) {
			t.Errorf("Parse(%q) = %v: a syntax error was expected", sql, err)
		}
	}
}
