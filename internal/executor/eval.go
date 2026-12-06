package executor

import (
	"github.com/marwanettahery/MoneDB/internal/catalog"
	"github.com/marwanettahery/MoneDB/internal/sql/ast"
	"github.com/marwanettahery/MoneDB/internal/types"
)

// compareValues applies the comparison operator op to l and r and returns a
// BOOLEAN value. The operators are the ones the parser produces: "=", "<>",
// "<", "<=", ">" and ">=" ("!=" is already "<>").
//
// The rules, in this order:
//
//  1. If l or r is NULL the result is NULL (types.Null()), whatever the
//     operator: NULL = NULL is NULL, not true.
//  2. Otherwise both values must have the same type, else ErrTypeMismatch
//     (an INT is never compared with a TEXT).
//  3. INT values are compared as numbers, TEXT values byte by byte (Go string
//     comparison, so "B" < "a").
//  4. BOOLEAN values only support "=" and "<>" (false and true are not
//     ordered): any other operator gives ErrUnsupported.
//  5. An operator that is not in the list above (AND, OR, +, ...) gives
//     ErrUnsupported.
//
// TODO : rendre ca plus dynamique avec le package go cmp
func compareValues(op string, l, r types.Value) (types.Value, error) {
	if l.IsNull() || r.IsNull() {
		return types.Null(), nil
	}
	if l.Type() != r.Type() {
		return types.Value{}, ErrTypeMismatch
	}
	switch l.Type() {
	case types.Int:
		switch op {
		case "=":
			return types.NewBool(l.Int() == r.Int()), nil
		case "<>":
			return types.NewBool(l.Int() != r.Int()), nil
		case "<":
			return types.NewBool(l.Int() < r.Int()), nil
		case "<=":
			return types.NewBool(l.Int() <= r.Int()), nil
		case ">":
			return types.NewBool(l.Int() > r.Int()), nil
		case ">=":
			return types.NewBool(l.Int() >= r.Int()), nil
		default:
			return types.Value{}, ErrUnsupported
		}
	case types.Text:
		switch op {
		case "=":
			return types.NewBool(l.Text() == r.Text()), nil
		case "<>":
			return types.NewBool(l.Text() != r.Text()), nil
		case "<":
			return types.NewBool(l.Text() < r.Text()), nil
		case "<=":
			return types.NewBool(l.Text() <= r.Text()), nil
		case ">":
			return types.NewBool(l.Text() > r.Text()), nil
		case ">=":
			return types.NewBool(l.Text() >= r.Text()), nil
		default:
			return types.Value{}, ErrUnsupported
		}
	case types.Bool:
		switch op {
		case "=":
			return types.NewBool(l.Bool() == r.Bool()), nil
		case "<>":
			return types.NewBool(l.Bool() != r.Bool()), nil
		default:
			return types.Value{}, ErrUnsupported
		}
	}
	return types.Value{}, ErrUnsupported
}

// evalExpr computes the value of e on one row of table, row holding one value
// per column of the table, in order (what row.Decode returns).
//
//	*ast.Literal    -> the value of the literal: nil is NULL, int64 an INT, string a TEXT,
//	                   bool a BOOLEAN; any other Go type (float64...) is ErrUnsupported
//	*ast.ColumnRef  -> the value of that column in row (table.ColumnIndex),
//	                   ErrUnknownColumn if the table has no such column
//	*ast.BinaryExpr -> evalExpr of both sides, then compareValues with its Op
//	anything else   -> ErrUnsupported (a *ast.Star, a nil expression...)
//
// The errors of the sub-expressions are returned as they are.
func evalExpr(table *catalog.Table, e ast.Expr, row []types.Value) (types.Value, error) {
	switch x := e.(type) {
	case *ast.BinaryExpr:
		left, err := evalExpr(table, x.Left, row)
		if err != nil {
			return types.Value{}, err
		}
		right, err := evalExpr(table, x.Right, row)
		if err != nil {
			return types.Value{}, err
		}
		return compareValues(x.Op, left, right)
	case *ast.ColumnRef:
		index, ok := table.ColumnIndex(x.Name)
		if !ok {
			return types.Value{}, ErrUnknownColumn
		}

		return row[index], nil
	case *ast.Literal:
		switch v := x.Value.(type) {
		case int64:
			return types.NewInt(v), nil
		case string:
			return types.NewText(v), nil
		case bool:
			return types.NewBool(v), nil
		case nil:
			return types.Null(), nil
		default:
			return types.Value{}, ErrUnsupported
		}
	default:
		return types.Value{}, ErrUnsupported
	}
}

// matches reports whether row satisfies the WHERE condition. It evaluates
// where with evalExpr, then:
//
//   - true  -> (true, nil): the row is kept
//   - false -> (false, nil): the row is dropped
//   - NULL  -> (false, nil): an unknown condition drops the row too
//   - any other type of value (WHERE id, with id an INT) -> ErrTypeMismatch:
//     a condition must be a BOOLEAN
//
// An error of evalExpr is returned as it is.
func matches(table *catalog.Table, where ast.Expr, row []types.Value) (bool, error) {
	v, err := evalExpr(table, where, row)
	if err != nil {
		return false, err
	}
	if v.IsNull() {
		return false, nil // unknown condition: the row is dropped
	}
	if v.Type() != types.Bool {
		return false, ErrTypeMismatch // a condition must be a BOOLEAN
	}
	return v.Bool(), nil
}
