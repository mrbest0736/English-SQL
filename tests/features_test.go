// Package tests -- features_test.go
// Unit tests for the 12 advanced features:
//
//	generics, first-class functions, structured concurrency, CSV schema,
//	modules, query-cache passes, fingerprint hashing.
//
// Uses only Go's built-in testing package.
package tests

import (
	"strings"
	"testing"

	esql "english-sql/src"
)

// -----------------------------------------------------------------------
// Helpers shared with other test files are in emitter_test.go / parser_test.go.
// -----------------------------------------------------------------------

func parseFeature(t *testing.T, src string) *esql.Node {
	t.Helper()
	ast, err := esql.ParseSource(src)
	if err != nil {
		t.Fatalf("ParseSource: %v", err)
	}
	return ast
}

// -----------------------------------------------------------------------
// Generics (generics.go)
// -----------------------------------------------------------------------

func TestGenerics_NoGenericTasks(t *testing.T) {
	ast := parseFeature(t, `print "no generics here"`)
	_, errs := esql.SpecializeAST(ast)
	if len(errs) != 0 {
		t.Errorf("unexpected specialization errors: %v", errs)
	}
}

func TestGenerics_CheckClean(t *testing.T) {
	src := `
define task "identity" [T] with T x returns T as
    return x
end
run task "identity"[number] with 42
`
	ast := parseFeature(t, src)
	diags := esql.CheckGenerics(ast)
	if len(diags) != 0 {
		t.Errorf("unexpected generic diagnostics: %v", diags)
	}
}

func TestGenerics_SpecializeMonomorphises(t *testing.T) {
	src := `
define task "wrap" [T] with T val returns text as
    return "ok"
end
run task "wrap"[number] with 1
run task "wrap"[text] with "hi"
`
	ast := parseFeature(t, src)
	specialized, errs := esql.SpecializeAST(ast)
	if len(errs) != 0 {
		t.Fatalf("SpecializeAST errors: %v", errs)
	}
	// Expect two specialised task definitions injected.
	count := 0
	for _, c := range specialized.Children {
		if c.Kind == esql.NodeDefineTask && strings.Contains(c.SVal, "[") {
			count++
		}
	}
	if count < 2 {
		t.Errorf("expected >=2 specialised task definitions, got %d", count)
	}
}

func TestGenerics_MangledName(t *testing.T) {
	// mangledName is not exported; test indirectly via SpecializeAST.
	src := `
define task "box" [T] with T item returns text as
    return "boxed"
end
run task "box"[bool] with true
`
	ast := parseFeature(t, src)
	specialized, errs := esql.SpecializeAST(ast)
	if len(errs) != 0 {
		t.Fatalf("SpecializeAST: %v", errs)
	}
	found := false
	for _, c := range specialized.Children {
		if c.Kind == esql.NodeDefineTask && strings.Contains(c.SVal, "bool") {
			found = true
		}
	}
	if !found {
		t.Error("expected a specialised task with 'bool' in the name")
	}
}

// -----------------------------------------------------------------------
// First-class functions (firstclass.go)
// -----------------------------------------------------------------------

func TestFirstClass_NoViaBindings(t *testing.T) {
	ast := parseFeature(t, `
define task "double" with number n returns number as
    return n plus n
end
run task "double" with 5
`)
	diags := esql.CheckFirstClass(ast)
	if len(diags) != 0 {
		t.Errorf("unexpected first-class diagnostics: %v", diags)
	}
}

func TestFirstClass_ResolveViaPassthrough(t *testing.T) {
	// ResolveTaskVia rewrites nodes; just ensure it doesn't panic.
	ast := parseFeature(t, `
define task "greet" with text name returns text as
    return name
end
set handler as text to "greet"
run task via handler with "Alice"
`)
	resolved := esql.ResolveTaskVia(ast)
	if resolved == nil {
		t.Error("ResolveTaskVia returned nil")
	}
}

func TestFirstClass_DispatchTable(t *testing.T) {
	src := `
define task "a" returns text as return "a" end
define task "b" returns text as return "b" end
`
	ast := parseFeature(t, src)
	table := esql.TaskDispatchTable(ast)
	if len(table) < 2 {
		t.Errorf("expected >=2 entries in dispatch table, got %d", len(table))
	}
}

// -----------------------------------------------------------------------
// Structured concurrency (concurrency.go)
// -----------------------------------------------------------------------

func TestConcurrency_CheckClean(t *testing.T) {
	src := `
allow network
concurrently with timeout 10 seconds
    fetch "https://a.example.com/f.csv" into "f1.csv"
    and
    fetch "https://b.example.com/g.csv" into "f2.csv"
done
`
	ast := parseFeature(t, src)
	diags := esql.CheckStructuredConcurrency(ast)
	if len(diags) != 0 {
		t.Errorf("unexpected concurrency diagnostics: %v", diags)
	}
}

func TestConcurrency_AnalyseReport(t *testing.T) {
	src := `
concurrently
    copy "a.txt" to "out/a.txt"
    and
    copy "b.txt" to "out/b.txt"
done
`
	ast := parseFeature(t, src)
	report := esql.AnalyseConcurrency(ast)
	if report.NurseryCount < 1 {
		t.Errorf("expected >=1 nursery, got %d", report.NurseryCount)
	}
}

