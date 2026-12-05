package types

import (
	"math"
	"testing"
)

// TestValueAccessors : chaque constructeur produit une valeur du bon type,
// non NULL, et l'accesseur de ce type renvoie ce qu'on a mis dedans.
func TestValueAccessors(t *testing.T) {
	i := NewInt(-42)
	if i.Type() != Int || i.IsNull() || i.Int() != -42 {
		t.Errorf("NewInt(-42) = type %v, null %v, int %d", i.Type(), i.IsNull(), i.Int())
	}
	s := NewText("héllo")
	if s.Type() != Text || s.IsNull() || s.Text() != "héllo" {
		t.Errorf("NewText(héllo) = type %v, null %v, text %q", s.Type(), s.IsNull(), s.Text())
	}
	b := NewBool(true)
	if b.Type() != Bool || b.IsNull() || !b.Bool() {
		t.Errorf("NewBool(true) = type %v, null %v, bool %v", b.Type(), b.IsNull(), b.Bool())
	}
	f := NewBool(false)
	if f.Type() != Bool || f.IsNull() || f.Bool() {
		t.Errorf("NewBool(false) = type %v, null %v, bool %v", f.Type(), f.IsNull(), f.Bool())
	}
}

// TestValueExtremes : les bornes d'un int64 et la chaîne vide sont des valeurs
// comme les autres (et ne sont pas NULL).
func TestValueExtremes(t *testing.T) {
	for _, n := range []int64{0, math.MinInt64, math.MaxInt64} {
		if v := NewInt(n); v.IsNull() || v.Int() != n {
			t.Errorf("NewInt(%d) = %v (null %v)", n, v.Int(), v.IsNull())
		}
	}
	if v := NewText(""); v.IsNull() || v.Type() != Text || v.Text() != "" {
		t.Errorf("NewText(\"\") must be an empty TEXT, not NULL: type %v, null %v", v.Type(), v.IsNull())
	}
}

// TestNull : NULL est NULL, n'a pas de type, et n'est égal à aucune valeur
// non NULL (comparaison avec ==).
func TestNull(t *testing.T) {
	n := Null()
	if !n.IsNull() {
		t.Error("Null().IsNull() = false")
	}
	if n.Type() != Invalid {
		t.Errorf("Null().Type() = %v; want Invalid", n.Type())
	}
	if n != Null() {
		t.Error("two NULL values must be equal with ==")
	}
	for _, v := range []Value{NewInt(0), NewText(""), NewBool(false)} {
		if v == n {
			t.Errorf("%v must not be equal to NULL", v)
		}
	}
}

// TestValueEquality : deux valeurs construites de la même façon sont égales
// avec ==, et des types différents ne le sont jamais (0, "" et false sont
// trois valeurs différentes).
func TestValueEquality(t *testing.T) {
	i1, i2 := NewInt(7), NewInt(7)
	s1, s2 := NewText("a"), NewText("a")
	b1, b2 := NewBool(true), NewBool(true)
	if i1 != i2 || s1 != s2 || b1 != b2 {
		t.Error("equal values must compare equal")
	}
	if NewInt(7) == NewInt(8) || NewText("a") == NewText("b") || NewBool(true) == NewBool(false) {
		t.Error("different values must compare different")
	}
	if NewInt(0) == NewBool(false) || NewInt(0) == NewText("") || NewText("") == NewBool(false) {
		t.Error("values of different types must never be equal")
	}
}

// TestValueString : affichage tel qu'un SELECT le montrerait.
func TestValueString(t *testing.T) {
	tests := []struct {
		v    Value
		want string
	}{
		{NewInt(42), "42"},
		{NewInt(-7), "-7"},
		{NewInt(math.MinInt64), "-9223372036854775808"},
		{NewText("alice"), "alice"},
		{NewText(""), ""},
		{NewBool(true), "true"},
		{NewBool(false), "false"},
		{Null(), "NULL"},
	}
	for _, tt := range tests {
		if got := tt.v.String(); got != tt.want {
			t.Errorf("String() = %q; want %q", got, tt.want)
		}
	}
}
