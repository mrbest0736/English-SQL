// Package esql – parser.go
// Recursive-descent parser that converts a flat Token stream into an
// Abstract Syntax Tree (AST). Uses only the Go standard library.
package esql

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// -----------------------------------------------------------------------
// AST node types
// -----------------------------------------------------------------------

// NodeKind enumerates every AST node variant.
type NodeKind int

const (
	NodeProgram    NodeKind = iota // root; Children = statements
	NodeCopy                       // copy src to dst
	NodeMove                       // move src to dst
	NodeDelete                     // delete path
	NodeList                       // list files in dir
	NodeShow                       // show [top N] all rows from file [where cond] [sorted by field asc/desc]
	NodePrint                      // print expr
	NodeCreateDir                  // create directory "path"
	NodeWhen                       // when "event" do stmt
	NodeCondition                  // AND/OR chain of simple_conds
	NodeSimpleCond                 // ident comparator expr
	NodeExpr                       // leaf value (string / number / ident / arithmetic)
	NodeSetVar                     // set name [as type] to expr
	NodeIfElse                     // if cond then stmts [else stmts] end
	NodeRepeat                     // repeat N times do stmts end
	NodeForEach                    // for each file in "dir/" do stmts end
	NodeDefineTask                 // define task "name" [returns type] as stmts end
	NodeRunTask                    // run task "name" [with arg1, arg2]
	NodeWrite                      // write expr to "file"
	NodeAppend                     // append expr to "file"
	NodeCount                      // count rows from "file" [where cond]
	NodeGroupBy                    // group rows from "file" by field
	NodeJoin                       // join "a.csv" with "b.csv" on field [into "out.csv"]
	NodeFetch                      // fetch "url" into "file"
	NodeCompress                   // compress "src" into "archive"
	NodeImport                     // import "other.esql"
	NodeDebug                      // debug on | debug off
	NodeParallel                   // parallel do stmt and stmt ... end
	NodeCall                       // call module.function(args...)
	NodeArith                      // arithmetic: left op right
	NodeBlock                      // sequence of statements (used inside if/repeat/etc.)
	NodePrepare                    // prepare "name" as: stmts end
	NodeExecute                    // execute "name"

	// ---- General-purpose language extensions ----
	NodeReturn       // return expr (inside a task)
	NodeListNew      // new list       → esql_list_t *
	NodeListAppend   // push X onto var
	NodeListGet      // get item N from var  → expr
	NodeListLen      // length of var        → expr
	NodeListPop      // pop from var
	NodeMapNew       // new map        → esql_map_t *
	NodeMapGet       // get key K from var   → expr
	NodeMapSet       // set key K in var to val
	NodeMapHas       // has key K in var     → condition
	NodeMapDel       // remove key K from var
	NodeTryCatch     // try block catch errvar block end
	NodeThrow        // throw expr
	NodeStringOp     // string operation; SVal = op name ("length","upper","lower","concat","substr","contains","replace")
	NodeCastExpr     // cast expr as type; SVal = target type
	NodeCallExpr     // call-in-expression; like NodeCall but yields a value
	NodeAllow        // allow cap1 and cap2 ...; SVal = comma-separated capability names
	NodeConcurrently // concurrently [with timeout N seconds] ... done
	NodeSchema       // schema "file.csv" expects col:type ...
	NodeModule       // module "name" [version "x.y.z"] — module declaration

	// --- Feature v2 nodes ---
	NodeWhileLoop  // while cond do block end
	NodeMathOp     // math built-in: SVal=op, Children=[arg] or [arg1, arg2]
	NodeReadFile   // read file "path" into var
	NodeReadLine   // read line from "path" into var
	NodeReadEnv    // read env "VAR" into var
	NodeAskInput   // ask "prompt" into var
	NodeMatchStmt  // match var when "val" then block... [else block] end
	NodeDateTime   // current date|time|timestamp → SVal = "date"|"time"|"timestamp"
	NodeHttpReq    // post/put "url" [with body "..."] into var; SVal=method
	NodeConstant   // define constant NAME as type to val; SVal=name, TypeHint=type
	NodeForEachRow // for each row in "file.csv" do ... end
	NodeRegexTest  // condition: varname matches pattern "regex"; SVal=varname, SVal2=pattern
	NodeAssert     // assert condition [with message "msg"]
	NodeLog        // log level "msg"; SVal=level
	NodeSleep      // sleep N seconds|milliseconds; NVal=ms
	NodeTest       // test "name" do...end (test block)
)

var nodeKindNames = [...]string{
	"Program", "Copy", "Move", "Delete", "List", "Show",
	"Print", "CreateDir", "When", "Condition", "SimpleCond", "Expr",
	"SetVar", "IfElse", "Repeat", "ForEach", "DefineTask", "RunTask",
	"Write", "Append", "Count", "GroupBy", "Join", "Fetch",
	"Compress", "Import", "Debug", "Parallel", "Call", "Arith", "Block",
	"Prepare", "Execute",
	// general-purpose
	"Return",
	"ListNew", "ListAppend", "ListGet", "ListLen", "ListPop",
	"MapNew", "MapGet", "MapSet", "MapHas", "MapDel",
	"TryCatch", "Throw",
	"StringOp", "CastExpr", "CallExpr",
	"Allow",
	"Concurrently",
	"Schema",
	"Module",
	// Feature v2
	"WhileLoop", "MathOp",
	"ReadFile", "ReadLine", "ReadEnv", "AskInput",
	"MatchStmt",
	"DateTime",
	"HttpReq",
	"Constant",
	"ForEachRow",
	"RegexTest",
	"Assert", "Log", "Sleep",
	"Test",
}

func (k NodeKind) String() string {
	if int(k) < len(nodeKindNames) {
		return nodeKindNames[k]
	}
	return fmt.Sprintf("Node(%d)", int(k))
}

// Comparator identifies the comparison operator in a simple condition.
type Comparator int

const (
	CmpGreaterThan Comparator = iota
	CmpLessThan
	CmpEqualTo
	CmpNotEqualTo
	CmpIs
)

// ArithOp identifies arithmetic operators.
type ArithOp int

const (
	ArithAdd ArithOp = iota
	ArithSub
	ArithMul
	ArithDiv
	ArithMod
)

// SortDir is the sort direction for ORDER BY.
type SortDir int

const (
	SortAsc SortDir = iota
	SortDesc
)

// ParamDef describes one parameter slot in a task definition.
type ParamDef struct {
	Name     string // parameter name (identifier)
	TypeHint string // "number", "text", "bool", "list", "map", "int", "float"
}

// Node is the universal AST node used for every construct.
type Node struct {
	Kind      NodeKind
	SVal      string     // string payload: path, message, field name, var name, event, etc.
	SVal2     string     // second string: destination path, else-branch label, etc.
	NVal      float64    // numeric payload (number literals, repeat count, top-N)
	Cmp       Comparator // for NodeSimpleCond
	Op        string     // for NodeCondition: "and"/"or"/"not"; NodeArith: operator text
	AriOp     ArithOp    // for NodeArith
	SortDir   SortDir    // for NodeShow with ORDER BY
	SortBy    string     // for NodeShow: field to sort by
	Limit     int        // for NodeShow: top-N limit (0 = all)
	DebugOn   bool       // for NodeDebug
	TypeHint  string     // for NodeSetVar: "number" / "text" / "bool" / "list" / "map" / "int" / "float"
	Params    []ParamDef // for NodeDefineTask: parameter definitions
	GParams   []string   // for NodeDefineTask: generic type parameter names e.g. ["T","U"]
	GTypeArgs []string   // for NodeRunTask: concrete type arguments e.g. ["number","text"]
	Returns   string     // for NodeDefineTask: return-type hint
	Children  []*Node
	Line      int
	Col       int
}

// -----------------------------------------------------------------------
// Parser
// -----------------------------------------------------------------------

// Parser holds the token stream and the current read position.
// maxNestDepth caps nested blocks (if/repeat/for-each/try) to prevent
// stack exhaustion via pathological deeply-nested programs.
const maxNestDepth = 200

type Parser struct {
	tokens []Token
	pos    int
	// importDir is the directory of the current source file, used to resolve imports.
	importDir string
	// collectedErrs accumulates non-fatal parse errors when running in recovery mode.
	collectedErrs []error
	// depth tracks the current block nesting level; capped at maxNestDepth.
	depth int
}

// NewParser creates a Parser from a slice of tokens.
func NewParser(tokens []Token) *Parser {
	return &Parser{tokens: tokens, pos: 0}
}

// NewParserWithDir creates a Parser and sets the base directory for imports.
func NewParserWithDir(tokens []Token, dir string) *Parser {
	return &Parser{tokens: tokens, pos: 0, importDir: dir}
}

// ---- low-level helpers -------------------------------------------------

// skipNewlines discards consecutive NEWLINE tokens.
func (p *Parser) skipNewlines() {
	for p.pos < len(p.tokens) && p.tokens[p.pos].Kind == TokNewline {
		p.pos++
	}
}

// peek returns the current token, skipping newlines.
func (p *Parser) peek() Token {
	i := p.pos
	for i < len(p.tokens) && p.tokens[i].Kind == TokNewline {
		i++
	}
	if i >= len(p.tokens) {
		return Token{Kind: TokEOF}
	}
	return p.tokens[i]
}

// peekAt skips k newlines-skipped tokens ahead.
func (p *Parser) peekAt(k int) Token {
	i := p.pos
	seen := 0
	for i < len(p.tokens) {
		if p.tokens[i].Kind != TokNewline {
			if seen == k {
				return p.tokens[i]
			}
			seen++
		}
		i++
	}
	return Token{Kind: TokEOF}
}

// advance consumes the current token (raw, including newlines).
func (p *Parser) advance() Token {
	tok := p.tokens[p.pos]
	p.pos++
	return tok
}

// consumeNonNewline advances past the next non-newline token.
func (p *Parser) consumeNonNewline() Token {
	p.skipNewlines()
	return p.advance()
}

// expect consumes a token of the required kind (skipping newlines) or errors.
func (p *Parser) expect(kind TokenKind) (Token, error) {
	tok := p.peek()
	if tok.Kind != kind {
		return Token{}, fmt.Errorf("L%d:C%d: expected %s but got %s %q",
			tok.Line, tok.Col, kind, tok.Kind, tok.Lexeme)
	}
	return p.consumeNonNewline(), nil
}

// skipNewlinesAndPeek is an alias for clarity in some places.
func (p *Parser) skipNewlinesAndPeek() Token { return p.peek() }

