// Package esql – lexer.go
// Hand-written lexer that converts a raw English-SQL source string into a
// flat stream of Tokens. Uses only the Go standard library.
package esql

import (
	"fmt"
	"strings"
	"unicode"
)

// -----------------------------------------------------------------------
// Token kinds
// -----------------------------------------------------------------------

// TokenKind identifies every possible terminal in the English-SQL grammar.
type TokenKind int

const (
	// Literals
	TokString TokenKind = iota // "hello"
	TokNumber                  // 42 | 3.14
	TokIdent                   // bare word that is not a keyword

	// File / directory operations
	TokCopy
	TokMove
	TokDelete
	TokList
	TokCreate
	TokDirectory
	TokWrite
	TokAppend
	TokCompress
	TokFetch

	// Query keywords
	TokShow
	TokAll
	TokRows
	TokFrom
	TokWhere
	TokFiles
	TokIn
	TokInto
	TokTop
	TokSorted
	TokBy
	TokAscending
	TokDescending
	TokCount
	TokGroup
	TokJoin
	TokWith
	TokOn

	// Logic / comparison
	TokAnd
	TokOr
	TokIs
	TokNot
	TokGreater
	TokLess
	TokThan
	TokEqual

	// Arithmetic operators
	TokPlus       // "plus"
	TokMinus      // "minus"
	TokTimes      // "times"  (also used in "repeat N times")
	TokDivided    // "divided"
	TokMultiplied // "multiplied"
	TokModulo     // "modulo"

	// Variable / assignment
	TokSet
	TokAs
	TokNumber_ // "number" (type keyword – distinct from TokNumber literal)
	TokText    // "text"   (type keyword)

	// Control flow
	TokIf
	TokThen
	TokElse
	TokEnd
	TokRepeat
	TokFor
	TokEach

	// Functions / procedures
	TokDefine
	TokTask
	TokRun
	TokCall
	TokReturns
	TokPrepare
	TokExecute

	// Misc keywords
	TokTo
	TokPrint
	TokWhen
	TokDo
	TokImport
	TokDebug
	TokOff
	TokParallel
	TokBegin
	TokTrue
	TokFalse

	// General-purpose language extensions
	TokReturn       // "return"
	TokBool_        // "bool" (type keyword)
	TokList_        // "list" (type keyword)
	TokMap_         // "map"  (type keyword)
	TokPush         // "push"
	TokPop          // "pop"
	TokAt           // "at"
	TokLength       // "length"
	TokTry          // "try"
	TokCatch        // "catch"
	TokThrow        // "throw"
	TokNew          // "new"
	TokContains     // "contains"
	TokRemove       // "remove"
	TokOf           // "of"
	TokOnto         // "onto"
	TokKey          // "key"
	TokIndex        // "index"
	TokUpper        // "upper"
	TokLower        // "lower"
	TokConcat       // "concat"
	TokSubstr       // "substr"
	TokSplit        // "split"
	TokHas          // "has"
	TokItem         // "item"  (used in list indexing)
	TokError        // "error" (catch variable marker)
	TokInt_         // "int"   (integer type keyword)
	TokFloat_       // "float" (float type keyword)
	TokGet          // "get"   (get item/key)
	TokAllow        // "allow" (capability declaration)
	TokConcurrently // "concurrently"
	TokDone         // "done"
	TokSeconds      // "seconds"
	TokSchema       // "schema"
	TokExpects      // "expects"
	TokModule       // "module"
	TokVersion      // "version"
	TokLBracket     // "["
	TokRBracket     // "]"
	TokColon        // ":"

	// --- Feature v2 tokens ---
	TokWhile        // "while"
	TokRead         // "read"
	TokAsk          // "ask"
	TokEnv          // "env"
	TokFile         // "file" (singular, for "read file …")
	TokLine         // "line" (for "read line …")
	TokMatch        // "match"
	TokCurrent      // "current" (current date/time)
	TokPost         // "post"  (HTTP POST)
	TokConstant     // "constant" (define constant …)
	TokRow          // "row" (for-each-row in csv)
	TokMatches      // "matches" (regex test condition)
	TokPattern      // "pattern"
	TokAssert       // "assert"
	TokLog          // "log"
	TokInfo         // "info"  (log level)
	TokWarn         // "warn"  (log level)
	TokSleep        // "sleep"
	TokMilliseconds // "milliseconds"
	TokTimestamp    // "timestamp"
	TokRound        // "round" (math)
	TokSqrt         // "sqrt"  (math)
	TokAbs          // "abs"   (math)
	TokMin          // "min"   (math)
	TokMax          // "max"   (math)
	TokPower        // "power" (math, power of x and y)
	TokTest         // "test"  (test block)

	// Structural
	TokNewline
	TokEOF
)

