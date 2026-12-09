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
	case p.at(lexer.Keyword, "INSERT"):
		return p.insertStmt()
	case p.at(lexer.Keyword, "CREATE"):
		return p.createTableStmt()
	case p.at(lexer.Keyword, "DELETE"):
		return p.deleteStmt()
	case p.at(lexer.Keyword, "UPDATE"):
		return p.updateStmt()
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
		if s.Where, err = p.expr(); err != nil {
			return nil, err
		}
	}
	if p.accept(lexer.Keyword, "ORDER") {
		if s.OrderBy, err = p.orderBy(); err != nil {
			return nil, err
		}
	}
	if p.accept(lexer.Keyword, "LIMIT") {
		if s.Limit, s.Offset, err = p.limitClause(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// orderBy parses what follows the ORDER keyword of a SELECT:
//
//	BY <orderItem> {, <orderItem>}
//
// The current token is the BY (ORDER was just accepted by selectStmt). At least
// one item is required: a missing BY, an empty list, a leading or trailing
// comma are syntax errors. The items are returned in the order of the statement.
func (p *parser) orderBy() ([]ast.OrderItem, error) {
	if _, err := p.expect(lexer.Keyword, "BY"); err != nil {
		return nil, err
	}
	orderItems := make([]ast.OrderItem, 0)
	for {
		item, err := p.orderItem()
		if err != nil {
			return nil, err
		}
		orderItems = append(orderItems, item)
		if !p.accept(lexer.Comma, "") {
			break
		}
	}
	return orderItems, nil
}

// orderItem parses one item of an ORDER BY:
//
//	<column> [ASC | DESC]
//
// The column is an identifier (a number is a syntax error: ORDER BY 1 is not
// supported). ASC and DESC are keywords; without any of them the order is
// ascending. Only one direction is allowed (ORDER BY a DESC ASC leaves ASC
// unread, and Parse rejects it).
func (p *parser) orderItem() (ast.OrderItem, error) {
	orderItem := ast.OrderItem{}
	t, err := p.expect(lexer.Ident, "")
	if err != nil {
		return ast.OrderItem{}, err
	}
	orderItem.Column = t.Value
	if p.accept(lexer.Keyword, "DESC") {
		orderItem.Desc = true
	} else {
		p.accept(lexer.Keyword, "ASC")
	}
	return orderItem, nil
}

// limitClause parses what follows the LIMIT keyword of a SELECT:
//
//	<count> [OFFSET <count>]
//
// The current token is the first count (LIMIT was just accepted by selectStmt).
// It returns the limit, and the offset or nil when there is no OFFSET. OFFSET is
// only allowed after a LIMIT. Both counts are read with count.
func (p *parser) limitClause() (limit, offset *int64, err error) {
	l, err := p.count()
	if err != nil {
		return nil, nil, err
	}
	limit = &l
	if p.accept(lexer.Keyword, "OFFSET") {
		off, err := p.count()
		if err != nil {
			return nil, nil, err
		}
		offset = &off
	}
	return limit, offset, nil
}

// count parses a non-negative integer: a number token made of digits only. It
// returns a syntax error for anything else: a word, a negative number (the '-'
// is not a number token), a decimal (1.5), a number too large for an int64.
func (p *parser) count() (int64, error) {
	t, err := p.expect(lexer.Number, "")
	if err != nil {
		return -1, err
	}
	n, err := strconv.ParseInt(t.Value, 10, 64)
	if err != nil {
		return -1, p.errorf("invalid count %q", t.Value)
	}
	return n, nil
}

// deleteStmt parses
//
//	DELETE FROM <table> [WHERE <expr>]
//
// The current token is DELETE. The condition is read with expr, the same way
// selectStmt reads it, so AND, OR, NOT and parentheses work. Without WHERE the
// Where field stays nil. It returns a syntax error (p.errorf or the error of
// expect) for anything else: a missing FROM, a missing or non-identifier table
// name, a WHERE with no condition, a condition that is not complete...
// Anything left after the statement (DELETE FROM t x) is rejected later, by Parse.
func (p *parser) deleteStmt() (*ast.DeleteStmt, error) {
	if _, err := p.expect(lexer.Keyword, "DELETE"); err != nil {
		return nil, err
	}
	if _, err := p.expect(lexer.Keyword, "FROM"); err != nil {
		return nil, err
	}
	idt, err := p.expect(lexer.Ident, "")
	if err != nil {
		return nil, err
	}
	dltStmt := &ast.DeleteStmt{}
	dltStmt.Table = idt.Value
	if p.accept(lexer.Keyword, "WHERE") {
		where, err := p.expr()
		if err != nil {
			return nil, err
		}
		dltStmt.Where = where
	}
	return dltStmt, nil

}

// updateStmt parses
//
//	UPDATE <table> SET <assignment> {, <assignment>} [WHERE <expr>]
//
// The current token is UPDATE. The assignments are read with assignment, one
// after the other while there is a comma; at least one is required. The
// condition is read with expr, as selectStmt and deleteStmt do. Without WHERE
// the Where field stays nil. It returns a syntax error (p.errorf or the error
// of expect) for anything else: a missing table (UPDATE SET ...), a missing SET,
// an empty list, a trailing comma, a WHERE with no condition...
func (p *parser) updateStmt() (*ast.UpdateStmt, error) {
	if _, err := p.expect(lexer.Keyword, "UPDATE"); err != nil {
		return nil, err
	}
	updateStmt := &ast.UpdateStmt{}
	v, err := p.expect(lexer.Ident, "")
	if err != nil {
		return nil, err
	}
	updateStmt.Table = v.Value
	if _, err := p.expect(lexer.Keyword, "SET"); err != nil {
		return nil, err
	}
	assSlice := make([]ast.Assignment, 0)
	for {
		ass, err := p.assignment()
		if err != nil {
			return nil, err
		}
		assSlice = append(assSlice, ass)
		if !p.accept(lexer.Comma, "") {
			break
		}

	}
	updateStmt.Sets = assSlice
	if p.accept(lexer.Keyword, "WHERE") {
		where, err := p.expr()
		if err != nil {
			return nil, err
		}
		updateStmt.Where = where
	}
	return updateStmt, nil

}

// assignment parses one item of a SET list:
//
//	<column> = <value>
//
// The column is an identifier. The value is read with primary, so it is a
// literal (5, -5, 'x', TRUE, NULL) or a column name; the parser accepts both,
// it is the executor that refuses a column. It returns a syntax error for a
// missing column, a missing "=" or a missing value.
func (p *parser) assignment() (ast.Assignment, error) {
	t, err := p.expect(lexer.Ident, "")
	if err != nil {
		return ast.Assignment{}, err
	}
	ass := ast.Assignment{}
	ass.Column = t.Value
	if _, err := p.expect(lexer.Eq, ""); err != nil {
		return ast.Assignment{}, err
	}
	value, err := p.primary()
	if err != nil {
		return ast.Assignment{}, err
	}
	ass.Value = value
	return ass, nil

}

// createTableStmt parses
//
//	CREATE TABLE <name> ( <columnDef> {, <columnDef>} )
//
// The current token is CREATE. It returns a syntax error (p.errorf or the
// error of expect) for anything else: a missing TABLE, a missing name, a
// missing or empty parenthesis, a trailing comma...
func (p *parser) createTableStmt() (*ast.CreateTableStmt, error) {
	res := &ast.CreateTableStmt{}
	res.Columns = make([]ast.ColumnDef, 0)
	_, err := p.expect(lexer.Keyword, "CREATE")
	if err != nil {
		return nil, err
	}
	_, err = p.expect(lexer.Keyword, "TABLE")
	if err != nil {
		return nil, err
	}
	t, err := p.expect(lexer.Ident, "")
	if err != nil {
		return nil, err
	}
	res.Name = t.Value
	_, err = p.expect(lexer.LParen, "")
	if err != nil {
		return nil, err
	}
	for {
		colDef, err := p.columnDef()
		if err != nil {
			return nil, err
		}
		res.Columns = append(res.Columns, colDef)
		if !p.accept(lexer.Comma, "") {
			break
		}

	}
	_, err = p.expect(lexer.RParen, "")
	if err != nil {
		return nil, err
	}
	return res, nil

}

// columnDef parses one column of a CREATE TABLE:
//
//	<name> <type> [ ( <number> ) ] { NOT NULL | PRIMARY KEY }
//
// <type> is one of the type keywords of the lexer (INT, INTEGER, BIGINT, TEXT,
// VARCHAR, BOOLEAN, BOOL); ColumnDef.Type is its upper-cased value. A length
// after the type, as in VARCHAR(255), is accepted and ignored. NOT NULL and
// PRIMARY KEY may come in any order and set NotNull and PrimaryKey as written
// (PRIMARY KEY does not imply NotNull here).
func (p *parser) columnDef() (ast.ColumnDef, error) {
	colDef := ast.ColumnDef{}
	t, err := p.expect(lexer.Ident, "")
	if err != nil {
		return colDef, err
	}
	colDef.Name = t.Value
	typ := p.cur()
	if typ.Kind != lexer.Keyword || !colTypes[typ.Value] {
		return ast.ColumnDef{}, p.errorf("expected a column type, got %q", typ.Value)
	}
	p.pos++
	if p.accept(lexer.LParen, "") {
		_, err = p.expect(lexer.Number, "")
		if err != nil {
			return ast.ColumnDef{}, err
		}
		_, err = p.expect(lexer.RParen, "")
		if err != nil {
			return ast.ColumnDef{}, err
		}
	}
	colDef.Type = typ.Value
	// constraints, in any order: NOT NULL, PRIMARY KEY
	for {
		switch {
		case p.accept(lexer.Keyword, "NOT"):
			if _, err := p.expect(lexer.Keyword, "NULL"); err != nil {
				return ast.ColumnDef{}, err
			}
			colDef.NotNull = true
		case p.accept(lexer.Keyword, "PRIMARY"):
			if _, err := p.expect(lexer.Keyword, "KEY"); err != nil {
				return ast.ColumnDef{}, err
			}
			colDef.PrimaryKey = true
		default:
			return colDef, nil
		}
	}
}

// insertStmt parses
//
//	INSERT INTO <table> [ ( <ident> {, <ident>} ) ] VALUES <tuple> {, <tuple>}
//
// The current token is INSERT. InsertStmt.Columns is nil (not empty) when
// there is no column list. Each tuple is parsed by valueTuple.
func (p *parser) insertStmt() (*ast.InsertStmt, error) {
	_, err := p.expect(lexer.Keyword, "INSERT")
	if err != nil {
		return nil, err
	}
	_, err = p.expect(lexer.Keyword, "INTO")
	if err != nil {
		return nil, err
	}
	insertStmt := &ast.InsertStmt{}
	t, err := p.expect(lexer.Ident, "")
	if err != nil {
		return nil, err
	}
	insertStmt.Table = t.Value
	if p.at(lexer.LParen, "") {
		listIdent, err := p.identList()
		if err != nil {
			return nil, err
		}
		insertStmt.Columns = listIdent
	}
	_, err = p.expect(lexer.Keyword, "VALUES")
	if err != nil {
		return nil, err
	}
	insertStmt.Rows = make([][]ast.Expr, 0)
	for {
		vTuples, err := p.valueTuple()
		if err != nil {
			return nil, err
		}
		insertStmt.Rows = append(insertStmt.Rows, vTuples)
		if !p.accept(lexer.Comma, "") {
			break
		}
	}

	return insertStmt, nil
}

// identList parses ( <ident> {, <ident>} ) and returns the names. An empty
// list "()" and a trailing comma are syntax errors.
func (p *parser) identList() (res []string, err error) {
	_, err = p.expect(lexer.LParen, "")
	if err != nil {
		return nil, err
	}
	for {
		t, err := p.expect(lexer.Ident, "")
		if err != nil {
			return nil, err
		}
		res = append(res, t.Value)
		if !p.accept(lexer.Comma, "") {
			break // no comma: the list of names is over
		}
	}
	if _, err := p.expect(lexer.RParen, ""); err != nil {
		return nil, err
	}
	return res, nil
}

// valueTuple parses ( <expr> {, <expr>} ), one row of VALUES, with p.primary
// for each expression. An empty tuple "()" and a trailing comma are syntax
// errors.
func (p *parser) valueTuple() ([]ast.Expr, error) {

	_, err := p.expect(lexer.LParen, "")
	if err != nil {
		return nil, err
	}
	res := make([]ast.Expr, 0)
	for {
		currentExpr, err := p.primary()
		if err != nil {
			return nil, err
		}
		res = append(res, currentExpr)
		if !p.accept(lexer.Comma, "") {
			break
		}
	}
	_, err = p.expect(lexer.RParen, "")
	if err != nil {
		return nil, err
	}
	return res, nil

}

var comparisonOps = map[lexer.Kind]bool{
	lexer.Eq: true, lexer.NotEq: true, lexer.Lt: true, lexer.Lte: true, lexer.Gt: true, lexer.Gte: true,
}

// A condition (the WHERE clause) is parsed by four functions, one per level of
// priority, from the loosest to the tightest:
//
//	expr       := andExpr { OR andExpr }
//	andExpr    := notExpr { AND notExpr }
//	notExpr    := NOT notExpr | term
//	term       := ( expr ) | comparison
//	comparison := primary [ <op> primary ]
//
// Each level calls the next one for its operands, so the tighter operator
// groups first: a OR b AND c is a OR (b AND c), and NOT a AND b is (NOT a) AND b.
// AND and OR are left-associative: a AND b AND c is (a AND b) AND c.

// expr parses a whole condition: andExpr { OR andExpr }. OR has the lowest
// priority. Every OR gives an *ast.BinaryExpr{Op: "OR"} whose Left is what was
// built so far (left-associative). It is the entry point: selectStmt calls it
// after WHERE, and it is what a parenthesis calls again.
func (p *parser) expr() (ast.Expr, error) {
	left, err := p.andExpr()
	if err != nil {
		return nil, err
	}
	for p.accept(lexer.Keyword, "OR") {
		right, err := p.andExpr()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Op: "OR", Left: left, Right: right}
	}
	return left, nil
}

// andExpr parses notExpr { AND notExpr } and builds *ast.BinaryExpr{Op: "AND"},
// left-associative, like expr does for OR.
func (p *parser) andExpr() (ast.Expr, error) {
	left, err := p.notExpr()
	if err != nil {
		return nil, err
	}
	for p.accept(lexer.Keyword, "AND") {
		right, err := p.notExpr()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Op: "AND", Left: left, Right: right}
	}
	return left, nil
}

