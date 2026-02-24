// Package esql – checker.go
// Static analysis pass: runs after parsing, before codegen.
// Reports issues as structured Diagnostic values so the caller can print them
// all at once.
//
// Checks performed:
//  1. Division/modulo by zero  – constant 0 denominator in arithmetic
//  2. Empty task body          – a define-task block with no statements
//  3. Unreachable code         – statements after an exit() call in a block
//  4. Zero-iteration repeat    – repeat 0 times (loop body is dead code)
//  5. Empty parallel           – parallel block with zero branches
//  6. Self-import              – import path matching the current source file
//  7. Assigned-never-read      – set variable that is never referenced again
//  8. Reassigned-before-read   – variable overwritten before previous value consumed
package esql

import (
	"fmt"
	"strings"
)

// -----------------------------------------------------------------------
// Diagnostic
// -----------------------------------------------------------------------

// DiagSeverity indicates whether a diagnostic is an error or a warning.
type DiagSeverity int

const (
	DiagError   DiagSeverity = iota
	DiagWarning DiagSeverity = iota
)

// Diagnostic is a single static-analysis finding.
type Diagnostic struct {
	Severity DiagSeverity
	Line     int
	Col      int
	Message  string
}

func (d Diagnostic) String() string {
	kind := "error"
	if d.Severity == DiagWarning {
		kind = "warning"
	}
	if d.Line > 0 {
		return fmt.Sprintf("L%d:%d: %s: %s", d.Line, d.Col, kind, d.Message)
	}
	return fmt.Sprintf("%s: %s", kind, d.Message)
}

// -----------------------------------------------------------------------
// Checker
// -----------------------------------------------------------------------

type checker struct {
	diags   []Diagnostic
	srcPath string
	// assigned[name] = line of the most-recent set-var for that name
	assigned map[string]int
	// readAfter[name] = true once the variable is used anywhere after assignment
	readAfter map[string]bool
}

// CheckAST performs static analysis on root and returns all diagnostics.
func CheckAST(root *Node) []Diagnostic {
	return CheckASTPath(root, "")
}

// CheckASTPath is like CheckAST but also checks for self-imports.
func CheckASTPath(root *Node, srcPath string) []Diagnostic {
	c := &checker{
		srcPath:   srcPath,
		assigned:  map[string]int{},
		readAfter: map[string]bool{},
	}
	c.walkBlock(root)
	c.flushAssignedNeverRead()
	// Security sweep: literal path traversal and shell-unsafe URLs.
	return append(c.diags, checkInputSafety(root)...)
}

// -----------------------------------------------------------------------
// Diagnostic helpers
// -----------------------------------------------------------------------

func (c *checker) errorf(n *Node, format string, args ...interface{}) {
	line, col := 0, 0
	if n != nil {
		line, col = n.Line, n.Col
	}
	c.diags = append(c.diags, Diagnostic{
		Severity: DiagError, Line: line, Col: col,
		Message: fmt.Sprintf(format, args...),
	})
}

func (c *checker) warnf(n *Node, format string, args ...interface{}) {
	line, col := 0, 0
	if n != nil {
		line, col = n.Line, n.Col
	}
	c.diags = append(c.diags, Diagnostic{
		Severity: DiagWarning, Line: line, Col: col,
		Message: fmt.Sprintf(format, args...),
	})
}

// -----------------------------------------------------------------------
// Variable tracking
// -----------------------------------------------------------------------

func (c *checker) noteAssign(name string, line int) {
	if prev, ok := c.assigned[name]; ok && !c.readAfter[name] && prev > 0 {
		c.diags = append(c.diags, Diagnostic{
			Severity: DiagWarning, Line: prev,
			Message: fmt.Sprintf("variable %q is reassigned before being read", name),
		})
	}
	c.assigned[name] = line
	c.readAfter[name] = false
}

// noteRead marks any SVal that matches a known variable name as read.
// NodeExpr is used for strings, numbers, and idents alike; we match by name.
func (c *checker) noteRead(sval string) {
	if _, ok := c.assigned[sval]; ok {
		c.readAfter[sval] = true
	}
}

func (c *checker) flushAssignedNeverRead() {
	for name, line := range c.assigned {
		if !c.readAfter[name] {
			c.diags = append(c.diags, Diagnostic{
				Severity: DiagWarning, Line: line,
				Message: fmt.Sprintf("variable %q is assigned but never read", name),
			})
		}
	}
}

