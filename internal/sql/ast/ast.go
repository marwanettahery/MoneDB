// Package ast defines the abstract syntax tree produced by the SQL parser.
package ast

// Statement is any top-level SQL statement.
type Statement interface{ stmt() }

// Expr is any SQL expression.
type Expr interface{ expr() }

// SelectStmt is:
//
//	SELECT <Columns> FROM <Table> [WHERE <Where>]
//	       [ORDER BY <OrderBy>] [LIMIT <Limit> [OFFSET <Offset>]]
type SelectStmt struct {
	Columns []Expr // a single *Star for SELECT *
	Table   string
	Where   Expr        // nil if absent
	OrderBy []OrderItem // nil if there is no ORDER BY, else at least one item
	Limit   *int64      // nil if there is no LIMIT (LIMIT 0 is a pointer to 0)
	Offset  *int64      // nil if there is no OFFSET
}

// OrderItem is one <Column> [ASC | DESC] of an ORDER BY. Desc is false for ASC,
// which is also what a missing direction means.
type OrderItem struct {
	Column string
	Desc   bool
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

// DeleteStmt is: DELETE FROM <Table> [WHERE <Where>]. Without a WHERE clause
// (Where is nil) every row of the table is deleted.
type DeleteStmt struct {
	Table string
	Where Expr // nil if absent
}

// UpdateStmt is: UPDATE <Table> SET <Sets> [WHERE <Where>]. Without a WHERE
// clause (Where is nil) every row of the table is updated.
type UpdateStmt struct {
	Table string
	Sets  []Assignment // at least one, in the order of the statement
	Where Expr         // nil if absent
}

// Assignment is one <Column> = <Value> of the SET list of an UPDATE.
type Assignment struct {
	Column string
	Value  Expr
}

// Star is the * in SELECT *.
type Star struct{}

// ColumnRef references a column by name.
type ColumnRef struct{ Name string }

// Literal is a constant value (number, string, bool or NULL).
type Literal struct{ Value any }

// BinaryExpr is <Left> <Op> <Right>. Op is a comparison ("=", "<>", "<", "<=",
// ">", ">=") as in age >= 18, or a logical operator ("AND", "OR", always upper
// case) as in age >= 18 AND city = 'Paris'.
type BinaryExpr struct {
	Op          string
	Left, Right Expr
}

// NotExpr is NOT <Expr>.
type NotExpr struct{ Expr Expr }

func (*SelectStmt) stmt()      {}
func (*CreateTableStmt) stmt() {}
func (*InsertStmt) stmt()      {}
func (*DeleteStmt) stmt()      {}
func (*UpdateStmt) stmt()      {}

func (*Star) expr()       {}
func (*ColumnRef) expr()  {}
func (*Literal) expr()    {}
func (*BinaryExpr) expr() {}
func (*NotExpr) expr()    {}