// notExpr parses NOT notExpr | term. Each NOT gives an *ast.NotExpr, so NOT NOT a
// is NotExpr{NotExpr{a}}. NOT binds tighter than AND: NOT a = 1 AND b = 2 is
// (NOT a = 1) AND (b = 2).
func (p *parser) notExpr() (ast.Expr, error) {
	if p.accept(lexer.Keyword, "NOT") {
		e, err := p.notExpr()
		if err != nil {
			return nil, err
		}
		return &ast.NotExpr{Expr: e}, nil
	}
	return p.term()
}

// term parses ( expr ) | comparison. The parenthesis returns the inner
// expression itself, no node is added for it: (a = 1) is the same AST as a = 1.
// A missing closing parenthesis, or an empty one, is a syntax error.
func (p *parser) term() (ast.Expr, error) {
	if p.cur().Kind == lexer.LParen {
		if _, err := p.expect(lexer.LParen, ""); err != nil {
			return nil, err
		}
		e, err := p.expr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(lexer.RParen, ""); err != nil {
			return nil, err
		}
		return e, nil
	}
	return p.comparison()
}

// comparison parses <primary> [<op> <primary>]. It is the last level of a
// condition, called by term.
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

// primary parses a column reference or a literal. A '-' just before a number
// is a negative literal (-5 is int64(-5), -2.5 is float64(-2.5)); a '-' before
// anything else is a syntax error.
func (p *parser) primary() (ast.Expr, error) {
	t := p.cur()
	switch {
	case t.Kind == lexer.Ident:
		p.pos++
		return &ast.ColumnRef{Name: t.Value}, nil
	case t.Kind == lexer.Minus:
		p.accept(lexer.Minus, "") // forcement c un true c juste qu'on veut avancer
		t, err := p.expect(lexer.Number, "")
		if err != nil {
			return nil, err
		}

		if i, err := strconv.ParseInt(t.Value, 10, 64); err == nil {
			return &ast.Literal{Value: -i}, nil
		}
		f, err := strconv.ParseFloat(t.Value, 64)
		if err != nil {
			return nil, err
		}
		return &ast.Literal{Value: -f}, nil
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

// colTypes is the set of type keywords accepted in CREATE TABLE.
var colTypes = map[string]bool{
	"INT": true, "INTEGER": true, "BIGINT": true,
	"TEXT": true, "VARCHAR": true, "BOOLEAN": true, "BOOL": true,
}
