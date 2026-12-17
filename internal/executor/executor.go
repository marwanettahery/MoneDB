package executor

import (
	"errors"
	"sort"
	"strings"

	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/row"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/storage/heap"
	"github.com/marwanettahery/MoneDB/internal/storage/page"
	"github.com/marwanettahery/MoneDB/internal/txn"
	"github.com/marwanettahery/MoneDB/internal/types"
)

// Errors returned by the executor. Errors of the catalog (ErrTableExists,
// ErrTableNotFound, ErrInvalidSchema...) are returned as they are, so callers
// can test them with errors.Is(err, catalog.ErrTableNotFound).
var (
	// ErrUnsupported is returned for a statement or an expression that this
	// executor cannot run yet (a nil statement, a WHERE clause, an expression
	// other than a literal in VALUES, or other than * or a column in a SELECT list).
	ErrUnsupported = errors.New("executor: unsupported statement or expression")
	// ErrUnknownType is returned by CREATE TABLE for a column type that does not exist.
	ErrUnknownType = errors.New("executor: unknown column type")
	// ErrUnknownColumn is returned when a statement names a column that the table does not have.
	ErrUnknownColumn = errors.New("executor: unknown column")
	// ErrDuplicateColumn is returned by INSERT when a column appears twice in the column list.
	ErrDuplicateColumn = errors.New("executor: column listed twice")
	// ErrValueCount is returned by INSERT when a row does not have as many values as columns.
	ErrValueCount = errors.New("executor: wrong number of values")
	// ErrTypeMismatch is returned by INSERT when a value does not fit the type of its column.
	ErrTypeMismatch = errors.New("executor: value does not match the column type")
)

// Result is what a statement returns.
type Result struct {
	// Columns are the names of the returned columns (SELECT only).
	Columns []string
	// Rows are the returned rows, in storage order (SELECT only). Each row has
	// one value per entry of Columns. It is empty, not an error, for an empty table.
	Rows [][]types.Value
	// Affected is the number of rows inserted (INSERT), deleted (DELETE) or updated (UPDATE).
	Affected int
}

// Executor runs parsed statements against a catalog. It is the first piece
// that connects the parser, the catalog, the heap files and the row codec.
type Executor struct {
	cat  *catalog.Catalog
	txns *txn.Manager
}

// New returns an Executor that works on cat. With a transaction manager, every
// statement is a transaction of its own and its changes are logged; with a nil
// one (the tests that do not care about the log) nothing is logged.
func New(cat *catalog.Catalog, txns *txn.Manager) *Executor {
	return &Executor{cat: cat, txns: txns}
}

