package lexer

import (
	"fmt"
	"strings"
)

// Tokenize splits input into tokens. The last token is always EOF.
func Tokenize(input string) ([]Token, error) {
	l := &lexer{in: input}
	var toks []Token
	for {
		t, err := l.next()
		if err != nil {
			return nil, err
		}
		toks = append(toks, t)
		if t.Kind == EOF {
			return toks, nil
		}
	}
}

type lexer struct {
	in  string
	pos int
}

func (l *lexer) peek(off int) byte {
	if l.pos+off >= len(l.in) {
		return 0
	}
	return l.in[l.pos+off]
}

func (l *lexer) skipSpaceAndComments() {
	for l.pos < len(l.in) {
		c := l.in[l.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			l.pos++
		case c == '-' && l.peek(1) == '-': // -- line comment
			for l.pos < len(l.in) && l.in[l.pos] != '\n' {
				l.pos++
			}
		default:
			return
		}
	}
}

func (l *lexer) next() (Token, error) {
	l.skipSpaceAndComments()
	start := l.pos
	if l.pos >= len(l.in) {
		return Token{Kind: EOF, Pos: start}, nil
	}
	c := l.in[l.pos]

	switch {
	case isLetter(c):
		for l.pos < len(l.in) && (isLetter(l.in[l.pos]) || isDigit(l.in[l.pos])) {
			l.pos++
		}
		word := l.in[start:l.pos]
		if IsKeyword(word) {
			return Token{Kind: Keyword, Value: strings.ToUpper(word), Pos: start}, nil
		}
		return Token{Kind: Ident, Value: strings.ToLower(word), Pos: start}, nil

	case isDigit(c):
		seenDot := false
		for l.pos < len(l.in) && (isDigit(l.in[l.pos]) || (l.in[l.pos] == '.' && !seenDot)) {
			if l.in[l.pos] == '.' {
				seenDot = true
			}
			l.pos++
		}
		return Token{Kind: Number, Value: l.in[start:l.pos], Pos: start}, nil

	case c == '\'':
		var sb strings.Builder
		l.pos++
		for {
			if l.pos >= len(l.in) {
				return Token{}, fmt.Errorf("unterminated string literal at position %d", start)
			}
			ch := l.in[l.pos]
			if ch == '\'' {
				if l.peek(1) == '\'' { // escaped quote ''
					sb.WriteByte('\'')
					l.pos += 2
					continue
				}
				l.pos++
				return Token{Kind: String, Value: sb.String(), Pos: start}, nil
			}
			sb.WriteByte(ch)
			l.pos++
		}
	}

	two := func(k Kind, v string) (Token, error) {
		l.pos += 2
		return Token{Kind: k, Value: v, Pos: start}, nil
	}
	one := func(k Kind) (Token, error) {
		l.pos++
		return Token{Kind: k, Value: string(c), Pos: start}, nil
	}

	switch c {
	case ',':
		return one(Comma)
	case ';':
		return one(Semicolon)
	case '(':
		return one(LParen)
	case ')':
		return one(RParen)
	case '*':
		return one(Star)
	case '.':
		return one(Dot)
	case '+':
		return one(Plus)
	case '-':
		return one(Minus)
	case '/':
		return one(Slash)
	case '=':
		return one(Eq)
	case '!':
		if l.peek(1) == '=' {
			return two(NotEq, "<>")
		}
	case '<':
		switch l.peek(1) {
		case '=':
			return two(Lte, "<=")
		case '>':
			return two(NotEq, "<>")
		}
		return one(Lt)
	case '>':
		if l.peek(1) == '=' {
			return two(Gte, ">=")
		}
		return one(Gt)
	}
	return Token{}, fmt.Errorf("unexpected character %q at position %d", c, start)
}

func isLetter(c byte) bool { return c == '_' || (c|0x20 >= 'a' && c|0x20 <= 'z') }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
