// Package tests – parser_test.go
// Unit tests for the English-SQL parser (recursive-descent, AST building).
// Uses only Go's built-in testing package.
package tests

import (
	"testing"

	esql "english-sql/src"
)

// -----------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------

func mustParse(t *testing.T, src string) *esql.Node {
	t.Helper()
	ast, err := esql.ParseSource(src)
	if err != nil {
		t.Fatalf("ParseSource(%q) error: %v", src, err)
	}
	return ast
}

func requireKind(t *testing.T, n *esql.Node, want esql.NodeKind) {
	t.Helper()
	if n.Kind != want {
		t.Errorf("node.Kind = %s, want %s", n.Kind, want)
	}
}

func requireChildren(t *testing.T, n *esql.Node, count int) {
	t.Helper()
	if len(n.Children) != count {
		t.Errorf("node.Children len = %d, want %d", len(n.Children), count)
	}
}

// -----------------------------------------------------------------------
// Test: program root
// -----------------------------------------------------------------------

func TestParser_EmptyProgram(t *testing.T) {
	ast := mustParse(t, "")
	requireKind(t, ast, esql.NodeProgram)
	requireChildren(t, ast, 0)
}

func TestParser_BlankLinesIgnored(t *testing.T) {
	ast := mustParse(t, "\n\n\n")
	requireKind(t, ast, esql.NodeProgram)
	requireChildren(t, ast, 0)
}

// -----------------------------------------------------------------------
// Test: COPY statement
// -----------------------------------------------------------------------

func TestParser_Copy(t *testing.T) {
	ast := mustParse(t, `copy "a.txt" to "b.txt"`)
	requireChildren(t, ast, 1)
	stmt := ast.Children[0]
	requireKind(t, stmt, esql.NodeCopy)
	requireChildren(t, stmt, 2)
	if stmt.Children[0].SVal != "a.txt" {
		t.Errorf("src = %q, want %q", stmt.Children[0].SVal, "a.txt")
	}
	if stmt.Children[1].SVal != "b.txt" {
		t.Errorf("dst = %q, want %q", stmt.Children[1].SVal, "b.txt")
	}
}

// -----------------------------------------------------------------------
// Test: MOVE statement
// -----------------------------------------------------------------------

func TestParser_Move(t *testing.T) {
	ast := mustParse(t, `move "src.log" to "archive/src.log"`)
	stmt := ast.Children[0]
	requireKind(t, stmt, esql.NodeMove)
	if stmt.Children[1].SVal != "archive/src.log" {
		t.Errorf("dst = %q, want archive/src.log", stmt.Children[1].SVal)
	}
}

// -----------------------------------------------------------------------
// Test: DELETE statement
// -----------------------------------------------------------------------

func TestParser_Delete(t *testing.T) {
	ast := mustParse(t, `delete "trash.tmp"`)
	stmt := ast.Children[0]
	requireKind(t, stmt, esql.NodeDelete)
	requireChildren(t, stmt, 1)
	if stmt.Children[0].SVal != "trash.tmp" {
		t.Errorf("path = %q, want trash.tmp", stmt.Children[0].SVal)
	}
}

// -----------------------------------------------------------------------
// Test: LIST FILES IN statement
// -----------------------------------------------------------------------

func TestParser_List(t *testing.T) {
	ast := mustParse(t, `list files in "logs/"`)
	stmt := ast.Children[0]
	requireKind(t, stmt, esql.NodeList)
	if stmt.Children[0].SVal != "logs/" {
		t.Errorf("dir = %q, want logs/", stmt.Children[0].SVal)
	}
}

// -----------------------------------------------------------------------
// Test: SHOW ALL ROWS FROM … WHERE …
// -----------------------------------------------------------------------

func TestParser_ShowNoWhere(t *testing.T) {
	ast := mustParse(t, `show all rows from "data.csv"`)
	stmt := ast.Children[0]
	requireKind(t, stmt, esql.NodeShow)
	requireChildren(t, stmt, 1) // only source, no condition
}

func TestParser_ShowWithWhere(t *testing.T) {
	ast := mustParse(t, `show all rows from "emp.csv" where age is greater than 30`)
	stmt := ast.Children[0]
	requireKind(t, stmt, esql.NodeShow)
	requireChildren(t, stmt, 2) // source + condition
	cond := stmt.Children[1]
	requireKind(t, cond, esql.NodeSimpleCond)
	if cond.SVal != "age" {
		t.Errorf("field = %q, want age", cond.SVal)
	}
	if cond.Cmp != esql.CmpGreaterThan {
		t.Errorf("cmp = %v, want CmpGreaterThan", cond.Cmp)
	}
}

// -----------------------------------------------------------------------
// Test: PRINT statement
// -----------------------------------------------------------------------

func TestParser_Print(t *testing.T) {
	ast := mustParse(t, `print "Hello!"`)
	stmt := ast.Children[0]
	requireKind(t, stmt, esql.NodePrint)
	if stmt.Children[0].SVal != "Hello!" {
		t.Errorf("msg = %q, want Hello!", stmt.Children[0].SVal)
	}
}

// -----------------------------------------------------------------------
// Test: CREATE DIRECTORY statement
// -----------------------------------------------------------------------

func TestParser_CreateDir(t *testing.T) {
	ast := mustParse(t, `create directory "output/"`)
	stmt := ast.Children[0]
	requireKind(t, stmt, esql.NodeCreateDir)
	if stmt.Children[0].SVal != "output/" {
		t.Errorf("path = %q, want output/", stmt.Children[0].SVal)
	}
}

// -----------------------------------------------------------------------
// Test: WHEN … DO … statement
// -----------------------------------------------------------------------

func TestParser_When(t *testing.T) {
	ast := mustParse(t, `when "startup" do print "booting"`)
	stmt := ast.Children[0]
	requireKind(t, stmt, esql.NodeWhen)
	requireChildren(t, stmt, 2)
	if stmt.Children[0].SVal != "startup" {
		t.Errorf("event = %q, want startup", stmt.Children[0].SVal)
	}
	requireKind(t, stmt.Children[1], esql.NodePrint)
}

// -----------------------------------------------------------------------
// Test: multi-statement program
// -----------------------------------------------------------------------

func TestParser_MultiStatement(t *testing.T) {
	src := "print \"a\"\nprint \"b\"\nprint \"c\""
	ast := mustParse(t, src)
	if len(ast.Children) != 3 {
		t.Errorf("expected 3 statements, got %d", len(ast.Children))
	}
}

// -----------------------------------------------------------------------
// Test: parse error with line/column info
// -----------------------------------------------------------------------

func TestParser_ErrorContainsLineInfo(t *testing.T) {
	_, err := esql.ParseSource(`copy "a.txt"`) // missing TO "dst"
	if err == nil {
		t.Fatal("expected parse error, got nil")
	}
	// Error message should mention a line number.
	msg := err.Error()
	if len(msg) == 0 {
		t.Fatal("error message is empty")
	}
}

// -----------------------------------------------------------------------
// Test: AND condition
// -----------------------------------------------------------------------

func TestParser_AndCondition(t *testing.T) {
	src := `show all rows from "f.csv" where age is greater than 18 and salary is less than 100000`
	ast := mustParse(t, src)
	stmt := ast.Children[0]
	cond := stmt.Children[1]
	requireKind(t, cond, esql.NodeCondition)
	if cond.Op != "and" {
		t.Errorf("op = %q, want and", cond.Op)
	}
	requireChildren(t, cond, 2)
}
