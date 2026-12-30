// Package lexer implements the Clank lexer.
package lexer

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dalurness/clank/internal/token"
)

func isAlpha(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
}

func isDigit(ch byte) bool {
	return ch >= '0' && ch <= '9'
}

func isIdentChar(ch byte) bool {
	return isAlpha(ch) || isDigit(ch) || ch == '_' || ch == '-'
}

func isWhitespace(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r'
}

// Lex tokenizes source into a slice of tokens, or returns a LexError.
func Lex(source string) ([]token.Token, *token.LexError) {
	// Skip a UTF-8 byte-order mark — common in files written by Windows
	// tools (PowerShell's utf8 encoding, Notepad).
	source = strings.TrimPrefix(source, "\xef\xbb\xbf")
	l := &lexer{source: source, line: 1, col: 1}
	return l.lex()
}

// LexNamed lexes source and stamps every token location (and any lex
// error) with file, so downstream errors can report which file they came
// from even after several files are linked into one program.
func LexNamed(source, file string) ([]token.Token, *token.LexError) {
	tokens, lexErr := Lex(source)
	if lexErr != nil {
		lexErr.Location.File = file
		return tokens, lexErr
	}
	for i := range tokens {
		tokens[i].Loc.File = file
	}
	return tokens, nil
}

// exponentPattern is the exponent of a number, as in 6.02e23.
var exponentPattern = regexp.MustCompile(`^[eE][+-]?[0-9]+`)

type lexer struct {
	source     string
	pos        int
	line       int
	col        int
	interpOpen []int // for each ${ not closed yet, how many { are open inside it
}

func (l *lexer) loc() token.Loc {
	return token.Loc{Line: l.line, Col: l.col}
}

func (l *lexer) endLoc() (int, int) {
	return l.line, l.col
}

func (l *lexer) peek() byte {
	if l.pos < len(l.source) {
		return l.source[l.pos]
	}
	return 0
}

func (l *lexer) advance() byte {
	ch := l.source[l.pos]
	l.pos++
	if ch == '\n' {
		l.line++
		l.col = 1
	} else {
		l.col++
	}
	return ch
}

func (l *lexer) lexError(msg string, at *token.Loc) *token.LexError {
	loc := l.loc()
	if at != nil {
		loc = *at
	}
	start := l.pos - 20
	if start < 0 {
		start = 0
	}
	end := l.pos + 20
	if end > len(l.source) {
		end = len(l.source)
	}
	return &token.LexError{Code: "E001", Message: msg, Location: loc, Context: l.source[start:end]}
}

