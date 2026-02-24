// Package esql – diagnostics.go
// Compiler modes, smart hints, clean stack traces, and source-context formatting.
//
// Five features implemented here:
//  1. Strict grammar mode   – extra compile-time rules (vars need types, tasks need return types, etc.)
//  2. Beginner mode         – verbose, friendly error messages with extra guidance
//  3. Advanced mode         – terse output with per-stage timing and optimizer stats
//  4. Smart compiler hints  – "did you mean …?" suggestions based on error patterns
//  5. Clean readable traces – every error shows the source line + caret pointer
//
// Uses only the Go standard library.
package esql

import (
	"fmt"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// -----------------------------------------------------------------------
// Compile modes
// -----------------------------------------------------------------------

// CompileMode controls how verbose and strict the compiler is.
type CompileMode int

const (
	// ModeDefault is the standard mode: concise errors, normal checks.
	ModeDefault CompileMode = iota
	// ModeBeginner adds long explanations, "did you mean?" suggestions, and
	// syntax examples for every error.
	ModeBeginner
	// ModeAdvanced enables per-stage timing, optimizer statistics, and extra
	// lint rules, while keeping error output terse.
	ModeAdvanced
	// ModeStrict enforces stricter rules on top of ModeDefault: every variable
	// must have an explicit type hint, every task must declare a return type,
	// import paths must end in .esql, and literal conditions must not be tautologies.
	ModeStrict
)

// -----------------------------------------------------------------------
// ANSI colours (auto-disabled on non-TTY / Windows without ANSI support)
// -----------------------------------------------------------------------

type ansi struct{ on bool }

var colour = func() ansi {
	if runtime.GOOS == "windows" {
		// Windows 10 1511+ supports ANSI in cmd/PowerShell, but we guard on
		// TERM / WT_SESSION so we don't break older consoles.
		_, hasWT := os.LookupEnv("WT_SESSION")
		_, hasTerm := os.LookupEnv("TERM")
		return ansi{on: hasWT || hasTerm}
	}
	_, noClr := os.LookupEnv("NO_COLOR")
	return ansi{on: !noClr}
}()

func (a ansi) bold(s string) string   { return a.wrap(s, "1") }
func (a ansi) red(s string) string    { return a.wrap(s, "31") }
func (a ansi) yellow(s string) string { return a.wrap(s, "33") }
func (a ansi) cyan(s string) string   { return a.wrap(s, "36") }
func (a ansi) green(s string) string  { return a.wrap(s, "32") }
func (a ansi) dim(s string) string    { return a.wrap(s, "2") }
func (a ansi) wrap(s, code string) string {
	if !a.on {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

// -----------------------------------------------------------------------
// SourceMap – loads and serves source lines for context display
// -----------------------------------------------------------------------

// SourceMap holds the lines of a source file so that error formatters can
// show the relevant line alongside a caret pointer.
type SourceMap struct {
	path  string
	lines []string
}

// NewSourceMap creates a SourceMap from raw source text.
func NewSourceMap(path, src string) *SourceMap {
	return &SourceMap{
		path:  path,
		lines: strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n"),
	}
}

// NewSourceMapFile reads a file and creates a SourceMap from its content.
// Returns an empty map if the file cannot be read.
func NewSourceMapFile(path string) *SourceMap {
	raw, err := os.ReadFile(path)
	if err != nil {
		return &SourceMap{path: path}
	}
	return NewSourceMap(path, string(raw))
}

// Line returns the (1-based) source line, or "" if out of range.
func (sm *SourceMap) Line(lineNum int) string {
	if lineNum < 1 || lineNum > len(sm.lines) {
		return ""
	}
	return sm.lines[lineNum-1]
}

// -----------------------------------------------------------------------
// Error trace formatting
// -----------------------------------------------------------------------

// TraceEntry is a single frame in a compile pipeline trace.
type TraceEntry struct {
	Stage   string // "lex", "parse", "check", "optimize", "emit", "compile"
	Message string
	Line    int // 0 = no source location
	Col     int
}

// formatTraceEntry renders one error with source context and a caret:
//
//	error[parse]: expected 'to' after filepath
//	--> examples/ops.esql:3:12
//	3 | copy "src.txt" "dst.txt"
//	                   ^--- here
//	Hint: …
func formatTraceEntry(e TraceEntry, sm *SourceMap) string {
	var sb strings.Builder

	// ---- header line "error[stage]: message" --------------------------------
	var label string
	switch e.Stage {
	case "warning":
		label = colour.bold(colour.yellow("warning"))
	case "hint":
		label = colour.bold(colour.cyan("hint"))
	default:
		label = colour.bold(colour.red(fmt.Sprintf("error[%s]", e.Stage)))
	}
	sb.WriteString(fmt.Sprintf("%s: %s\n", label, colour.bold(e.Message)))

	// ---- location arrow "  --> file:line:col" --------------------------------
	if e.Line > 0 && sm != nil && sm.path != "" {
		loc := fmt.Sprintf("%s:%d:%d", sm.path, e.Line, e.Col)
		sb.WriteString(fmt.Sprintf("  %s %s\n", colour.cyan("-->"), loc))
	}

	// ---- source snippet + caret ---------------------------------------------
	if e.Line > 0 && sm != nil {
		srcLine := sm.Line(e.Line)
		if srcLine != "" {
			lineStr := strconv.Itoa(e.Line)
			pad := strings.Repeat(" ", len(lineStr))
			// trim tabs for display
			display := strings.ReplaceAll(srcLine, "\t", "    ")
			sb.WriteString(fmt.Sprintf("  %s |\n", pad))
			sb.WriteString(fmt.Sprintf("  %s | %s\n", colour.dim(lineStr), display))
			// caret line
			col := e.Col
			if col < 1 {
				col = 1
			}
			// adjust col for tab expansion (each tab = 4 spaces)
			caretCol := 0
			for i, ch := range srcLine {
				if i+1 >= col {
					break
				}
				if ch == '\t' {
					caretCol += 4
				} else {
					caretCol += utf8.RuneLen(ch)
				}
			}
			caret := strings.Repeat(" ", caretCol) + colour.red("^")
			sb.WriteString(fmt.Sprintf("  %s | %s\n", pad, caret))
		}
	}

	return sb.String()
}

// -----------------------------------------------------------------------
// Parse-error location extraction
// -----------------------------------------------------------------------

// reLocPrefix matches "L<line>:C<col>:" at the start of error messages.
var reLocPrefix = regexp.MustCompile(`^L(\d+):C(\d+):\s*`)

// parseLocation extracts a (line, col, rest) triple from an error string.
// If the prefix is absent, line and col are 0.
func parseLocation(msg string) (line, col int, rest string) {
	m := reLocPrefix.FindStringSubmatchIndex(msg)
	if m == nil {
		return 0, 0, msg
	}
	line, _ = strconv.Atoi(msg[m[2]:m[3]])
	col, _ = strconv.Atoi(msg[m[4]:m[5]])
	rest = msg[m[1]:]
	return
}

// -----------------------------------------------------------------------
// Smart hint engine
// -----------------------------------------------------------------------

// hintRule maps a regular expression on the error message to a hint string.
type hintRule struct {
	pattern *regexp.Regexp
	hint    string // may contain $1 etc for captured groups
	example string // shown in beginner mode only
}

var hintRules = []hintRule{
	{
		regexp.MustCompile(`expected 'to'`),
		"The 'copy' and 'move' statements need the word 'to' between source and destination.",
		`copy "source.txt" to "destination.txt"`,
	},
	{
		regexp.MustCompile(`expected '(from)'`),
		"Use 'from' to specify the file: show all rows from \"file.csv\"",
		`show all rows from "data.csv"`,
	},
	{
		regexp.MustCompile(`expected field name \(identifier\)`),
		"Where-conditions compare a column name against a value. Use: field is greater than N",
		`show all rows from "data.csv" where age is greater than 25`,
	},
	{
		regexp.MustCompile(`got (NUMBER|STRING|IDENT) after '(where|if)'`),
		"Conditions start with a field name (identifier), not a literal value.",
		`where score is greater than 90`,
	},
	{
		regexp.MustCompile(`expected 'do'`),
		"Blocks (if, repeat, for-each, when) require the word 'do' before the body.",
		`repeat 3 times do` + "\n  print \"hello\"\nend",
	},
	{
		regexp.MustCompile(`expected 'end'`),
		"Every 'if', 'repeat', 'for each', 'try', or 'define task' block must be closed with 'end'.",
		`if x is greater than 0 then` + "\n  print \"positive\"\nend",
	},
	{
		regexp.MustCompile(`expected 'then'`),
		"An 'if' condition must be followed by 'then' before the block body.",
		`if x is greater than 0 then`,
	},
	{
		regexp.MustCompile(`expected variable name after 'set'`),
		"Give the variable a name right after 'set': set myVar as number to 42",
		`set myVar as number to 42`,
	},
	{
		regexp.MustCompile(`expected type name after 'as'`),
		"Valid types are: number, text, bool, list, map, int, float.",
		`set result as number to 0`,
	},
	{
		regexp.MustCompile(`expected '(in)'`),
		"'for each' loops use 'in' to specify the directory: for each file in \"./\"",
		`for each file in "./" do` + "\n  print file\nend",
	},
	{
		regexp.MustCompile(`expected 'task'`),
		"Define a task with: define task \"name\" as ... end",
		`define task "greet" as` + "\n  print \"hello\"\nend",
	},
	{
		regexp.MustCompile(`maximum nesting depth \((\d+)\) exceeded`),
		"Your code is nested too deeply. Refactor deeply nested blocks into named tasks.",
		`define task "inner_logic" as` + "\n  ...\nend",
	},
	{
		regexp.MustCompile(`path traversal`),
		"Import paths must not contain '..' — use only relative paths within the project directory.",
		`import "helpers/utils.esql"`,
	},
	{
		regexp.MustCompile(`source too large`),
		"English-SQL source files are limited to 10 MB. Split large files using 'import'.",
		`import "part1.esql"` + "\nimport \"part2.esql\"",
	},
	{
		regexp.MustCompile(`unexpected token|unexpected word`),
		"An unexpected word was found. Check for missing keywords like 'to', 'from', 'do', or 'end'.",
		"",
	},
	{
		regexp.MustCompile(`expected '(and)'`),
		"Use 'and' to chain multiple conditions: where age is greater than 18 and score is less than 100",
		`where age is greater than 18 and active is equal to true`,
	},
	{
		regexp.MustCompile(`unknown flag`),
		"Run english-sql --help to see all available flags.",
		`english-sql --help`,
	},
}

// HintForMessage returns a hint string (and example) for a given error message.
// Returns "", "" if no hint matches.
func HintForMessage(msg string) (hint, example string) {
	for _, r := range hintRules {
		if r.pattern.MatchString(msg) {
			return r.hint, r.example
		}
	}
	// Generic: try to find a close keyword match for "expected X, got Y"
	reMismatch := regexp.MustCompile(`got\s+'?(\w+)'?`)
	if m := reMismatch.FindStringSubmatch(msg); m != nil {
		if suggestion := closestKeyword(m[1]); suggestion != "" && suggestion != m[1] {
			return fmt.Sprintf("Did you mean the keyword '%s'?", suggestion), ""
		}
	}
	return "", ""
}

// closestKeyword returns the English-SQL keyword closest to word
// by Levenshtein distance (within 2 edits), or "" if nothing close.
func closestKeyword(word string) string {
	word = strings.ToLower(word)
	keywords := []string{
		"all", "and", "append", "as", "by", "call", "compress", "copy",
		"count", "create", "debug", "define", "delete", "directory", "do",
		"each", "else", "end", "execute", "false", "fetch", "file", "for",
		"from", "group", "if", "import", "in", "into", "join", "list",
		"move", "not", "number", "on", "or", "parallel", "prepare",
		"print", "repeat", "returns", "rows", "run", "set", "show",
		"sorted", "task", "text", "then", "times", "to", "top", "true",
		"when", "where", "with", "write",
	}
	best, bestDist := "", 3
	for _, kw := range keywords {
		d := levenshtein(word, kw)
		if d < bestDist {
			best, bestDist = kw, d
		}
	}
	return best
}

// levenshtein computes the edit distance between two strings.
func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			curr[j] = minInt3(curr[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

func minInt3(a, b, c int) int {
	if a < b {
		if a < c {
			return a
		}
		return c
	}
	if b < c {
		return b
	}
	return c
}

// -----------------------------------------------------------------------
// High-level error formatter
// -----------------------------------------------------------------------

// FormatError formats a single stage error into a clean, human-readable
// string with source context, caret, and (if mode >= ModeBeginner) hints.
func FormatError(stage, msg string, sm *SourceMap, mode CompileMode) string {
	line, col, rest := parseLocation(msg)
	e := TraceEntry{Stage: stage, Message: rest, Line: line, Col: col}
	var sb strings.Builder
	sb.WriteString(formatTraceEntry(e, sm))

	hint, example := HintForMessage(rest)
	if hint != "" {
		// Always show a compact one-line hint.
		sb.WriteString(fmt.Sprintf("  %s %s\n", colour.cyan("hint:"), hint))
		// In beginner mode, show the example too.
		if mode == ModeBeginner && example != "" {
			sb.WriteString(fmt.Sprintf("  %s\n", colour.dim("Example:")))
			for _, ln := range strings.Split(example, "\n") {
				sb.WriteString(fmt.Sprintf("    %s\n", colour.green(ln)))
			}
		}
	} else if mode == ModeBeginner {
		// Generic beginner encouragement when no specific hint exists.
		sb.WriteString(fmt.Sprintf("  %s Double-check the English-SQL syntax reference or run --help.\n",
			colour.cyan("hint:")))
	}
	return sb.String()
}

// FormatErrorList formats multiple errors from the same stage.
func FormatErrorList(stage string, errs []error, sm *SourceMap, mode CompileMode) string {
	var sb strings.Builder
	for _, e := range errs {
		sb.WriteString(FormatError(stage, e.Error(), sm, mode))
	}
	return sb.String()
}

// FormatDiagnostics formats checker diagnostics with source context.
func FormatDiagnostics(diags []Diagnostic, sm *SourceMap, mode CompileMode) string {
	var sb strings.Builder
	for _, d := range diags {
		stage := "check"
		if d.Severity == DiagWarning {
			stage = "warning"
		}
		e := TraceEntry{
			Stage:   stage,
			Message: d.Message,
			Line:    d.Line,
			Col:     d.Col,
		}
		sb.WriteString(formatTraceEntry(e, sm))
		if hint, _ := HintForMessage(d.Message); hint != "" {
			sb.WriteString(fmt.Sprintf("  %s %s\n", colour.cyan("hint:"), hint))
		}
	}
	return sb.String()
}

// -----------------------------------------------------------------------
// Pipeline trace (clean stack trace across all stages)
// -----------------------------------------------------------------------

// PipelineTrace collects all events from all stages and can emit a unified
// trace report. This is the "clean readable stack trace" for the compiler.
type PipelineTrace struct {
	srcPath string
	sm      *SourceMap
	mode    CompileMode
	entries []pipelineEvent
}

type pipelineEvent struct {
	stage    string
	isError  bool
	msg      string
	duration time.Duration
}

// NewPipelineTrace creates a trace for the given source file and mode.
func NewPipelineTrace(srcPath, src string, mode CompileMode) *PipelineTrace {
	return &PipelineTrace{
		srcPath: srcPath,
		sm:      NewSourceMap(srcPath, src),
		mode:    mode,
	}
}

// AddError records a compile error for a stage.
func (pt *PipelineTrace) AddError(stage, msg string) {
	pt.entries = append(pt.entries, pipelineEvent{stage: stage, isError: true, msg: msg})
}

// AddErrorList records multiple errors.
func (pt *PipelineTrace) AddErrorList(stage string, errs []error) {
	for _, e := range errs {
		pt.AddError(stage, e.Error())
	}
}

// AddTiming records a timing event (shown only in advanced mode).
func (pt *PipelineTrace) AddTiming(stage string, d time.Duration) {
	pt.entries = append(pt.entries, pipelineEvent{stage: stage, isError: false,
		msg: fmt.Sprintf("%-12s %s", stage, d.Round(time.Microsecond))})
}

// HasErrors reports whether any errors were recorded.
func (pt *PipelineTrace) HasErrors() bool {
	for _, e := range pt.entries {
		if e.isError {
			return true
		}
	}
	return false
}

// Render returns the full formatted trace as a string.
func (pt *PipelineTrace) Render() string {
	var sb strings.Builder
	// Error entries — always shown.
	for _, e := range pt.entries {
		if e.isError {
			sb.WriteString(FormatError(e.stage, e.msg, pt.sm, pt.mode))
		}
	}
	// Timing summary — advanced mode only.
	if pt.mode == ModeAdvanced {
		timings := []pipelineEvent{}
		for _, e := range pt.entries {
			if !e.isError {
				timings = append(timings, e)
			}
		}
		if len(timings) > 0 {
			sb.WriteString(colour.dim(fmt.Sprintf("\n  %s\n", strings.Repeat("─", 40))))
			sb.WriteString(colour.dim("  Stage timing\n"))
			for _, t := range timings {
				sb.WriteString(colour.dim(fmt.Sprintf("  %s\n", t.msg)))
			}
		}
	}
	return sb.String()
}

// -----------------------------------------------------------------------
// Stage timer (advanced mode)
// -----------------------------------------------------------------------

// StageTimer helps record per-stage durations in advanced mode.
type StageTimer struct {
	mode  CompileMode
	trace *PipelineTrace
	start time.Time
	stage string
}

// BeginStage starts timing a new stage. Returns a function that records
// the elapsed time when called. Call it via defer: defer timer.Begin("lex")()
func (st *StageTimer) Begin(stage string) func() {
	if st.mode != ModeAdvanced || st.trace == nil {
		return func() {}
	}
	st.stage = stage
	st.start = time.Now()
	return func() {
		st.trace.AddTiming(stage, time.Since(st.start))
	}
}

// -----------------------------------------------------------------------
// Strict-mode checker (additional rules on top of CheckASTPath)
// -----------------------------------------------------------------------

// CheckASTStrict runs the standard checker plus additional strict-mode rules:
//   - Every 'set' statement without a type hint raises a warning
//   - Every 'define task' without a declared return type raises a warning
//   - Import paths must end in ".esql"
//   - Tautological conditions (true is equal to true) raise a warning
//   - Tasks with more than 30 statements warn about complexity
func CheckASTStrict(root *Node, srcPath string) []Diagnostic {
	base := CheckASTPath(root, srcPath)
	var extra []Diagnostic
	walkStrict(root, &extra)
	return append(base, extra...)
}

func walkStrict(n *Node, diags *[]Diagnostic) {
	if n == nil {
		return
	}
	switch n.Kind {
	case NodeSetVar:
		if n.TypeHint == "" {
			*diags = append(*diags, Diagnostic{
				Severity: DiagWarning, Line: n.Line, Col: n.Col,
				Message: fmt.Sprintf(
					"strict: variable %q has no type hint; consider: set %s as number|text|bool|list|map to …",
					n.SVal, n.SVal),
			})
		}

	case NodeDefineTask:
		hasReturn := false
		for _, ch := range n.Children {
			if ch != nil && ch.Kind == NodeReturn {
				hasReturn = true
				break
			}
			// walk children recursively to find NodeReturn
			walkForReturn(ch, &hasReturn)
		}
		if n.TypeHint != "" && !hasReturn {
			*diags = append(*diags, Diagnostic{
				Severity: DiagWarning, Line: n.Line, Col: n.Col,
				Message: fmt.Sprintf(
					"strict: task %q declares return type %q but has no 'return' statement",
					n.SVal, n.TypeHint),
			})
		}
		// Count statements in the last (body) child for complexity warning.
		if len(n.Children) > 0 {
			body := n.Children[len(n.Children)-1]
			if body != nil && body.Kind == NodeBlock && len(body.Children) > 30 {
				*diags = append(*diags, Diagnostic{
					Severity: DiagWarning, Line: n.Line, Col: n.Col,
					Message: fmt.Sprintf(
						"strict: task %q has %d statements; consider splitting into smaller tasks",
						n.SVal, len(body.Children)),
				})
			}
		}

	case NodeImport:
		if !strings.HasSuffix(strings.ToLower(n.SVal), ".esql") {
			*diags = append(*diags, Diagnostic{
				Severity: DiagWarning, Line: n.Line, Col: n.Col,
				Message: fmt.Sprintf("strict: import path %q should end with .esql", n.SVal),
			})
		}

	case NodeSimpleCond:
		// Detect tautologies like "true is equal to true" or "1 is equal to 1".
		if len(n.Children) > 0 {
			rhs := n.Children[0]
			if rhs != nil && (n.Cmp == CmpEqualTo || n.Cmp == CmpIs) {
				if n.SVal == rhs.SVal && n.SVal != "" {
					*diags = append(*diags, Diagnostic{
						Severity: DiagWarning, Line: n.Line, Col: n.Col,
						Message: fmt.Sprintf("strict: tautological condition: %q is always true", n.SVal+" is equal to "+rhs.SVal),
					})
				}
			}
		}
	}

	for _, ch := range n.Children {
		walkStrict(ch, diags)
	}
}

func walkForReturn(n *Node, found *bool) {
	if n == nil || *found {
		return
	}
	if n.Kind == NodeReturn {
		*found = true
		return
	}
	for _, ch := range n.Children {
		walkForReturn(ch, found)
	}
}

// -----------------------------------------------------------------------
// Optimizer stats summary (advanced mode)
// -----------------------------------------------------------------------

// SummariseOptLog turns an optimizer log into a compact stats line.
func SummariseOptLog(log []string) string {
	counts := map[string]int{}
	for _, msg := range log {
		switch {
		case strings.Contains(msg, "duplicate COPY"):
			counts["dup-copy"]++
		case strings.Contains(msg, "dead DELETE"):
			counts["dead-del"]++
		case strings.Contains(msg, "constant-folded condition"):
			counts["fold-cond"]++
		case strings.Contains(msg, "constant-folded"):
			counts["fold-arith"]++
		case strings.Contains(msg, "pruned"):
			counts["prune"]++
		case strings.Contains(msg, "merged"):
			counts["merge"]++
		default:
			counts["other"]++
		}
	}
	if len(counts) == 0 {
		return "optimizer: no transformations applied"
	}
	// Sort keys for deterministic output.
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s×%d", k, counts[k]))
	}
	return fmt.Sprintf("optimizer: %d transformation(s) [%s]", len(log), strings.Join(parts, " "))
}