// -----------------------------------------------------------------------
// Expression parsers
// -----------------------------------------------------------------------

// parseAtomExpr parses a single value: STRING | NUMBER | IDENT | true | false
// | new list | new map | length of VAR | get item N from VAR | get key K from VAR
// | string upper/lower/concat/substr/length of ... | call-expr
func (p *Parser) parseAtomExpr() (*Node, error) {
	tok := p.peek()
	switch tok.Kind {
	case TokString, TokIdent:
		p.consumeNonNewline()
		return &Node{Kind: NodeExpr, SVal: tok.Lexeme, Line: tok.Line, Col: tok.Col}, nil
	case TokNumber:
		p.consumeNonNewline()
		v, err := strconv.ParseFloat(tok.Lexeme, 64)
		if err != nil {
			return nil, fmt.Errorf("L%d:C%d: bad number %q: %w", tok.Line, tok.Col, tok.Lexeme, err)
		}
		return &Node{Kind: NodeExpr, SVal: tok.Lexeme, NVal: v, Line: tok.Line, Col: tok.Col}, nil
	case TokTrue:
		p.consumeNonNewline()
		return &Node{Kind: NodeExpr, SVal: "1", NVal: 1, Line: tok.Line, Col: tok.Col}, nil
	case TokFalse:
		p.consumeNonNewline()
		return &Node{Kind: NodeExpr, SVal: "0", NVal: 0, Line: tok.Line, Col: tok.Col}, nil

	// new list / new map
	case TokNew:
		p.consumeNonNewline()
		next := p.peek()
		switch next.Kind {
		case TokList, TokList_:
			p.consumeNonNewline()
			return &Node{Kind: NodeListNew, Line: tok.Line, Col: tok.Col}, nil
		case TokMap_:
			p.consumeNonNewline()
			return &Node{Kind: NodeMapNew, Line: tok.Line, Col: tok.Col}, nil
		default:
			return nil, fmt.Errorf("L%d:C%d: expected 'list' or 'map' after 'new', got %s",
				next.Line, next.Col, next.Kind)
		}

	// length of VAR
	case TokLength:
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		varTok, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeListLen, Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, varTok)
		return n, nil

	// string upper|lower|length|concat|substr|contains|replace of ...
	case TokUpper:
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		arg, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeStringOp, SVal: "upper", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, arg)
		return n, nil
	case TokLower:
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		arg, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeStringOp, SVal: "lower", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, arg)
		return n, nil
	case TokConcat:
		// concat of A and B
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		a, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokAnd); err != nil {
			return nil, err
		}
		b, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeStringOp, SVal: "concat", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, a, b)
		return n, nil
	case TokSubstr:
		// substr of VAR from N length M
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		src, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokFrom); err != nil {
			return nil, err
		}
		start, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokLength); err != nil {
			return nil, err
		}
		len2, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeStringOp, SVal: "substr", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, src, start, len2)
		return n, nil
	case TokContains:
		// contains of VAR :: needle (or: contains of VAR and needle)
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		src, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokAnd); err != nil {
			return nil, err
		}
		needle, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeStringOp, SVal: "contains", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, src, needle)
		return n, nil
	case TokSplit:
		// split of VAR by SEP  →  returns a new list
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		src, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokBy); err != nil {
			return nil, err
		}
		sep, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeStringOp, SVal: "split", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, src, sep)
		return n, nil

	// get item N from VAR
	case TokAt:
		// at N of VAR  (alternative short syntax)
		p.consumeNonNewline()
		idx, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		varExpr, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeListGet, Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, varExpr, idx)
		return n, nil

	// get item / get key handled in parseStatement via leading TokGet
	case TokGet:
		p.consumeNonNewline()
		next := p.peek()
		switch next.Kind {
		case TokItem, TokIndex:
			p.consumeNonNewline()
			idx, err := p.parseArithExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.expect(TokFrom); err != nil {
				return nil, err
			}
			varExpr, err := p.parseAtomExpr()
			if err != nil {
				return nil, err
			}
			n := &Node{Kind: NodeListGet, SVal: varExpr.SVal, Line: tok.Line, Col: tok.Col}
			n.Children = append(n.Children, idx)
			return n, nil
		case TokKey:
			p.consumeNonNewline()
			keyExpr, err := p.parseAtomExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.expect(TokFrom); err != nil {
				return nil, err
			}
			varExpr, err := p.parseAtomExpr()
			if err != nil {
				return nil, err
			}
			n := &Node{Kind: NodeMapGet, SVal: varExpr.SVal, Line: tok.Line, Col: tok.Col}
			n.Children = append(n.Children, keyExpr)
			return n, nil
		default:
			return nil, fmt.Errorf("L%d:C%d: expected 'item' or 'key' after 'get', got %s",
				next.Line, next.Col, next.Kind)
		}

	// ---- Math built-in functions: round/sqrt/abs/floor/ceil/min/max/power of … ----
	case TokRound:
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		arg, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeMathOp, SVal: "round", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, arg)
		return n, nil
	case TokSqrt:
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		arg, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeMathOp, SVal: "sqrt", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, arg)
		return n, nil
	case TokAbs:
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		arg, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeMathOp, SVal: "abs", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, arg)
		return n, nil
	case TokMin:
		// min of A and B
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		a, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokAnd); err != nil {
			return nil, err
		}
		b, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeMathOp, SVal: "min", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, a, b)
		return n, nil
	case TokMax:
		// max of A and B
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		a, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokAnd); err != nil {
			return nil, err
		}
		b, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeMathOp, SVal: "max", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, a, b)
		return n, nil
	case TokPower:
		// power of A and B
		p.consumeNonNewline()
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		a, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokAnd); err != nil {
			return nil, err
		}
		b, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeMathOp, SVal: "power", Line: tok.Line, Col: tok.Col}
		n.Children = append(n.Children, a, b)
		return n, nil

	// ---- Date/time atoms: current date | current time | current timestamp ----
	case TokCurrent:
		p.consumeNonNewline()
		next2 := p.peek()
		var dtOp string
		switch next2.Kind {
		case TokTimestamp:
			dtOp = "timestamp"
			p.consumeNonNewline()
		default:
			// Check lexeme for "date" (TokFile is not right; "date" is TokIdent if not added)
			// We added TokTimestamp but not TokDate. "date" is TokFile? No.
			// Actually in our keywords: we didn't add "date" as a token.
			// "date" is TokIdent with lexeme "date"; "time" is NOT in keywords (wait TokLine could conflict)
			// Let's handle by lexeme:
			if next2.Kind == TokIdent && next2.Lexeme == "date" {
				dtOp = "date"
				p.consumeNonNewline()
			} else if next2.Kind == TokIdent && next2.Lexeme == "time" {
				dtOp = "time"
				p.consumeNonNewline()
			} else {
				dtOp = "date" // default
			}
		}
		return &Node{Kind: NodeDateTime, SVal: dtOp, Line: tok.Line, Col: tok.Col}, nil

	default:
		return nil, fmt.Errorf("L%d:C%d: expected value (string/number/identifier), got %s %q",
			tok.Line, tok.Col, tok.Kind, tok.Lexeme)
	}
}

// parseArithExpr parses an arithmetic expression (left-associative chain).
// atom { (plus|minus|times|divided by|multiplied by|modulo) atom }
func (p *Parser) parseArithExpr() (*Node, error) {
	left, err := p.parseAtomExpr()
	if err != nil {
		return nil, err
	}
	for {
		tok := p.peek()
		var op ArithOp
		var opStr string
		switch tok.Kind {
		case TokPlus:
			op, opStr = ArithAdd, "+"
			p.consumeNonNewline()
		case TokMinus:
			op, opStr = ArithSub, "-"
			p.consumeNonNewline()
		case TokTimes:
			op, opStr = ArithMul, "*"
			p.consumeNonNewline()
		case TokMultiplied:
			// "multiplied by"
			p.consumeNonNewline()
			if _, err2 := p.expect(TokBy); err2 != nil {
				return nil, err2
			}
			op, opStr = ArithMul, "*"
		case TokDivided:
			// "divided by"
			p.consumeNonNewline()
			if _, err2 := p.expect(TokBy); err2 != nil {
				return nil, err2
			}
			op, opStr = ArithDiv, "/"
		case TokModulo:
			op, opStr = ArithMod, "%"
			p.consumeNonNewline()
		default:
			return left, nil
		}
		right, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		node := &Node{Kind: NodeArith, AriOp: op, Op: opStr, Line: tok.Line, Col: tok.Col}
		node.Children = append(node.Children, left, right)
		left = node
	}
}

// parseStringExpr parses a string-valued expression (path or identifier).
func (p *Parser) parseStringExpr() (*Node, error) {
	tok := p.peek()
	if tok.Kind != TokString && tok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected string or identifier, got %s %q",
			tok.Line, tok.Col, tok.Kind, tok.Lexeme)
	}
	p.consumeNonNewline()
	return &Node{Kind: NodeExpr, SVal: tok.Lexeme, Line: tok.Line, Col: tok.Col}, nil
}

// -----------------------------------------------------------------------
// Condition parser
// -----------------------------------------------------------------------

func (p *Parser) parseComparator() (Comparator, error) {
	tok := p.peek()
	if tok.Kind != TokIs {
		return 0, fmt.Errorf("L%d:C%d: expected 'is', got %s", tok.Line, tok.Col, tok.Kind)
	}
	p.consumeNonNewline()

	next := p.peek()
	switch next.Kind {
	case TokGreater:
		p.consumeNonNewline()
		if _, err := p.expect(TokThan); err != nil {
			return 0, err
		}
		return CmpGreaterThan, nil
	case TokLess:
		p.consumeNonNewline()
		if _, err := p.expect(TokThan); err != nil {
			return 0, err
		}
		return CmpLessThan, nil
	case TokNot:
		p.consumeNonNewline()
		if _, err := p.expect(TokEqual); err != nil {
			return 0, err
		}
		if p.peek().Kind == TokTo {
			p.consumeNonNewline()
		}
		return CmpNotEqualTo, nil
	case TokEqual:
		p.consumeNonNewline()
		if p.peek().Kind == TokTo {
			p.consumeNonNewline()
		}
		return CmpEqualTo, nil
	default:
		return CmpIs, nil
	}
}

