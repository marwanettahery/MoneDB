// Package types defines the SQL data types supported by MoneDB.
package types

import "fmt"

// Type is a SQL column type.
type Type uint8

// Supported types.
const (
	Invalid Type = iota
	Int          // 64-bit signed integer (INT, INTEGER, BIGINT)
	Text         // variable-length UTF-8 string (TEXT, VARCHAR)
	Bool         // BOOLEAN
)

func (t Type) String() string {
	switch t {
	case Int:
		return "INT"
	case Text:
		return "TEXT"
	case Bool:
		return "BOOLEAN"
	default:
		return "INVALID"
	}
}

// FromName maps a SQL type keyword to a Type.
func FromName(name string) (Type, error) {
	switch name {
	case "INT", "INTEGER", "BIGINT":
		return Int, nil
	case "TEXT", "VARCHAR":
		return Text, nil
	case "BOOL", "BOOLEAN":
		return Bool, nil
	}
	return Invalid, fmt.Errorf("unknown type %q", name)
}
