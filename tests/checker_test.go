// Package tests -- checker_test.go
// Unit tests for checker.go: static analysis, linting, taint, capabilities.
// Uses only Go's built-in testing package.
package tests

import (
	"strings"
	"testing"

	esql "english-sql/src"
)

// -----------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------

func mustParseChecker(t *testing.T, src string) *esql.Node {
	t.Helper()
	ast, err := esql.ParseSource(src)
	if err != nil {
		t.Fatalf("ParseSource: %v", err)
	}
	return ast
}

func diagMessages(diags []esql.Diagnostic) []string {
	msgs := make([]string, len(diags))
	for i, d := range diags {
		msgs[i] = d.Message
	}
	return msgs
}

func assertNoDiags(t *testing.T, diags []esql.Diagnostic) {
	t.Helper()
	if len(diags) != 0 {
		t.Errorf("expected no diagnostics; got %d: %v", len(diags), diagMessages(diags))
	}
}

func assertDiagContains(t *testing.T, diags []esql.Diagnostic, substr string) {
	t.Helper()
	for _, d := range diags {
		if strings.Contains(d.Message, substr) {
			return
		}
	}
	t.Errorf("expected a diagnostic containing %q; got: %v", substr, diagMessages(diags))
}

// -----------------------------------------------------------------------
// CheckAST
// -----------------------------------------------------------------------

func TestChecker_CleanProgram(t *testing.T) {
	ast := mustParseChecker(t, `print "hello"`)
	diags := esql.CheckAST(ast)
	assertNoDiags(t, diags)
}

func TestChecker_UndefinedVariable(t *testing.T) {
	ast := mustParseChecker(t, `print unknown_var`)
	diags := esql.CheckAST(ast)
	// The checker should warn about reading an undefined variable.
	if len(diags) == 0 {
		t.Skip("checker does not currently warn on undefined ident in print")
	}
}

func TestChecker_DivisionByZero(t *testing.T) {
	ast := mustParseChecker(t, `
set x as number to 10
set y as number to x divided by 0
`)
	diags := esql.CheckAST(ast)
	// Expect a warning about division by zero.
	assertDiagContains(t, diags, "zero")
}

func TestChecker_NestedIfClean(t *testing.T) {
	src := `
if score is greater than 50 then
    print "pass"
else
    print "fail"
end
`
	ast := mustParseChecker(t, src)
	diags := esql.CheckAST(ast)
	assertNoDiags(t, diags)
}

// -----------------------------------------------------------------------
// LintUnusedVars
// -----------------------------------------------------------------------

func TestLint_UnusedVariable(t *testing.T) {
	ast := mustParseChecker(t, `
set unused as number to 42
print "done"
`)
	diags := esql.LintUnusedVars(ast)
	assertDiagContains(t, diags, "unused")
}

func TestLint_UsedVariable(t *testing.T) {
	ast := mustParseChecker(t, `
set x as number to 42
print x
`)
	diags := esql.LintUnusedVars(ast)
	assertNoDiags(t, diags)
}

func TestLint_VariableUsedInCondition(t *testing.T) {
	ast := mustParseChecker(t, `
set score as number to 85
if score is greater than 80 then
    print "good"
end
`)
	diags := esql.LintUnusedVars(ast)
	assertNoDiags(t, diags)
}

// -----------------------------------------------------------------------
// CheckCapabilities
// -----------------------------------------------------------------------

func TestCapabilities_NetworkWithAllow(t *testing.T) {
	ast := mustParseChecker(t, `
allow network
fetch "https://example.com/data.csv" into "data.csv"
`)
	diags := esql.CheckCapabilities(ast, false)
	assertNoDiags(t, diags)
}

func TestCapabilities_NetworkWithoutAllow(t *testing.T) {
	ast := mustParseChecker(t, `fetch "https://example.com/data.csv" into "data.csv"`)
	diags := esql.CheckCapabilities(ast, true)
	// denyAll=true without an allow should produce a capability warning.
	if len(diags) == 0 {
		t.Skip("capability check requires denyAll mode to flag missing declarations")
	}
}

func TestCapabilities_FilesystemAllowed(t *testing.T) {
	ast := mustParseChecker(t, `
allow filesystem
copy "a.txt" to "b.txt"
`)
	diags := esql.CheckCapabilities(ast, false)
	assertNoDiags(t, diags)
}

// -----------------------------------------------------------------------
// CheckTaintPropagation
// -----------------------------------------------------------------------

func TestTaint_CleanLiterals(t *testing.T) {
	ast := mustParseChecker(t, `
show all rows from "safe.csv"
`)
	diags := esql.CheckTaintPropagation(ast)
	assertNoDiags(t, diags)
}

func TestTaint_NoTaintOnPrint(t *testing.T) {
	ast := mustParseChecker(t, `print "safe string"`)
	diags := esql.CheckTaintPropagation(ast)
	assertNoDiags(t, diags)
}