func (p *Parser) parseSimpleCond() (*Node, error) {
	tok := p.peek()
	if tok.Kind == TokNot {
		p.consumeNonNewline()
		inner, err := p.parseSimpleCond()
		if err != nil {
			return nil, err
		}
		node := &Node{Kind: NodeCondition, Op: "not", Line: tok.Line, Col: tok.Col}
		node.Children = append(node.Children, inner)
		return node, nil
	}
	field := p.peek()
	// Accept identifiers OR numeric literals on the left-hand side (enables
	// constant-folded conditions such as "10 is greater than 5").
	if field.Kind != TokIdent && field.Kind != TokNumber && field.Kind != TokString {
		return nil, fmt.Errorf("L%d:C%d: expected field name (identifier), got %s",
			field.Line, field.Col, field.Kind)
	}
	fieldTok := field
	p.consumeNonNewline()

	// "varname has key K" → NodeMapHas (only valid for identifier fields)
	if fieldTok.Kind == TokIdent && p.peek().Kind == TokHas {
		p.consumeNonNewline()
		if _, err := p.expect(TokKey); err != nil {
			return nil, err
		}
		keyExpr, err := p.parseArithExpr()
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeMapHas, SVal: fieldTok.Lexeme, Line: fieldTok.Line, Col: fieldTok.Col}
		n.Children = append(n.Children, keyExpr)
		return n, nil
	}

	// "varname matches pattern "regex"" → NodeRegexTest
	if fieldTok.Kind == TokIdent && p.peek().Kind == TokMatches {
		p.consumeNonNewline()
		if _, err := p.expect(TokPattern); err != nil {
			return nil, err
		}
		patTok, err := p.expect(TokString)
		if err != nil {
			return nil, err
		}
		n := &Node{Kind: NodeRegexTest, SVal: fieldTok.Lexeme, SVal2: patTok.Lexeme,
			Line: fieldTok.Line, Col: fieldTok.Col}
		return n, nil
	}

	cmp, err := p.parseComparator()
	if err != nil {
		return nil, err
	}
	valExpr, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	node := &Node{Kind: NodeSimpleCond, SVal: fieldTok.Lexeme, Cmp: cmp,
		Line: fieldTok.Line, Col: fieldTok.Col}
	node.Children = append(node.Children, valExpr)
	return node, nil
}

func (p *Parser) parseCondition() (*Node, error) {
	left, err := p.parseSimpleCond()
	if err != nil {
		return nil, err
	}
	for {
		next := p.peek()
		if next.Kind != TokAnd && next.Kind != TokOr {
			break
		}
		op := next.Lexeme
		p.consumeNonNewline()
		right, err := p.parseSimpleCond()
		if err != nil {
			return nil, err
		}
		combined := &Node{Kind: NodeCondition, Op: op, Line: next.Line, Col: next.Col}
		combined.Children = append(combined.Children, left, right)
		left = combined
	}
	return left, nil
}

// -----------------------------------------------------------------------
// Block parser – reads statements until a stop-kind token appears
// -----------------------------------------------------------------------

// stopKinds lists token kinds that terminate a block.
func isBlockStop(k TokenKind) bool {
	return k == TokEnd || k == TokElse || k == TokEOF || k == TokDone
}

// parseBlock reads zero or more statements until a stop token.
func (p *Parser) parseBlock() (*Node, error) {
	block := &Node{Kind: NodeBlock}
	for {
		p.skipNewlines()
		if isBlockStop(p.peek().Kind) {
			break
		}
		stmt, err := p.parseStatement()
		if err != nil {
			return nil, err
		}
		block.Children = append(block.Children, stmt)
		p.skipNewlines()
	}
	return block, nil
}

// -----------------------------------------------------------------------
// Statement parsers
// -----------------------------------------------------------------------

func (p *Parser) parseCopy(line, col int) (*Node, error) {
	src, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokTo); err != nil {
		return nil, err
	}
	dst, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeCopy, Line: line, Col: col}
	n.Children = append(n.Children, src, dst)
	return n, nil
}

func (p *Parser) parseMove(line, col int) (*Node, error) {
	src, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokTo); err != nil {
		return nil, err
	}
	dst, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeMove, Line: line, Col: col}
	n.Children = append(n.Children, src, dst)
	return n, nil
}

func (p *Parser) parseDelete(line, col int) (*Node, error) {
	path, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeDelete, Line: line, Col: col}
	n.Children = append(n.Children, path)
	return n, nil
}

func (p *Parser) parseList(line, col int) (*Node, error) {
	if _, err := p.expect(TokFiles); err != nil {
		return nil, err
	}
	if _, err := p.expect(TokIn); err != nil {
		return nil, err
	}
	dir, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeList, Line: line, Col: col}
	n.Children = append(n.Children, dir)
	return n, nil
}

// parseShow: SHOW [TOP NUMBER] ALL ROWS FROM string [WHERE cond] [SORTED BY field ASC|DESC]
func (p *Parser) parseShow(line, col int) (*Node, error) {
	n := &Node{Kind: NodeShow, Line: line, Col: col}

	// optional: TOP <number>
	if p.peek().Kind == TokTop {
		p.consumeNonNewline()
		numTok := p.peek()
		if numTok.Kind != TokNumber {
			return nil, fmt.Errorf("L%d:C%d: expected number after 'top', got %s",
				numTok.Line, numTok.Col, numTok.Kind)
		}
		p.consumeNonNewline()
		v, _ := strconv.ParseFloat(numTok.Lexeme, 64)
		n.Limit = int(v)
	}

	if _, err := p.expect(TokAll); err != nil {
		return nil, err
	}
	if _, err := p.expect(TokRows); err != nil {
		return nil, err
	}
	if _, err := p.expect(TokFrom); err != nil {
		return nil, err
	}
	src, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n.Children = append(n.Children, src)

	if p.peek().Kind == TokWhere {
		p.consumeNonNewline()
		cond, err := p.parseCondition()
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, cond)
	}

	// optional: SORTED BY field [ASCENDING|DESCENDING]
	if p.peek().Kind == TokSorted {
		p.consumeNonNewline()
		if _, err := p.expect(TokBy); err != nil {
			return nil, err
		}
		fieldTok := p.peek()
		if fieldTok.Kind != TokIdent && fieldTok.Kind != TokString {
			return nil, fmt.Errorf("L%d:C%d: expected field name after 'sorted by'", fieldTok.Line, fieldTok.Col)
		}
		p.consumeNonNewline()
		n.SortBy = fieldTok.Lexeme
		n.SortDir = SortAsc
		if p.peek().Kind == TokDescending {
			p.consumeNonNewline()
			n.SortDir = SortDesc
		} else if p.peek().Kind == TokAscending {
			p.consumeNonNewline()
		}
	}

	// optional: INTO "output.csv"
	if p.peek().Kind == TokInto {
		p.consumeNonNewline()
		out, err := p.parseStringExpr()
		if err != nil {
			return nil, err
		}
		n.SVal2 = out.SVal // output file
	}

	return n, nil
}

func (p *Parser) parsePrint(line, col int) (*Node, error) {
	msg, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodePrint, Line: line, Col: col}
	n.Children = append(n.Children, msg)
	return n, nil
}

func (p *Parser) parseCreateDir(line, col int) (*Node, error) {
	if _, err := p.expect(TokDirectory); err != nil {
		return nil, err
	}
	path, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeCreateDir, Line: line, Col: col}
	n.Children = append(n.Children, path)
	return n, nil
}

func (p *Parser) parseWhen(line, col int) (*Node, error) {
	event, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokDo); err != nil {
		return nil, err
	}
	body, err := p.parseStatement()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeWhen, Line: line, Col: col}
	n.Children = append(n.Children, event, body)
	return n, nil
}

// parseSetVar: SET name [AS number|text] TO expr
func (p *Parser) parseSetVar(line, col int) (*Node, error) {
	nameTok := p.peek()
	if nameTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected variable name after 'set', got %s",
			nameTok.Line, nameTok.Col, nameTok.Kind)
	}
	p.consumeNonNewline()
	n := &Node{Kind: NodeSetVar, SVal: nameTok.Lexeme, Line: line, Col: col}

	// optional: AS number|text|bool|list|map|int|float
	if p.peek().Kind == TokAs {
		p.consumeNonNewline()
		typeTok := p.peek()
		switch typeTok.Kind {
		case TokNumber_:
			n.TypeHint = "number"
			p.consumeNonNewline()
		case TokText:
			n.TypeHint = "text"
			p.consumeNonNewline()
		case TokBool_:
			n.TypeHint = "bool"
			p.consumeNonNewline()
		case TokList, TokList_:
			n.TypeHint = "list"
			p.consumeNonNewline()
		case TokMap_:
			n.TypeHint = "map"
			p.consumeNonNewline()
		case TokInt_:
			n.TypeHint = "int"
			p.consumeNonNewline()
		case TokFloat_:
			n.TypeHint = "float"
			p.consumeNonNewline()
		default:
			return nil, fmt.Errorf("L%d:C%d: expected type name after 'as', got %s",
				typeTok.Line, typeTok.Col, typeTok.Kind)
		}
	}

	if _, err := p.expect(TokTo); err != nil {
		return nil, err
	}
	val, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	n.Children = append(n.Children, val)
	return n, nil
}

// parseIfElse: IF cond THEN block [ELSE IF cond THEN block ...] [ELSE block] END
func (p *Parser) parseIfElse(line, col int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxNestDepth {
		return nil, fmt.Errorf("L%d:C%d: maximum nesting depth (%d) exceeded", line, col, maxNestDepth)
	}
	cond, err := p.parseCondition()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokThen); err != nil {
		return nil, err
	}
	thenBlock, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeIfElse, Line: line, Col: col}
	n.Children = append(n.Children, cond, thenBlock)

	if p.peek().Kind == TokElse {
		p.consumeNonNewline()
		if p.peek().Kind == TokIf {
			// else if → parse chain without consuming the final end here
			p.consumeNonNewline()
			innerLine, innerCol := p.peek().Line, p.peek().Col
			inner, err := p.parseIfElseNoEnd(innerLine, innerCol)
			if err != nil {
				return nil, err
			}
			n.Children = append(n.Children, inner)
		} else {
			elseBlock, err := p.parseBlock()
			if err != nil {
				return nil, err
			}
			n.Children = append(n.Children, elseBlock)
		}
	}
	if _, err := p.expect(TokEnd); err != nil {
		return nil, err
	}
	return n, nil
}

