// Package tests – lexer_test.go
// Unit tests for the English-SQL lexer.
// Uses only Go's built-in testing package (no external dependencies).
package tests

import (
	"testing"

	esql "english-sql/src"
)

// -----------------------------------------------------------------------
// Helper
// -----------------------------------------------------------------------

func mustTokenize(t *testing.T, src string) []esql.Token {
	t.Helper()
	toks, err := esql.TokenizeSource(src)
	if err != nil {
		t.Fatalf("TokenizeSource(%q) error: %v", src, err)
	}
	return toks
}

func kindAt(t *testing.T, toks []esql.Token, idx int, want esql.TokenKind) {
	t.Helper()
	if idx >= len(toks) {
		t.Fatalf("token[%d] out of range (len=%d)", idx, len(toks))
	}
	if toks[idx].Kind != want {
		t.Errorf("token[%d]: got %s, want %s (lexeme=%q)", idx, toks[idx].Kind, want, toks[idx].Lexeme)
	}
}

func lexemeAt(t *testing.T, toks []esql.Token, idx int, want string) {
	t.Helper()
	if idx >= len(toks) {
		t.Fatalf("token[%d] out of range (len=%d)", idx, len(toks))
	}
	if toks[idx].Lexeme != want {
		t.Errorf("token[%d] lexeme: got %q, want %q", idx, toks[idx].Lexeme, want)
	}
}

// -----------------------------------------------------------------------
// Test: reserved keywords
// -----------------------------------------------------------------------

func TestLexer_Keywords(t *testing.T) {
	src := "copy move delete list show print create directory from to in where all rows files and or is not greater less than equal when do"
	toks := mustTokenize(t, src)

	expected := []esql.TokenKind{
		esql.TokCopy, esql.TokMove, esql.TokDelete, esql.TokList,
		esql.TokShow, esql.TokPrint, esql.TokCreate, esql.TokDirectory,
		esql.TokFrom, esql.TokTo, esql.TokIn, esql.TokWhere,
		esql.TokAll, esql.TokRows, esql.TokFiles,
		esql.TokAnd, esql.TokOr, esql.TokIs, esql.TokNot,
		esql.TokGreater, esql.TokLess, esql.TokThan, esql.TokEqual,
		esql.TokWhen, esql.TokDo,
		esql.TokEOF,
	}
	if len(toks) != len(expected) {
		t.Fatalf("got %d tokens, want %d", len(toks), len(expected))
	}
	for i, want := range expected {
		kindAt(t, toks, i, want)
	}
}

// -----------------------------------------------------------------------
// Test: double-quoted string literals
// -----------------------------------------------------------------------

func TestLexer_StringLiteral(t *testing.T) {
	toks := mustTokenize(t, `"hello world"`)
	kindAt(t, toks, 0, esql.TokString)
	lexemeAt(t, toks, 0, "hello world")
}

func TestLexer_StringEscapes(t *testing.T) {
	toks := mustTokenize(t, `"say \"hi\""`)
	kindAt(t, toks, 0, esql.TokString)
	lexemeAt(t, toks, 0, `say "hi"`)
}

func TestLexer_UnterminatedString(t *testing.T) {
	_, err := esql.TokenizeSource(`"oops`)
	if err == nil {
		t.Fatal("expected error for unterminated string, got nil")
	}
}

// -----------------------------------------------------------------------
// Test: numeric literals
// -----------------------------------------------------------------------

func TestLexer_Integer(t *testing.T) {
	toks := mustTokenize(t, "42")
	kindAt(t, toks, 0, esql.TokNumber)
	lexemeAt(t, toks, 0, "42")
}

func TestLexer_Decimal(t *testing.T) {
	toks := mustTokenize(t, "3.14")
	kindAt(t, toks, 0, esql.TokNumber)
	lexemeAt(t, toks, 0, "3.14")
}

// -----------------------------------------------------------------------
// Test: identifiers
// -----------------------------------------------------------------------

func TestLexer_Identifier(t *testing.T) {
	toks := mustTokenize(t, "myVariable")
	kindAt(t, toks, 0, esql.TokIdent)
	lexemeAt(t, toks, 0, "myVariable")
}

// -----------------------------------------------------------------------
// Test: comments are discarded
// -----------------------------------------------------------------------

func TestLexer_CommentDiscarded(t *testing.T) {
	toks := mustTokenize(t, "# this is a comment\ncopy")
	// First non-newline token should be COPY.
	found := false
	for _, tok := range toks {
		if tok.Kind == esql.TokCopy {
			found = true
		}
	}
	if !found {
		t.Fatal("expected TokCopy after comment line")
	}
}

// -----------------------------------------------------------------------
// Test: newlines are tokens
// -----------------------------------------------------------------------

func TestLexer_NewlineToken(t *testing.T) {
	toks := mustTokenize(t, "copy\nmove")
	kindAt(t, toks, 0, esql.TokCopy)
	kindAt(t, toks, 1, esql.TokNewline)
	kindAt(t, toks, 2, esql.TokMove)
}

// -----------------------------------------------------------------------
// Test: case insensitivity of keywords
// -----------------------------------------------------------------------

func TestLexer_CaseInsensitiveKeywords(t *testing.T) {
	toks := mustTokenize(t, "COPY MOVE DELETE")
	kindAt(t, toks, 0, esql.TokCopy)
	kindAt(t, toks, 1, esql.TokMove)
	kindAt(t, toks, 2, esql.TokDelete)
}

// -----------------------------------------------------------------------
// Test: unexpected character returns error
// -----------------------------------------------------------------------

func TestLexer_UnexpectedChar(t *testing.T) {
	_, err := esql.TokenizeSource("@bad")
	if err == nil {
		t.Fatal("expected error for unexpected character '@', got nil")
	}
}

// -----------------------------------------------------------------------
// Test: line/column tracking
// -----------------------------------------------------------------------

func TestLexer_LineTracking(t *testing.T) {
	toks := mustTokenize(t, "copy\nmove")
	if toks[2].Line != 2 {
		t.Errorf("expected 'move' at line 2, got line %d", toks[2].Line)
	}
}
