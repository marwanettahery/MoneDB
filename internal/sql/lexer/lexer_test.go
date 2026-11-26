package lexer

import "testing"

func TestTokenize(t *testing.T) {
	toks, err := Tokenize("select id, name FROM Users WHERE age >= 18 AND name <> 'O''Brien'; -- comment")
	if err != nil {
		t.Fatal(err)
	}
	want := []Token{
		{Kind: Keyword, Value: "SELECT"},
		{Kind: Ident, Value: "id"},
		{Kind: Comma, Value: ","},
		{Kind: Ident, Value: "name"},
		{Kind: Keyword, Value: "FROM"},
		{Kind: Ident, Value: "users"},
		{Kind: Keyword, Value: "WHERE"},
		{Kind: Ident, Value: "age"},
		{Kind: Gte, Value: ">="},
		{Kind: Number, Value: "18"},
		{Kind: Keyword, Value: "AND"},
		{Kind: Ident, Value: "name"},
		{Kind: NotEq, Value: "<>"},
		{Kind: String, Value: "O'Brien"},
		{Kind: Semicolon, Value: ";"},
		{Kind: EOF},
	}
	if len(toks) != len(want) {
		t.Fatalf("got %d tokens, want %d: %+v", len(toks), len(want), toks)
	}
	for i := range want {
		if toks[i].Kind != want[i].Kind || toks[i].Value != want[i].Value {
			t.Errorf("token %d: got %s %q, want %s %q", i, toks[i].Kind, toks[i].Value, want[i].Kind, want[i].Value)
		}
	}
}

func TestTokenizeErrors(t *testing.T) {
	for _, in := range []string{"'unterminated", "SELECT #"} {
		if _, err := Tokenize(in); err == nil {
			t.Errorf("Tokenize(%q): expected error", in)
		}
	}
}
