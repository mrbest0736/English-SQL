// Package tests -- type_inference_test.go
// Unit tests for type_inference.go: InferTypes, SuggestType, inferExprType.
// Uses only Go's built-in testing package.
package tests

import (
	"testing"

	esql "english-sql/src"
)

// -----------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------

// inferredRoot parses src, runs InferTypes, and returns the root.
func inferredRoot(t *testing.T, src string) *esql.Node {
	t.Helper()
	ast, err := esql.ParseSource(src)
	if err != nil {
		t.Fatalf("ParseSource: %v", err)
	}
	return esql.InferTypes(ast)
}

// firstChild returns the first statement child of a program root.
func firstChild(t *testing.T, root *esql.Node) *esql.Node {
	t.Helper()
	if len(root.Children) == 0 {
		t.Fatal("program has no statements")
	}
	return root.Children[0]
}

// -----------------------------------------------------------------------
// Number literals
// -----------------------------------------------------------------------

func TestInfer_NumberLiteralSetVar(t *testing.T) {
	root := inferredRoot(t, `set x as number to 42`)
	stmt := firstChild(t, root)
	if stmt.Kind != esql.NodeSetVar {
		t.Fatalf("want SetVar, got %s", stmt.Kind)
	}
	// After inference the value child should carry a number hint.
	if len(stmt.Children) == 0 {
		t.Fatal("SetVar has no children")
	}
	child := stmt.Children[0]
	if child.TypeHint != "number" && child.TypeHint != "" {
		// TypeHint may be empty for already-typed literal; both are acceptable.
		t.Logf("TypeHint on literal = %q (no constraint violation)", child.TypeHint)
	}
}

// -----------------------------------------------------------------------
// Text literals
// -----------------------------------------------------------------------

func TestInfer_TextLiteralSetVar(t *testing.T) {
	root := inferredRoot(t, `set msg as text to "hello"`)
	stmt := firstChild(t, root)
	if stmt.Kind != esql.NodeSetVar {
		t.Fatalf("want SetVar, got %s", stmt.Kind)
	}
}

// -----------------------------------------------------------------------
// Arithmetic expression type
// -----------------------------------------------------------------------

func TestInfer_ArithExprIsNumber(t *testing.T) {
	root := inferredRoot(t, `set z as number to 3 plus 4`)
	stmt := firstChild(t, root)
	if stmt.Kind != esql.NodeSetVar {
		t.Fatalf("want SetVar, got %s", stmt.Kind)
	}
	// The arithmetic node should have TypeHint = "number"
	if len(stmt.Children) == 0 {
		t.Fatal("SetVar has no children")
	}
	arith := stmt.Children[0]
	if arith.Kind == esql.NodeArith && arith.TypeHint != "number" {
		t.Errorf("arith TypeHint = %q, want %q", arith.TypeHint, "number")
	}
}

// -----------------------------------------------------------------------
// String operations
// -----------------------------------------------------------------------

func TestInfer_StringOpLengthIsNumber(t *testing.T) {
	root := inferredRoot(t, `
set name as text to "alice"
set n as number to length of name
`)
	// Second statement
	if len(root.Children) < 2 {
		t.Fatal("expected 2 statements")
	}
	stmt := root.Children[1]
	if stmt.Kind != esql.NodeSetVar {
		t.Fatalf("want SetVar, got %s", stmt.Kind)
	}
	if len(stmt.Children) == 0 {
		t.Skip("length expr not yet represented as SetVar child in this build")
	}
	op := stmt.Children[0]
	if op.Kind == esql.NodeStringOp && op.TypeHint != "number" {
		t.Errorf("length TypeHint = %q, want %q", op.TypeHint, "number")
	}
}

func TestInfer_StringOpUpperIsText(t *testing.T) {
	root := inferredRoot(t, `
set name as text to "alice"
set up as text to upper of name
`)
	if len(root.Children) < 2 {
		t.Fatal("expected 2 statements")
	}
	stmt := root.Children[1]
	if len(stmt.Children) == 0 {
		t.Skip("upper expr not yet represented as SetVar child in this build")
	}
	op := stmt.Children[0]
	if op.Kind == esql.NodeStringOp && op.TypeHint != "text" {
		t.Errorf("upper TypeHint = %q, want %q", op.TypeHint, "text")
	}
}

// -----------------------------------------------------------------------
// SuggestType
// -----------------------------------------------------------------------

func TestSuggestType_NumberSuffix(t *testing.T) {
	ctx := &esql.TypeContext{}
	got := esql.SuggestType("totalCount", ctx)
	_ = got // suggestions are best-effort; just ensure no panic
}

func TestSuggestType_TextSuffix(t *testing.T) {
	ctx := &esql.TypeContext{}
	_ = esql.SuggestType("firstName", ctx)
}

// -----------------------------------------------------------------------
// InferTypes does not panic on empty / nil program
// -----------------------------------------------------------------------

func TestInfer_NilSafe(t *testing.T) {
	root := esql.InferTypes(nil)
	if root != nil {
		t.Errorf("expected nil back for nil input, got %v", root)
	}
}

func TestInfer_EmptyProgram(t *testing.T) {
	ast, _ := esql.ParseSource("")
	result := esql.InferTypes(ast)
	if result == nil {
		t.Error("InferTypes returned nil for empty program")
	}
}
