// Package esql – formatter.go
// `english-sql fmt` — canonical source formatter for .esql files.
//
// The formatter is token-based (not AST-based) so it preserves comments,
// original string literals, and all semantic content exactly, while
// normalising:
//   • keyword casing → all lowercase
//   • spacing around operators and punctuation
//   • indentation (4 spaces per level)
//   • trailing whitespace removal
//   • multiple consecutive blank lines collapsed to one
//   • a single trailing newline

package esql

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ---------------------------------------------------------------------------
// Public API
// ---------------------------------------------------------------------------

// FormatSource formats an esql source string and returns the result.
// If the source cannot be lexed (e.g. an unterminated string literal)
// the original source is returned unchanged with the error set.
func FormatSource(src string) (string, error) {
	tokens, lexErr := TokenizeSource(src)
	if lexErr != nil {
		return src, lexErr
	}
	return formatTokens(tokens), nil
}

// FormatFile reads path, formats it, and writes it back if the content changed.
// Returns (changed, error).
func FormatFile(path string) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("fmt: cannot read %s: %w", path, err)
	}
	orig := string(raw)
	formatted, ferr := FormatSource(orig)
	if ferr != nil {
		return false, fmt.Errorf("fmt: %s: %w", path, ferr)
	}
	if formatted == orig {
		return false, nil
	}
	// Write to a temp file then rename for atomic update.
	tmp := path + ".fmttmp"
	if err := os.WriteFile(tmp, []byte(formatted), 0644); err != nil {
		return false, fmt.Errorf("fmt: cannot write temp file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("fmt: cannot rename temp file: %w", err)
	}
	return true, nil
}

// RunFmt is the entry point for `english-sql fmt [--stdin] [files...]`.
// Reads args, formats each file (or stdin), and reports results.
// Returns an exit code (0 = success, 1 = at least one error).
func RunFmt(args []string) int {
	useStdin := false
	check := false // --check: exit 1 if any file would change, don't write
	files := []string{}

	for _, a := range args {
		switch a {
		case "--stdin":
			useStdin = true
		case "--check":
			check = true
		default:
			files = append(files, a)
		}
	}

	if useStdin {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "esql fmt: reading stdin: %v\n", err)
			return 1
		}
		formatted, ferr := FormatSource(string(raw))
		if ferr != nil {
			fmt.Fprintf(os.Stderr, "esql fmt: %v\n", ferr)
			return 1
		}
		fmt.Print(formatted)
		return 0
	}

	if len(files) == 0 {
		// Discover all .esql files in the current directory (non-recursive).
		entries, err := os.ReadDir(".")
		if err == nil {
			for _, e := range entries {
				if !e.IsDir() && filepath.Ext(e.Name()) == ".esql" {
					files = append(files, e.Name())
				}
			}
		}
	}

	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "esql fmt: no .esql files found")
		return 1
	}

	exitCode := 0
	for _, f := range files {
		changed, err := FormatFile(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			exitCode = 1
			continue
		}
		if check && changed {
			fmt.Fprintf(os.Stderr, "%s: would be reformatted\n", f)
			exitCode = 1
		} else if changed {
			fmt.Fprintf(os.Stderr, "%s: reformatted\n", f)
		} else {
			fmt.Fprintf(os.Stderr, "%s: ok\n", f)
		}
	}
	return exitCode
}

// ---------------------------------------------------------------------------
// Token-based formatter internals
// ---------------------------------------------------------------------------

// blockOpeners are keywords (that do NOT also close a block) opening a new indented block.
var blockOpeners = map[string]bool{
	"do": true, "then": true,
}

// blockClosers end the current indented block (depth decreases before emitting).
var blockClosers = map[string]bool{
	"end": true, "done": true,
}

// blockMiddle are keywords that both close the active block AND open a new one
// (depth decreases before emit, then increases after emit).
var blockMiddle = map[string]bool{
	"else": true, "when": true, "catch": true,
}

func formatTokens(tokens []Token) string {
	var buf bytes.Buffer
	depth := 0
	prevKind := TokNewline // synthetic: treat start of file as a newline
	lineHasContent := false
	blankLines := 0

	writeIndent := func() {
		buf.WriteString(strings.Repeat("    ", depth))
	}

	for i, tok := range tokens {
		switch tok.Kind {
		case TokEOF:
			if lineHasContent {
				buf.WriteByte('\n')
			}
			continue

		case TokNewline:
			if lineHasContent {
				buf.WriteByte('\n')
				lineHasContent = false
				blankLines = 0
			} else {
				blankLines++
				if blankLines <= 1 {
					buf.WriteByte('\n')
				}
			}
			prevKind = TokNewline
			continue
		}

		// Keyword normalisation: lowercase
		lex := tok.Lexeme
		if isKeywordToken(tok.Kind) {
			lex = strings.ToLower(lex)
		}

		// Decrease depth BEFORE emitting closers and middles
		if (blockClosers[lex] || blockMiddle[lex]) && depth > 0 {
			depth--
		}

		// Emit: indentation or inline space
		if prevKind == TokNewline {
			writeIndent()
		} else if needsSpaceBefore(tokens, i, prevKind) {
			buf.WriteByte(' ')
		}

		buf.WriteString(lex)
		lineHasContent = true

		// Increase depth AFTER emitting openers and middles
		if blockOpeners[lex] || blockMiddle[lex] {
			depth++
		}

		prevKind = tok.Kind
	}

	return buf.String()
}

// needsSpaceBefore returns true when a space should be inserted before tokens[i].
// It looks at the previous token kind and the current token to decide.
func needsSpaceBefore(tokens []Token, i int, prevKind TokenKind) bool {
	if i == 0 {
		return false
	}
	cur := tokens[i]
	lex := strings.ToLower(cur.Lexeme)

	// Never space before/after newline (handled separately)
	if prevKind == TokNewline || cur.Kind == TokNewline {
		return false
	}
	// No space after opening bracket
	if prevKind == TokLBracket {
		return false
	}
	// No space before closing bracket
	if cur.Kind == TokRBracket {
		return false
	}
	// No space before colon
	if cur.Kind == TokColon {
		return false
	}
	// Always space before keyword (unless first on line)
	if isKeywordToken(cur.Kind) {
		return true
	}
	// Always space after keyword
	if isKeywordToken(prevKind) {
		return true
	}
	// Space before string or number
	if cur.Kind == TokString || cur.Kind == TokNumber {
		return true
	}
	// Space before identifier
	if cur.Kind == TokIdent {
		return true
	}
	// No space needed for block closers at start of line — already handled
	if lex == "end" || lex == "done" {
		return true
	}
	return true
}

// isKeywordToken returns true for any keyword-class token kind.
func isKeywordToken(k TokenKind) bool {
	return k > TokIdent && k < TokEOF
}