// -----------------------------------------------------------------------
// Block / statement / expression traversal
// -----------------------------------------------------------------------

// walkBlock walks n.Children as a statement list, reporting unreachable code.
func (c *checker) walkBlock(n *Node) {
	if n == nil {
		return
	}
	terminated := false
	for i, stmt := range n.Children {
		if terminated {
			c.warnf(stmt, "unreachable statement (follows exit() call at position %d)", i)
		}
		c.walkStmt(stmt)
		if stmt != nil && stmt.Kind == NodeCall &&
			strings.EqualFold(stmt.SVal, "exit") {
			terminated = true
		}
	}
}

func (c *checker) walkStmt(n *Node) {
	if n == nil {
		return
	}
	switch n.Kind {

	case NodeSetVar:
		// Scan RHS for reads before marking this assignment.
		for _, ch := range n.Children {
			c.walkExpr(ch)
		}
		c.noteAssign(n.SVal, n.Line)

	case NodeIfElse:
		if len(n.Children) > 0 {
			c.walkExpr(n.Children[0])
		}
		for _, branch := range n.Children[1:] {
			c.walkBlock(branch)
		}

	case NodeRepeat:
		if n.NVal == 0 {
			c.warnf(n, "repeat 0 times: loop body will never execute")
		}
		for _, ch := range n.Children {
			c.walkBlock(ch)
		}

	case NodeForEach:
		// Children[0] is the path expression; rest is the body.
		if len(n.Children) > 0 {
			c.walkExpr(n.Children[0])
		}
		for _, ch := range n.Children[1:] {
			c.walkBlock(ch)
		}

	case NodeDefineTask:
		if len(n.Children) == 0 {
			c.warnf(n, "task %q has an empty body", n.SVal)
			return
		}
		body := n.Children[len(n.Children)-1]
		if body.Kind == NodeBlock && len(body.Children) == 0 {
			c.warnf(n, "task %q has an empty body", n.SVal)
		}
		c.walkBlock(body)

	case NodeParallel:
		if len(n.Children) == 0 {
			c.warnf(n, "parallel block has no branches")
		}
		for _, branch := range n.Children {
			c.walkBlock(branch)
		}

	case NodeBlock, NodeProgram:
		c.walkBlock(n)

	case NodeImport:
		if c.srcPath != "" && n.SVal != "" &&
			strings.EqualFold(n.SVal, c.srcPath) {
			c.errorf(n, "file imports itself: %q", n.SVal)
		}

	case NodeArith:
		c.checkArith(n)

	default:
		for _, ch := range n.Children {
			c.walkExpr(ch)
		}
	}
}

func (c *checker) walkExpr(n *Node) {
	if n == nil {
		return
	}
	switch n.Kind {
	case NodeExpr:
		c.noteRead(n.SVal)
	case NodeArith:
		c.checkArith(n)
	default:
		for _, ch := range n.Children {
			c.walkExpr(ch)
		}
	}
}

func (c *checker) checkArith(n *Node) {
	if (n.Op == "/" || n.Op == "%") && len(n.Children) == 2 {
		rhs := n.Children[1]
		if rhs != nil && rhs.Kind == NodeExpr && rhs.NVal == 0 && rhs.SVal == "0" {
			c.errorf(n, "division by zero: constant 0 used as denominator in %q", n.Op)
		}
	}
	for _, ch := range n.Children {
		c.walkExpr(ch)
	}
}

// -----------------------------------------------------------------------
// LintUnusedVars – lightweight standalone pass for normal compilation
// -----------------------------------------------------------------------

// unusedLinter is a minimal AST walker that only tracks set-var / read usage.
type unusedLinter struct {
	assigned  map[string]int  // name → line of most recent assignment
	readAfter map[string]bool // name → read at least once after last assign
}

// LintUnusedVars walks the AST and returns warnings for every variable that is
// assigned but never subsequently read. This runs automatically during normal
// compilation (without --check) so developers always see unused-variable hints.
func LintUnusedVars(root *Node) []Diagnostic {
	ul := &unusedLinter{
		assigned:  map[string]int{},
		readAfter: map[string]bool{},
	}
	ul.walk(root)
	var diags []Diagnostic
	for name, line := range ul.assigned {
		if !ul.readAfter[name] {
			diags = append(diags, Diagnostic{
				Severity: DiagWarning,
				Line:     line,
				Message:  fmt.Sprintf("variable %q is set but never read", name),
			})
		}
	}
	return diags
}