// parseIfElseNoEnd: parses "cond THEN block [ELSE IF ...] [ELSE block]" without consuming END.
// Used to build else-if chains; the outer parseIfElse consumes the single END.
func (p *Parser) parseIfElseNoEnd(line, col int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxNestDepth {
		return nil, fmt.Errorf("L%d:C%d: maximum nesting depth (%d) exceeded", line, col, maxNestDepth)
	}
	cond, err := p.parseCondition()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokThen); err != nil {
		return nil, err
	}
	thenBlock, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeIfElse, Line: line, Col: col}
	n.Children = append(n.Children, cond, thenBlock)
	if p.peek().Kind == TokElse {
		p.consumeNonNewline()
		if p.peek().Kind == TokIf {
			p.consumeNonNewline()
			innerLine, innerCol := p.peek().Line, p.peek().Col
			inner, err := p.parseIfElseNoEnd(innerLine, innerCol)
			if err != nil {
				return nil, err
			}
			n.Children = append(n.Children, inner)
		} else {
			elseBlock, err := p.parseBlock()
			if err != nil {
				return nil, err
			}
			n.Children = append(n.Children, elseBlock)
		}
	}
	return n, nil
}

// parseRepeat: REPEAT expr TIMES DO block END
func (p *Parser) parseRepeat(line, col int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxNestDepth {
		return nil, fmt.Errorf("L%d:C%d: maximum nesting depth (%d) exceeded", line, col, maxNestDepth)
	}
	// Use parseAtomExpr here instead of parseArithExpr: the `times` keyword
	// terminates the count and is also TokTimes (the multiply operator), so an
	// arithmetic expression parser would eagerly consume `times` as `*`.
	count, err := p.parseAtomExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokTimes); err != nil {
		return nil, err
	}
	if _, err := p.expect(TokDo); err != nil {
		return nil, err
	}
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokEnd); err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeRepeat, Line: line, Col: col}
	n.Children = append(n.Children, count, body)
	return n, nil
}

// parseForEach: FOR EACH [FILE] IN "dir/" DO block END
// Also: FOR EACH row IN "file.csv" DO block END  →  NodeForEachRow
func (p *Parser) parseForEach(line, col int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxNestDepth {
		return nil, fmt.Errorf("L%d:C%d: maximum nesting depth (%d) exceeded", line, col, maxNestDepth)
	}
	if _, err := p.expect(TokEach); err != nil {
		return nil, err
	}
	// variable name (file, row, item, etc.)
	varTok := p.peek()
	var varName string
	isRow := varTok.Kind == TokRow
	if varTok.Kind == TokIdent || varTok.Kind == TokFiles ||
		varTok.Kind == TokFile || varTok.Kind == TokRow {
		varName = varTok.Lexeme
		p.consumeNonNewline()
	} else {
		varName = "item"
	}
	if _, err := p.expect(TokIn); err != nil {
		return nil, err
	}
	src, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokDo); err != nil {
		return nil, err
	}
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokEnd); err != nil {
		return nil, err
	}
	kind := NodeForEach
	if isRow {
		kind = NodeForEachRow
	}
	n := &Node{Kind: kind, SVal: varName, Line: line, Col: col}
	n.Children = append(n.Children, src, body)
	return n, nil
}

// parseDefineTask:
//
//	DEFINE TASK "name" [WITH type paramN AND type paramM ...] [RETURNS type] AS block END
func (p *Parser) parseDefineTask(line, col int) (*Node, error) {
	if _, err := p.expect(TokTask); err != nil {
		return nil, err
	}
	nameTok, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeDefineTask, SVal: nameTok.SVal, Line: line, Col: col}

	// optional generic type params: [T] or [T, U, ...]
	if p.peek().Kind == TokLBracket {
		p.consumeNonNewline()
		for {
			tok := p.peek()
			if tok.Kind == TokRBracket {
				break
			}
			// Type param names are identifiers (e.g. T, U, K, V)
			if tok.Kind != TokIdent {
				return nil, fmt.Errorf("L%d:C%d: expected type parameter name, got %s",
					tok.Line, tok.Col, tok.Kind)
			}
			p.consumeNonNewline()
			n.GParams = append(n.GParams, tok.Lexeme)
			// Skip optional 'and' separator between type params
			if p.peek().Kind == TokAnd {
				p.consumeNonNewline()
			}
		}
		if _, err := p.expect(TokRBracket); err != nil {
			return nil, err
		}
	}
	if p.peek().Kind == TokWith {
		p.consumeNonNewline()
		for {
			thint := p.parseTypeHint()
			paramTok := p.peek()
			// Accept TokIdent and any keyword token as a parameter name.
			// Keywords can be used as param names in generic tasks (e.g. "item", "key", "val").
			if paramTok.Kind == TokNewline || paramTok.Kind == TokEOF ||
				paramTok.Kind == TokReturns || paramTok.Kind == TokAs {
				return nil, fmt.Errorf("L%d:C%d: expected parameter name, got %s",
					paramTok.Line, paramTok.Col, paramTok.Kind)
			}
			p.consumeNonNewline()
			n.Params = append(n.Params, ParamDef{Name: paramTok.Lexeme, TypeHint: thint})
			if p.peek().Kind == TokAnd {
				p.consumeNonNewline()
			} else {
				break
			}
		}
	}

	// optional RETURNS type
	if p.peek().Kind == TokReturns {
		p.consumeNonNewline()
		n.Returns = p.parseTypeHint()
	}

	if _, err := p.expect(TokAs); err != nil {
		return nil, err
	}
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokEnd); err != nil {
		return nil, err
	}
	n.Children = append(n.Children, body)
	return n, nil
}

// parseTypeHint reads an optional type keyword and returns it as a string.
// Returns "" if the next token is not a type keyword.
func (p *Parser) parseTypeHint() string {
	switch p.peek().Kind {
	case TokNumber_:
		p.consumeNonNewline()
		return "number"
	case TokText:
		p.consumeNonNewline()
		return "text"
	case TokBool_:
		p.consumeNonNewline()
		return "bool"
	case TokList, TokList_:
		p.consumeNonNewline()
		return "list"
	case TokMap_:
		p.consumeNonNewline()
		return "map"
	case TokInt_:
		p.consumeNonNewline()
		return "int"
	case TokFloat_:
		p.consumeNonNewline()
		return "float"
	case TokTask:
		// 'task' is also used as a type for first-class function references.
		p.consumeNonNewline()
		return "task"
	case TokIdent:
		// Generic type parameter names (e.g. T, U, K, V) are plain identifiers.
		// Accept them as type hints so that generic task definitions parse:
		//   define task "identity" [T] with T x returns T as
		tok := p.peek()
		p.consumeNonNewline()
		return tok.Lexeme
	}
	return ""
}

// parseRunTask: RUN TASK "name" [WITH expr AND expr ...]
func (p *Parser) parseRunTask(line, col int) (*Node, error) {
	if _, err := p.expect(TokTask); err != nil {
		return nil, err
	}
	// Indirect call: RUN TASK VIA varName [WITH args]
	if p.peek().Kind == TokIdent && strings.ToLower(p.peek().Lexeme) == "via" {
		p.consumeNonNewline()
		varTok := p.peek()
		if varTok.Kind != TokIdent {
			return nil, fmt.Errorf("L%d:C%d: expected variable name after 'via', got %s",
				varTok.Line, varTok.Col, varTok.Kind)
		}
		p.consumeNonNewline()
		n := &Node{Kind: NodeRunTask, SVal2: varTok.Lexeme, Line: line, Col: col}
		if p.peek().Kind == TokWith {
			p.consumeNonNewline()
			for {
				arg, err := p.parseArithExpr()
				if err != nil {
					return nil, err
				}
				n.Children = append(n.Children, arg)
				if p.peek().Kind == TokAnd {
					p.consumeNonNewline()
				} else {
					break
				}
			}
		}
		return n, nil
	}
	name, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeRunTask, SVal: name.SVal, Line: line, Col: col}

	// optional concrete type args: [number] or [number, text]
	if p.peek().Kind == TokLBracket {
		p.consumeNonNewline()
		for {
			if p.peek().Kind == TokRBracket {
				break
			}
			typeHint := p.parseTypeHint()
			if typeHint == "" {
				// Allow bare identifier as type arg (e.g. user-defined types)
				if p.peek().Kind == TokIdent {
					typeHint = p.peek().Lexeme
					p.consumeNonNewline()
				} else {
					break
				}
			}
			n.GTypeArgs = append(n.GTypeArgs, typeHint)
			if p.peek().Kind == TokAnd {
				p.consumeNonNewline()
			}
		}
		if _, err := p.expect(TokRBracket); err != nil {
			return nil, err
		}
	}
	// optional: WITH arg AND arg ...
	if p.peek().Kind == TokWith {
		p.consumeNonNewline()
		for {
			arg, err := p.parseArithExpr()
			if err != nil {
				return nil, err
			}
			n.Children = append(n.Children, arg)
			if p.peek().Kind == TokAnd {
				p.consumeNonNewline()
			} else {
				break
			}
		}
	}
	return n, nil
}

// parseWrite: WRITE expr TO "file"
func (p *Parser) parseWrite(line, col int) (*Node, error) {
	val, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokTo); err != nil {
		return nil, err
	}
	file, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeWrite, Line: line, Col: col}
	n.Children = append(n.Children, val, file)
	return n, nil
}

// parseAppend: APPEND expr TO "file"
func (p *Parser) parseAppend(line, col int) (*Node, error) {
	val, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokTo); err != nil {
		return nil, err
	}
	file, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeAppend, Line: line, Col: col}
	n.Children = append(n.Children, val, file)
	return n, nil
}

// parseCount: COUNT ROWS FROM "file" [WHERE cond]
func (p *Parser) parseCount(line, col int) (*Node, error) {
	if _, err := p.expect(TokRows); err != nil {
		return nil, err
	}
	if _, err := p.expect(TokFrom); err != nil {
		return nil, err
	}
	src, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeCount, Line: line, Col: col}
	n.Children = append(n.Children, src)
	if p.peek().Kind == TokWhere {
		p.consumeNonNewline()
		cond, err := p.parseCondition()
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, cond)
	}
	return n, nil
}

// parseGroupBy: GROUP ROWS FROM "file" BY field
func (p *Parser) parseGroupBy(line, col int) (*Node, error) {
	if _, err := p.expect(TokRows); err != nil {
		return nil, err
	}
	if _, err := p.expect(TokFrom); err != nil {
		return nil, err
	}
	src, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokBy); err != nil {
		return nil, err
	}
	fieldTok := p.peek()
	if fieldTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected field name after 'by', got %s",
			fieldTok.Line, fieldTok.Col, fieldTok.Kind)
	}
	p.consumeNonNewline()
	n := &Node{Kind: NodeGroupBy, SVal: fieldTok.Lexeme, Line: line, Col: col}
	n.Children = append(n.Children, src)
	return n, nil
}

