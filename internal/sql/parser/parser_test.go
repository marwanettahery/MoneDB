package parser

import (
	"errors"
	"reflect"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/sql/ast"
)

func TestParseSelect(t *testing.T) {
	got, err := Parse("SELECT id, name FROM users WHERE age >= 18;")
	if err != nil {
		t.Fatal(err)
	}
	want := &ast.SelectStmt{
		Columns: []ast.Expr{&ast.ColumnRef{Name: "id"}, &ast.ColumnRef{Name: "name"}},
		Table:   "users",
		Where: &ast.BinaryExpr{
			Op:    ">=",
			Left:  &ast.ColumnRef{Name: "age"},
			Right: &ast.Literal{Value: int64(18)},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestParseSelectStar(t *testing.T) {
	got, err := Parse("select * from t")
	if err != nil {
		t.Fatal(err)
	}
	s := got.(*ast.SelectStmt)
	if _, ok := s.Columns[0].(*ast.Star); !ok || s.Table != "t" {
		t.Errorf("unexpected AST: %#v", s)
	}
}

func TestParseErrors(t *testing.T) {
	for _, in := range []string{"DROP TABLE t", "UPDATE t SET a = 1", "DELETE FROM t"} {
		if _, err := Parse(in); !errors.Is(err, ErrNotImplemented) {
			t.Errorf("Parse(%q): got %v, want ErrNotImplemented", in, err)
		}
	}
	for _, in := range []string{"", "SELECT FROM t", "SELECT a FROM", "SELECT a FROM t extra"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q): expected error", in)
		}
	}
}

func mustParse(t *testing.T, sql string) ast.Statement {
	t.Helper()
	stmt, err := Parse(sql)
	if err != nil {
		t.Fatalf("Parse(%q): %v", sql, err)
	}
	return stmt
}

func lit(v any) ast.Expr { return &ast.Literal{Value: v} }

func TestParseCreateTable(t *testing.T) {
	got := mustParse(t, "CREATE TABLE users (id INT PRIMARY KEY, name TEXT NOT NULL, active BOOL);")
	want := &ast.CreateTableStmt{
		Name: "users",
		Columns: []ast.ColumnDef{
			{Name: "id", Type: "INT", PrimaryKey: true},
			{Name: "name", Type: "TEXT", NotNull: true},
			{Name: "active", Type: "BOOL"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestParseCreateTableCaseAndLength(t *testing.T) {
	// keywords are case-insensitive, identifiers are lower-cased by the lexer,
	// and the length of VARCHAR(255) is accepted and ignored
	got := mustParse(t, "create table Items (ID integer, Label varchar(255), Big BigInt)")
	want := &ast.CreateTableStmt{
		Name: "items",
		Columns: []ast.ColumnDef{
			{Name: "id", Type: "INTEGER"},
			{Name: "label", Type: "VARCHAR"},
			{Name: "big", Type: "BIGINT"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestParseCreateTableConstraintOrder(t *testing.T) {
	// the constraints may come in any order
	got := mustParse(t, "CREATE TABLE t (a INT NOT NULL PRIMARY KEY, b INT PRIMARY KEY NOT NULL)")
	want := &ast.CreateTableStmt{
		Name: "t",
		Columns: []ast.ColumnDef{
			{Name: "a", Type: "INT", NotNull: true, PrimaryKey: true},
			{Name: "b", Type: "INT", NotNull: true, PrimaryKey: true},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestParseCreateTableErrors(t *testing.T) {
	for _, in := range []string{
		"CREATE",
		"CREATE TABLE",
		"CREATE TABLE t",
		"CREATE TABLE (a INT)",
		"CREATE users (a INT)",
		"CREATE TABLE t ()",
		"CREATE TABLE t (a)",
		"CREATE TABLE t (a FOO)",
		"CREATE TABLE t (INT)",
		"CREATE TABLE t (a INT,)",
		"CREATE TABLE t (a INT b INT)",
		"CREATE TABLE t (a INT",
		"CREATE TABLE t (a INT) extra",
		"CREATE TABLE t (a INT PRIMARY)",
		"CREATE TABLE t (a INT NOT)",
		"CREATE TABLE t (a VARCHAR(abc))",
		"CREATE TABLE t (a VARCHAR(10)",
	} {
		_, err := Parse(in)
		if err == nil {
			t.Errorf("Parse(%q): expected an error", in)
			continue
		}
		if errors.Is(err, ErrNotImplemented) {
			t.Errorf("Parse(%q): got %v, want a syntax error", in, err)
		}
	}
}

func TestParseInsert(t *testing.T) {
	got := mustParse(t, "INSERT INTO users VALUES (1, 'alice', true);")
	want := &ast.InsertStmt{
		Table: "users",
		Rows:  [][]ast.Expr{{lit(int64(1)), lit("alice"), lit(true)}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestParseInsertColumnsAndManyRows(t *testing.T) {
	got := mustParse(t, "insert into users (name, id) values ('a', 1), ('b', 2), ('it''s', 3)")
	want := &ast.InsertStmt{
		Table:   "users",
		Columns: []string{"name", "id"},
		Rows: [][]ast.Expr{
			{lit("a"), lit(int64(1))},
			{lit("b"), lit(int64(2))},
			{lit("it's"), lit(int64(3))},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestParseInsertNullAndFalse(t *testing.T) {
	got := mustParse(t, "INSERT INTO t VALUES (NULL, false, 2.5)")
	want := &ast.InsertStmt{
		Table: "t",
		Rows:  [][]ast.Expr{{lit(nil), lit(false), lit(2.5)}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestParseNegativeLiteral(t *testing.T) {
	got := mustParse(t, "INSERT INTO t VALUES (-5, -2.5, 7)")
	want := &ast.InsertStmt{
		Table: "t",
		Rows:  [][]ast.Expr{{lit(int64(-5)), lit(-2.5), lit(int64(7))}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v\nwant %#v", got, want)
	}
}

func TestParseNegativeLiteralErrors(t *testing.T) {
	for _, in := range []string{
		"INSERT INTO t VALUES (-)",
		"INSERT INTO t VALUES (-'a')",
		"INSERT INTO t VALUES (-true)",
		"INSERT INTO t VALUES (-x)",
	} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q): expected an error", in)
		}
	}
}

func TestParseInsertErrors(t *testing.T) {
	for _, in := range []string{
		"INSERT",
		"INSERT INTO",
		"INSERT INTO t",
		"INSERT t VALUES (1)",
		"INSERT INTO t VALUES",
		"INSERT INTO t VALUES ()",
		"INSERT INTO t VALUES (1",
		"INSERT INTO t VALUES (1,)",
		"INSERT INTO t VALUES (1) (2)",
		"INSERT INTO t VALUES (1),",
		"INSERT INTO t () VALUES (1)",
		"INSERT INTO t (a,) VALUES (1)",
		"INSERT INTO t (a VALUES (1)",
		"INSERT INTO t (1) VALUES (1)",
		"INSERT INTO t (a) (1)",
		"INSERT INTO t VALUES (1) extra",
	} {
		_, err := Parse(in)
		if err == nil {
			t.Errorf("Parse(%q): expected an error", in)
			continue
		}
		if errors.Is(err, ErrNotImplemented) {
			t.Errorf("Parse(%q): got %v, want a syntax error", in, err)
		}
	}
}

func TestParseKeepsSelectWorking(t *testing.T) {
	// the new statements must not break the existing one
	if _, ok := mustParse(t, "SELECT a FROM t").(*ast.SelectStmt); !ok {
		t.Error("SELECT is no longer parsed as a SelectStmt")
	}
}
