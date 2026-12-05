package row

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/types"
)

// roundTrip encode puis decode, et vérifie qu'on retrouve exactement les valeurs.
func roundTrip(t *testing.T, schema []types.Type, values []types.Value) []byte {
	t.Helper()
	b, err := Encode(schema, values)
	if err != nil {
		t.Fatalf("Encode(%v): %v", values, err)
	}
	got, err := Decode(schema, b)
	if err != nil {
		t.Fatalf("Decode(Encode(%v)): %v", values, err)
	}
	if len(values) == 0 {
		if len(got) != 0 {
			t.Fatalf("Decode of an empty row = %v; want no value", got)
		}
		return b
	}
	if !reflect.DeepEqual(got, values) {
		t.Fatalf("round trip: got %v, want %v", got, values)
	}
	return b
}

var (
	intTextBool = []types.Type{types.Int, types.Text, types.Bool}
	row1        = []types.Value{types.NewInt(1), types.NewText("alice"), types.NewBool(true)}
)

// TestRoundTrip : une ligne avec un Int, un Text et un Bool se relit à l'identique.
func TestRoundTrip(t *testing.T) {
	roundTrip(t, intTextBool, row1)
	roundTrip(t, intTextBool, []types.Value{types.NewInt(-5), types.NewText(""), types.NewBool(false)})
}

// TestRoundTripExtremes : bornes d'un int64, texte non ASCII, texte long.
func TestRoundTripExtremes(t *testing.T) {
	schema := []types.Type{types.Int, types.Int, types.Int, types.Text, types.Text}
	roundTrip(t, schema, []types.Value{
		types.NewInt(0), types.NewInt(math.MinInt64), types.NewInt(math.MaxInt64),
		types.NewText("clients_été — 日本語 🚀"), types.NewText(strings.Repeat("x", 3000)),
	})
}

// TestRoundTripNulls : NULL accepté pour n'importe quel type, au début, au milieu,
// à la fin, ou partout ; et distinct de 0, "" et false.
func TestRoundTripNulls(t *testing.T) {
	n := types.Null()
	cases := [][]types.Value{
		{n, types.NewText("a"), types.NewBool(true)},
		{types.NewInt(1), n, types.NewBool(true)},
		{types.NewInt(1), types.NewText("a"), n},
		{n, n, n},
		{types.NewInt(0), types.NewText(""), types.NewBool(false)}, // pas des NULL
	}
	for _, values := range cases {
		roundTrip(t, intTextBool, values)
	}
}

// TestNullHasNoValueBytes : une colonne NULL n'occupe aucun octet de valeur ;
// seule la bitmap reste (1 octet pour 3 colonnes).
func TestNullHasNoValueBytes(t *testing.T) {
	b, err := Encode(intTextBool, []types.Value{types.Null(), types.Null(), types.Null()})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 1 {
		t.Errorf("a row of 3 NULL encodes to %d bytes; want 1 (the bitmap only)", len(b))
	}
}

// TestRoundTripManyColumns : au-delà de 8 colonnes, la bitmap occupe plusieurs octets.
func TestRoundTripManyColumns(t *testing.T) {
	for _, n := range []int{8, 9, 16, 17, 40} {
		schema := make([]types.Type, n)
		values := make([]types.Value, n)
		for i := range schema {
			schema[i] = types.Int
			if i%3 == 0 {
				values[i] = types.Null()
			} else {
				values[i] = types.NewInt(int64(i))
			}
		}
		roundTrip(t, schema, values)
	}
}

// TestEmptySchema : zéro colonne, zéro octet.
func TestEmptySchema(t *testing.T) {
	b := roundTrip(t, nil, nil)
	if len(b) != 0 {
		t.Errorf("a row without column encodes to %d bytes; want 0", len(b))
	}
}

// TestEncodeSchemaMismatch : nombre de valeurs faux, type faux, schéma invalide.
func TestEncodeSchemaMismatch(t *testing.T) {
	tests := []struct {
		name   string
		schema []types.Type
		values []types.Value
	}{
		{"too few values", intTextBool, row1[:2]},
		{"too many values", intTextBool, append(append([]types.Value{}, row1...), types.NewInt(9))},
		{"text in an int column", intTextBool, []types.Value{types.NewText("1"), types.NewText("a"), types.NewBool(true)}},
		{"int in a bool column", intTextBool, []types.Value{types.NewInt(1), types.NewText("a"), types.NewInt(1)}},
		{"invalid column type", []types.Type{types.Invalid}, []types.Value{types.NewInt(1)}},
		{"invalid column type with NULL", []types.Type{types.Invalid}, []types.Value{types.Null()}},
		{"values without schema", nil, []types.Value{types.NewInt(1)}},
	}
	for _, tt := range tests {
		if _, err := Encode(tt.schema, tt.values); !errors.Is(err, ErrSchemaMismatch) {
			t.Errorf("%s: err = %v; want ErrSchemaMismatch", tt.name, err)
		}
	}
}

// TestDecodeInvalidSchema : un schéma qui contient Invalid est refusé.
func TestDecodeInvalidSchema(t *testing.T) {
	if _, err := Decode([]types.Type{types.Int, types.Invalid}, make([]byte, 16)); !errors.Is(err, ErrSchemaMismatch) {
		t.Errorf("err = %v; want ErrSchemaMismatch", err)
	}
}