// parseJoin: JOIN "a.csv" WITH "b.csv" ON field [INTO "out.csv"]
func (p *Parser) parseJoin(line, col int) (*Node, error) {
	left, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokWith); err != nil {
		return nil, err
	}
	right, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokOn); err != nil {
		return nil, err
	}
	fieldTok := p.peek()
	if fieldTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected join field, got %s",
			fieldTok.Line, fieldTok.Col, fieldTok.Kind)
	}
	p.consumeNonNewline()
	n := &Node{Kind: NodeJoin, SVal: fieldTok.Lexeme, Line: line, Col: col}
	n.Children = append(n.Children, left, right)
	if p.peek().Kind == TokInto {
		p.consumeNonNewline()
		out, err := p.parseStringExpr()
		if err != nil {
			return nil, err
		}
		n.SVal2 = out.SVal
	}
	return n, nil
}

// parseFetch: FETCH "url" INTO "file"
func (p *Parser) parseFetch(line, col int) (*Node, error) {
	url, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokInto); err != nil {
		return nil, err
	}
	file, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeFetch, Line: line, Col: col}
	n.Children = append(n.Children, url, file)
	return n, nil
}

// parseCompress: COMPRESS "src" INTO "archive.zip"
func (p *Parser) parseCompress(line, col int) (*Node, error) {
	src, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokInto); err != nil {
		return nil, err
	}
	arc, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeCompress, Line: line, Col: col}
	n.Children = append(n.Children, src, arc)
	return n, nil
}

// parseImport: IMPORT "other.esql"
func (p *Parser) parseImport(line, col int) (*Node, error) {
	path, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	// Resolve and inline the imported file's statements immediately.
	fullPath := path.SVal
	if p.importDir != "" && !filepath.IsAbs(fullPath) {
		fullPath = filepath.Join(p.importDir, fullPath)
	}
	// Security: reject path traversal in import statements.
	// filepath.Clean collapses ".." segments; if the cleaned path escapes the
	// import directory we refuse it to prevent reading arbitrary files.
	clean := filepath.Clean(fullPath)
	if p.importDir != "" {
		absClean, err2 := filepath.Abs(clean)
		absBase, err3 := filepath.Abs(p.importDir)
		if err2 == nil && err3 == nil && !strings.HasPrefix(absClean+string(filepath.Separator), absBase+string(filepath.Separator)) {
			return nil, fmt.Errorf("L%d:C%d: import: path escapes import directory: %q", line, col, fullPath)
		}
	}
	// Also reject explicit traversal lexemes so error messages are clear.
	if strings.Contains(filepath.ToSlash(path.SVal), "../") || path.SVal == ".." {
		return nil, fmt.Errorf("L%d:C%d: import: path traversal rejected: %q", line, col, path.SVal)
	}
	raw, err := os.ReadFile(clean)
	if err != nil {
		return nil, fmt.Errorf("L%d:C%d: import: cannot read %q: %w", line, col, fullPath, err)
	}
	toks, err := TokenizeSource(string(raw))
	if err != nil {
		return nil, fmt.Errorf("import %q: lex error: %w", fullPath, err)
	}
	subParser := NewParserWithDir(toks, filepath.Dir(fullPath))
	subAST, err := subParser.Parse()
	if err != nil {
		return nil, fmt.Errorf("import %q: parse error: %w", fullPath, err)
	}
	// Return a transparent block of the imported statements.
	block := &Node{Kind: NodeBlock, Line: line, Col: col}
	block.Children = subAST.Children
	return block, nil
}

// parseModule: MODULE "name" [VERSION "x.y.z"]
// Declares this file as a named module.  SVal = module name, SVal2 = version.
func (p *Parser) parseModule(line, col int) (*Node, error) {
	nameTok, err := p.expect(TokString)
	if err != nil {
		return nil, fmt.Errorf("L%d: module: expected name string: %w", line, err)
	}
	n := &Node{Kind: NodeModule, SVal: nameTok.Lexeme, Line: line, Col: col}
	// optional VERSION "x.y.z"
	if p.peek().Kind == TokVersion {
		p.consumeNonNewline()
		verTok, verErr := p.expect(TokString)
		if verErr == nil {
			n.SVal2 = verTok.Lexeme
		}
	}
	return n, nil
}

// parseSchema: SCHEMA "file.csv" EXPECTS col1:type1 col2:type2 ...
// column names and types are recorded in GParams / GTypeArgs.
func (p *Parser) parseSchema(line, col int) (*Node, error) {
	// expect file path string
	fileTok, err := p.expect(TokString)
	if err != nil {
		return nil, fmt.Errorf("L%d: schema: expected csv file path string: %w", line, err)
	}
	// expect "expects"
	if _, err := p.expect(TokExpects); err != nil {
		return nil, fmt.Errorf("L%d: schema: expected 'expects' keyword: %w", line, err)
	}

	n := &Node{Kind: NodeSchema, SVal: fileTok.Lexeme, Line: line, Col: col}

	// Parse col:type pairs until end of line or EOF.
	// Format: colname : typename  (colon is a distinct TokColon token).
	// Also accepts space-separated "colname typename" for forward compatibility.
	// IMPORTANT: peek() skips newlines, so we must check the raw token stream
	// (p.tokens[p.pos]) to detect end-of-line and stop parsing columns.
	for {
		// Check the raw (non-newline-skipping) next token to detect EOL.
		rawPos := p.pos
		if rawPos < len(p.tokens) {
			raw := p.tokens[rawPos]
			if raw.Kind == TokNewline || raw.Kind == TokEOF {
				break
			}
		}
		tok := p.peek()
		if tok.Kind == TokNewline || tok.Kind == TokEOF {
			break
		}
		if tok.Kind == TokAnd {
			p.consumeNonNewline()
			continue
		}
		// Consume the column name token (any IDENT or keyword used as a name).
		p.consumeNonNewline()
		colName := tok.Lexeme

		colType := "text" // default when no type is specified
		nxt := p.peek()
		switch nxt.Kind {
		case TokColon:
			// name:type  — consume the colon, then read the type token
			p.consumeNonNewline()
			typeTok := p.peek()
			if typeTok.Kind != TokNewline && typeTok.Kind != TokEOF && typeTok.Kind != TokAnd {
				p.consumeNonNewline()
				colType = typeTok.Lexeme
			}
		case TokNewline, TokEOF, TokAnd:
			// no type annotation — use default "text"
		default:
			// space-separated: IDENT IDENT (e.g. "name text")
			p.consumeNonNewline()
			colType = nxt.Lexeme
		}
		n.GParams = append(n.GParams, colName)
		n.GTypeArgs = append(n.GTypeArgs, colType)
	}

	if len(n.GParams) == 0 {
		return nil, fmt.Errorf("L%d:C%d: schema declaration has no columns", line, col)
	}
	return n, nil
}

// ---------------------------------------------------------------------------
// Feature v2 parse functions
// ---------------------------------------------------------------------------

// parseWhile: WHILE cond DO block END
func (p *Parser) parseWhile(line, col int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxNestDepth {
		return nil, fmt.Errorf("L%d:C%d: maximum nesting depth (%d) exceeded", line, col, maxNestDepth)
	}
	cond, err := p.parseCondition()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokDo); err != nil {
		return nil, err
	}
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokEnd); err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeWhileLoop, Line: line, Col: col}
	n.Children = append(n.Children, cond, body)
	return n, nil
}

// parseRead: READ FILE "path" INTO var
//
//	READ LINE FROM "path" INTO var
//	READ ENV "VARNAME" INTO var
func (p *Parser) parseRead(line, col int) (*Node, error) {
	tok := p.peek()
	switch tok.Kind {
	case TokFile:
		// read file "path" into var
		p.consumeNonNewline()
		pathTok, err := p.parseStringExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokInto); err != nil {
			return nil, err
		}
		varTok := p.peek()
		if varTok.Kind != TokIdent {
			return nil, fmt.Errorf("L%d:C%d: expected variable name after 'into', got %s",
				varTok.Line, varTok.Col, varTok.Kind)
		}
		p.consumeNonNewline()
		n := &Node{Kind: NodeReadFile, SVal: varTok.Lexeme, Line: line, Col: col}
		n.Children = append(n.Children, pathTok)
		return n, nil

	case TokLine:
		// read line from "path" into var
		p.consumeNonNewline()
		if _, err := p.expect(TokFrom); err != nil {
			return nil, err
		}
		pathTok, err := p.parseStringExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokInto); err != nil {
			return nil, err
		}
		varTok := p.peek()
		if varTok.Kind != TokIdent {
			return nil, fmt.Errorf("L%d:C%d: expected variable name after 'into', got %s",
				varTok.Line, varTok.Col, varTok.Kind)
		}
		p.consumeNonNewline()
		n := &Node{Kind: NodeReadLine, SVal: varTok.Lexeme, Line: line, Col: col}
		n.Children = append(n.Children, pathTok)
		return n, nil

	case TokEnv:
		// read env "VARNAME" into var
		p.consumeNonNewline()
		nameTok, err := p.parseStringExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokInto); err != nil {
			return nil, err
		}
		varTok := p.peek()
		if varTok.Kind != TokIdent {
			return nil, fmt.Errorf("L%d:C%d: expected variable name after 'into', got %s",
				varTok.Line, varTok.Col, varTok.Kind)
		}
		p.consumeNonNewline()
		n := &Node{Kind: NodeReadEnv, SVal: varTok.Lexeme, Line: line, Col: col}
		n.Children = append(n.Children, nameTok)
		return n, nil

	default:
		return nil, fmt.Errorf("L%d:C%d: expected 'file', 'line', or 'env' after 'read', got %s",
			tok.Line, tok.Col, tok.Kind)
	}
}

// parseAsk: ASK "prompt" INTO var
func (p *Parser) parseAsk(line, col int) (*Node, error) {
	prompt, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokInto); err != nil {
		return nil, err
	}
	varTok := p.peek()
	if varTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected variable name after 'into', got %s",
			varTok.Line, varTok.Col, varTok.Kind)
	}
	p.consumeNonNewline()
	n := &Node{Kind: NodeAskInput, SVal: varTok.Lexeme, Line: line, Col: col}
	n.Children = append(n.Children, prompt)
	return n, nil
}