// Execute runs one statement and returns its result. Every statement is a
// transaction (an implicit one: the client does not write BEGIN or COMMIT):
//
//   - without a transaction manager, the statement just runs, nothing is logged;
//   - otherwise it begins a transaction, runs the statement with it (run), and
//     commits if the statement succeeded. Once Commit returned, the statement is
//     on stable storage: its records, and the commit record, are durable;
//   - if the statement failed, the transaction is aborted (the error of Abort
//     is not reported: the error of the statement is the one that matters) and
//     the error of the statement is returned;
//   - if Commit fails, the statement is reported as failed: it is not durable.
//
// A statement that writes nothing (a SELECT, a DELETE that matches no row)
// leaves nothing in the log, whatever happens.
func (e *Executor) Execute(stmt ast.Statement) (*Result, error) {
	if e.txns == nil {
		return e.run(nil, stmt)
	}
	tx, logger := e.begin()
	res, err := e.run(logger, stmt)
	if err != nil {
		_ = tx.Abort()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return res, nil
}

// begin starts the transaction of a statement. It returns the transaction, to
// commit or abort it, and the same transaction as a heap.Logger, to give to the
// functions that log. Without a transaction manager it returns nil twice.
//
// Careful with the second value: a nil *txn.Tx put in a heap.Logger is not a nil
// heap.Logger (the interface holds a type), and the heap would call Append on
// it. When there is no transaction, the Logger must be the nil interface.
func (e *Executor) begin() (*txn.Tx, heap.Logger) {
	if e.txns == nil {
		return nil, nil
	}
	tx := e.txns.Begin()
	return tx, tx
}

// run dispatches on the statement type to execCreateTable, execInsert,
// execSelect, execDelete and execUpdate, and returns ErrUnsupported for a nil
// statement or any other type. tx is where the statement logs its changes, nil
// to log nothing.
func (e *Executor) run(tx heap.Logger, stmt ast.Statement) (*Result, error) {

	switch s := stmt.(type) {
	case *ast.CreateTableStmt:
		return e.execCreateTable(tx, s)
	case *ast.InsertStmt:
		return e.execInsert(tx, s)
	case *ast.SelectStmt:
		return e.execSelect(s)
	case *ast.DeleteStmt:
		return e.execDelete(tx, s)
	case *ast.UpdateStmt:
		return e.execUpdate(tx, s)
	default:
		return nil, ErrUnsupported
	}
}

// execCreateTable runs CREATE TABLE. It converts the column definitions with
// columnsFromDefs and calls catalog.CreateTable. The result is empty (no
// columns, no rows, Affected 0). NOT NULL and PRIMARY KEY are ignored for now:
// the catalog does not store them.
func (e *Executor) execCreateTable(tx heap.Logger, s *ast.CreateTableStmt) (*Result, error) {
	cols, err := columnsFromDefs(s.Columns)
	if err != nil {
		return nil, err
	}
	_, err = e.cat.CreateTable(tx, s.Name, cols)
	if err != nil {
		return nil, err
	}
	return &Result{}, nil
}

// execInsert runs INSERT INTO table [(columns)] VALUES (...), (...).
//
// It looks the table up (catalog.ErrTableNotFound), builds every row with
// buildInsertRow, and only then encodes (row.Encode) and inserts them
// (heap.Insert) one by one. All the rows are therefore validated before the
// first one is written: a statement that fails because of its third row
// inserts nothing. Affected is the number of rows inserted.
func (e *Executor) execInsert(tx heap.Logger, s *ast.InsertStmt) (*Result, error) {
	table, err := e.cat.GetTable(s.Table)
	if err != nil {
		return nil, err
	}
	schema := schemaTypes(table)

	// First loop: validate and encode every row. Nothing is written yet, so an
	// error here leaves the table untouched.
	encoded := make([][]byte, 0, len(s.Rows))
	for _, rowExprs := range s.Rows {
		values, err := buildInsertRow(table, s.Columns, rowExprs)
		if err != nil {
			return nil, err
		}
		buf, err := row.Encode(schema, values)
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, buf)
	}

	// Second loop: write the rows.
	res := &Result{}
	for _, buf := range encoded {
		if _, err := table.Heap().Insert(tx, buf); err != nil {
			return nil, err
		}
		res.Affected++
	}
	return res, nil
}

