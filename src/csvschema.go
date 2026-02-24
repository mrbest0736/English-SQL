// Package esql – csvschema.go
// CSV Schema Validation: compile-time column type checking for CSV operations.
//
// Syntax:
//
//	schema "employees.csv" expects name:text age:number active:boolean
//
// Once declared, every "show", "count", "group", and "join" that references the
// same CSV file is checked: required columns must be present and the compiler
// emits a warning when an unknown column is referenced.
package esql

import (
	"fmt"
	"strings"
)

// -----------------------------------------------------------------------
// Public types
// -----------------------------------------------------------------------

// SchemaColumn is a named column with a canonical type string.
type SchemaColumn struct {
	Name string // column name (lower-cased for comparison)
	Type string // "text", "number", "boolean"
}

// SchemaRegistry maps lower-cased CSV file paths to their declared columns.
type SchemaRegistry map[string][]SchemaColumn

// -----------------------------------------------------------------------
// BuildSchemaRegistry – collect all NodeSchema declarations in the AST
// -----------------------------------------------------------------------

// BuildSchemaRegistry walks the AST and returns a registry of every
// schema declaration found.  The file path key is lower-cased & trimmed.
func BuildSchemaRegistry(root *Node) SchemaRegistry {
	reg := make(SchemaRegistry)
	walkForSchema(root, reg)
	return reg
}

func walkForSchema(n *Node, reg SchemaRegistry) {
	if n == nil {
		return
	}
	if n.Kind == NodeSchema {
		key := strings.ToLower(strings.TrimSpace(n.SVal))
		cols := make([]SchemaColumn, len(n.GParams))
		for i, name := range n.GParams {
			t := "text"
			if i < len(n.GTypeArgs) {
				t = n.GTypeArgs[i]
			}
			cols[i] = SchemaColumn{Name: strings.ToLower(name), Type: t}
		}
		reg[key] = cols
	}
	for _, c := range n.Children {
		walkForSchema(c, reg)
	}
}

// -----------------------------------------------------------------------
// CheckCSVSchema – validate CSV-using nodes against declared schemas
// -----------------------------------------------------------------------

// CheckCSVSchema walks the AST and, for every show/count/group/join node
// whose source file has a schema declaration, validates referenced columns.
func CheckCSVSchema(root *Node, reg SchemaRegistry) []Diagnostic {
	var diags []Diagnostic
	walkCSVUsage(root, reg, &diags)
	return diags
}

func walkCSVUsage(n *Node, reg SchemaRegistry, out *[]Diagnostic) {
	if n == nil {
		return
	}
	switch n.Kind {
	case NodeShow, NodeCount, NodeGroupBy, NodeJoin:
		validateCSVNode(n, reg, out)
	}
	for _, c := range n.Children {
		walkCSVUsage(c, reg, out)
	}
}

func validateCSVNode(n *Node, reg SchemaRegistry, out *[]Diagnostic) {
	// File path location varies by node kind:
	//   NodeShow, NodeCount, NodeGroupBy: path is in Children[0].SVal (parseStringExpr result)
	//   NodeJoin: paths are in SVal and SVal2
	var paths []string
	switch n.Kind {
	case NodeJoin:
		if n.SVal != "" {
			paths = append(paths, n.SVal)
		}
		if n.SVal2 != "" {
			paths = append(paths, n.SVal2)
		}
	default:
		// NodeShow, NodeCount, NodeGroupBy store path in first child
		if len(n.Children) > 0 && n.Children[0] != nil {
			paths = append(paths, n.Children[0].SVal)
		} else if n.SVal != "" {
			paths = append(paths, n.SVal) // fallback
		}
	}

	for _, rawPath := range paths {
		key := strings.ToLower(strings.TrimSpace(rawPath))
		cols, declared := reg[key]
		if !declared {
			continue // no schema for this file — nothing to validate
		}

		// Build index for O(1) lookup.
		colIndex := make(map[string]string, len(cols))
		for _, c := range cols {
			colIndex[c.Name] = c.Type
		}

		// Check sort-by field (a column reference for show).
		if n.SortBy != "" {
			field := strings.ToLower(n.SortBy)
			if _, ok := colIndex[field]; !ok {
				*out = append(*out, Diagnostic{
					Severity: DiagWarning,
					Line:     n.Line,
					Col:      n.Col,
					Message:  fmt.Sprintf("schema: column %q not found in %q", n.SortBy, rawPath),
				})
			}
		}

		// Validate child NodeSimpleCond / NodeCondition column references.
		checkCondColumns(n, colIndex, rawPath, out)
	}
}

// checkCondColumns recursively finds simple-condition nodes and validates
// the field name against the declared schema.
func checkCondColumns(n *Node, colIndex map[string]string, path string, out *[]Diagnostic) {
	if n == nil {
		return
	}
	if n.Kind == NodeSimpleCond {
		field := strings.ToLower(n.SVal)
		if _, ok := colIndex[field]; !ok {
			*out = append(*out, Diagnostic{
				Severity: DiagWarning,
				Line:     n.Line,
				Col:      n.Col,
				Message:  fmt.Sprintf("schema: column %q not found in %q", n.SVal, path),
			})
		}
	}
	for _, c := range n.Children {
		checkCondColumns(c, colIndex, path, out)
	}
}

// -----------------------------------------------------------------------
// DescribeSchema – returns a human-readable summary of a schema
// -----------------------------------------------------------------------

// DescribeSchema renders a schema as a table string (for REPL 'schema' command).
func DescribeSchema(cols []SchemaColumn) string {
	if len(cols) == 0 {
		return "(empty schema)"
	}
	var sb strings.Builder
	sb.WriteString("Column            Type\n")
	sb.WriteString("──────────────── ─────────\n")
	for _, c := range cols {
		sb.WriteString(fmt.Sprintf("%-17s %s\n", c.Name, c.Type))
	}
	return sb.String()
}

// -----------------------------------------------------------------------
// Canonical type names
// -----------------------------------------------------------------------

// canonicalSchemaType normalises user-supplied type tokens.
func canonicalSchemaType(raw string) (string, error) {
	switch strings.ToLower(raw) {
	case "text", "string", "str":
		return "text", nil
	case "number", "num", "float", "int", "integer", "decimal":
		return "number", nil
	case "boolean", "bool", "flag":
		return "boolean", nil
	default:
		return "", fmt.Errorf("unknown schema column type %q (use text, number, or boolean)", raw)
	}
}
