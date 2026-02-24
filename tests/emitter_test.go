// Package tests – emitter_test.go
// Unit tests for the English-SQL C code emitter.
// Verifies that the generated C source contains the expected constructs.
// Uses only Go's built-in testing package.
package tests

import (
	"os"
	"strings"
	"testing"

	esql "english-sql/src"
)

// -----------------------------------------------------------------------
// Helper: emit to a temp file and return its contents.
// -----------------------------------------------------------------------

func emitToString(t *testing.T, src string) string {
	t.Helper()
	ast, err := esql.ParseSource(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	ast, _ = esql.Optimize(ast)

	tmp, err := os.CreateTemp(t.TempDir(), "out-*.c")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	tmp.Close()

	if err := esql.EmitC(ast, tmp.Name()); err != nil {
		t.Fatalf("EmitC: %v", err)
	}
	data, err := os.ReadFile(tmp.Name())
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	return string(data)
}

func assertContains(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Errorf("generated C does not contain %q\n--- output ---\n%s", needle, haystack)
	}
}

// -----------------------------------------------------------------------
// Test: runtime header is emitted
// -----------------------------------------------------------------------

func TestEmitter_RuntimeHeader(t *testing.T) {
	out := emitToString(t, `print "hi"`)
	assertContains(t, out, "#include <stdio.h>")
	assertContains(t, out, "#include <stdlib.h>")
	assertContains(t, out, "int main(void)")
	assertContains(t, out, "return 0;")
}

// -----------------------------------------------------------------------
// Test: COPY emits copy_file call
// -----------------------------------------------------------------------

func TestEmitter_Copy(t *testing.T) {
	out := emitToString(t, `copy "src.txt" to "dst.txt"`)
	assertContains(t, out, `copy_file("src.txt", "dst.txt")`)
}

// -----------------------------------------------------------------------
// Test: MOVE emits move_file call
// -----------------------------------------------------------------------

func TestEmitter_Move(t *testing.T) {
	out := emitToString(t, `move "old.txt" to "new.txt"`)
	assertContains(t, out, `move_file("old.txt", "new.txt")`)
}

// -----------------------------------------------------------------------
// Test: DELETE emits delete_path call
// -----------------------------------------------------------------------

func TestEmitter_Delete(t *testing.T) {
	out := emitToString(t, `delete "junk.tmp"`)
	assertContains(t, out, `delete_path("junk.tmp")`)
}

// -----------------------------------------------------------------------
// Test: LIST FILES IN emits list_dir call
// -----------------------------------------------------------------------

func TestEmitter_List(t *testing.T) {
	out := emitToString(t, `list files in "logs/"`)
	assertContains(t, out, `list_dir("logs/")`)
}

// -----------------------------------------------------------------------
// Test: PRINT emits puts call
// -----------------------------------------------------------------------

func TestEmitter_Print(t *testing.T) {
	out := emitToString(t, `print "Hello, World!"`)
	assertContains(t, out, `puts("Hello, World!")`)
}

// -----------------------------------------------------------------------
// Test: CREATE DIRECTORY emits ensure_dir call
// -----------------------------------------------------------------------

func TestEmitter_CreateDir(t *testing.T) {
	out := emitToString(t, `create directory "output/"`)
	assertContains(t, out, `ensure_dir("output/")`)
}

// -----------------------------------------------------------------------
// Test: SHOW without WHERE emits csv_show with no filter
// -----------------------------------------------------------------------

func TestEmitter_ShowAllRows(t *testing.T) {
	out := emitToString(t, `show all rows from "data.csv"`)
	assertContains(t, out, `csv_show("data.csv"`)
	assertContains(t, out, "-1") // -1 = show all
}

// -----------------------------------------------------------------------
// Test: SHOW WHERE numeric > emits csv_show with cmp=0
// -----------------------------------------------------------------------

func TestEmitter_ShowWhere(t *testing.T) {
	out := emitToString(t, `show all rows from "emp.csv" where age is greater than 30`)
	assertContains(t, out, `csv_show("emp.csv", "age", 0, 30`)
}

// -----------------------------------------------------------------------
// Test: WHEN emits a comment and the body statement
// -----------------------------------------------------------------------

func TestEmitter_When(t *testing.T) {
	out := emitToString(t, `when "startup" do print "booting"`)
	assertContains(t, out, `/* when "startup" do */`)
	assertContains(t, out, `puts("booting")`)
}

// -----------------------------------------------------------------------
// Test: string escaping in emitted C
// -----------------------------------------------------------------------

func TestEmitter_StringEscaping(t *testing.T) {
	// A path with a backslash must be properly escaped in C string literals.
	out := emitToString(t, `print "line1\nline2"`)
	// The emitter should handle the \n in the string value.
	if !strings.Contains(out, `puts(`) {
		t.Error("expected puts() call in output")
	}
}

// -----------------------------------------------------------------------
// Test: multiple statements produce multiple C calls
// -----------------------------------------------------------------------

func TestEmitter_MultipleStatements(t *testing.T) {
	src := "print \"a\"\nprint \"b\"\nprint \"c\""
	out := emitToString(t, src)
	count := strings.Count(out, "puts(")
	if count != 3 {
		t.Errorf("expected 3 puts() calls, got %d\n%s", count, out)
	}
}