// execSelect runs SELECT <columns> FROM table. It looks the table up
// (catalog.ErrTableNotFound), resolves the select list with projection, scans
// the heap (heap.Scan), decodes each tuple (row.Decode) and keeps the selected
// columns, in the order of the select list. It must close the iterator and
// check its error.
//
// With a WHERE clause, a decoded row is kept only if matches(table, s.Where,
// values) is true; the condition sees the whole row, not only the selected
// columns (SELECT name FROM users WHERE id = 2 is fine). An error of matches
// stops the statement.
//
// With ORDER BY, LIMIT and OFFSET, the rows that passed the WHERE are, in this
// order:
//
//  1. sorted by sortRows, with the keys of resolveOrderBy. The keys are resolved
//     before the table is read, like the select list: an unknown column fails
//     right away. Like the WHERE, the ORDER BY sees the whole row, so it can
//     sort on a column that is not selected;
//  2. cut by limitRows (s.Offset rows skipped, then at most s.Limit kept);
//  3. only then projected on the select list.
//
// Without ORDER BY the rows stay in storage order, whatever the LIMIT.
func (e *Executor) execSelect(s *ast.SelectStmt) (*Result, error) {
	result := &Result{}
	result.Rows = make([][]types.Value, 0)
	table, err := e.cat.GetTable(s.Table)
	if err != nil {
		return nil, err
	}
	// resolve the select list before reading: an unknown column fails right away
	names, indexes, err := projection(table, s.Columns)
	if err != nil {
		return nil, err
	}
	result.Columns = names
	keys, err := resolveOrderBy(table, s.OrderBy)
	if err != nil {
		return nil, err
	}

	h := table.Heap()
	it := h.Scan()
	defer it.Close()
	buffer := make([][]types.Value, 0)
	schema := schemaTypes(table)
	for it.Next() {
		_, EncodedTuple := it.Tuple()
		values, err := row.Decode(schema, EncodedTuple)
		if err != nil {
			return nil, err
		}
		if s.Where != nil {
			ok, err := matches(table, s.Where, values)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		buffer = append(buffer, values)
	}
	if err := it.Err(); err != nil {
		return nil, err
	}
	sortRows(buffer, keys)
	buffer = limitRows(buffer, s.Limit, s.Offset)
	for j := 0; j < len(buffer); j++ {
		tempBuff := make([]types.Value, 0, len(indexes))
		for _, i := range indexes {
			tempBuff = append(tempBuff, buffer[j][i])
		}
		result.Rows = append(result.Rows, tempBuff)
	}
	return result, nil
}

// execDelete runs DELETE FROM table [WHERE condition].
//
// It looks the table up (catalog.ErrTableNotFound), finds the rows to delete
// with matchingRIDs, and only then deletes them one by one (heap.Delete).
// Finding first and deleting after matters twice: the scan must be over (and
// its page released) before the heap is modified, and a condition that fails
// on any row (unknown column, type mismatch...) deletes nothing at all.
// Without a WHERE every row is deleted. Affected is the number of rows deleted;
// a condition that matches nothing is not an error (Affected 0). A row whose
// condition is NULL is not deleted, as in a SELECT.
func (e *Executor) execDelete(tx heap.Logger, s *ast.DeleteStmt) (*Result, error) {
	res := &Result{}
	table, err := e.cat.GetTable(s.Table)
	if err != nil {
		return nil, err
	}
	rids, err := matchingRIDs(table, s.Where)
	if err != nil {
		return nil, err
	}
	for _, rid := range rids {
		if err := table.Heap().Delete(tx, rid); err != nil {
			return nil, err
		}
		res.Affected++
	}

	return res, nil

}

// matchingRIDs scans the heap of table and returns the RID of every row that
// satisfies where, in storage order; a nil where matches every row. Each tuple
// is decoded (row.Decode) and given to matches, which sees the whole row. It
// returns an empty slice, not an error, when no row matches. It must close the
// iterator and check its error, and it deletes nothing: it only reads.
func matchingRIDs(table *catalog.Table, where ast.Expr) ([]heap.RID, error) {
	h := table.Heap()
	it := h.Scan()
	defer it.Close()
	schema := schemaTypes(table)
	rids := make([]heap.RID, 0)
	for it.Next() {
		rid, EncodedTuple := it.Tuple()
		values, err := row.Decode(schema, EncodedTuple)
		if err != nil {
			return nil, err
		}
		if where != nil {
			ok, err := matches(table, where, values)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}

		}
		rids = append(rids, rid)
	}
	if err := it.Err(); err != nil {
		return nil, err
	}
	return rids, nil

}