var tokenNames = map[TokenKind]string{
	TokString: "STRING", TokNumber: "NUMBER", TokIdent: "IDENT",
	TokCopy: "COPY", TokMove: "MOVE", TokDelete: "DELETE",
	TokList: "LIST", TokCreate: "CREATE", TokDirectory: "DIRECTORY",
	TokWrite: "WRITE", TokAppend: "APPEND", TokCompress: "COMPRESS", TokFetch: "FETCH",
	TokShow: "SHOW", TokAll: "ALL", TokRows: "ROWS",
	TokFrom: "FROM", TokWhere: "WHERE", TokFiles: "FILES", TokIn: "IN",
	TokInto: "INTO", TokTop: "TOP", TokSorted: "SORTED", TokBy: "BY",
	TokAscending: "ASCENDING", TokDescending: "DESCENDING",
	TokCount: "COUNT", TokGroup: "GROUP", TokJoin: "JOIN",
	TokWith: "WITH", TokOn: "ON",
	TokAnd: "AND", TokOr: "OR", TokIs: "IS", TokNot: "NOT",
	TokGreater: "GREATER", TokLess: "LESS", TokThan: "THAN", TokEqual: "EQUAL",
	TokPlus: "PLUS", TokMinus: "MINUS", TokTimes: "TIMES",
	TokDivided: "DIVIDED", TokMultiplied: "MULTIPLIED", TokModulo: "MODULO",
	TokSet: "SET", TokAs: "AS", TokNumber_: "NUMBER_TYPE", TokText: "TEXT",
	TokIf: "IF", TokThen: "THEN", TokElse: "ELSE", TokEnd: "END",
	TokRepeat: "REPEAT", TokFor: "FOR", TokEach: "EACH",
	TokDefine: "DEFINE", TokTask: "TASK", TokRun: "RUN",
	TokCall: "CALL", TokReturns: "RETURNS",
	TokPrepare: "PREPARE", TokExecute: "EXECUTE",
	TokTo: "TO", TokPrint: "PRINT", TokWhen: "WHEN", TokDo: "DO",
	TokImport: "IMPORT", TokDebug: "DEBUG", TokOff: "OFF",
	TokParallel: "PARALLEL", TokBegin: "BEGIN",
	TokTrue: "TRUE", TokFalse: "FALSE",
	TokReturn: "RETURN", TokBool_: "BOOL_TYPE", TokList_: "LIST_TYPE", TokMap_: "MAP_TYPE",
	TokPush: "PUSH", TokPop: "POP", TokAt: "AT", TokLength: "LENGTH",
	TokTry: "TRY", TokCatch: "CATCH", TokThrow: "THROW",
	TokNew: "NEW", TokContains: "CONTAINS", TokRemove: "REMOVE",
	TokOf: "OF", TokOnto: "ONTO", TokKey: "KEY",
	TokIndex: "INDEX", TokUpper: "UPPER", TokLower: "LOWER",
	TokConcat: "CONCAT", TokSubstr: "SUBSTR", TokSplit: "SPLIT",
	TokHas: "HAS", TokItem: "ITEM", TokError: "ERROR",
	TokInt_: "INT_TYPE", TokFloat_: "FLOAT_TYPE",
	TokGet:     "GET",
	TokAllow:   "ALLOW",
	TokNewline: "NEWLINE", TokEOF: "EOF",
	TokLBracket: "[", TokRBracket: "]", TokColon: ":",
	// Feature v2
	TokWhile: "WHILE", TokRead: "READ", TokAsk: "ASK",
	TokEnv: "ENV", TokFile: "FILE", TokLine: "LINE",
	TokMatch: "MATCH", TokCurrent: "CURRENT",
	TokPost: "POST", TokConstant: "CONSTANT",
	TokRow: "ROW", TokMatches: "MATCHES", TokPattern: "PATTERN",
	TokAssert: "ASSERT", TokLog: "LOG",
	TokInfo: "INFO", TokWarn: "WARN",
	TokSleep: "SLEEP", TokMilliseconds: "MILLISECONDS",
	TokTimestamp: "TIMESTAMP",
	TokRound:     "ROUND", TokSqrt: "SQRT", TokAbs: "ABS",
	TokMin: "MIN", TokMax: "MAX", TokPower: "POWER",
	TokTest: "TEST",
}

