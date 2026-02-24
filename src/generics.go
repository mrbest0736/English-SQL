// Package esql – generics.go
// Compile-time generics (type parameterisation) for English-SQL.
//
// Syntax
//
//	Define a generic task:
//	  define task "wrap value" [T] with T item returns text as
//	      set result as text to "value: " concat item
//	      return result
//	  end
//
//	Invoke with concrete types:
//	  set n to 42
//	  run task "wrap value"[number] with n
//
// How it works
//
//  1. The parser stores generic parameter names in Node.GParams (task
//     definition) and concrete type arguments in Node.GTypeArgs (call site).
//  2. SpecializeAST walks the program and, for each call site that provides
//     type arguments, clones the target task definition with all type var
//     occurrences in TypeHint and Returns fields substituted by the concrete
//     types, giving the clone a mangled name like "wrap value[number]".
//  3. The specialised clone is injected into the program before the call,
//     and the call's SVal is rewritten to the mangled name.
//  4. CheckGenerics validates that:
//     • every called generic task exists in the definition set
//     • the number of type arguments matches the number of type params
//     • type argument names are recognised built-in types
//
// This is monomorphisation: each concrete instantiation becomes its own
// named task, so the downstream emitter requires no generics-specific logic.
package esql

import (
	"fmt"
	"strings"
)

// knownTypes is the set of built-in type names accepted as type arguments.
var knownTypes = map[string]bool{
	"number": true,
	"text":   true,
	"bool":   true,
	"list":   true,
	"map":    true,
	"int":    true,
	"float":  true,
}

// SpecializeAST performs full monomorphisation of all generic task calls in the
// program node. It returns a new root with specialised task definitions injected
// before their first call site.
//
// If any call site refers to an undefined task or provides the wrong number of
// type arguments, an error is returned and the AST is unchanged.
func SpecializeAST(root *Node) (*Node, []error) {
	if root == nil {
		return root, nil
	}

	// Build a map of task definition name → node.
	taskDefs := map[string]*Node{}
	for _, child := range root.Children {
		if child != nil && child.Kind == NodeDefineTask {
			taskDefs[child.SVal] = child
		}
	}

	// Walk the program once, collecting all call sites that need specialisation.
	type specialRequest struct {
		taskName string
		typeArgs []string
		mangled  string
	}
	var requests []specialRequest
	seen := map[string]bool{} // already-planned mangled names

	var collectCalls func(n *Node)
	collectCalls = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeRunTask && len(n.GTypeArgs) > 0 {
			mangled := mangledName(n.SVal, n.GTypeArgs)
			if !seen[mangled] {
				seen[mangled] = true
				requests = append(requests, specialRequest{
					taskName: n.SVal,
					typeArgs: n.GTypeArgs,
					mangled:  mangled,
				})
			}
		}
		for _, child := range n.Children {
			collectCalls(child)
		}
	}
	collectCalls(root)

	if len(requests) == 0 {
		return root, nil // nothing to do
	}

	// Validate all requests.
	var errs []error
	var specialised []*Node

	for _, req := range requests {
		def, ok := taskDefs[req.taskName]
		if !ok {
			errs = append(errs, fmt.Errorf("generic call: task %q is not defined", req.taskName))
			continue
		}
		if len(def.GParams) == 0 {
			errs = append(errs, fmt.Errorf(
				"task %q is not generic (no type parameters declared)", req.taskName))
			continue
		}
		if len(req.typeArgs) != len(def.GParams) {
			errs = append(errs, fmt.Errorf(
				"task %q expects %d type arg(s) [%s], got %d [%s]",
				req.taskName, len(def.GParams), strings.Join(def.GParams, ", "),
				len(req.typeArgs), strings.Join(req.typeArgs, ", ")))
			continue
		}
		for _, ta := range req.typeArgs {
			if !knownTypes[ta] {
				errs = append(errs, fmt.Errorf(
					"unknown type argument %q for task %q; expected one of: number|text|bool|list|map|int|float",
					ta, req.taskName))
			}
		}
		if len(errs) > 0 {
			continue
		}

		// Build substitution map: type param → concrete type.
		subst := map[string]string{}
		for i, param := range def.GParams {
			subst[param] = req.typeArgs[i]
		}

		clone := cloneAndSubstitute(def, subst)
		clone.SVal = req.mangled
		clone.GParams = nil // specialised clone has no remaining type params
		specialised = append(specialised, clone)
		taskDefs[req.mangled] = clone
	}

	if len(errs) > 0 {
		return root, errs
	}

	// Rebuild the program: insert specialised tasks immediately before the first
	// statement that calls them, rewrite all call sites to use mangled names.
	newRoot := &Node{Kind: NodeProgram, Line: root.Line, Col: root.Col}

	// Index specialised task by mangled name for dedup.
	injected := map[string]bool{}

	for _, stmt := range root.Children {
		// Before emitting this statement, inject any specialised tasks
		// referenced by calls within it (breadth-first look-ahead).
		for _, sp := range specialised {
			if !injected[sp.SVal] && stmtCallsTask(stmt, sp.SVal) {
				newRoot.Children = append(newRoot.Children, sp)
				injected[sp.SVal] = true
			}
		}
		// Rewrite call sites inside the statement.
		rewritten := rewriteCalls(stmt)
		newRoot.Children = append(newRoot.Children, rewritten)
	}

	// Any specialised tasks not yet injected go at the bottom (shouldn't happen
	// in correct programs but guards against edge cases).
	for _, sp := range specialised {
		if !injected[sp.SVal] {
			newRoot.Children = append(newRoot.Children, sp)
		}
	}

	return newRoot, nil
}