// execUpdate runs UPDATE table SET column = value [, ...] [WHERE condition].
//
// The heap has no way to change a tuple in place (a new value can be longer),
// so a row is updated by writing its new version and deleting the old one.
// To never leave the table half updated, the statement works in phases and
// only the last one writes:
//
//  1. look the table up (catalog.ErrTableNotFound) and resolve the SET list
//     with resolveSets;
//  2. find the rows to update with matchingRIDs;
//  3. for each of them, read the tuple (heap.Get), decode it (row.Decode),
//     apply the SET list with applySets and encode the new row (row.Encode).
//     A new tuple longer than page.MaxTupleSize can never be stored: return
//     heap.ErrTupleTooLarge right here. The new tuples are all ready before
//     the heap is touched, so any error up to this point updates nothing;
//  4. only then, for each row, insert the new tuple (heap.Insert) and delete the
//     old one (heap.Delete), in that order: if the insert fails, the old row is
//     still there.
//
// Affected is the number of rows updated: every row matched by the WHERE, even
// one whose value does not change. A condition that matches nothing is not an
// error (Affected 0); a row whose condition is NULL is not updated. The new
// versions are written at the end of the table, so a later SELECT may return
// the updated rows in another order.
func (e *Executor) execUpdate(tx heap.Logger, s *ast.UpdateStmt) (*Result, error) {
	table, err := e.cat.GetTable(s.Table)
	if err != nil {
		return nil, err
	}
	indexes, values, err := resolveSets(table, s.Sets)
	if err != nil {
		return nil, err
	}

	rids, err := matchingRIDs(table, s.Where)
	if err != nil {
		return nil, err
	}
	schema := schemaTypes(table)
	h := table.Heap()
	newTuples := make([][]byte, 0, len(rids))
	for _, rid := range rids {
		old, err := h.Get(rid)
		if err != nil {
			return nil, err
		}
		oldRow, err := row.Decode(schema, old)
		if err != nil {
			return nil, err
		}
		buf, err := row.Encode(schema, applySets(oldRow, indexes, values))
		if err != nil {
			return nil, err
		}
		if len(buf) > page.MaxTupleSize {
			return nil, heap.ErrTupleTooLarge
		}
		newTuples = append(newTuples, buf)
	}
	for k, rid := range rids { // phase 2 : écrire
		// d'abord le nouveau...
		if _, err := h.Insert(tx, newTuples[k]); err != nil {
			return nil, err
		}
		// ...puis l'ancien
		if err := h.Delete(tx, rid); err != nil {
			return nil, err
		}
	}
	return &Result{Affected: len(rids)}, nil

}

// resolveSets resolves the SET list of an UPDATE against table. It returns,
// for each assignment in order, the index of its column in the table and the
// value to store, converted with exprToValue for the type of that column.
//
// It returns ErrUnknownColumn for a column the table does not have,
// ErrDuplicateColumn for a column set twice (SET a = 1, a = 2), and the errors
// of exprToValue: ErrTypeMismatch for a value that does not fit its column
// (NULL fits any column) and ErrUnsupported for a value that is not a literal
// (SET a = b is refused for now).
func resolveSets(table *catalog.Table, sets []ast.Assignment) (indexes []int, values []types.Value, err error) {
	seen := make(map[string]bool)
	for _, ass := range sets {
		index, ok := table.ColumnIndex(ass.Column)
		if !ok {
			return nil, nil, ErrUnknownColumn
		}
		if seen[ass.Column] {
			return nil, nil, ErrDuplicateColumn
		}
		seen[ass.Column] = true
		value, err := exprToValue(ass.Value, table.Columns[index].Type)
		if err != nil {
			return nil, nil, err
		}
		indexes = append(indexes, index)
		values = append(values, value)
	}
	return indexes, values, nil
}

// applySets returns a copy of row in which the column indexes[i] holds
// values[i], for every i. The other columns keep their value. row itself is
// not modified: the caller still needs the old version.
func applySets(row []types.Value, indexes []int, values []types.Value) []types.Value {
	res := make([]types.Value, len(row))
	copy(res, row)
	for j, index := range indexes {
		res[index] = values[j]
	}
	return res
}

// sortKey is one resolved item of an ORDER BY: the index of the column in the
// table and the direction.
type sortKey struct {
	index int
	desc  bool
}

// resolveOrderBy resolves the ORDER BY of a SELECT against table: one sortKey per
// item, in the order of the statement. It returns ErrUnknownColumn for a column
// the table does not have. The same column may appear twice, which is useless
// but harmless. No items gives no keys and no error.
func resolveOrderBy(table *catalog.Table, items []ast.OrderItem) ([]sortKey, error) {
	srtKey := make([]sortKey, len(items))
	for i, orderItem := range items {
		srtKey[i].desc = orderItem.Desc
		index, ok := table.ColumnIndex(orderItem.Column)
		if !ok {
			return nil, ErrUnknownColumn
		}
		srtKey[i].index = index
	}
	return srtKey, nil
}