func (l *lexer) lex() ([]token.Token, *token.LexError) {
	var tokens []token.Token

	for l.pos < len(l.source) {
		ch := l.peek()

		// Whitespace
		if isWhitespace(ch) {
			l.advance()
			continue
		}

		// Comment
		if ch == '#' {
			for l.pos < len(l.source) && l.peek() != '\n' {
				l.advance()
			}
			continue
		}

		start := l.loc()

		// Comments of other languages; no program needs these operators.
		if rest := l.source[l.pos:]; strings.HasPrefix(rest, "//") || strings.HasPrefix(rest, "-- ") {
			return nil, l.lexError(fmt.Sprintf("unexpected '%s'; a comment starts with #", rest[:2]), &start)
		}

		// String literal (with interpolation support)
		if ch == '"' {
			l.advance() // opening quote
			toks, err := l.scanString(&start)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, toks...)
			continue
		}

		// Number literal
		if isDigit(ch) {
			var num strings.Builder
			for l.pos < len(l.source) && isDigit(l.peek()) {
				num.WriteByte(l.advance())
			}
			fraction := l.peek() == '.' && l.pos+1 < len(l.source) && isDigit(l.source[l.pos+1])
			if fraction {
				num.WriteByte(l.advance()) // the dot
				for l.pos < len(l.source) && isDigit(l.peek()) {
					num.WriteByte(l.advance())
				}
			}
			exponent := exponentPattern.FindString(l.source[l.pos:])
			for range exponent {
				num.WriteByte(l.advance())
			}
			if fraction || exponent != "" {
				if _, err := strconv.ParseFloat(num.String(), 64); err != nil {
					return nil, l.lexError("number too large: "+num.String(), &start)
				}
				endLine, endCol := l.endLoc()
				tokens = append(tokens, token.Token{Tag: token.Rat, Value: num.String(), Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
			} else {
				endLine, endCol := l.endLoc()
				tokens = append(tokens, token.Token{Tag: token.Int, Value: num.String(), Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
			}
			continue
		}

		// Identifier or keyword
		if isAlpha(ch) || ch == '_' {
			var word strings.Builder
			for l.pos < len(l.source) && isIdentChar(l.peek()) {
				word.WriteByte(l.advance())
			}
			endLine, endCol := l.endLoc()
			w := word.String()
			loc := token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}
			if w == "true" || w == "false" {
				tokens = append(tokens, token.Token{Tag: token.Bool, Value: w, Loc: loc})
			} else if token.Keywords[w] {
				tokens = append(tokens, token.Token{Tag: token.Keyword, Value: w, Loc: loc})
			} else {
				tokens = append(tokens, token.Token{Tag: token.Ident, Value: w, Loc: loc})
			}
			continue
		}

		// Multi-char operators
		if l.pos+1 < len(l.source) {
			two := l.source[l.pos : l.pos+2]
			found := false
			for _, op := range token.MultiOps {
				if two == op {
					found = true
					break
				}
			}
			if found {
				l.advance()
				l.advance()
				endLine, endCol := l.endLoc()
				tokens = append(tokens, token.Token{Tag: token.Op, Value: two, Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
				continue
			}
		}

		// Range operators: ..= (3-char) and .. (2-char)
		if ch == '.' && l.pos+1 < len(l.source) && l.source[l.pos+1] == '.' {
			if l.pos+2 < len(l.source) && l.source[l.pos+2] == '=' {
				l.advance()
				l.advance()
				l.advance()
				endLine, endCol := l.endLoc()
				tokens = append(tokens, token.Token{Tag: token.Op, Value: "..=", Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
			} else {
				l.advance()
				l.advance()
				endLine, endCol := l.endLoc()
				tokens = append(tokens, token.Token{Tag: token.Op, Value: "..", Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
			}
			continue
		}

		// Single-char operators
		if token.SingleOps[ch] {
			l.advance()
			endLine, endCol := l.endLoc()
			tokens = append(tokens, token.Token{Tag: token.Op, Value: string(ch), Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
			continue
		}

		// Delimiters
		if token.Delimiters[ch] {
			// Inside string interpolation, the } that no { in it opened ends it.
			if at := len(l.interpOpen) - 1; at >= 0 && ch == '{' {
				l.interpOpen[at]++
			} else if at >= 0 && ch == '}' && l.interpOpen[at] > 0 {
				l.interpOpen[at]--
			} else if at >= 0 && ch == '}' {
				l.advance()
				endLine, endCol := l.endLoc()
				tokens = append(tokens, token.Token{Tag: token.InterpEnd, Value: "}", Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
				l.interpOpen = l.interpOpen[:at]
				// Resume scanning the rest of the string
				strStart := l.loc()
				toks, err := l.scanString(&strStart)
				if err != nil {
					return nil, err
				}
				tokens = append(tokens, toks...)
				continue
			}
			l.advance()
			endLine, endCol := l.endLoc()
			tokens = append(tokens, token.Token{Tag: token.Delim, Value: string(ch), Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
			continue
		}

		// Unknown character
		return nil, l.lexError("unexpected character '"+string(ch)+"'", &start)
	}

	tokens = append(tokens, token.Token{Tag: token.EOF, Value: "", Loc: l.loc()})
	return tokens, nil
}

// scanString scans the body of a string literal (after the opening " or after
// an InterpEnd resumes). It returns tokens until the closing " or the next ${.
// On ${, it emits a Str token for the content so far, then an InterpStart
// token, notes the open interpolation, and returns — the main loop lexes the
// expression, and when it hits the matching }, it calls scanString again.
func (l *lexer) scanString(start *token.Loc) ([]token.Token, *token.LexError) {
	var tokens []token.Token
	var buf strings.Builder

	for l.pos < len(l.source) && l.peek() != '"' {
		// Interpolation: ${
		if l.peek() == '$' && l.pos+1 < len(l.source) && l.source[l.pos+1] == '{' {
			// Emit accumulated string content
			endLine, endCol := l.endLoc()
			tokens = append(tokens, token.Token{Tag: token.Str, Value: buf.String(), Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
			buf.Reset()

			// Emit InterpStart and consume ${
			interpStart := l.loc()
			l.advance() // $
			l.advance() // {
			endLine, endCol = l.endLoc()
			tokens = append(tokens, token.Token{Tag: token.InterpStart, Value: "${", Loc: token.Loc{Line: interpStart.Line, Col: interpStart.Col, EndLine: endLine, EndCol: endCol}})
			l.interpOpen = append(l.interpOpen, 0)
			return tokens, nil
		}

		// Escape sequences
		if l.peek() == '\\' {
			l.advance()
			if l.pos >= len(l.source) {
				return nil, l.lexError("unterminated string escape", start)
			}
			esc := l.advance()
			switch esc {
			case 'n':
				buf.WriteByte('\n')
			case 't':
				buf.WriteByte('\t')
			case 'r':
				buf.WriteByte('\r')
			case 'e':
				buf.WriteByte(0x1b)
			case '\\':
				buf.WriteByte('\\')
			case '"':
				buf.WriteByte('"')
			case '$':
				buf.WriteByte('$')
			case 'x':
				// \xNN — exactly two hex digits, one byte
				if l.pos+2 > len(l.source) {
					return nil, l.lexError("\\x escape needs two hex digits", start)
				}
				hex := l.source[l.pos : l.pos+2]
				n, convErr := strconv.ParseUint(hex, 16, 8)
				if convErr != nil {
					return nil, l.lexError("invalid \\x escape \\x"+hex+" (need two hex digits)", start)
				}
				l.advance()
				l.advance()
				buf.WriteByte(byte(n))
			case 'u':
				// \u{NNNNNN} — 1-6 hex digits, a Unicode code point
				if l.pos >= len(l.source) || l.source[l.pos] != '{' {
					return nil, l.lexError("\\u escape needs braces: \\u{1F600}", start)
				}
				l.advance() // {
				hexStart := l.pos
				for l.pos < len(l.source) && l.source[l.pos] != '}' {
					l.advance()
				}
				if l.pos >= len(l.source) {
					return nil, l.lexError("unterminated \\u{...} escape", start)
				}
				hex := l.source[hexStart:l.pos]
				l.advance() // }
				if len(hex) == 0 || len(hex) > 6 {
					return nil, l.lexError("\\u{...} escape needs 1-6 hex digits", start)
				}
				n, convErr := strconv.ParseUint(hex, 16, 32)
				if convErr != nil || !utf8.ValidRune(rune(n)) {
					return nil, l.lexError("invalid Unicode code point \\u{"+hex+"}", start)
				}
				buf.WriteRune(rune(n))
			default:
				return nil, l.lexError("invalid escape \\"+string(esc), start)
			}
			continue
		}

		buf.WriteByte(l.advance())
	}

	if l.pos >= len(l.source) {
		return nil, l.lexError("unterminated string", start)
	}

	l.advance() // closing "
	endLine, endCol := l.endLoc()
	tokens = append(tokens, token.Token{Tag: token.Str, Value: buf.String(), Loc: token.Loc{Line: start.Line, Col: start.Col, EndLine: endLine, EndCol: endCol}})
	return tokens, nil
}
