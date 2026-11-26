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
	if _, err := Parse("INSERT INTO t VALUES (1)"); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("INSERT: got %v, want ErrNotImplemented", err)
	}
	for _, in := range []string{"", "SELECT FROM t", "SELECT a FROM", "SELECT a FROM t extra"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q): expected error", in)
		}
	}
}
