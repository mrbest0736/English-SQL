// Package tests -- vm_test.go
// Unit tests for vm.go: bytecode compiler, chunk serialisation, VM execution.
// Uses only Go's built-in testing package.
package tests

import (
	"os"
	"path/filepath"
	"testing"

	esql "english-sql/src"
)

// -----------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------

// compileVM parses src and compiles it to a Chunk.
func compileVM(t *testing.T, src string) *esql.Chunk {
	t.Helper()
	ast, err := esql.ParseSource(src)
	if err != nil {
		t.Fatalf("ParseSource: %v", err)
	}
	chunk, err := esql.CompileToVM(ast)
	if err != nil {
		t.Fatalf("CompileToVM: %v", err)
	}
	return chunk
}

// -----------------------------------------------------------------------
// CompileToVM
// -----------------------------------------------------------------------

func TestVM_CompileEmptyProgram(t *testing.T) {
	ast, _ := esql.ParseSource("")
	chunk, err := esql.CompileToVM(ast)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chunk == nil {
		t.Fatal("CompileToVM returned nil chunk")
	}
}

func TestVM_CompilePrint(t *testing.T) {
	chunk := compileVM(t, `print "hello"`)
	if len(chunk.Code) == 0 {
		t.Error("expected non-empty bytecode for 'print'")
	}
}

func TestVM_CompileSetVar(t *testing.T) {
	chunk := compileVM(t, `set x as number to 42`)
	if len(chunk.Code) == 0 {
		t.Error("expected bytecode for 'set x to 42'")
	}
}

func TestVM_CompileArithmetic(t *testing.T) {
	chunk := compileVM(t, `
set a as number to 10
set b as number to 20
set c as number to a plus b
`)
	if len(chunk.Code) == 0 {
		t.Error("expected non-empty bytecode")
	}
}

func TestVM_CompileIfElse(t *testing.T) {
	chunk := compileVM(t, `
set x as number to 5
if x is greater than 3 then
    print "big"
else
    print "small"
end
`)
	if len(chunk.Code) == 0 {
		t.Error("expected bytecode for if/else")
	}
}

func TestVM_CompileRepeat(t *testing.T) {
	chunk := compileVM(t, `
repeat 3 times do
    print "tick"
end
`)
	if len(chunk.Code) == 0 {
		t.Error("expected bytecode for repeat")
	}
}

func TestVM_CompileTask(t *testing.T) {
	chunk := compileVM(t, `
define task "add" with number a and number b returns number as
    set result as number to a plus b
    return result
end
`)
	if len(chunk.Tasks) == 0 {
		t.Error("expected at least one task entry in chunk")
	}
}

// -----------------------------------------------------------------------
// DisassembleChunk
// -----------------------------------------------------------------------

func TestVM_Disassemble(t *testing.T) {
	chunk := compileVM(t, `print "disassemble me"`)
	dis := esql.DisassembleChunk(chunk)
	if dis == "" {
		t.Error("DisassembleChunk returned empty string")
	}
}

// -----------------------------------------------------------------------
// WriteChunk / ReadChunk (round-trip)
// -----------------------------------------------------------------------

func TestVM_WriteReadRoundTrip(t *testing.T) {
	chunk := compileVM(t, `
set x as number to 7
print x
`)
	dir := t.TempDir()
	path := filepath.Join(dir, "test.esqlbc")

	if err := esql.WriteChunk(path, chunk); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("bytecode file not created: %v", err)
	}

	loaded, err := esql.ReadChunk(path)
	if err != nil {
		t.Fatalf("ReadChunk: %v", err)
	}
	if len(loaded.Code) != len(chunk.Code) {
		t.Errorf("Code len: got %d, want %d", len(loaded.Code), len(chunk.Code))
	}
	if len(loaded.Strings) != len(chunk.Strings) {
		t.Errorf("Strings len: got %d, want %d", len(loaded.Strings), len(chunk.Strings))
	}
}

func TestVM_WriteReadTaskParams(t *testing.T) {
	chunk := compileVM(t, `
define task "greet" with text name returns text as
    return name
end
`)
	dir := t.TempDir()
	path := filepath.Join(dir, "task.esqlbc")
	if err := esql.WriteChunk(path, chunk); err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}
	loaded, err := esql.ReadChunk(path)
	if err != nil {
		t.Fatalf("ReadChunk: %v", err)
	}
	if len(loaded.TaskParams) == 0 && len(chunk.TaskParams) > 0 {
		t.Error("TaskParams not preserved across serialisation")
	}
}

// -----------------------------------------------------------------------
// VM.Run (execution)
// -----------------------------------------------------------------------

func TestVM_RunPrint(t *testing.T) {
	chunk := compileVM(t, `print "vm test"`)
	vm := esql.NewVM(chunk)
	if err := vm.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestVM_RunSetAndAdd(t *testing.T) {
	chunk := compileVM(t, `
set a as number to 3
set b as number to 4
set c as number to a plus b
`)
	vm := esql.NewVM(chunk)
	if err := vm.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestVM_RunIfTrue(t *testing.T) {
	chunk := compileVM(t, `
set x as number to 10
if x is greater than 5 then
    print "yes"
end
`)
	vm := esql.NewVM(chunk)
	if err := vm.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestVM_RunIfFalse(t *testing.T) {
	chunk := compileVM(t, `
set x as number to 2
if x is greater than 5 then
    print "yes"
else
    print "no"
end
`)
	vm := esql.NewVM(chunk)
	if err := vm.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestVM_RunRepeat(t *testing.T) {
	chunk := compileVM(t, `
set n as number to 0
repeat 3 times do
    set n to n plus 1
end
`)
	vm := esql.NewVM(chunk)
	if err := vm.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
}
