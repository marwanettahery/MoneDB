// Package lexer turns a SQL string into a stream of tokens.
package lexer

import "strings"

// Kind identifies the category of a token.
type Kind int

// Token kinds.
const (
	Illegal Kind = iota
	EOF

	Ident  // users, id
	Number // 42, 3.14
	String // 'hello'

	Keyword // SELECT, FROM, ...

	Comma     // ,
	Semicolon // ;
	LParen    // (
	RParen    // )
	Star      // *
	Dot       // .
	Plus      // +
	Minus     // -
	Slash     // /
	Eq        // =
	NotEq     // <> or !=
	Lt        // <
	Lte       // <=
	Gt        // >
	Gte       // >=
)

var kindNames = map[Kind]string{
	Illegal: "ILLEGAL", EOF: "EOF", Ident: "IDENT", Number: "NUMBER", String: "STRING",
	Keyword: "KEYWORD", Comma: ",", Semicolon: ";", LParen: "(", RParen: ")", Star: "*",
	Dot: ".", Plus: "+", Minus: "-", Slash: "/", Eq: "=", NotEq: "<>", Lt: "<", Lte: "<=",
	Gt: ">", Gte: ">=",
}

func (k Kind) String() string {
	if s, ok := kindNames[k]; ok {
		return s
	}
	return "UNKNOWN"
}

// Token is a lexical unit. For keywords, Value is upper-cased.
type Token struct {
	Kind  Kind
	Value string
	Pos   int // byte offset in the input
}

var keywords = map[string]struct{}{}

func init() {
	for _, k := range []string{
		"SELECT", "FROM", "WHERE", "INSERT", "INTO", "VALUES", "UPDATE", "SET", "DELETE",
		"CREATE", "DROP", "TABLE", "INDEX", "ON", "PRIMARY", "KEY", "NOT", "NULL",
		"AND", "OR", "TRUE", "FALSE", "INT", "INTEGER", "BIGINT", "TEXT", "VARCHAR",
		"BOOLEAN", "BOOL", "ORDER", "BY", "ASC", "DESC", "LIMIT", "OFFSET", "AS",
		"BEGIN", "COMMIT", "ROLLBACK",
	} {
		keywords[k] = struct{}{}
	}
}

// IsKeyword reports whether s (any case) is a reserved SQL keyword.
func IsKeyword(s string) bool {
	_, ok := keywords[strings.ToUpper(s)]
	return ok
}