// String returns a human-readable name for the token kind.
func (k TokenKind) String() string {
	if s, ok := tokenNames[k]; ok {
		return s
	}
	return fmt.Sprintf("TOK(%d)", int(k))
}

// keywords maps lowercase word → TokenKind for every reserved word.
var keywords = map[string]TokenKind{
	// file ops
	"copy": TokCopy, "move": TokMove, "delete": TokDelete,
	"list": TokList, "create": TokCreate, "directory": TokDirectory,
	"write": TokWrite, "append": TokAppend, "compress": TokCompress, "fetch": TokFetch,
	// query
	"show": TokShow, "all": TokAll, "rows": TokRows,
	"from": TokFrom, "where": TokWhere, "files": TokFiles, "in": TokIn,
	"into": TokInto, "top": TokTop, "sorted": TokSorted, "by": TokBy,
	"ascending": TokAscending, "descending": TokDescending,
	"count": TokCount, "group": TokGroup, "join": TokJoin,
	"with": TokWith, "on": TokOn,
	// logic
	"and": TokAnd, "or": TokOr, "is": TokIs, "not": TokNot,
	"greater": TokGreater, "less": TokLess, "than": TokThan, "equal": TokEqual,
	// arithmetic
	"plus": TokPlus, "minus": TokMinus, "times": TokTimes,
	"divided": TokDivided, "multiplied": TokMultiplied, "modulo": TokModulo,
	// variables
	"set": TokSet, "as": TokAs, "number": TokNumber_, "text": TokText,
	// control flow
	"if": TokIf, "then": TokThen, "else": TokElse, "end": TokEnd,
	"repeat": TokRepeat, "for": TokFor, "each": TokEach,
	// functions
	"define": TokDefine, "task": TokTask, "run": TokRun,
	"call": TokCall, "returns": TokReturns,
	"prepare": TokPrepare, "execute": TokExecute,
	// misc
	"to": TokTo, "print": TokPrint, "when": TokWhen, "do": TokDo,
	"import": TokImport, "debug": TokDebug, "off": TokOff,
	"parallel": TokParallel, "begin": TokBegin,
	"true": TokTrue, "false": TokFalse,
	// general-purpose extensions
	"return":       TokReturn,
	"bool":         TokBool_,
	"map":          TokMap_,
	"push":         TokPush,
	"pop":          TokPop,
	"at":           TokAt,
	"length":       TokLength,
	"try":          TokTry,
	"catch":        TokCatch,
	"throw":        TokThrow,
	"new":          TokNew,
	"contains":     TokContains,
	"remove":       TokRemove,
	"of":           TokOf,
	"onto":         TokOnto,
	"key":          TokKey,
	"index":        TokIndex,
	"upper":        TokUpper,
	"lower":        TokLower,
	"concat":       TokConcat,
	"substr":       TokSubstr,
	"split":        TokSplit,
	"has":          TokHas,
	"item":         TokItem,
	"error":        TokError,
	"int":          TokInt_,
	"float":        TokFloat_,
	"get":          TokGet,
	"allow":        TokAllow,
	"concurrently": TokConcurrently,
	"done":         TokDone,
	"seconds":      TokSeconds,
	"schema":       TokSchema,
	"expects":      TokExpects,
	"module":       TokModule,
	"version":      TokVersion,
	// Feature v2
	"while":        TokWhile,
	"read":         TokRead,
	"ask":          TokAsk,
	"env":          TokEnv,
	"file":         TokFile,
	"line":         TokLine,
	"match":        TokMatch,
	"current":      TokCurrent,
	"post":         TokPost,
	"constant":     TokConstant,
	"row":          TokRow,
	"matches":      TokMatches,
	"pattern":      TokPattern,
	"assert":       TokAssert,
	"log":          TokLog,
	"info":         TokInfo,
	"warn":         TokWarn,
	"sleep":        TokSleep,
	"milliseconds": TokMilliseconds,
	"timestamp":    TokTimestamp,
	"round":        TokRound,
	"sqrt":         TokSqrt,
	"abs":          TokAbs,
	"min":          TokMin,
	"max":          TokMax,
	"power":        TokPower,
	"test":         TokTest,
}

