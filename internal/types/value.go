package types

import "strconv"

// Value is one SQL value: an INT, a TEXT, a BOOLEAN, or NULL.
//
// A Value is a plain comparable struct, so two values can be compared with ==.
// Its fields are private: build one with NewInt, NewText, NewBool or Null, and
// read it with the accessors.
//
// NULL has no type of its own: Null().Type() is Invalid. A NULL can be stored
// in a column of any type.
type Value struct {
	typ  Type
	null bool
	i    int64
	s    string
	b    bool
}

// NewInt returns an INT value.
func NewInt(v int64) Value {
	return Value{typ: Int, i: v}
}

// NewText returns a TEXT value.
func NewText(v string) Value {
	return Value{typ: Text, s: v}
}

// NewBool returns a BOOLEAN value.
func NewBool(v bool) Value {
	return Value{typ: Bool, b: v}
}

// Null returns the NULL value.
func Null() Value {
	return Value{typ: Invalid, null: true}
}

// Type returns the type of v: Int, Text or Bool, and Invalid for NULL.
func (v Value) Type() Type {
	return v.typ

}

// IsNull reports whether v is NULL.
func (v Value) IsNull() bool {
	return v.null
}

// Int returns the integer held by v. It is only meaningful when v.Type() is Int.
func (v Value) Int() int64 {
	return v.i
}

// Text returns the string held by v. It is only meaningful when v.Type() is Text.
func (v Value) Text() string {
	return v.s
}

// Bool returns the boolean held by v. It is only meaningful when v.Type() is Bool.
func (v Value) Bool() bool {
	return v.b
}

// String returns the value as it would be displayed by a SELECT: the decimal
// number for an INT, the text itself (no quotes) for a TEXT, "true" or "false"
// for a BOOLEAN, and "NULL" for NULL.
func (v Value) String() string {
	if v.null {
		return "NULL"
	}
	switch v.typ {
	case Int:
		return strconv.FormatInt(v.i, 10)
	case Bool:
		return strconv.FormatBool(v.b)
	default:
		return v.s
	}
}
