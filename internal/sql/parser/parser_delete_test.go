package parser

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/sql/ast"
)

func TestParseDelete(t *testing.T) {
	tests := []struct {
		sql  string
		want *ast.DeleteStmt
	}{
		// without WHERE: every row, Where stays nil
		{"DELETE FROM users", &ast.DeleteStmt{Table: "users"}},
		{"DELETE FROM users;", &ast.DeleteStmt{Table: "users"}},
		{"delete from users", &ast.DeleteStmt{Table: "users"}},

		// with a simple condition
		{
			"DELETE FROM users WHERE id = 2",
			&ast.DeleteStmt{Table: "users", Where: binx("=", colx("id"), lit(int64(2)))},
		},
		{
			"delete from users where name <> 'bob';",
			&ast.DeleteStmt{Table: "users", Where: binx("<>", colx("name"), lit("bob"))},
		},
		{
			"DELETE FROM users WHERE active",
			&ast.DeleteStmt{Table: "users", Where: colx("active")},
		},

		// the whole condition grammar is available: AND, OR, NOT, parentheses
		{
			"DELETE FROM t WHERE a = 1 OR b = 2 AND c = 3",
			&ast.DeleteStmt{Table: "t", Where: binx("OR",
				binx("=", colx("a"), lit(int64(1))),
				binx("AND",
					binx("=", colx("b"), lit(int64(2))),
					binx("=", colx("c"), lit(int64(3)))))},
		},
		{
			"DELETE FROM t WHERE NOT (a = 1 OR b = 2)",
			&ast.DeleteStmt{Table: "t", Where: notx(binx("OR",
				binx("=", colx("a"), lit(int64(1))),
				binx("=", colx("b"), lit(int64(2)))))},
		},
	}
	for _, tt := range tests {
		got, err := Parse(tt.sql)
		if err != nil {
			t.Errorf("Parse(%q): %v", tt.sql, err)
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Parse(%q) = %s, want %s", tt.sql, dumpDelete(got), dumpDelete(tt.want))
		}
	}
}

// dumpDelete renders a DELETE on one line, to read the failures of the test above.
func dumpDelete(s ast.Statement) string {
	d, ok := s.(*ast.DeleteStmt)
	if !ok {
		return fmt.Sprintf("%T", s)
	}
	return "DELETE FROM " + d.Table + " WHERE " + dump(d.Where)
}

func TestParseDeleteReturnsADeleteStmt(t *testing.T) {
	// not a *SelectStmt, not nil: the executor dispatches on the type
	stmt := mustParse(t, "DELETE FROM users WHERE id = 1")
	if _, ok := stmt.(*ast.DeleteStmt); !ok {
		t.Fatalf("Parse returned a %T, want *ast.DeleteStmt", stmt)
	}
}

func TestParseDeleteErrors(t *testing.T) {
	for _, sql := range []string{
		"DELETE",                                // nothing after DELETE
		"DELETE users",                          // FROM is missing
		"DELETE FROM",                           // no table
		"DELETE FROM 5",                         // the table is not a name
		"DELETE FROM *",                         // a star is not a table
		"DELETE FROM users WHERE",               // WHERE without a condition
		"DELETE FROM users WHERE id =",          // incomplete condition
		"DELETE FROM users WHERE id = 1 AND",    // dangling AND
		"DELETE FROM users WHERE (id = 1",       // unclosed parenthesis
		"DELETE FROM users WHERE ()",            // empty parenthesis
		"DELETE FROM users WHERE id = 1 id = 2", // two conditions without operator
		"DELETE FROM users users",               // trailing garbage
		"DELETE FROM users WHERE id = 1 x",      // trailing garbage after a condition
		"DELETE FROM users, orders",             // one table only
		"DELETE id FROM users",                  // DELETE has no column list
		"DELETE * FROM users",                   // neither has it a star
	} {
		_, err := Parse(sql)
		if err == nil {
			t.Errorf("Parse(%q): expected a syntax error", sql)
		} else if errors.Is(err, ErrNotImplemented) || errors.Is(err, errTODO) {
			t.Errorf("Parse(%q) = %v: a syntax error was expected", sql, err)
		}
	}
}