// -----------------------------------------------------------------------
// Token
// -----------------------------------------------------------------------

// Token carries the token kind, its literal text, and its source position.
type Token struct {
	Kind   TokenKind
	Lexeme string
	Line   int
	Col    int
}

// String formats a Token for debug output.
func (t Token) String() string {
	return fmt.Sprintf("[%s %q L%d:C%d]", t.Kind, t.Lexeme, t.Line, t.Col)
}

// -----------------------------------------------------------------------
// Lexer
// -----------------------------------------------------------------------

// Lexer holds the complete source text and the current scan position.
type Lexer struct {
	src  []rune
	pos  int
	line int
	col  int
}

// NewLexer creates a Lexer from the given source string.
func NewLexer(source string) *Lexer {
	return &Lexer{src: []rune(source), pos: 0, line: 1, col: 1}
}

// peek returns the rune at the current position without advancing.
func (l *Lexer) peek() rune {
	if l.pos >= len(l.src) {
		return 0
	}
	return l.src[l.pos]
}

// advance consumes one rune and updates line/col tracking.
func (l *Lexer) advance() rune {
	r := l.src[l.pos]
	l.pos++
	if r == '\n' {
		l.line++
		l.col = 1
	} else {
		l.col++
	}
	return r
}

// skipWhitespace skips spaces and tabs (but NOT newlines, which are tokens).
func (l *Lexer) skipWhitespace() {
	for l.pos < len(l.src) {
		r := l.peek()
		if r == ' ' || r == '\t' || r == '\r' {
			l.advance()
		} else {
			break
		}
	}
}

// skipComment discards from '#' to end of line.
func (l *Lexer) skipComment() {
	for l.pos < len(l.src) && l.peek() != '\n' {
		l.advance()
	}
}

// scanString reads a double-quoted string literal.
// Supports \" and \\ escape sequences.
func (l *Lexer) scanString(startLine, startCol int) (Token, error) {
	l.advance() // consume opening "
	var sb strings.Builder
	for {
		if l.pos >= len(l.src) {
			return Token{}, fmt.Errorf("unterminated string at L%d:C%d", startLine, startCol)
		}
		r := l.advance()
		if r == '"' {
			break
		}
		if r == '\\' {
			if l.pos >= len(l.src) {
				return Token{}, fmt.Errorf("unexpected EOF in string escape at L%d:C%d", startLine, startCol)
			}
			esc := l.advance()
			switch esc {
			case '"':
				sb.WriteRune('"')
			case '\\':
				sb.WriteRune('\\')
			case 'n':
				sb.WriteRune('\n')
			case 't':
				sb.WriteRune('\t')
			default:
				sb.WriteRune('\\')
				sb.WriteRune(esc)
			}
		} else {
			sb.WriteRune(r)
		}
	}
	return Token{Kind: TokString, Lexeme: sb.String(), Line: startLine, Col: startCol}, nil
}

