// Package tests – optimizer_test.go
// Unit tests for the English-SQL AST optimizer passes.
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

func optimizeSource(t *testing.T, src string) (*esql.Node, []string) {
	t.Helper()
	ast, err := esql.ParseSource(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return esql.Optimize(ast)
}

func countKind(root *esql.Node, kind esql.NodeKind) int {
	n := 0
	for _, c := range root.Children {
		if c.Kind == kind {
			n++
		}
	}
	return n
}

// -----------------------------------------------------------------------
// Test: duplicate COPY deduplication
// -----------------------------------------------------------------------

func TestOptimizer_DeduplicateCopies(t *testing.T) {
	src := "copy \"a.txt\" to \"b.txt\"\ncopy \"a.txt\" to \"b.txt\""
	ast, log := optimizeSource(t, src)

	copies := countKind(ast, esql.NodeCopy)
	if copies != 1 {
		t.Errorf("expected 1 COPY after dedup, got %d", copies)
	}
	if len(log) == 0 {
		t.Error("expected optimizer log entry for removed duplicate, got none")
	}
}

func TestOptimizer_NonDuplicateCopiesPreserved(t *testing.T) {
	src := "copy \"a.txt\" to \"b.txt\"\ncopy \"a.txt\" to \"c.txt\""
	ast, _ := optimizeSource(t, src)
	copies := countKind(ast, esql.NodeCopy)
	if copies != 2 {
		t.Errorf("expected 2 distinct COPYs, got %d", copies)
	}
}

func TestOptimizer_ThreeConsecutiveDuplicates(t *testing.T) {
	src := "copy \"x\" to \"y\"\ncopy \"x\" to \"y\"\ncopy \"x\" to \"y\""
	ast, log := optimizeSource(t, src)
	copies := countKind(ast, esql.NodeCopy)
	if copies != 1 {
		t.Errorf("expected 1 COPY after triple-dedup, got %d", copies)
	}
	if len(log) < 2 {
		t.Errorf("expected at least 2 log entries, got %d", len(log))
	}
}

// -----------------------------------------------------------------------
// Test: dead DELETE elimination
// -----------------------------------------------------------------------

func TestOptimizer_DeadDeleteEliminated(t *testing.T) {
	src := "delete \"tmp.txt\"\ndelete \"tmp.txt\""
	ast, log := optimizeSource(t, src)
	deletes := countKind(ast, esql.NodeDelete)
	if deletes != 1 {
		t.Errorf("expected 1 DELETE after dead-code elim, got %d", deletes)
	}
	if len(log) == 0 {
		t.Error("expected optimizer log entry for eliminated delete")
	}
}

func TestOptimizer_DeleteResurrectedByMove(t *testing.T) {
	// After a MOVE recreates dst, a DELETE of dst is live again.
	src := "delete \"f.txt\"\nmove \"other.txt\" to \"f.txt\"\ndelete \"f.txt\""
	ast, log := optimizeSource(t, src)
	deletes := countKind(ast, esql.NodeDelete)
	if deletes != 2 {
		t.Errorf("expected 2 DELETEs (resurrection), got %d; log: %v", deletes, log)
	}
}

// -----------------------------------------------------------------------
// Test: constant folding
// -----------------------------------------------------------------------

func TestOptimizer_ConstantFoldTrue(t *testing.T) {
	// "10 is greater than 5" should fold to __true__ (show all rows)
	src := `show all rows from "f.csv" where 10 is greater than 5`
	_, log := optimizeSource(t, src)
	found := false
	for _, msg := range log {
		if strings.Contains(msg, "constant-folded") {
			found = true
		}
	}
	if !found {
		t.Log("optimizer log:", log)
		t.Error("expected constant-fold log entry")
	}
}

func TestOptimizer_ConstantFoldFalse(t *testing.T) {
	// "3 is greater than 99" should fold to __false__ (show nothing)
	src := `show all rows from "f.csv" where 3 is greater than 99`
	_, log := optimizeSource(t, src)
	found := false
	for _, msg := range log {
		if strings.Contains(msg, "constant-folded") {
			found = true
		}
	}
	if !found {
		t.Log("optimizer log:", log)
		t.Error("expected constant-fold log entry")
	}
}

// -----------------------------------------------------------------------
// Test: optimizer is idempotent
// -----------------------------------------------------------------------

func TestOptimizer_Idempotent(t *testing.T) {
	src := "copy \"a\" to \"b\"\nprint \"done\""
	ast1, _ := optimizeSource(t, src)
	// Run optimizer a second time on already-optimized AST.
	ast2, log2 := esql.Optimize(ast1)
	if len(log2) != 0 {
		t.Errorf("second optimization pass produced log entries: %v", log2)
	}
	if len(ast2.Children) != 2 {
		t.Errorf("expected 2 children after second pass, got %d", len(ast2.Children))
	}
}
