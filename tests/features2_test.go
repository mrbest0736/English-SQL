// Package tests -- features2_test.go
// Unit tests for the 15 new language features added in v2:
//
//	while loop, string interpolation, math built-ins, read file/line/env/ask,
//	else-if chains, match/switch, date/time, HTTP post, named constants,
//	for-each-row CSV, regex, assert, log, sleep.
package tests

import (
	"strings"
	"testing"

	esql "english-sql/src"
)

// -----------------------------------------------------------------------
// Helpers (uses emitToString from emitter_test.go in same package)
// -----------------------------------------------------------------------

func parseOnly(t *testing.T, src string) *esql.Node {
	t.Helper()
	ast, err := esql.ParseSource(src)
	if err != nil {
		t.Fatalf("ParseSource: %v", err)
	}
	return ast
}

// -----------------------------------------------------------------------
// Feature 1: while loop
// -----------------------------------------------------------------------

func TestWhile_ParsesCorrectly(t *testing.T) {
	src := `
set x as number to 0
while x is less than 5 do
    set x as number to x plus 1
end
`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeWhileLoop {
			found = true
		}
	}
	if !found {
		t.Error("expected NodeWhileLoop in AST")
	}
}

func TestWhile_EmitsWhileLoop(t *testing.T) {
	src := `
set counter as number to 0
while counter is less than 3 do
    set counter as number to counter plus 1
end
`
	out := emitToString(t, src)
	if !strings.Contains(out, "while (") {
		t.Errorf("expected 'while (' in output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 2: string interpolation in set
// -----------------------------------------------------------------------

func TestStringInterp_SetVar(t *testing.T) {
	src := `
set name as text to "Alice"
set greeting as text to "Hello {name}!"
`
	out := emitToString(t, src)
	if !strings.Contains(out, "snprintf") {
		t.Errorf("expected snprintf for interpolated assignment\n%s", out)
	}
	if !strings.Contains(out, "%s") {
		t.Errorf("expected %%s format for name interpolation\n%s", out)
	}
}

func TestStringInterp_Print(t *testing.T) {
	src := `
set x as text to "world"
print "hi {x}"
`
	out := emitToString(t, src)
	if !strings.Contains(out, `_pi`) {
		t.Errorf("expected interpolated print buffer\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 3: math built-ins
// -----------------------------------------------------------------------

func TestMath_ParsesSqrt(t *testing.T) {
	src := `set r as number to sqrt of 9`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeSetVar {
			if len(c.Children) > 0 && c.Children[0].Kind == esql.NodeMathOp {
				found = true
			}
		}
	}
	if !found {
		t.Error("expected NodeMathOp in set-var child")
	}
}

func TestMath_EmitsSqrt(t *testing.T) {
	src := `set r as number to sqrt of 16`
	out := emitToString(t, src)
	if !strings.Contains(out, "esql_math_sqrt") {
		t.Errorf("expected esql_math_sqrt in output\n%s", out)
	}
}

func TestMath_EmitsRound(t *testing.T) {
	src := `set roundval as number to 3
set r as number to round of roundval`
	out := emitToString(t, src)
	if !strings.Contains(out, "round(") {
		t.Errorf("expected round() in output\n%s", out)
	}
}

func TestMath_EmitsMinOf(t *testing.T) {
	src := `set a as number to 3
set b as number to 7
set r as number to min of a and b`
	out := emitToString(t, src)
	if !strings.Contains(out, "fmin") {
		t.Errorf("expected fmin in output\n%s", out)
	}
}

func TestMath_EmitsMaxOf(t *testing.T) {
	src := `set a as number to 3
set b as number to 7
set r as number to max of a and b`
	out := emitToString(t, src)
	if !strings.Contains(out, "fmax") {
		t.Errorf("expected fmax in output\n%s", out)
	}
}

func TestMath_EmitsPowerOf(t *testing.T) {
	src := `set r as number to power of 2 and 10`
	out := emitToString(t, src)
	if !strings.Contains(out, "esql_math_pow") {
		t.Errorf("expected esql_math_pow in output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 4: read file / read line / read env / ask
// -----------------------------------------------------------------------

func TestReadFile_Parses(t *testing.T) {
	src := `
set content as text to ""
read file "data.txt" into content
`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeReadFile {
			found = true
		}
	}
	if !found {
		t.Error("expected NodeReadFile in AST")
	}
}

func TestReadFile_Emits(t *testing.T) {
	src := `
set content as text to ""
read file "data.txt" into content
`
	out := emitToString(t, src)
	if !strings.Contains(out, "esql_read_file") {
		t.Errorf("expected esql_read_file in output\n%s", out)
	}
}

func TestReadLine_Emits(t *testing.T) {
	src := `
set linedata as text to ""
read line from "data.txt" into linedata
`
	out := emitToString(t, src)
	if !strings.Contains(out, "esql_read_first_line") {
		t.Errorf("expected esql_read_first_line in output\n%s", out)
	}
}

func TestReadEnv_Emits(t *testing.T) {
	src := `
set homedir as text to ""
read env "HOME" into homedir
`
	out := emitToString(t, src)
	if !strings.Contains(out, "getenv") {
		t.Errorf("expected getenv in output\n%s", out)
	}
}

func TestAsk_Emits(t *testing.T) {
	src := `
set answer as text to ""
ask "Enter name: " into answer
`
	out := emitToString(t, src)
	if !strings.Contains(out, "esql_ask_input") {
		t.Errorf("expected esql_ask_input in output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 5: else if chains
// -----------------------------------------------------------------------

func TestElseIf_Parses(t *testing.T) {
	src := `
set x as number to 2
if x is equal to 1 then
    print "one"
else if x is equal to 2 then
    print "two"
else
    print "other"
end
`
	// Should parse without error — all in one if/else chain
	_ = parseOnly(t, src)
}

func TestElseIf_EmitsElseIf(t *testing.T) {
	src := `
set v as number to 2
if v is equal to 1 then
    print "one"
else if v is equal to 2 then
    print "two"
else
    print "other"
end
`
	out := emitToString(t, src)
	if !strings.Contains(out, "} else if") && !strings.Contains(out, "else if (") {
		t.Errorf("expected else-if chain in output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 6: match / switch
// -----------------------------------------------------------------------

func TestMatch_Parses(t *testing.T) {
	src := `
set color as text to "red"
match color
    when "red" then
        print "stop"
    when "green" then
        print "go"
    else
        print "unknown"
end
`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeMatchStmt {
			found = true
		}
	}
	if !found {
		t.Error("expected NodeMatchStmt in AST")
	}
}

func TestMatch_EmitsIfChain(t *testing.T) {
	src := `
set color as text to "red"
match color
    when "red" then
        print "stop"
    when "green" then
        print "go"
    else
        print "unknown"
end
`
	out := emitToString(t, src)
	if !strings.Contains(out, "strcmp") {
		t.Errorf("expected strcmp in match output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 8: date/time — current date/time/timestamp
// -----------------------------------------------------------------------

func TestDateTime_CurrentDate(t *testing.T) {
	src := `set today as text to current date`
	out := emitToString(t, src)
	if !strings.Contains(out, "esql_date_now") {
		t.Errorf("expected esql_date_now in output\n%s", out)
	}
}

func TestDateTime_CurrentTimestamp(t *testing.T) {
	src := `set ts as text to current timestamp`
	out := emitToString(t, src)
	if !strings.Contains(out, "esql_date_timestamp") {
		t.Errorf("expected esql_date_timestamp in output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 9: HTTP post
// -----------------------------------------------------------------------

func TestHttpPost_Parses(t *testing.T) {
	src := `
set resp as text to ""
post "https://example.com/api" with body "hello" into resp
`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeHttpReq {
			found = true
		}
	}
	if !found {
		t.Error("expected NodeHttpReq in AST")
	}
}

func TestHttpPost_EmitsCurl(t *testing.T) {
	src := `
set resp as text to ""
post "https://api.example.com/data" with body "payload" into resp
`
	out := emitToString(t, src)
	if !strings.Contains(out, "curl") {
		t.Errorf("expected curl command in output\n%s", out)
	}
	if !strings.Contains(out, "POST") {
		t.Errorf("expected POST method in output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 10: named constants
// -----------------------------------------------------------------------

func TestConstant_Parses(t *testing.T) {
	src := `define constant MAX as number to 100`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeConstant {
			found = true
		}
	}
	if !found {
		t.Error("expected NodeConstant in AST")
	}
}

func TestConstant_Emits(t *testing.T) {
	src := `define constant LIMIT as number to 50`
	out := emitToString(t, src)
	if !strings.Contains(out, "limit") && !strings.Contains(out, "LIMIT") {
		t.Errorf("expected constant name in output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 11: for each row in CSV
// -----------------------------------------------------------------------

func TestForEachRow_Parses(t *testing.T) {
	src := `
for each row in "employees.csv" do
    print "processing row"
end
`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeForEachRow {
			found = true
		}
	}
	if !found {
		t.Error("expected NodeForEachRow in AST")
	}
}

func TestForEachRow_EmitsCSVLoop(t *testing.T) {
	src := `
for each row in "employees.csv" do
    print "row"
end
`
	out := emitToString(t, src)
	if !strings.Contains(out, "fopen") || !strings.Contains(out, "fgets") {
		t.Errorf("expected fopen/fgets in for-each-row output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 12: regex matches pattern
// -----------------------------------------------------------------------

func TestRegex_ParsesInCondition(t *testing.T) {
	src := `
set name as text to "Alice"
if name matches pattern "^[A-Z]" then
    print "starts with uppercase"
end
`
	ast := parseOnly(t, src)
	_ = ast // just verify no parse error
}

func TestRegex_EmitsRegexMatch(t *testing.T) {
	src := `
set name as text to "Alice"
if name matches pattern "^[A-Z]" then
    print "yes"
end
`
	out := emitToString(t, src)
	if !strings.Contains(out, "esql_regex_match") {
		t.Errorf("expected esql_regex_match in output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 13: assert
// -----------------------------------------------------------------------

func TestAssert_Parses(t *testing.T) {
	src := `
set x as number to 5
assert x is greater than 0
`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeAssert {
			found = true
		}
	}
	if !found {
		t.Error("expected NodeAssert in AST")
	}
}

func TestAssert_EmitsAbort(t *testing.T) {
	src := `
set y as number to 10
assert y is greater than 0
`
	out := emitToString(t, src)
	if !strings.Contains(out, "abort()") {
		t.Errorf("expected abort() in assert output\n%s", out)
	}
}

func TestAssert_WithMessage(t *testing.T) {
	src := `
set z as number to 5
assert z is greater than 0 with message "z must be positive"
`
	out := emitToString(t, src)
	if !strings.Contains(out, "z must be positive") {
		t.Errorf("expected custom message in assert output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 14: log
// -----------------------------------------------------------------------

func TestLog_Parses(t *testing.T) {
	src := `log info "Starting process"`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeLog {
			found = true
		}
	}
	if !found {
		t.Error("expected NodeLog in AST")
	}
}

func TestLog_EmitsFprintf(t *testing.T) {
	src := `log info "Starting"`
	out := emitToString(t, src)
	if !strings.Contains(out, "fprintf") {
		t.Errorf("expected fprintf in log output\n%s", out)
	}
	if !strings.Contains(out, "INFO") {
		t.Errorf("expected INFO level in log output\n%s", out)
	}
}

func TestLog_WarnLevel(t *testing.T) {
	src := `log warn "Low disk space"`
	out := emitToString(t, src)
	if !strings.Contains(out, "WARN") {
		t.Errorf("expected WARN level in log output\n%s", out)
	}
}

func TestLog_ErrorLevel(t *testing.T) {
	src := `log error "Critical failure"`
	out := emitToString(t, src)
	if !strings.Contains(out, "ERROR") {
		t.Errorf("expected ERROR level in log output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Feature 15: sleep
// -----------------------------------------------------------------------

func TestSleep_Parses(t *testing.T) {
	src := `sleep 2 seconds`
	ast := parseOnly(t, src)
	found := false
	for _, c := range ast.Children {
		if c.Kind == esql.NodeSleep {
			found = true
		}
	}
	if !found {
		t.Error("expected NodeSleep in AST")
	}
}

func TestSleep_EmitsSleep(t *testing.T) {
	src := `sleep 1 seconds`
	out := emitToString(t, src)
	if !strings.Contains(out, "Sleep(") && !strings.Contains(out, "usleep(") {
		t.Errorf("expected Sleep/usleep in output\n%s", out)
	}
}

func TestSleep_Milliseconds(t *testing.T) {
	src := `sleep 500 milliseconds`
	out := emitToString(t, src)
	if !strings.Contains(out, "Sleep(") && !strings.Contains(out, "usleep(") {
		t.Errorf("expected Sleep/usleep in output\n%s", out)
	}
}

// -----------------------------------------------------------------------
// Integration: multiple features together
// -----------------------------------------------------------------------

func TestFeatures2_Combined(t *testing.T) {
	src := `
define constant MAX as number to 10
set counter as number to 0
while counter is less than 3 do
    log info "iteration"
    set counter as number to counter plus 1
end
assert counter is equal to 3
`
	out := emitToString(t, src)
	if !strings.Contains(out, "while (") {
		t.Error("expected while loop")
	}
	if !strings.Contains(out, "fprintf") {
		t.Error("expected log fprintf")
	}
	if !strings.Contains(out, "abort()") {
		t.Error("expected assert abort")
	}
}
