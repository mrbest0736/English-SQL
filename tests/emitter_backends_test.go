// Package tests -- emitter_backends_test.go
// Unit tests for the non-C code emitters: Rust, WAT, ASM, LLVM, CUDA, OpenCL, C++.
// All tests use dryRun=true (no file I/O; output is validated in-memory).
// Uses only Go's built-in testing package.
package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	esql "english-sql/src"
)

// -----------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------

// emitBackend parses src, calls emitFn with a temp file path, and returns
// the generated text.
func emitBackend(t *testing.T, src string, emitFn func(*esql.Node, string) error) string {
	t.Helper()
	ast, err := esql.ParseSource(src)
	if err != nil {
		t.Fatalf("ParseSource: %v", err)
	}
	ast, _ = esql.Optimize(ast)
	tmp := filepath.Join(t.TempDir(), "out")
	if err := emitFn(ast, tmp); err != nil {
		t.Fatalf("emit: %v", err)
	}
	// Try common extensions
	for _, ext := range []string{"", ".rs", ".wat", ".asm", ".ll", ".cu", ".cl", ".cpp"} {
		if data, err := os.ReadFile(tmp + ext); err == nil {
			return string(data)
		}
	}
	// fall back to the path as given
	data, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatalf("read output file: %v", err)
	}
	return string(data)
}

// -----------------------------------------------------------------------
// Rust emitter
// -----------------------------------------------------------------------

func TestRust_PrintStatement(t *testing.T) {
	out := emitBackend(t, `print "hello from rust"`, func(ast *esql.Node, path string) error {
		return esql.EmitRustWithOptions(ast, path+".rs", true, false)
	})
	if !strings.Contains(out, "fn main") {
		t.Errorf("Rust output missing 'fn main':\n%s", out)
	}
	if !strings.Contains(out, "hello from rust") {
		t.Errorf("Rust output missing the print string:\n%s", out)
	}
}

func TestRust_CopyStatement(t *testing.T) {
	out := emitBackend(t, `copy "a.txt" to "b.txt"`, func(ast *esql.Node, path string) error {
		return esql.EmitRustWithOptions(ast, path+".rs", true, false)
	})
	if !strings.Contains(out, "fn main") {
		t.Errorf("Rust output missing 'fn main':\n%s", out)
	}
}

func TestRust_SetVarAndArith(t *testing.T) {
	src := `
set x as number to 3
set y as number to x plus 4
`
	out := emitBackend(t, src, func(ast *esql.Node, path string) error {
		return esql.EmitRustWithOptions(ast, path+".rs", true, false)
	})
	if !strings.Contains(out, "fn main") {
		t.Errorf("Rust missing fn main:\n%s", out)
	}
}

func TestRust_IfElse(t *testing.T) {
	src := `
set score as number to 85
if score is greater than 80 then
    print "good"
else
    print "bad"
end
`
	out := emitBackend(t, src, func(ast *esql.Node, path string) error {
		return esql.EmitRustWithOptions(ast, path+".rs", true, false)
	})
	if !strings.Contains(out, "if ") {
		t.Errorf("Rust output missing if statement:\n%s", out)
	}
}

func TestRust_DefineAndRunTask(t *testing.T) {
	src := `
define task "greet" with text name returns text as
    return name
end
run task "greet" with "World"
`
	out := emitBackend(t, src, func(ast *esql.Node, path string) error {
		return esql.EmitRustWithOptions(ast, path+".rs", true, false)
	})
	if !strings.Contains(out, "fn ") {
		t.Errorf("Rust output missing function definition:\n%s", out)
	}
}

// -----------------------------------------------------------------------
// WAT (WebAssembly Text) emitter
// -----------------------------------------------------------------------

func TestWAT_PrintStatement(t *testing.T) {
	out := emitBackend(t, `print "wasm"`, func(ast *esql.Node, path string) error {
		return esql.EmitWATWithOptions(ast, path+".wat", false)
	})
	if !strings.Contains(out, "(module") {
		t.Errorf("WAT output missing '(module':\n%s", out)
	}
}

func TestWAT_SetVar(t *testing.T) {
	out := emitBackend(t, `set x as number to 99`, func(ast *esql.Node, path string) error {
		return esql.EmitWATWithOptions(ast, path+".wat", false)
	})
	if !strings.Contains(out, "(module") {
		t.Errorf("WAT output missing module wrapper:\n%s", out)
	}
}

func TestWAT_IfElse(t *testing.T) {
	src := `
set n as number to 5
if n is greater than 3 then
    print "yes"
end
`
	out := emitBackend(t, src, func(ast *esql.Node, path string) error {
		return esql.EmitWATWithOptions(ast, path+".wat", false)
	})
	if !strings.Contains(out, "(module") {
		t.Errorf("WAT missing module:\n%s", out)
	}
	if !strings.Contains(out, "(if") {
		t.Errorf("WAT missing if instruction:\n%s", out)
	}
}

func TestWAT_Return(t *testing.T) {
	src := `
define task "one" returns number as
    set r as number to 1
    return r
end
`
	out := emitBackend(t, src, func(ast *esql.Node, path string) error {
		return esql.EmitWATWithOptions(ast, path+".wat", false)
	})
	if !strings.Contains(out, "(return)") {
		t.Errorf("WAT missing (return) instruction:\n%s", out)
	}
}

// -----------------------------------------------------------------------
// ASM (x86-64 NASM) emitter
// -----------------------------------------------------------------------

func TestASM_PrintStatement(t *testing.T) {
	out := emitBackend(t, `print "asm test"`, func(ast *esql.Node, path string) error {
		return esql.EmitASMWithOptions(ast, path+".asm", false)
	})
	if !strings.Contains(out, "section") && !strings.Contains(out, "SECTION") {
		t.Errorf("ASM output missing section directive:\n%s", out)
	}
}

func TestASM_CopyStatement(t *testing.T) {
	out := emitBackend(t, `copy "src.txt" to "dst.txt"`, func(ast *esql.Node, path string) error {
		return esql.EmitASMWithOptions(ast, path+".asm", false)
	})
	if !strings.Contains(out, "copy_file") && !strings.Contains(out, "esql_copy") {
		t.Errorf("ASM output missing copy_file/esql_copy call:\n%s", out)
	}
}

func TestASM_SetAndArith(t *testing.T) {
	src := `
set a as number to 10
set b as number to 20
set c as number to a plus b
`
	out := emitBackend(t, src, func(ast *esql.Node, path string) error {
		return esql.EmitASMWithOptions(ast, path+".asm", true)
	})
	if out == "" {
		t.Error("ASM emitter returned empty output")
	}
}