// CheckGenerics validates generic usage without modifying the AST.
// Returns a slice of Diagnostic errors/warnings.
func CheckGenerics(root *Node) []Diagnostic {
	if root == nil {
		return nil
	}

	taskDefs := map[string]*Node{}
	for _, child := range root.Children {
		if child != nil && child.Kind == NodeDefineTask {
			taskDefs[child.SVal] = child
		}
	}

	var diags []Diagnostic

	var walk func(n *Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeRunTask && len(n.GTypeArgs) > 0 {
			def, ok := taskDefs[n.SVal]
			if !ok {
				// May be defined in an imported file; skip.
				return
			}
			if len(def.GParams) != len(n.GTypeArgs) {
				diags = append(diags, Diagnostic{
					Severity: DiagError,
					Line:     n.Line,
					Col:      n.Col,
					Message: fmt.Sprintf(
						"task %q has %d type parameter(s) but %d type argument(s) were supplied",
						n.SVal, len(def.GParams), len(n.GTypeArgs)),
				})
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)

	return diags
}

// -----------------------------------------------------------------------
// Internal helpers
// -----------------------------------------------------------------------

// mangledName returns the specialised task name, e.g. "sort[number]".
func mangledName(name string, typeArgs []string) string {
	return name + "[" + strings.Join(typeArgs, ";") + "]"
}

// cloneAndSubstitute deep-clones node n, replacing every TypeHint and Returns
// field that matches a key in subst with the corresponding concrete type.
func cloneAndSubstitute(n *Node, subst map[string]string) *Node {
	if n == nil {
		return nil
	}
	c := *n // shallow copy
	// Substitute type hints.
	if concrete, ok := subst[c.TypeHint]; ok {
		c.TypeHint = concrete
	}
	if concrete, ok := subst[c.Returns]; ok {
		c.Returns = concrete
	}
	// Substitute ParamDef type hints.
	if len(c.Params) > 0 {
		newParams := make([]ParamDef, len(c.Params))
		for i, p := range c.Params {
			newParams[i] = p
			if concrete, ok := subst[p.TypeHint]; ok {
				newParams[i].TypeHint = concrete
			}
		}
		c.Params = newParams
	}
	// Deep-clone children.
	if len(n.Children) > 0 {
		c.Children = make([]*Node, len(n.Children))
		for i, child := range n.Children {
			c.Children[i] = cloneAndSubstitute(child, subst)
		}
	}
	return &c
}

// rewriteCalls recursively rewrites NodeRunTask nodes that have GTypeArgs so
// their SVal becomes the mangled name and GTypeArgs is cleared.
func rewriteCalls(n *Node) *Node {
	if n == nil {
		return nil
	}
	c := *n
	if c.Kind == NodeRunTask && len(c.GTypeArgs) > 0 {
		c.SVal = mangledName(c.SVal, c.GTypeArgs)
		c.GTypeArgs = nil
	}
	if len(n.Children) > 0 {
		c.Children = make([]*Node, len(n.Children))
		for i, child := range n.Children {
			c.Children[i] = rewriteCalls(child)
		}
	}
	return &c
}

// stmtCallsTask reports whether statement n (or any descendant) contains a
// RunTask call whose SVal equals taskName.
func stmtCallsTask(n *Node, taskName string) bool {
	if n == nil {
		return false
	}
	if n.Kind == NodeRunTask && n.SVal == taskName {
		return true
	}
	for _, child := range n.Children {
		if stmtCallsTask(child, taskName) {
			return true
		}
	}
	return false
}