func (ul *unusedLinter) assign(name string, line int) {
	// Flush previous assignment if it was never read.
	ul.assigned[name] = line
	ul.readAfter[name] = false
}

func (ul *unusedLinter) read(sval string) {
	if _, ok := ul.assigned[sval]; ok {
		ul.readAfter[sval] = true
	}
}

func (ul *unusedLinter) walk(n *Node) {
	if n == nil {
		return
	}
	switch n.Kind {
	case NodeSetVar:
		for _, ch := range n.Children {
			ul.walkExpr(ch)
		}
		ul.assign(n.SVal, n.Line)
	case NodeExpr:
		// Leaf expression used as a statement — count any ident SVal as a read.
		ul.read(n.SVal)
	case NodeSimpleCond, NodeCondition:
		// Condition nodes: SVal holds the field/variable name being compared.
		ul.read(n.SVal)
		for _, ch := range n.Children {
			ul.walkExpr(ch)
		}
	default:
		// Scan the node's own SVal for interpolated variables (e.g. print "Hi {name}!")
		ul.readInterpolated(n.SVal)
		for _, ch := range n.Children {
			if ch == nil {
				continue
			}
			// Leaf exprs are read contexts; everything else is a statement context.
			if ch.Kind == NodeExpr || ch.Kind == NodeArith ||
				ch.Kind == NodeStringOp || ch.Kind == NodeCastExpr ||
				ch.Kind == NodeCallExpr || ch.Kind == NodeListLen ||
				ch.Kind == NodeListGet || ch.Kind == NodeMapGet ||
				ch.Kind == NodeMapHas {
				ul.walkExpr(ch)
			} else {
				ul.walk(ch)
			}
		}
	}
}

func (ul *unusedLinter) walkExpr(n *Node) {
	if n == nil {
		return
	}
	if n.Kind == NodeExpr {
		ul.read(n.SVal)
		ul.readInterpolated(n.SVal)
		return
	}
	ul.readInterpolated(n.SVal)
	for _, ch := range n.Children {
		ul.walkExpr(ch)
	}
}

// readInterpolated scans a string for {varname} patterns and marks each
// referenced identifier as read — so variables used only in string
// interpolation (e.g. print "Hello, {name}!") are not flagged as unused.
func (ul *unusedLinter) readInterpolated(s string) {
	for {
		start := strings.IndexByte(s, '{')
		if start < 0 {
			break
		}
		s = s[start+1:]
		end := strings.IndexByte(s, '}')
		if end < 0 {
			break
		}
		name := s[:end]
		s = s[end+1:]
		if isLinterIdent(name) {
			ul.read(name)
		}
	}
}