// compareForSort orders two values of the same column, and returns a negative
// number, 0 or a positive number when a is before, equal to or after b. It is a
// total order, unlike compareValues, because a sort needs one:
//
//   - NULL is greater than every value, and equal to another NULL, as in
//     PostgreSQL: NULL comes last in an ascending order and first in a
//     descending one;
//   - INT values are compared as numbers, TEXT values byte by byte;
//   - for BOOLEAN, false is before true.
//
// Two non-NULL values of different types never happen inside one column; it is
// not an error here, but the result is not specified.
func compareForSort(a, b types.Value) int {
	// so this function doesn't check that both are the same type
	if b.IsNull() || a.IsNull() {
		if b.IsNull() && a.IsNull() {
			return 0
		}
		if b.IsNull() {
			return -1
		}
		return 1
	}
	if b.Type() == types.Int { // assume both are the same type
		if a.Int() == b.Int() {
			return 0
		}
		if a.Int() > b.Int() {
			return 1
		}
		return -1
	}
	if b.Type() == types.Text {
		if a.Text() == b.Text() {
			return 0
		}
		if a.Text() > b.Text() {
			return 1
		}
		return -1
	}
	if b.Type() == types.Bool {
		if a.Bool() == b.Bool() {
			return 0
		}
		if a.Bool() {
			return 1
		}
		return -1
	}
	return 0 // Normally we should't be here because it's not supported but the function signature doesn't supprot it
}

// sortRows sorts rows in place by keys: the first key decides, the next one only
// breaks the ties of the previous one, and so on. A descending key reverses its
// own comparison (compareForSort) only. The sort is stable: rows that are equal
// for every key stay in their original order, in an ascending key as well as in a
// descending one. With no keys the rows are left as they are. The rows are the
// full rows of the table (one value per column, keys[i].index is a column index).
func sortRows(rows [][]types.Value, keys []sortKey) {
	if len(keys) == 0 {
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		for _, k := range keys {
			c := compareForSort(rows[i][k.index], rows[j][k.index])
			if k.desc {
				c = -c
			}
			if c != 0 {
				return c < 0
			}
		}
		return false
	})
}

// limitRows applies OFFSET and LIMIT to rows: it skips the first *offset rows,
// then keeps at most *limit of the following ones. A nil offset skips nothing, a
// nil limit keeps everything that is left. An offset past the end, or a limit of 0,
// gives no rows (an empty slice or nil, not an error). It returns rows or a
// sub-slice of it and never fails: the parser guarantees that the counts are
// not negative.
func limitRows(rows [][]types.Value, limit, offset *int64) [][]types.Value {
	limitRows := make([][]types.Value, len(rows))
	copy(limitRows, rows)
	if offset != nil {
		if *offset >= int64(len(limitRows)) {
			return nil
		}
		limitRows = limitRows[*offset:]
	}
	if limit != nil && *limit < int64(len(limitRows)) {
		limitRows = limitRows[:*limit]
	}
	return limitRows
}

// columnsFromDefs converts the columns of a CREATE TABLE into catalog columns.
// Type names are case-insensitive ("int", "INT", "VarChar" are all fine) and
// are resolved with types.FromName. An unknown name returns ErrUnknownType.
func columnsFromDefs(defs []ast.ColumnDef) ([]catalog.Column, error) {
	buffer := make([]catalog.Column, 0)
	for _, colDef := range defs {
		col := catalog.Column{}
		col.Name = colDef.Name
		switch strings.ToUpper(colDef.Type) {
		case "INT", "INTEGER", "BIGINT":
			col.Type = types.Int
		case "TEXT", "VARCHAR":
			col.Type = types.Text
		case "BOOL", "BOOLEAN":
			col.Type = types.Bool
		default:
			return nil, ErrUnknownType
		}
		buffer = append(buffer, col)
	}
	return buffer, nil

}

