// Package esql – test_runner.go
// Implements `english-sql test [files...]`.
//
// Test syntax (inside any .esql file):
//
//   test "my test name" do
//       set x as number to 2 plus 2
//       assert x is equal to 4 with "2+2 should be 4"
//   end
//
// The test runner:
//  1. Lexes + parses all .test.esql (or *_test.esql) files, or files given on
//     the command-line.
//  2. Finds every NodeTest node.
//  3. Compiles the body to a standalone C program with a test harness that
//     catches assertion failures and prints pass/fail.
//  4. Runs each test binary and collects results.
//  5. Prints a summary (go-test-style) and exits 0 if all pass, 1 otherwise.

package esql

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// TestResult holds the result of one test case.
// ---------------------------------------------------------------------------
type TestResult struct {
	Name   string
	Passed bool
	Output string
	Dur    time.Duration
}

// ---------------------------------------------------------------------------
// RunTests is the entry point for `english-sql test [files...]`.
// ---------------------------------------------------------------------------
func RunTests(args []string) int {
	verbose := false
	files := []string{}
	for _, a := range args {
		switch a {
		case "--verbose", "-v":
			verbose = true
		default:
			files = append(files, a)
		}
	}

	// Auto-discover *_test.esql and *.test.esql files if none given
	if len(files) == 0 {
		filepath.WalkDir(".", func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			base := filepath.Base(p)
			if strings.HasSuffix(base, "_test.esql") || strings.HasSuffix(base, ".test.esql") {
				files = append(files, p)
			}
			return nil
		})
	}

	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "esql test: no test files found (name them *_test.esql or *.test.esql)")
		return 1
	}

	var allResults []TestResult
	exitCode := 0

	for _, srcPath := range files {
		results, err := runTestFile(srcPath, verbose)
		if err != nil {
			fmt.Fprintf(os.Stderr, "esql test: %s: %v\n", srcPath, err)
			exitCode = 1
			continue
		}
		allResults = append(allResults, results...)
	}

	// Summary
	pass, fail := 0, 0
	for _, r := range allResults {
		if r.Passed {
			pass++
			status := colour.green("PASS")
			fmt.Printf("%s  %s (%.2fms)\n", status, r.Name, float64(r.Dur.Milliseconds()))
		} else {
			fail++
			status := colour.red("FAIL")
			fmt.Printf("%s  %s (%.2fms)\n", status, r.Name, float64(r.Dur.Milliseconds()))
			if r.Output != "" {
				for _, line := range strings.Split(strings.TrimSpace(r.Output), "\n") {
					fmt.Printf("      %s\n", line)
				}
			}
		}
	}

	fmt.Printf("\n%d passed, %d failed, %d total\n", pass, fail, pass+fail)
	if fail > 0 {
		return 1
	}
	return exitCode
}

// ---------------------------------------------------------------------------
// runTestFile runs all NodeTest cases in a single .esql source file.
// ---------------------------------------------------------------------------
func runTestFile(srcPath string, verbose bool) ([]TestResult, error) {
	src, err := os.ReadFile(srcPath)
	if err != nil {
		return nil, fmt.Errorf("cannot read: %w", err)
	}

	tokens, lexErr := TokenizeSource(string(src))
	if lexErr != nil {
		return nil, fmt.Errorf("lex error: %w", lexErr)
	}
	dir := filepath.Dir(srcPath)
	p := NewParserWithDir(tokens, dir)
	ast, parseErrs := p.ParseAll()
	if len(parseErrs) > 0 {
		return nil, fmt.Errorf("parse error: %v", parseErrs[0])
	}
	ast = InferTypes(ast)

	// Collect test nodes
	tests := collectTests(ast)
	if len(tests) == 0 {
		if verbose {
			fmt.Printf("  %s: no test blocks found\n", srcPath)
		}
		return nil, nil
	}

	var results []TestResult
	for _, tn := range tests {
		r := runOneTest(tn, ast, srcPath, verbose)
		results = append(results, r)
	}
	return results, nil
}

// ---------------------------------------------------------------------------
// collectTests gathers all NodeTest nodes from the AST.
// ---------------------------------------------------------------------------
func collectTests(root *Node) []*Node {
	var out []*Node
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeTest {
			out = append(out, n)
		}
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(root)
	return out
}

