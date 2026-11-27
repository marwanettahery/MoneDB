package types

import "testing"

func TestFromName(t *testing.T) {
	tests := map[string]Type{
		"INT": Int, "INTEGER": Int, "BIGINT": Int,
		"TEXT": Text, "VARCHAR": Text,
		"BOOL": Bool, "BOOLEAN": Bool,
	}
	for name, want := range tests {
		got, err := FromName(name)
		if err != nil || got != want {
			t.Errorf("FromName(%q) = %v, %v; want %v", name, got, err, want)
		}
	}
}

func TestFromNameUnknown(t *testing.T) {
	for _, name := range []string{"", "FLOAT", "int"} { // names are expected in upper case
		if got, err := FromName(name); err == nil || got != Invalid {
			t.Errorf("FromName(%q) = %v, %v; want Invalid and an error", name, got, err)
		}
	}
}

func TestTypeString(t *testing.T) {
	tests := map[Type]string{Int: "INT", Text: "TEXT", Bool: "BOOLEAN", Invalid: "INVALID", Type(200): "INVALID"}
	for typ, want := range tests {
		if got := typ.String(); got != want {
			t.Errorf("Type(%d).String() = %q, want %q", typ, got, want)
		}
	}
}