// scanNumber reads an integer or decimal literal.
func (l *Lexer) scanNumber(startLine, startCol int) Token {
	var sb strings.Builder
	for l.pos < len(l.src) && (unicode.IsDigit(l.peek()) || l.peek() == '.') {
		sb.WriteRune(l.advance())
	}
	return Token{Kind: TokNumber, Lexeme: sb.String(), Line: startLine, Col: startCol}
}

// scanWord reads an identifier or keyword.
func (l *Lexer) scanWord(startLine, startCol int) Token {
	var sb strings.Builder
	for l.pos < len(l.src) && (unicode.IsLetter(l.peek()) || unicode.IsDigit(l.peek()) || l.peek() == '_') {
		sb.WriteRune(l.advance())
	}
	word := sb.String()
	lower := strings.ToLower(word)
	if kind, ok := keywords[lower]; ok {
		return Token{Kind: kind, Lexeme: lower, Line: startLine, Col: startCol}
	}
	return Token{Kind: TokIdent, Lexeme: word, Line: startLine, Col: startCol}
}

// NextToken returns the next Token from the source stream.
// Callers should continue until TokEOF is returned.
func (l *Lexer) NextToken() (Token, error) {
	l.skipWhitespace()

	if l.pos >= len(l.src) {
		return Token{Kind: TokEOF, Lexeme: "", Line: l.line, Col: l.col}, nil
	}

	startLine, startCol := l.line, l.col
	r := l.peek()

	switch {
	case r == '#':
		l.skipComment()
		return l.NextToken() // tail-recurse past the comment

	case r == '\n':
		l.advance()
		return Token{Kind: TokNewline, Lexeme: "\n", Line: startLine, Col: startCol}, nil

	case r == '"':
		return l.scanString(startLine, startCol)

	case unicode.IsDigit(r):
		return l.scanNumber(startLine, startCol), nil

	case unicode.IsLetter(r) || r == '_':
		return l.scanWord(startLine, startCol), nil

	case r == '[':
		l.advance()
		return Token{Kind: TokLBracket, Lexeme: "[", Line: startLine, Col: startCol}, nil

	case r == ']':
		l.advance()
		return Token{Kind: TokRBracket, Lexeme: "]", Line: startLine, Col: startCol}, nil

	case r == ':':
		l.advance()
		return Token{Kind: TokColon, Lexeme: ":", Line: startLine, Col: startCol}, nil

	default:
		l.advance()
		return Token{}, fmt.Errorf("unexpected character %q at L%d:C%d", r, startLine, startCol)
	}
}

// Tokenize lexes the entire source and returns all tokens including TokEOF.
// Returns an error on the first lexical problem encountered.
func (l *Lexer) Tokenize() ([]Token, error) {
	var tokens []Token
	for {
		tok, err := l.NextToken()
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, tok)
		if tok.Kind == TokEOF {
			break
		}
	}
	return tokens, nil
}

// maxSourceBytes is the maximum accepted source size (10 MiB).
// Files larger than this are rejected immediately to prevent DoS via memory
// exhaustion in the lexer or parser.
const maxSourceBytes = 10 * 1024 * 1024

// TokenizeSource is a convenience wrapper: NewLexer(src).Tokenize().
// TokenizeSource lexes src into a Token slice.
// A leading shebang line ("#!/...") is silently stripped so that .esql
// scripts can be made directly executable on Unix with #!/usr/bin/env english-sql.
func TokenizeSource(src string) ([]Token, error) {
	if len(src) > maxSourceBytes {
		return nil, fmt.Errorf("source too large: %d bytes (limit %d)", len(src), maxSourceBytes)
	}
	if strings.HasPrefix(src, "#!") {
		if nl := strings.IndexByte(src, '\n'); nl >= 0 {
			src = src[nl+1:]
		} else {
			src = ""
		}
	}
	return NewLexer(src).Tokenize()
}