// parseMatch: MATCH varname\n  WHEN "val" THEN block\n  [WHEN ...]\n  [ELSE block]\n END
// SVal = variable to match; Children = [NodeIfElse chain built from cases]
func (p *Parser) parseMatch(line, col int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxNestDepth {
		return nil, fmt.Errorf("L%d:C%d: maximum nesting depth (%d) exceeded", line, col, maxNestDepth)
	}
	// Subject expression (variable or literal)
	subj, err := p.parseAtomExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeMatchStmt, SVal: subj.SVal, Line: line, Col: col}
	n.Children = append(n.Children, subj) // Children[0] = subject

	p.skipNewlines()
	for p.peek().Kind == TokWhen {
		p.consumeNonNewline()
		val, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokThen); err != nil {
			return nil, err
		}
		body, err := p.parseMatchBlock()
		if err != nil {
			return nil, err
		}
		// Pack: case node with SVal = val.SVal, Children[0] = body
		caseNode := &Node{Kind: NodeBlock, SVal: val.SVal, Line: val.Line, Col: val.Col}
		caseNode.Children = append(caseNode.Children, body)
		n.Children = append(n.Children, caseNode)
		p.skipNewlines()
	}
	// Optional else block
	if p.peek().Kind == TokElse {
		p.consumeNonNewline()
		elseBody, err := p.parseMatchBlock()
		if err != nil {
			return nil, err
		}
		// Special sentinel: SVal = "__else__"
		elseNode := &Node{Kind: NodeBlock, SVal: "__else__", Line: line, Col: col}
		elseNode.Children = append(elseNode.Children, elseBody)
		n.Children = append(n.Children, elseNode)
		p.skipNewlines()
	}
	if _, err := p.expect(TokEnd); err != nil {
		return nil, err
	}
	return n, nil
}

// parseMatchBlock reads statements until TokWhen, TokElse, TokEnd, TokDone, or TokEOF.
func (p *Parser) parseMatchBlock() (*Node, error) {
	block := &Node{Kind: NodeBlock}
	for {
		p.skipNewlines()
		k := p.peek().Kind
		if k == TokEnd || k == TokElse || k == TokEOF || k == TokDone || k == TokWhen {
			break
		}
		stmt, err := p.parseStatement()
		if err != nil {
			return nil, err
		}
		block.Children = append(block.Children, stmt)
	}
	return block, nil
}

// parseHttpReq: POST "url" [WITH BODY expr] INTO var
//
//	PUT  "url" [WITH BODY expr] INTO var
func (p *Parser) parseHttpReq(method string, line, col int) (*Node, error) {
	url, err := p.parseStringExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeHttpReq, SVal: method, Line: line, Col: col}
	n.Children = append(n.Children, url)

	// optional: WITH BODY expr
	if p.peek().Kind == TokWith {
		p.consumeNonNewline()
		// expect "body" as IDENT keyword
		bodyKw := p.peek()
		if bodyKw.Kind == TokIdent && strings.ToLower(bodyKw.Lexeme) == "body" {
			p.consumeNonNewline()
		}
		body, err := p.parseArithExpr()
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, body)
	}

	if _, err := p.expect(TokInto); err != nil {
		return nil, err
	}
	varTok := p.peek()
	if varTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected variable name after 'into', got %s",
			varTok.Line, varTok.Col, varTok.Kind)
	}
	p.consumeNonNewline()
	n.SVal2 = varTok.Lexeme
	return n, nil
}

// parseConstant: (called after DEFINE CONSTANT) NAME AS type TO val
// NAME may be an identifier or any keyword token (e.g. MAX gets lexed as TokMax).
func (p *Parser) parseConstant(line, col int) (*Node, error) {
	nameTok := p.peek()
	var name string
	switch nameTok.Kind {
	case TokString:
		p.consumeNonNewline()
		name = nameTok.Lexeme
	case TokNewline, TokEOF:
		return nil, fmt.Errorf("L%d:C%d: expected constant name, got %s",
			nameTok.Line, nameTok.Col, nameTok.Kind)
	default:
		// Accept any other token (TokIdent or any keyword) as the constant name.
		p.consumeNonNewline()
		name = nameTok.Lexeme
	}
	n := &Node{Kind: NodeConstant, SVal: name, Line: line, Col: col}

	// optional: AS type
	if p.peek().Kind == TokAs {
		p.consumeNonNewline()
		n.TypeHint = p.parseTypeHint()
		if n.TypeHint == "" {
			n.TypeHint = "text"
		}
	}
	if _, err := p.expect(TokTo); err != nil {
		return nil, err
	}
	val, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	n.Children = append(n.Children, val)
	return n, nil
}

// parseAssert: ASSERT condition [WITH MESSAGE "msg"]
func (p *Parser) parseAssert(line, col int) (*Node, error) {
	cond, err := p.parseCondition()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeAssert, Line: line, Col: col}
	n.Children = append(n.Children, cond)
	// optional: with message "..."
	if p.peek().Kind == TokWith {
		p.consumeNonNewline()
		msgKw := p.peek()
		if msgKw.Kind == TokIdent && strings.ToLower(msgKw.Lexeme) == "message" {
			p.consumeNonNewline()
		}
		msg, err := p.parseArithExpr()
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, msg)
	}
	return n, nil
}

// parseLog: LOG level expr
// level = info | warn | error | debug (treated as identifier)
func (p *Parser) parseLog(line, col int) (*Node, error) {
	var level string
	tok := p.peek()
	switch tok.Kind {
	case TokInfo:
		level = "info"
		p.consumeNonNewline()
	case TokWarn:
		level = "warn"
		p.consumeNonNewline()
	case TokError:
		level = "error"
		p.consumeNonNewline()
	case TokIdent:
		level = strings.ToLower(tok.Lexeme)
		p.consumeNonNewline()
	default:
		level = "info" // default level, expr starts immediately
	}
	msg, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeLog, SVal: level, Line: line, Col: col}
	n.Children = append(n.Children, msg)
	return n, nil
}

// parseSleep: SLEEP expr SECONDS | MILLISECONDS
func (p *Parser) parseSleep(line, col int) (*Node, error) {
	expr, err := p.parseAtomExpr()
	if err != nil {
		return nil, err
	}
	unit := "seconds" // default
	switch p.peek().Kind {
	case TokSeconds:
		p.consumeNonNewline()
		unit = "seconds"
	case TokMilliseconds:
		p.consumeNonNewline()
		unit = "milliseconds"
	}
	n := &Node{Kind: NodeSleep, SVal: unit, Line: line, Col: col}
	n.Children = append(n.Children, expr)
	return n, nil
}

// parseAllow: ALLOW cap1 [AND cap2 ...] — declares runtime capabilities.
// SVal stores comma-separated capability names, e.g. "file_read,file_write,network".
// Valid capabilities: file_read file_write file_delete network exec compress
func (p *Parser) parseAllow(line, col int) (*Node, error) {
	n := &Node{Kind: NodeAllow, Line: line, Col: col}
	var caps []string
	for {
		tok := p.peek()
		if tok.Kind == TokNewline || tok.Kind == TokEOF {
			break
		}
		if tok.Kind == TokAnd {
			p.consumeNonNewline()
			continue
		}
		p.consumeNonNewline()
		caps = append(caps, strings.ToLower(tok.Lexeme))
	}
	n.SVal = strings.Join(caps, ",")
	return n, nil
}

// parseDebug: DEBUG ON | DEBUG OFF
func (p *Parser) parseDebug(line, col int) (*Node, error) {
	tok := p.peek()
	n := &Node{Kind: NodeDebug, Line: line, Col: col}
	switch tok.Kind {
	case TokOn:
		p.consumeNonNewline()
		n.DebugOn = true
	case TokOff:
		p.consumeNonNewline()
		n.DebugOn = false
	default:
		return nil, fmt.Errorf("L%d:C%d: expected 'on' or 'off' after 'debug', got %s",
			tok.Line, tok.Col, tok.Kind)
	}
	return n, nil
}

// parseParallel: PARALLEL DO stmt AND stmt ... END
func (p *Parser) parseParallel(line, col int) (*Node, error) {
	if _, err := p.expect(TokDo); err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeParallel, Line: line, Col: col}
	for {
		p.skipNewlines()
		if p.peek().Kind == TokEnd || p.peek().Kind == TokEOF {
			break
		}
		stmt, err := p.parseStatement()
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, stmt)
		// consume optional "and" between parallel branches
		if p.peek().Kind == TokAnd {
			p.consumeNonNewline()
		}
	}
	if _, err := p.expect(TokEnd); err != nil {
		return nil, err
	}
	return n, nil
}

// parseCall: CALL module.function(args...)
// Supports: call math.sqrt(x), call string.upper(x), call date.now(), call json.parse("f")
func (p *Parser) parseCall(line, col int) (*Node, error) {
	// Expect an identifier (module)
	modTok := p.peek()
	if modTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected module name after 'call', got %s",
			modTok.Line, modTok.Col, modTok.Kind)
	}
	p.consumeNonNewline()
	module := modTok.Lexeme

	// Expect dot -- treated as an IDENT containing "." in some contexts.
	// We handle it by peeking at the raw lexeme.
	dotTok := p.peek()
	if dotTok.Kind != TokIdent || !isDot(dotTok.Lexeme) {
		return nil, fmt.Errorf("L%d:C%d: expected '.function' after module name", dotTok.Line, dotTok.Col)
	}
	// The lexer produces identifiers; "math.sqrt" would be tokenised as one
	// word because '.' is not a letter. So actually, handle "module.func" as
	// a single IDENT if the whole thing is one token, otherwise expect two.
	// Try: if module contains '.', split it.
	var funcName string
	if idx := indexDot(module); idx >= 0 {
		funcName = module[idx+1:]
		module = module[:idx]
	} else {
		// expect next token to be the function name (dotTok carries it)
		p.consumeNonNewline()
		funcName = dotTok.Lexeme
	}

	n := &Node{Kind: NodeCall, SVal: module, SVal2: funcName, Line: line, Col: col}

	// Parse optional argument list in parentheses ( expr, expr, ... )
	// We tolerate missing parens too.
	if p.peek().Kind == TokIdent && p.peek().Lexeme == "(" {
		p.consumeNonNewline()
		for p.peek().Kind != TokEOF {
			if p.peek().Lexeme == ")" {
				p.consumeNonNewline()
				break
			}
			arg, err := p.parseArithExpr()
			if err != nil {
				return nil, err
			}
			n.Children = append(n.Children, arg)
			if p.peek().Lexeme == "," {
				p.consumeNonNewline()
			}
		}
	} else {
		// Accept a single argument without parentheses
		tok := p.peek()
		if tok.Kind == TokString || tok.Kind == TokNumber || tok.Kind == TokIdent {
			arg, err := p.parseAtomExpr()
			if err == nil {
				n.Children = append(n.Children, arg)
			}
		}
	}
	return n, nil
}

