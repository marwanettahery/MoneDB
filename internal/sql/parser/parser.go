// Package parser builds an AST from SQL text (recursive-descent parser).
package parser

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/sql/lexer"
)

// ErrNotImplemented is returned for statements the parser does not support yet.
var ErrNotImplemented = errors.New("statement not implemented yet")

// Parse parses a single SQL statement (a trailing ';' is allowed).
func Parse(sql string) (ast.Statement, error) {
	toks, err := lexer.Tokenize(sql)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	stmt, err := p.statement()
	if err != nil {
		return nil, err
	}
	p.accept(lexer.Semicolon, "")
	if !p.at(lexer.EOF, "") {
		return nil, p.errorf("unexpected %q after end of statement", p.cur().Value)
	}
	return stmt, nil
}

type parser struct {
	toks []lexer.Token
	pos  int
}

func (p *parser) cur() lexer.Token { return p.toks[p.pos] }

func (p *parser) at(k lexer.Kind, v string) bool {
	t := p.cur()
	return t.Kind == k && (v == "" || t.Value == v)
}

func (p *parser) accept(k lexer.Kind, v string) bool {
	if p.at(k, v) {
		p.pos++
		return true
	}
	return false
}

func (p *parser) expect(k lexer.Kind, v string) (lexer.Token, error) {
	t := p.cur()
	if !p.at(k, v) {
		want := v
		if want == "" {
			want = k.String()
		}
		return t, p.errorf("expected %s, got %q", want, t.Value)
	}
	p.pos++
	return t, nil
}

func (p *parser) errorf(format string, args ...any) error {
	return fmt.Errorf("syntax error at position %d: %s", p.cur().Pos, fmt.Sprintf(format, args...))
}

func (p *parser) statement() (ast.Statement, error) {
	switch {
	case p.at(lexer.Keyword, "SELECT"):
		return p.selectStmt()
	case p.at(lexer.EOF, ""):
		return nil, p.errorf("empty query")
	default:
		return nil, fmt.Errorf("%q: %w", p.cur().Value, ErrNotImplemented)
	}
}

func (p *parser) selectStmt() (*ast.SelectStmt, error) {
	p.pos++ // SELECT
	s := &ast.SelectStmt{}

	if p.accept(lexer.Star, "") {
		s.Columns = []ast.Expr{&ast.Star{}}
	} else {
		for {
			e, err := p.primary()
			if err != nil {
				return nil, err
			}
			s.Columns = append(s.Columns, e)
			if !p.accept(lexer.Comma, "") {
				break
			}
		}
	}

	if _, err := p.expect(lexer.Keyword, "FROM"); err != nil {
		return nil, err
	}
	tbl, err := p.expect(lexer.Ident, "")
	if err != nil {
		return nil, err
	}
	s.Table = tbl.Value

	if p.accept(lexer.Keyword, "WHERE") {
		if s.Where, err = p.comparison(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

var comparisonOps = map[lexer.Kind]bool{
	lexer.Eq: true, lexer.NotEq: true, lexer.Lt: true, lexer.Lte: true, lexer.Gt: true, lexer.Gte: true,
}

// comparison parses <primary> [<op> <primary>]. TODO: AND/OR, precedence, arithmetic.
func (p *parser) comparison() (ast.Expr, error) {
	left, err := p.primary()
	if err != nil {
		return nil, err
	}
	if op := p.cur(); comparisonOps[op.Kind] {
		p.pos++
		right, err := p.primary()
		if err != nil {
			return nil, err
		}
		return &ast.BinaryExpr{Op: op.Value, Left: left, Right: right}, nil
	}
	return left, nil
}

func (p *parser) primary() (ast.Expr, error) {
	t := p.cur()
	switch {
	case t.Kind == lexer.Ident:
		p.pos++
		return &ast.ColumnRef{Name: t.Value}, nil
	case t.Kind == lexer.String:
		p.pos++
		return &ast.Literal{Value: t.Value}, nil
	case t.Kind == lexer.Number:
		p.pos++
		if n, err := strconv.ParseInt(t.Value, 10, 64); err == nil {
			return &ast.Literal{Value: n}, nil
		}
		f, err := strconv.ParseFloat(t.Value, 64)
		if err != nil {
			return nil, p.errorf("invalid number %q", t.Value)
		}
		return &ast.Literal{Value: f}, nil
	case t.Kind == lexer.Keyword && (t.Value == "TRUE" || t.Value == "FALSE"):
		p.pos++
		return &ast.Literal{Value: t.Value == "TRUE"}, nil
	case t.Kind == lexer.Keyword && t.Value == "NULL":
		p.pos++
		return &ast.Literal{Value: nil}, nil
	}
	return nil, p.errorf("unexpected %q", t.Value)
}