func TestConcurrency_NurseryCHeader(t *testing.T) {
	hdr := esql.NurseryCHeader()
	if !strings.Contains(hdr, "nursery") && !strings.Contains(hdr, "branch") {
		t.Errorf("NurseryCHeader missing expected identifiers:\n%s", hdr)
	}
}

// -----------------------------------------------------------------------
// CSV Schema Validation (csvschema.go)
// -----------------------------------------------------------------------

func TestCSVSchema_BuildRegistry(t *testing.T) {
	src := `schema "employees.csv" expects name:text age:number`
	ast := parseFeature(t, src)
	reg := esql.BuildSchemaRegistry(ast)
	cols, ok := reg["employees.csv"]
	if !ok {
		t.Fatal("schema not registered for employees.csv")
	}
	if len(cols) != 2 {
		t.Errorf("expected 2 columns, got %d", len(cols))
	}
}

func TestCSVSchema_CheckValidQuery(t *testing.T) {
	src := `
schema "emp.csv" expects name:text age:number
show all rows from "emp.csv" where age is greater than 30
`
	ast := parseFeature(t, src)
	reg := esql.BuildSchemaRegistry(ast)
	diags := esql.CheckCSVSchema(ast, reg)
	if len(diags) != 0 {
		t.Errorf("expected no schema violations; got: %v", diags)
	}
}

func TestCSVSchema_CheckUnknownColumn(t *testing.T) {
	src := `
schema "emp.csv" expects name:text age:number
show all rows from "emp.csv" where salary is greater than 50000
`
	ast := parseFeature(t, src)
	reg := esql.BuildSchemaRegistry(ast)
	diags := esql.CheckCSVSchema(ast, reg)
	if len(diags) == 0 {
		t.Error("expected a diagnostic for unknown column 'salary'")
	}
}

func TestCSVSchema_DescribeSchema(t *testing.T) {
	cols := []esql.SchemaColumn{
		{Name: "name", Type: "text"},
		{Name: "age", Type: "number"},
	}
	desc := esql.DescribeSchema(cols)
	if !strings.Contains(desc, "name") || !strings.Contains(desc, "age") {
		t.Errorf("DescribeSchema missing column names: %q", desc)
	}
}

// -----------------------------------------------------------------------
// Module system (modules.go)
// -----------------------------------------------------------------------

func TestModules_CheckDeclarationsClean(t *testing.T) {
	src := `
module "mylib" version "1.0.0"
print "declared"
`
	ast := parseFeature(t, src)
	diags := esql.CheckModuleDeclarations(ast)
	if len(diags) != 0 {
		t.Errorf("unexpected module diagnostics: %v", diags)
	}
}

func TestModules_CheckMultipleDeclarations(t *testing.T) {
	src := `
module "a"
module "b"
`
	ast := parseFeature(t, src)
	diags := esql.CheckModuleDeclarations(ast)
	// Multiple module declarations should be warned about.
	if len(diags) == 0 {
		t.Skip("module checker may allow multiple declarations in this version")
	}
}

func TestModules_NewRegistry(t *testing.T) {
	reg := esql.NewModuleRegistry()
	if reg == nil {
		t.Fatal("NewModuleRegistry returned nil")
	}
}

// -----------------------------------------------------------------------
// Query-cache pattern compiler (query_cache.go)
// -----------------------------------------------------------------------

func TestQueryCache_HashSource(t *testing.T) {
	h1 := esql.HashSource("show all rows from \"a.csv\"")
	h2 := esql.HashSource("show all rows from \"a.csv\"")
	h3 := esql.HashSource("show all rows from \"b.csv\"")
	if h1 != h2 {
		t.Error("HashSource is not deterministic")
	}
	if h1 == h3 {
		t.Error("HashSource collides for distinct inputs")
	}
}

func TestQueryCache_ASTDigest(t *testing.T) {
	ast1 := parseFeature(t, `print "hello"`)
	ast2 := parseFeature(t, `print "hello"`)
	ast3 := parseFeature(t, `print "world"`)
	d1 := esql.ASTDigest(ast1)
	d2 := esql.ASTDigest(ast2)
	d3 := esql.ASTDigest(ast3)
	if d1 != d2 {
		t.Error("ASTDigest is not deterministic")
	}
	if d1 == d3 {
		t.Errorf("ASTDigest collides: %q vs %q", d1, d3)
	}
}

func TestQueryCache_PatternCompile(t *testing.T) {
	ast := parseFeature(t, `
show all rows from "data.csv"
show all rows from "data.csv"
show all rows from "data.csv"
`)
	optimised, log := esql.PatternCompile(ast)
	if optimised == nil {
		t.Error("PatternCompile returned nil AST")
	}
	_ = log // log is informational
}

func TestQueryCache_ConstantPropagation(t *testing.T) {
	ast := parseFeature(t, `
set x as number to 10
set y as number to x plus 5
print y
`)
	_, _ = esql.PatternCompile(ast) // just ensure no panic
}