func isDot(s string) bool { return s == "." }
func indexDot(s string) int {
	for i, c := range s {
		if c == '.' {
			return i
		}
	}
	return -1
}

// -----------------------------------------------------------------------
// New general-purpose statement parsers
// -----------------------------------------------------------------------

// parseReturn: RETURN expr
func (p *Parser) parseReturn(line, col int) (*Node, error) {
	n := &Node{Kind: NodeReturn, Line: line, Col: col}
	// A bare "return" (no expression) is allowed — defaults to 0/empty.
	tok := p.peek()
	notExprStart := tok.Kind == TokEnd || tok.Kind == TokElse ||
		tok.Kind == TokEOF || tok.Kind == TokNewline
	if !notExprStart {
		val, err := p.parseArithExpr()
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, val)
	}
	return n, nil
}

// parsePush: PUSH expr ONTO var
func (p *Parser) parsePush(line, col int) (*Node, error) {
	val, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokOnto); err != nil {
		return nil, err
	}
	varTok := p.peek()
	if varTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected list variable name, got %s",
			varTok.Line, varTok.Col, varTok.Kind)
	}
	p.consumeNonNewline()
	n := &Node{Kind: NodeListAppend, SVal: varTok.Lexeme, Line: line, Col: col}
	n.Children = append(n.Children, val)
	return n, nil
}

// parsePop: POP FROM var
func (p *Parser) parsePop(line, col int) (*Node, error) {
	if _, err := p.expect(TokFrom); err != nil {
		return nil, err
	}
	varTok := p.peek()
	if varTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected list variable name, got %s",
			varTok.Line, varTok.Col, varTok.Kind)
	}
	p.consumeNonNewline()
	return &Node{Kind: NodeListPop, SVal: varTok.Lexeme, Line: line, Col: col}, nil
}

// parseGet: GET ITEM N FROM var  |  GET KEY "k" FROM var
func (p *Parser) parseGet(line, col int) (*Node, error) {
	tok := p.peek()
	switch tok.Kind {
	case TokItem, TokIndex:
		// GET ITEM N FROM var
		p.consumeNonNewline()
		idx, err := p.parseArithExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokFrom); err != nil {
			return nil, err
		}
		varTok := p.peek()
		if varTok.Kind != TokIdent {
			return nil, fmt.Errorf("L%d:C%d: expected list variable, got %s", varTok.Line, varTok.Col, varTok.Kind)
		}
		p.consumeNonNewline()
		// This is an expression-as-statement; wrap it as a print for now.
		// Usually this would be: set x to get item N from list
		n := &Node{Kind: NodeListGet, SVal: varTok.Lexeme, Line: line, Col: col}
		n.Children = append(n.Children, idx)
		return n, nil
	case TokKey:
		// GET KEY "k" FROM var
		p.consumeNonNewline()
		keyExpr, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokFrom); err != nil {
			return nil, err
		}
		varTok := p.peek()
		if varTok.Kind != TokIdent {
			return nil, fmt.Errorf("L%d:C%d: expected map variable, got %s", varTok.Line, varTok.Col, varTok.Kind)
		}
		p.consumeNonNewline()
		n := &Node{Kind: NodeMapGet, SVal: varTok.Lexeme, Line: line, Col: col}
		n.Children = append(n.Children, keyExpr)
		return n, nil
	default:
		return nil, fmt.Errorf("L%d:C%d: expected 'item' or 'key' after 'get', got %s",
			tok.Line, tok.Col, tok.Kind)
	}
}

// parseMapSet: SET KEY "k" IN var TO val
// This is a variant of parseSetVar triggered when "set key" is seen.
func (p *Parser) parseMapSetStmt(line, col int) (*Node, error) {
	// Already consumed SET; check if next is KEY
	if _, err := p.expect(TokKey); err != nil {
		return nil, err
	}
	keyExpr, err := p.parseAtomExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokIn); err != nil {
		return nil, err
	}
	varTok := p.peek()
	if varTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected map variable, got %s", varTok.Line, varTok.Col, varTok.Kind)
	}
	p.consumeNonNewline()
	if _, err := p.expect(TokTo); err != nil {
		return nil, err
	}
	val, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeMapSet, SVal: varTok.Lexeme, Line: line, Col: col}
	n.Children = append(n.Children, keyExpr, val)
	return n, nil
}

// parseRemove: REMOVE KEY "k" FROM var
func (p *Parser) parseRemove(line, col int) (*Node, error) {
	if _, err := p.expect(TokKey); err != nil {
		return nil, err
	}
	keyExpr, err := p.parseAtomExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokFrom); err != nil {
		return nil, err
	}
	varTok := p.peek()
	if varTok.Kind != TokIdent {
		return nil, fmt.Errorf("L%d:C%d: expected map variable, got %s", varTok.Line, varTok.Col, varTok.Kind)
	}
	p.consumeNonNewline()
	n := &Node{Kind: NodeMapDel, SVal: varTok.Lexeme, Line: line, Col: col}
	n.Children = append(n.Children, keyExpr)
	return n, nil
}

// parseTryCatch: TRY block CATCH [ERROR [AS varname]] block END
func (p *Parser) parseTryCatch(line, col int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxNestDepth {
		return nil, fmt.Errorf("L%d:C%d: maximum nesting depth (%d) exceeded", line, col, maxNestDepth)
	}
	tryBlock, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokCatch); err != nil {
		return nil, err
	}
	// optional: error [as varname]
	errVar := "_err"
	if p.peek().Kind == TokError {
		p.consumeNonNewline()
		if p.peek().Kind == TokAs {
			p.consumeNonNewline()
			vt := p.peek()
			if vt.Kind == TokIdent {
				errVar = vt.Lexeme
				p.consumeNonNewline()
			}
		}
	}
	catchBlock, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokEnd); err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeTryCatch, SVal: errVar, Line: line, Col: col}
	n.Children = append(n.Children, tryBlock, catchBlock)
	return n, nil
}

// parseConcurrently: CONCURRENTLY [WITH TIMEOUT N SECONDS] body DONE
// Implements the structured-concurrency nursery pattern.
func (p *Parser) parseConcurrently(line, col int) (*Node, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxNestDepth {
		return nil, fmt.Errorf("L%d:C%d: maximum nesting depth (%d) exceeded", line, col, maxNestDepth)
	}

	n := &Node{Kind: NodeConcurrently, Line: line, Col: col}

	// optional: WITH TIMEOUT N [SECONDS]
	if p.peek().Kind == TokWith {
		p.consumeNonNewline()
		// expect the identifier "timeout"
		timeoutKw := p.peek()
		if timeoutKw.Kind != TokIdent || strings.ToLower(timeoutKw.Lexeme) != "timeout" {
			return nil, fmt.Errorf("L%d:C%d: expected 'timeout' after 'with', got %q",
				timeoutKw.Line, timeoutKw.Col, timeoutKw.Lexeme)
		}
		p.consumeNonNewline()
		numTok, err := p.expect(TokNumber)
		if err != nil {
			return nil, fmt.Errorf("L%d: concurrently: expected timeout number: %w", line, err)
		}
		if v, convErr := strconv.ParseFloat(numTok.Lexeme, 64); convErr == nil {
			n.NVal = v
		}
		// optional keyword "seconds"
		if p.peek().Kind == TokSeconds {
			p.consumeNonNewline()
		}
	}

	// Parse body: statements separated by optional `and` until `done`.
	for {
		p.skipNewlines()
		if p.peek().Kind == TokDone || p.peek().Kind == TokEOF {
			break
		}
		// consume optional `and` separator between branches
		if p.peek().Kind == TokAnd {
			p.consumeNonNewline()
			p.skipNewlines()
			continue
		}
		stmt, err := p.parseStatement()
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, stmt)
	}

	if _, err := p.expect(TokDone); err != nil {
		return nil, fmt.Errorf("L%d: concurrently: missing 'done': %w", line, err)
	}
	return n, nil
}

// parseThrow: THROW expr
func (p *Parser) parseThrow(line, col int) (*Node, error) {
	msg, err := p.parseArithExpr()
	if err != nil {
		return nil, err
	}
	n := &Node{Kind: NodeThrow, Line: line, Col: col}
	n.Children = append(n.Children, msg)
	return n, nil
}

// parsePrepare handles: prepare "name" as[:]  stmts  end
func (p *Parser) parsePrepare(line, col int) (*Node, error) {
	// consume optional "as" / "as:"
	nameTok, err := p.expect(TokString)
	if err != nil {
		return nil, fmt.Errorf("L%d: prepare: expected name string: %w", line, err)
	}
	if p.peek().Kind == TokAs {
		p.consumeNonNewline()
	}
	// consume optional colon-like marker stored as Ident ":"
	if p.peek().Lexeme == ":" {
		p.consumeNonNewline()
	}
	body, err := p.parseBlock()
	if err != nil {
		return nil, fmt.Errorf("L%d: prepare %q body: %w", line, nameTok.Lexeme, err)
	}
	n := &Node{Kind: NodePrepare, SVal: nameTok.Lexeme, Line: line, Col: col}
	n.Children = []*Node{body}
	return n, nil
}

// parseExecute handles: execute "name"
func (p *Parser) parseExecute(line, col int) (*Node, error) {
	nameTok, err := p.expect(TokString)
	if err != nil {
		return nil, fmt.Errorf("L%d: execute: expected name string: %w", line, err)
	}
	return &Node{Kind: NodeExecute, SVal: nameTok.Lexeme, Line: line, Col: col}, nil
}

// -----------------------------------------------------------------------
// parseStatement – dispatch on leading keyword
// -----------------------------------------------------------------------

