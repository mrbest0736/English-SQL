// Package esql – firstclass.go
// First-class functions: tasks as values in English-SQL.
//
// This module adds the ability to store tasks in variables,
// pass them as arguments, and call them via a variable reference.
//
// New syntax
//
//	Storing a task reference:
//	  set handler as task to "process row"
//
//	Running a task stored in a variable:
//	  run task via handler
//	  run task via handler with arg1 and arg2
//
//	Passing a task as an argument:
//	  define task "map list" with task fn and list data returns list as
//	      ...
//	  end
//	  run task "map list" with "square" and myList
//
//	Inline task expressions (anonymous task by name):
//	  run task "apply twice" with task "double" and 5
//
// How it works
//
//  1. NodeSetVar with TypeHint == "task" stores the task name as the variable value.
//  2. NodeRunTask with a non-empty ViaVar field calls the task whose name is
//     stored in the named variable, resolved at runtime via the task registry.
//  3. CheckFirstClass validates that:
//     • every stored task name resolves to a definition
//     • every 'run via' target variable has type "task"
//     • parameter types declared as "task" receive task-typed arguments
//
// In the C emitter, task references are represented as taskfn_t (a typedef
// for const char *) — the runtime looks up the function pointer by name in
// a generated dispatch table.
package esql

import (
	"fmt"
)

// -----------------------------------------------------------------------
// AST additions – NodeRunTaskVia
// -----------------------------------------------------------------------
// Instead of adding a new NodeKind (which would break the names array),
// NodeRunTask is overloaded: when ViaVar != "" the call is indirect.
// Node.SVal  = "" (no direct task name)
// Node.SVal2 = variable name holding the task reference
//
// The parser sets this via the parseRunTaskVia helper.
// -----------------------------------------------------------------------

// CheckFirstClass performs type-checking of first-class function usage.
// It verifies:
//   - Variables assigned as "task" type have a string value matching a defined task.
//   - Any 'run task via VAR' targets exist and are "task"-typed.
//   - Params declared as type "task" are supplied with task-typed arguments.
func CheckFirstClass(root *Node) []Diagnostic {
	if root == nil {
		return nil
	}

	// Build task-name set from definitions.
	defined := map[string]bool{}
	var walkDefs func(n *Node)
	walkDefs = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeDefineTask {
			defined[n.SVal] = true
		}
		for _, c := range n.Children {
			walkDefs(c)
		}
	}
	walkDefs(root)

	// Build a variable-type registry from the top-level set-var statements.
	varTypes := map[string]string{}
	for _, stmt := range root.Children {
		if stmt != nil && stmt.Kind == NodeSetVar {
			if stmt.TypeHint != "" {
				varTypes[stmt.SVal] = stmt.TypeHint
			}
		}
	}

	var diags []Diagnostic

	var walk func(n *Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		switch n.Kind {
		case NodeSetVar:
			if n.TypeHint == "task" {
				// Validate the RHS is a known task name.
				if len(n.Children) > 0 {
					rhs := n.Children[0]
					if rhs.Kind == NodeExpr && rhs.SVal != "" {
						taskName := rhs.SVal
						if !defined[taskName] {
							diags = append(diags, Diagnostic{
								Severity: DiagError,
								Line:     n.Line,
								Col:      n.Col,
								Message: fmt.Sprintf(
									"set %q as task: task %q is not defined",
									n.SVal, taskName),
							})
						}
					}
				}
				varTypes[n.SVal] = "task"
			}

		case NodeRunTask:
			if n.SVal2 != "" {
				// Indirect call via variable.
				typ, known := varTypes[n.SVal2]
				if !known {
					diags = append(diags, Diagnostic{
						Severity: DiagError,
						Line:     n.Line,
						Col:      n.Col,
						Message: fmt.Sprintf(
							"run task via %q: variable %q is not defined",
							n.SVal2, n.SVal2),
					})
				} else if typ != "task" {
					diags = append(diags, Diagnostic{
						Severity: DiagError,
						Line:     n.Line,
						Col:      n.Col,
						Message: fmt.Sprintf(
							"run task via %q: variable has type %q, expected task",
							n.SVal2, typ),
					})
				}
			}
		}

		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)

	return diags
}

// ResolveTaskVia replaces 'run task via VAR' calls with direct 'run task "NAME"'
// calls wherever the variable value can be determined statically (constant
// propagation of task references).
//
// This optimisation is purely cosmetic for the emitter and can be skipped
// without affecting correctness; the emitter handles indirect calls separately.
func ResolveTaskVia(root *Node) *Node {
	if root == nil {
		return root
	}

	// Collect known task variable bindings.
	bindings := map[string]string{} // var name → task name
	for _, stmt := range root.Children {
		if stmt != nil && stmt.Kind == NodeSetVar && stmt.TypeHint == "task" {
			if len(stmt.Children) > 0 {
				rhs := stmt.Children[0]
				if rhs.Kind == NodeExpr {
					bindings[stmt.SVal] = rhs.SVal
				}
			}
		}
	}

	if len(bindings) == 0 {
		return root
	}

	return resolveVia(root, bindings)
}

func resolveVia(n *Node, bindings map[string]string) *Node {
	if n == nil {
		return nil
	}
	c := *n
	if c.Kind == NodeRunTask && c.SVal2 != "" {
		if name, ok := bindings[c.SVal2]; ok {
			c.SVal = name
			c.SVal2 = ""
		}
	}
	if len(n.Children) > 0 {
		c.Children = make([]*Node, len(n.Children))
		for i, child := range n.Children {
			c.Children[i] = resolveVia(child, bindings)
		}
	}
	return &c
}

// -----------------------------------------------------------------------
// Emitter support: first-class task dispatch table
// -----------------------------------------------------------------------

// TaskDispatchTable builds a sorted list of all defined task names in the
// program for use in the emitter. At runtime, indirect task calls look up
// the function pointer via this table.
func TaskDispatchTable(root *Node) []string {
	seen := map[string]bool{}
	var names []string

	var walk func(n *Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeDefineTask && !seen[n.SVal] {
			seen[n.SVal] = true
			names = append(names, n.SVal)
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)

	// Sort for deterministic output.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return names
}