func isLinterIdent(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i, c := range s {
		if i == 0 && !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
			return false
		}
		if i > 0 && !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

// -----------------------------------------------------------------------
// Security sweep: literal path-traversal & shell-injection detection
// -----------------------------------------------------------------------

// checkInputSafety walks the full AST and emits warnings for every
// file-operation node whose literal string argument contains a ".."
// path traversal component, or whose URL argument contains a character
// that would break a shell command string.
func checkInputSafety(root *Node) []Diagnostic {
	var diags []Diagnostic
	walkForSafety(root, &diags)
	return diags
}

func walkForSafety(n *Node, diags *[]Diagnostic) {
	if n == nil {
		return
	}
	switch n.Kind {
	case NodeCopy, NodeMove:
		if len(n.Children) >= 1 {
			warnPathLiteral(n.Children[0], "source path", diags)
		}
		if len(n.Children) >= 2 {
			warnPathLiteral(n.Children[1], "destination path", diags)
		}
	case NodeDelete, NodeList, NodeCreateDir:
		if len(n.Children) >= 1 {
			warnPathLiteral(n.Children[0], "path", diags)
		}
	case NodeWrite, NodeAppend:
		// Children[1] is the destination file path.
		if len(n.Children) >= 2 {
			warnPathLiteral(n.Children[1], "file path", diags)
		}
	case NodeFetch:
		if len(n.Children) >= 1 {
			warnUrlLiteral(n.Children[0], "URL", diags)
		}
		if len(n.Children) >= 2 {
			warnPathLiteral(n.Children[1], "destination path", diags)
		}
	case NodeCompress:
		if len(n.Children) >= 1 {
			warnPathLiteral(n.Children[0], "source path", diags)
		}
		if len(n.Children) >= 2 {
			warnPathLiteral(n.Children[1], "archive path", diags)
		}
	case NodeShow, NodeCount, NodeGroupBy:
		if len(n.Children) >= 1 {
			warnPathLiteral(n.Children[0], "CSV file path", diags)
		}
	case NodeJoin:
		if len(n.Children) >= 1 {
			warnPathLiteral(n.Children[0], "primary CSV path", diags)
		}
		if len(n.Children) >= 2 {
			warnPathLiteral(n.Children[1], "secondary CSV path", diags)
		}
	}
	for _, ch := range n.Children {
		walkForSafety(ch, diags)
	}
}

// warnPathLiteral appends a DiagWarning when n is a literal string whose
// value contains a ".." directory-traversal component.
func warnPathLiteral(n *Node, ctx string, diags *[]Diagnostic) {
	if n == nil || n.Kind != NodeExpr || n.SVal == "" {
		return
	}
	parts := strings.FieldsFunc(n.SVal, func(r rune) bool { return r == '/' || r == '\\' })
	for _, part := range parts {
		if part == ".." {
			*diags = append(*diags, Diagnostic{
				Severity: DiagWarning,
				Line:     n.Line,
				Col:      n.Col,
				Message:  fmt.Sprintf("security: %s contains path traversal (..): %q", ctx, n.SVal),
			})
			return
		}
	}
}

// warnUrlLiteral appends a DiagWarning when n is a literal URL string
// that contains a character with special meaning in a POSIX/cmd shell.
func warnUrlLiteral(n *Node, ctx string, diags *[]Diagnostic) {
	if n == nil || n.Kind != NodeExpr || n.SVal == "" {
		return
	}
	const shellUnsafe = "`$&;|<>!\n\r"
	for _, r := range n.SVal {
		if strings.ContainsRune(shellUnsafe, r) {
			*diags = append(*diags, Diagnostic{
				Severity: DiagWarning,
				Line:     n.Line,
				Col:      n.Col,
				Message:  fmt.Sprintf("security: %s contains shell-unsafe character %q: %q", ctx, string(r), n.SVal),
			})
			return
		}
	}
}

// -----------------------------------------------------------------------
// Capability model — checks that declared 'allow' covers every operation
// -----------------------------------------------------------------------

// capabilityRequired maps NodeKind values to the capability name required.
var capabilityRequired = map[NodeKind]string{
	NodeCopy:      "file_read",
	NodeMove:      "file_write",
	NodeDelete:    "file_delete",
	NodeList:      "file_read",
	NodeShow:      "file_read",
	NodeCount:     "file_read",
	NodeGroupBy:   "file_read",
	NodeJoin:      "file_read",
	NodeWrite:     "file_write",
	NodeAppend:    "file_write",
	NodeFetch:     "network",
	NodeCompress:  "compress",
	NodeCreateDir: "file_write",
}

// CheckCapabilities walks the AST for NodeAllow declarations, then checks each
// operation node. If denyAll is true and no matching 'allow' was declared,
// a DiagError is emitted; otherwise a DiagWarning is emitted.
func CheckCapabilities(root *Node, denyAll bool) []Diagnostic {
	// Collect all declared capabilities from NodeAllow nodes.
	allowed := map[string]bool{}
	collectAllowNodes(root, allowed)

	if !denyAll && len(allowed) == 0 {
		// No capability declarations and not in deny-all mode — nothing to check.
		return nil
	}

	var diags []Diagnostic
	walkForCapabilities(root, allowed, denyAll, &diags)
	return diags
}

func collectAllowNodes(n *Node, allowed map[string]bool) {
	if n == nil {
		return
	}
	if n.Kind == NodeAllow && n.SVal != "" {
		for _, cap := range strings.Split(n.SVal, ",") {
			cap = strings.TrimSpace(cap)
			if cap != "" {
				allowed[cap] = true
			}
		}
	}
	for _, ch := range n.Children {
		collectAllowNodes(ch, allowed)
	}
}

func walkForCapabilities(n *Node, allowed map[string]bool, denyAll bool, diags *[]Diagnostic) {
	if n == nil {
		return
	}
	if req, ok := capabilityRequired[n.Kind]; ok {
		if !allowed[req] {
			sev := DiagWarning
			if denyAll {
				sev = DiagError
			}
			*diags = append(*diags, Diagnostic{
				Severity: sev,
				Line:     n.Line,
				Col:      n.Col,
				Message: fmt.Sprintf(
					"capability: operation %q requires '%s' but no 'allow %s' found",
					n.Kind.String(), req, req),
			})
		}
	}
	for _, ch := range n.Children {
		walkForCapabilities(ch, allowed, denyAll, diags)
	}
}

// -----------------------------------------------------------------------
// Taint tracking — detect variable paths flowing into file operations
// -----------------------------------------------------------------------

// CheckTaintPropagation walks the AST and warns when a variable (non-literal)
// is used as a file-path argument to any file operation. This catches cases
// where externally sourced data (user input, fetched content) could be used
// to construct a path without validation.
func CheckTaintPropagation(root *Node) []Diagnostic {
	var diags []Diagnostic
	tainted := map[string]int{} // varName → line where it was assigned a non-literal
	walkForTaint(root, tainted, &diags)
	return diags
}

func walkForTaint(n *Node, tainted map[string]int, diags *[]Diagnostic) {
	if n == nil {
		return
	}
	// Track variable assignments: if RHS is a non-literal (identifier reference),
	// mark the variable as potentially tainted.
	if n.Kind == NodeSetVar && len(n.Children) > 0 {
		rhs := n.Children[0]
		if isNonLiteralExpr(rhs) {
			tainted[n.SVal] = n.Line
		}
	}
	// Check path arguments for tainted variable use.
	warnTaintedPath := func(child *Node, ctx string) {
		if child == nil {
			return
		}
		if child.Kind == NodeExpr && child.NVal == 0 && child.SVal != "" {
			// It's an identifier reference (not a quoted string).
			if _, isTainted := tainted[child.SVal]; isTainted {
				*diags = append(*diags, Diagnostic{
					Severity: DiagWarning,
					Line:     child.Line,
					Col:      child.Col,
					Message: fmt.Sprintf(
						"taint: variable %q used as %s — value may derive from external input; validate before use",
						child.SVal, ctx),
				})
			}
		}
	}
	switch n.Kind {
	case NodeCopy, NodeMove:
		if len(n.Children) >= 1 {
			warnTaintedPath(n.Children[0], "source path")
		}
		if len(n.Children) >= 2 {
			warnTaintedPath(n.Children[1], "destination path")
		}
	case NodeWrite, NodeAppend:
		if len(n.Children) >= 2 {
			warnTaintedPath(n.Children[1], "file path")
		}
	case NodeDelete, NodeList, NodeCreateDir:
		if len(n.Children) >= 1 {
			warnTaintedPath(n.Children[0], "path")
		}
	case NodeFetch:
		if len(n.Children) >= 1 {
			warnTaintedPath(n.Children[0], "URL")
		}
		if len(n.Children) >= 2 {
			warnTaintedPath(n.Children[1], "destination path")
		}
	case NodeShow, NodeCount, NodeGroupBy:
		if len(n.Children) >= 1 {
			warnTaintedPath(n.Children[0], "CSV file path")
		}
	case NodeJoin:
		if len(n.Children) >= 1 {
			warnTaintedPath(n.Children[0], "primary CSV path")
		}
		if len(n.Children) >= 2 {
			warnTaintedPath(n.Children[1], "secondary CSV path")
		}
	}
	for _, ch := range n.Children {
		walkForTaint(ch, tainted, diags)
	}
}

// isNonLiteralExpr returns true when n is an expression that references a
// variable rather than a compile-time literal string or number.
func isNonLiteralExpr(n *Node) bool {
	if n == nil {
		return false
	}
	if n.Kind != NodeExpr {
		return false
	}
	// A string literal has SVal set AND is distinguishable from an identifier
	// because the lexer stores quoted strings differently from identifiers.
	// NVal != 0 means it's a numeric literal. An identifier has SVal without
	// surrounding quotes and NVal == 0.
	//
	// Heuristic: if SVal looks like an identifier (no slashes, no dots in
	// extension position), treat it as a variable reference.
	s := n.SVal
	if s == "" || s == "true" || s == "false" {
		return false
	}
	if n.NVal != 0 {
		return false
	}
	// If it contains a path separator or extension it's likely a literal path.
	if strings.ContainsAny(s, "/\\.") {
		return false
	}
	return true
}