// schemaTypes returns the type of each column of t, in order: the schema that
// row.Encode and row.Decode expect.
func schemaTypes(t *catalog.Table) []types.Type {

	typs := make([]types.Type, len(t.Columns))
	for i, col := range t.Columns {
		typs[i] = col.Type
	}
	return typs
}

// exprToValue converts an expression of a VALUES list to a value for a column
// of type t. Only literals are supported (ErrUnsupported otherwise).
//
//	nil (NULL)  -> types.Null(), for a column of any type
//	int64       -> an INT value, for an Int column
//	string      -> a TEXT value, for a Text column
//	bool        -> a BOOLEAN value, for a Bool column
//
// Any other combination (a string in an INT column, a float64, a Go int...)
// returns ErrTypeMismatch.
func exprToValue(e ast.Expr, t types.Type) (types.Value, error) {
	lit, ok := e.(*ast.Literal)
	if !ok {
		return types.Value{}, ErrUnsupported
	}

	switch v := lit.Value.(type) {
	case nil:
		return types.Null(), nil
	case int64:
		if t == types.Int {
			return types.NewInt(v), nil
		}
	case string:
		if t == types.Text {
			return types.NewText(v), nil
		}
	case bool:
		if t == types.Bool {
			return types.NewBool(v), nil
		}
	}
	// a literal of an unknown type, or one that does not fit the column
	return types.Value{}, ErrTypeMismatch
}

// buildInsertRow builds one row of table from the values of one tuple of an
// INSERT.
//
// Without a column list (columns is empty) the values are in the order of the
// table, and there must be exactly one per column. With a column list, the
// i-th value goes to the column named columns[i], and every column that is not
// listed gets NULL. It returns ErrValueCount when the number of values differs
// from the number of columns (or of listed columns), ErrUnknownColumn for a
// name the table does not have, ErrDuplicateColumn for a name listed twice,
// and the errors of exprToValue.
func buildInsertRow(table *catalog.Table, columns []string, exprs []ast.Expr) (values []types.Value, err error) {
	if len(columns) == 0 {
		if len(exprs) != len(table.Columns) {
			return nil, ErrValueCount
		}
		for i, e := range exprs {
			v, err := exprToValue(e, table.Columns[i].Type)
			if err != nil {
				return nil, err
			}
			values = append(values, v)
		}
	} else {
		if len(columns) != len(exprs) {
			return nil, ErrValueCount
		}
		// one slot per column of the table, NULL unless a value is given
		values = make([]types.Value, len(table.Columns))
		for i := range values {
			values[i] = types.Null()
		}
		seen := make(map[string]bool)
		for k, colName := range columns {
			if seen[colName] {
				return nil, ErrDuplicateColumn
			}
			seen[colName] = true
			i, ok := table.ColumnIndex(colName)
			if !ok {
				return nil, ErrUnknownColumn
			}
			v, err := exprToValue(exprs[k], table.Columns[i].Type)
			if err != nil {
				return nil, err
			}
			values[i] = v // position i of the table, not the next free slot
		}

	}
	return values, nil
}

// projection resolves the select list of a SELECT. It returns the name of each
// output column and, for each of them, its index in the table.
//
// A single * stands for every column of the table, in order. A column
// reference stands for that column (ErrUnknownColumn if the table has no such
// column), and the same column may be selected several times. Any other
// expression returns ErrUnsupported.
func projection(table *catalog.Table, exprs []ast.Expr) (names []string, indexes []int, err error) {
	for _, e := range exprs {
		switch x := e.(type) {
		case *ast.Star:
			for i, col := range table.Columns {
				names = append(names, col.Name)
				indexes = append(indexes, i)
			}
		case *ast.ColumnRef:
			i, ok := table.ColumnIndex(x.Name)
			if !ok {
				return nil, nil, ErrUnknownColumn
			}
			names = append(names, x.Name)
			indexes = append(indexes, i)
		default:
			return nil, nil, ErrUnsupported
		}
	}

	return names, indexes, nil
}