// TestDecodeTruncated : toute troncature stricte d'un encodage valide est
// ErrCorrupt, sans panic.
func TestDecodeTruncated(t *testing.T) {
	b, err := Encode(intTextBool, row1)
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(b); n++ {
		if _, err := Decode(intTextBool, b[:n]); !errors.Is(err, ErrCorrupt) {
			t.Errorf("Decode of the first %d bytes (of %d): err = %v; want ErrCorrupt", n, len(b), err)
		}
	}
	// aussi avec des NULL et plusieurs octets de bitmap
	schema := make([]types.Type, 12)
	values := make([]types.Value, 12)
	for i := range schema {
		schema[i] = types.Text
		values[i] = types.NewText("ab")
	}
	values[3], values[10] = types.Null(), types.Null()
	b, err = Encode(schema, values)
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(b); n++ {
		if _, err := Decode(schema, b[:n]); !errors.Is(err, ErrCorrupt) {
			t.Errorf("12 columns, first %d bytes (of %d): err = %v; want ErrCorrupt", n, len(b), err)
		}
	}
}

// TestDecodeTrailingBytes : des octets en trop après la ligne sont une corruption.
func TestDecodeTrailingBytes(t *testing.T) {
	b, err := Encode(intTextBool, row1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(intTextBool, append(b, 0)); !errors.Is(err, ErrCorrupt) {
		t.Errorf("err = %v; want ErrCorrupt", err)
	}
	if _, err := Decode(nil, []byte{0}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("empty schema with 1 byte: err = %v; want ErrCorrupt", err)
	}
}

// TestDecodeBadBool : un octet de booléen autre que 0 ou 1 est une corruption.
func TestDecodeBadBool(t *testing.T) {
	schema := []types.Type{types.Bool}
	for _, v := range []byte{0, 1} {
		if _, err := Decode(schema, []byte{0, v}); err != nil {
			t.Errorf("Bool byte %d: err = %v; want nil", v, err)
		}
	}
	if _, err := Decode(schema, []byte{0, 2}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Bool byte 2: err = %v; want ErrCorrupt", err)
	}
}

// TestDecodeHugeTextLength : une longueur de texte énorme ne doit ni paniquer
// ni allouer : ErrCorrupt.
func TestDecodeHugeTextLength(t *testing.T) {
	schema := []types.Type{types.Text}
	b := []byte{0, 0xFF, 0xFF, 0xFF, 0xFF, 'a', 'b'} // bitmap, longueur 4 294 967 295, 2 octets
	if _, err := Decode(schema, b); !errors.Is(err, ErrCorrupt) {
		t.Errorf("err = %v; want ErrCorrupt", err)
	}
}

// TestDecodePaddingBits : les bits inutilisés de la bitmap doivent valoir 0.
func TestDecodePaddingBits(t *testing.T) {
	schema := []types.Type{types.Bool} // 1 colonne : seul le bit 0 est utilisé
	if _, err := Decode(schema, []byte{0b0000_0010, 1}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("padding bit set: err = %v; want ErrCorrupt", err)
	}
	if _, err := Decode(schema, []byte{0b0000_0001}); err != nil {
		t.Errorf("NULL column: err = %v; want nil", err)
	}
}

// TestDecodeNeverPanics : n'importe quels octets, de toute taille, pour
// plusieurs schémas : une erreur ou un résultat, jamais de panic.
func TestDecodeNeverPanics(t *testing.T) {
	decode := func(schema []types.Type, b []byte) {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("Decode(%v, %v) panicked: %v", schema, b, r)
			}
		}()
		_, _ = Decode(schema, b)
	}
	schemas := [][]types.Type{
		nil,
		{types.Int},
		{types.Text},
		{types.Bool, types.Text, types.Int},
		{types.Text, types.Text, types.Text, types.Text, types.Text, types.Text, types.Text, types.Text, types.Text},
	}
	seed := uint32(12345)
	next := func() byte {
		seed = seed*1664525 + 1013904223
		return byte(seed >> 24)
	}
	for _, schema := range schemas {
		for size := 0; size < 40; size++ {
			for range 50 {
				b := make([]byte, size)
				for i := range b {
					b[i] = next()
				}
				decode(schema, b)
			}
		}
	}
}

// TestDecodeDoesNotAlias : les valeurs décodées ne partagent pas la mémoire de
// b (dans le heap, b pointe dans une page du buffer pool, réutilisée ensuite).
func TestDecodeDoesNotAlias(t *testing.T) {
	b, err := Encode(intTextBool, row1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(intTextBool, b)
	if err != nil {
		t.Fatal(err)
	}
	for i := range b {
		b[i] = 0xFF
	}
	if !reflect.DeepEqual(got, row1) {
		t.Errorf("values changed after b was overwritten: got %v, want %v", got, row1)
	}
}

// TestEncodeDoesNotAlias : modifier le slice de valeurs après Encode ne change
// pas les octets produits, et Encode ne modifie pas ses entrées.
func TestEncodeDoesNotAlias(t *testing.T) {
	values := append([]types.Value{}, row1...)
	b, err := Encode(intTextBool, values)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]byte{}, b...)
	values[0] = types.NewInt(999)
	if !reflect.DeepEqual(b, want) {
		t.Error("the encoded bytes changed when the input slice was modified")
	}
	if !reflect.DeepEqual(row1, []types.Value{types.NewInt(1), types.NewText("alice"), types.NewBool(true)}) {
		t.Error("Encode modified its input")
	}
}

// TestEncodeDeterministic : même ligne, mêmes octets.
func TestEncodeDeterministic(t *testing.T) {
	a, _ := Encode(intTextBool, row1)
	b, _ := Encode(intTextBool, row1)
	if !reflect.DeepEqual(a, b) {
		t.Error("two encodings of the same row differ")
	}
}