// ---------------------------------------------------------------------------
// runOneTest compiles and runs a single test block.
// ---------------------------------------------------------------------------
func runOneTest(testNode *Node, programAST *Node, _ string, _ bool) TestResult {
	name := testNode.SVal
	start := time.Now()

	// Build a synthetic AST that is just the test body + assert harness
	// We emit a small C program: variable declarations from the whole program
	// (for type info) + the test body + a main() that calls it.
	tmpDir, err := os.MkdirTemp("", "esql_test_*")
	if err != nil {
		return TestResult{Name: name, Passed: false, Output: err.Error()}
	}
	defer os.RemoveAll(tmpDir)

	outC := filepath.Join(tmpDir, "test_prog.c")

	// Emit test harness C file
	if err := emitTestHarness(programAST, testNode, outC); err != nil {
		return TestResult{Name: name, Passed: false, Output: fmt.Sprintf("emit: %v", err)}
	}

	// Compile
	exeName := filepath.Join(tmpDir, "test_prog")
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}
	compiler := findExe("gcc", "cc", "clang")
	if compiler == "" {
		return TestResult{Name: name, Passed: false, Output: "no C compiler found"}
	}
	compArgs := []string{"-O0", "-std=c11", outC, "-o", exeName, "-DESQL_TEST=1"}
	if runtime.GOOS != "windows" {
		compArgs = append(compArgs, "-lm", "-lpthread")
	}
	if outB, cerr := exec.Command(compiler, compArgs...).CombinedOutput(); cerr != nil {
		return TestResult{Name: name, Passed: false, Output: "compile error:\n" + string(outB), Dur: time.Since(start)}
	}

	// Run
	cmd := exec.Command(exeName)
	outB, runErr := cmd.CombinedOutput()
	dur := time.Since(start)
	outStr := strings.TrimSpace(string(outB))

	passed := runErr == nil && !strings.Contains(outStr, "[ASSERT FAIL]")
	return TestResult{
		Name:   name,
		Passed: passed,
		Output: outStr,
		Dur:    dur,
	}
}

// ---------------------------------------------------------------------------
// emitTestHarness writes a C file that exercises one test block.
// The file contains all runtime helpers + variable declarations from the
// whole program + the test body wrapped in a main() that exits 0 on pass,
// 1 on the first assertion failure, printing a [ASSERT FAIL] marker.
// ---------------------------------------------------------------------------
func emitTestHarness(programAST *Node, testNode *Node, outPath string) error {
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()

	e := NewEmitter(f)

	// Emit runtime headers (same as normal emission, without perf extras)
	e.emit("%s", runtimeHeader)

	// Replace assert macro with test-harness version that doesn't abort
	e.emit(`
/* ---- test harness assert override ---- */
#undef assert
#define ESQL_TEST_FAILED 0
static int _esql_test_fail_count = 0;
#define esql_test_assert(cond, msg, line) \
    do { if (!(cond)) { \
        fprintf(stderr, "[ASSERT FAIL] %%s (line %%d)\n", (msg), (line)); \
        _esql_test_fail_count++; \
    } } while(0)

`)

	// Task definitions (so the test body can call tasks defined in the file)
	e.emitTaskDefs(programAST)

	e.emit("int main(void) {\n")
	e.depth = 1

	// Variable declarations from the entire program for type info
	e.emitVarDecls(programAST)
	// Also from test body
	if len(testNode.Children) > 0 {
		e.emitVarDecls(testNode.Children[0])
	}

	// Emit test body statements
	if len(testNode.Children) > 0 {
		for _, stmt := range testNode.Children[0].Children {
			if stmt.Kind == NodeAssert {
				e.emitTestAssert(stmt)
			} else {
				e.emitStatement(stmt)
			}
		}
	}

	e.line("return _esql_test_fail_count > 0 ? 1 : 0;")
	e.emit("}\n")
	return e.err
}

// emitTestAssert emits an assertion using the test harness macro instead of abort().
func (e *Emitter) emitTestAssert(n *Node) {
	if len(n.Children) == 0 {
		return
	}
	condExpr := e.emitCondC(n.Children[0])
	msg := "assertion failed"
	if len(n.Children) >= 2 {
		msg = escapeCStr(n.Children[1].SVal)
	}
	e.line("esql_test_assert((%s), \"%s\", %d);", condExpr, msg, n.Line)
}
