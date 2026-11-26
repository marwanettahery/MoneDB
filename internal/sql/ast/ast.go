// Package ast defines the abstract syntax tree produced by the SQL parser.
package ast

// Statement is any top-level SQL statement.
type Statement interface{ stmt() }

// Expr is any SQL expression.
type Expr interface{ expr() }

// SelectStmt is: SELECT <Columns> FROM <Table> [WHERE <Where>].
type SelectStmt struct {
	Columns []Expr // a single *Star for SELECT *
	Table   string
	Where   Expr // nil if absent
}

// CreateTableStmt is: CREATE TABLE <Name> (<Columns>).
type CreateTableStmt struct {
	Name    string
	Columns []ColumnDef
}

// ColumnDef describes one column in CREATE TABLE.
type ColumnDef struct {
	Name       string
	Type       string
	NotNull    bool
	PrimaryKey bool
}

// InsertStmt is: INSERT INTO <Table> [(<Columns>)] VALUES (<Values>), ...
type InsertStmt struct {
	Table   string
	Columns []string
	Rows    [][]Expr
}

// Star is the * in SELECT *.
type Star struct{}

// ColumnRef references a column by name.
type ColumnRef struct{ Name string }

// Literal is a constant value (number, string, bool or NULL).
type Literal struct{ Value any }

// BinaryExpr is <Left> <Op> <Right>, e.g. age >= 18.
type BinaryExpr struct {
	Op          string
	Left, Right Expr
}

func (*SelectStmt) stmt()      {}
func (*CreateTableStmt) stmt() {}
func (*InsertStmt) stmt()      {}

func (*Star) expr()       {}
func (*ColumnRef) expr()  {}
func (*Literal) expr()    {}
func (*BinaryExpr) expr() {}