func (p *Parser) parseStatement() (*Node, error) {
	tok := p.peek()
	line, col := tok.Line, tok.Col

	// Attempt a helpful suggestion for common misspellings.
	suggestion := didYouMean(tok.Lexeme)

	switch tok.Kind {
	case TokCopy:
		p.consumeNonNewline()
		return p.parseCopy(line, col)
	case TokMove:
		p.consumeNonNewline()
		return p.parseMove(line, col)
	case TokDelete:
		p.consumeNonNewline()
		return p.parseDelete(line, col)
	case TokList:
		p.consumeNonNewline()
		return p.parseList(line, col)
	case TokShow:
		p.consumeNonNewline()
		return p.parseShow(line, col)
	case TokPrint:
		p.consumeNonNewline()
		return p.parsePrint(line, col)
	case TokCreate:
		p.consumeNonNewline()
		return p.parseCreateDir(line, col)
	case TokWhen:
		p.consumeNonNewline()
		return p.parseWhen(line, col)
	case TokSet:
		p.consumeNonNewline()
		// "set key …" → map-set statement, "set <ident> …" → variable assignment
		if p.peek().Kind == TokKey {
			return p.parseMapSetStmt(line, col)
		}
		return p.parseSetVar(line, col)
	case TokIf:
		p.consumeNonNewline()
		return p.parseIfElse(line, col)
	case TokRepeat:
		p.consumeNonNewline()
		return p.parseRepeat(line, col)
	case TokFor:
		p.consumeNonNewline()
		return p.parseForEach(line, col)
	case TokRun:
		p.consumeNonNewline()
		return p.parseRunTask(line, col)
	case TokWrite:
		p.consumeNonNewline()
		return p.parseWrite(line, col)
	case TokAppend:
		p.consumeNonNewline()
		return p.parseAppend(line, col)
	case TokCount:
		p.consumeNonNewline()
		return p.parseCount(line, col)
	case TokGroup:
		p.consumeNonNewline()
		return p.parseGroupBy(line, col)
	case TokJoin:
		p.consumeNonNewline()
		return p.parseJoin(line, col)
	case TokFetch:
		p.consumeNonNewline()
		return p.parseFetch(line, col)
	case TokCompress:
		p.consumeNonNewline()
		return p.parseCompress(line, col)
	case TokImport:
		p.consumeNonNewline()
		return p.parseImport(line, col)
	case TokDebug:
		p.consumeNonNewline()
		return p.parseDebug(line, col)
	case TokParallel:
		p.consumeNonNewline()
		return p.parseParallel(line, col)
	case TokCall:
		p.consumeNonNewline()
		return p.parseCall(line, col)
	case TokPrepare:
		p.consumeNonNewline()
		return p.parsePrepare(line, col)
	case TokExecute:
		p.consumeNonNewline()
		return p.parseExecute(line, col)
	case TokAllow:
		p.consumeNonNewline()
		return p.parseAllow(line, col)
	// ---- General-purpose language extensions ----
	case TokReturn:
		p.consumeNonNewline()
		return p.parseReturn(line, col)
	case TokGet:
		p.consumeNonNewline()
		return p.parseGet(line, col)
	case TokPush:
		p.consumeNonNewline()
		return p.parsePush(line, col)
	case TokPop:
		p.consumeNonNewline()
		return p.parsePop(line, col)
	case TokAt:
		// "at N of list" as an expression-statement (rare, but allow)
		p.consumeNonNewline()
		idx, err := p.parseAtomExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokOf); err != nil {
			return nil, err
		}
		varTok := p.peek()
		if varTok.Kind != TokIdent {
			return nil, fmt.Errorf("L%d:C%d: expected list variable, got %s", varTok.Line, varTok.Col, varTok.Kind)
		}
		p.consumeNonNewline()
		n := &Node{Kind: NodeListGet, SVal: varTok.Lexeme, Line: line, Col: col}
		n.Children = append(n.Children, idx)
		return n, nil
	case TokRemove:
		p.consumeNonNewline()
		return p.parseRemove(line, col)
	case TokTry:
		p.consumeNonNewline()
		return p.parseTryCatch(line, col)
	case TokThrow:
		p.consumeNonNewline()
		return p.parseThrow(line, col)
	case TokConcurrently:
		p.consumeNonNewline()
		return p.parseConcurrently(line, col)
	case TokSchema:
		p.consumeNonNewline()
		return p.parseSchema(line, col)
	case TokModule:
		p.consumeNonNewline()
		return p.parseModule(line, col)
	// ---- Feature v2 statements ----
	case TokWhile:
		p.consumeNonNewline()
		return p.parseWhile(line, col)
	case TokRead:
		p.consumeNonNewline()
		return p.parseRead(line, col)
	case TokAsk:
		p.consumeNonNewline()
		return p.parseAsk(line, col)
	case TokMatch:
		p.consumeNonNewline()
		return p.parseMatch(line, col)
	case TokPost:
		p.consumeNonNewline()
		return p.parseHttpReq("POST", line, col)
	case TokAssert:
		p.consumeNonNewline()
		return p.parseAssert(line, col)
	case TokLog:
		p.consumeNonNewline()
		return p.parseLog(line, col)
	case TokSleep:
		p.consumeNonNewline()
		return p.parseSleep(line, col)
	case TokTest:
		p.consumeNonNewline()
		return p.parseTestBlock(line, col)
	case TokDefine:
		p.consumeNonNewline()
		// check for "define constant ..."
		if p.peek().Kind == TokConstant {
			p.consumeNonNewline()
			return p.parseConstant(line, col)
		}
		return p.parseDefineTask(line, col)
	default:
		if suggestion != "" {
			return nil, fmt.Errorf("L%d:C%d: unexpected token %s %q at start of statement (did you mean '%s'?)",
				tok.Line, tok.Col, tok.Kind, tok.Lexeme, suggestion)
		}
		return nil, fmt.Errorf("L%d:C%d: unexpected token %s %q at start of statement",
			tok.Line, tok.Col, tok.Kind, tok.Lexeme)
	}
}

// didYouMean returns a suggestion for common typos.
func didYouMean(word string) string {
	suggestions := map[string]string{
		"cpy": "copy", "cpoy": "copy", "mve": "move",
		"delet": "delete", "delte": "delete",
		"lst": "list", "lis": "list",
		"pint": "print", "prnt": "print",
		"witre": "write", "apend": "append",
	}
	return suggestions[strings.ToLower(word)]
}

// -----------------------------------------------------------------------
// Parse – top-level entry point
// -----------------------------------------------------------------------

// Parse converts the token stream into a NodeProgram AST root.
// skipToNextStatement advances the token cursor until it sits at a token
// that plausibly begins a new top-level statement, or at EOF.
// This is used for error recovery in ParseAll.
func (p *Parser) skipToNextStatement() {
	statementStarters := map[TokenKind]bool{
		TokSet: true, TokCopy: true, TokMove: true, TokDelete: true,
		TokList: true, TokShow: true, TokPrint: true, TokCreate: true,
		TokIf: true, TokRepeat: true, TokFor: true, TokDefine: true,
		TokRun: true, TokWrite: true, TokAppend: true, TokFetch: true,
		TokCompress: true, TokImport: true, TokDebug: true,
		TokParallel: true, TokCall: true, TokCount: true,
		TokGroup: true, TokJoin: true, TokWhen: true,
		TokPrepare: true, TokExecute: true,
		TokReturn: true, TokPush: true, TokPop: true,
		TokGet: true, TokRemove: true, TokTry: true, TokThrow: true,
		// Feature v2
		TokWhile: true, TokRead: true, TokAsk: true, TokMatch: true,
		TokPost: true, TokAssert: true, TokLog: true, TokSleep: true,
		TokTest: true,
	}
	for p.pos < len(p.tokens) {
		tok := p.tokens[p.pos]
		if tok.Kind == TokEOF {
			break
		}
		if tok.Kind == TokNewline {
			p.pos++
			// After a newline, check if the next non-newline is a starter.
			i := p.pos
			for i < len(p.tokens) && p.tokens[i].Kind == TokNewline {
				i++
			}
			if i < len(p.tokens) && statementStarters[p.tokens[i].Kind] {
				p.pos = i
				return
			}
			continue
		}
		if statementStarters[tok.Kind] {
			return
		}
		p.pos++
	}
}

// ParseAll parses the entire token stream with error recovery.
// Unlike Parse which stops at the first error, ParseAll continues after each
// bad statement, collects all errors, and returns the partial AST alongside
// them. Programs with errors can still be analysed (e.g. by --check).
func (p *Parser) ParseAll() (*Node, []error) {
	root := &Node{Kind: NodeProgram}
	var errs []error
	for {
		p.skipNewlines()
		if p.peek().Kind == TokEOF {
			break
		}
		savedPos := p.pos
		stmt, err := p.parseStatement()
		if err != nil {
			errs = append(errs, err)
			// If pos didn't advance (pathological), force it forward to avoid
			// an infinite loop.
			if p.pos == savedPos {
				p.pos++
			}
			p.skipToNextStatement()
			continue
		}
		if stmt.Kind == NodeBlock {
			root.Children = append(root.Children, stmt.Children...)
		} else {
			root.Children = append(root.Children, stmt)
		}
		p.skipNewlines()
	}
	return root, errs
}

func (p *Parser) Parse() (*Node, error) {
	root := &Node{Kind: NodeProgram}
	for {
		p.skipNewlines()
		if p.peek().Kind == TokEOF {
			break
		}
		stmt, err := p.parseStatement()
		if err != nil {
			return nil, err
		}
		// Flatten imported blocks directly into the program.
		if stmt.Kind == NodeBlock {
			root.Children = append(root.Children, stmt.Children...)
		} else {
			root.Children = append(root.Children, stmt)
		}
		p.skipNewlines()
	}
	return root, nil
}

// ParseSource is a convenience wrapper: tokenise then parse.
func ParseSource(src string) (*Node, error) {
	tokens, err := TokenizeSource(src)
	if err != nil {
		return nil, err
	}
	return NewParser(tokens).Parse()
}

// ParseFile reads a file by path, tokenises, and parses it.
func ParseFile(path string) (*Node, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	tokens, err := TokenizeSource(string(raw))
	if err != nil {
		return nil, err
	}
	return NewParserWithDir(tokens, filepath.Dir(path)).Parse()
}

// parseTestBlock: test "name" do\n...\nend
// Children[0] = body block
func (p *Parser) parseTestBlock(line, col int) (*Node, error) {
	// expect string name
	nameTok := p.peek()
	var name string
	switch nameTok.Kind {
	case TokString, TokIdent:
		name = nameTok.Lexeme
		p.consumeNonNewline()
	default:
		name = fmt.Sprintf("test@L%d", line)
	}
	// skip optional "do"
	if p.peek().Kind == TokDo {
		p.consumeNonNewline()
	}
	// consume newline
	for p.peek().Kind == TokNewline {
		p.pos++
	}
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	// expect "end"
	if p.peek().Kind == TokEnd {
		p.consumeNonNewline()
	}
	n := &Node{Kind: NodeTest, SVal: name, Line: line, Col: col}
	n.Children = []*Node{body}
	return n, nil
}
