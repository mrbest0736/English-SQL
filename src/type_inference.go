// Package esql – type_inference.go
// Automatic type inference engine: walks the AST and infers types for variables,
// function returns, and expressions where type hints are not explicitly provided.
//
// Inference rules (in priority order):
//  1. Literal expressions: "text" → "text", 123 → "number"
//  2. Arithmetic operands: a+b, a*b → "number" if both are number-like
//  3. String concatenation: "a" + "b" → "text"
//  4. Built-in functions: csv_count(...) → "number", csv_show(...) → no type
//  5. List/map operations: new list → "list", new map → "map"
//  6. Comparison results → "bool"
//  7. Function calls: infer return type from function definition or extern
//
// Call InferTypes(ast) after parsing to populate Node.TypeHint fields.
package esql

import (
	"strings"
)

// TypeContext tracks inferred and declared types throughout the AST walk.
type TypeContext struct {
	varTypes map[string]string // varName → type
	funcRets map[string]string // funcName → return type
}

// InferTypes walks the AST and populates all unset Node.TypeHint fields
// based on context and heuristics. Returns the modified AST.
func InferTypes(root *Node) *Node {
	ctx := &TypeContext{
		varTypes: make(map[string]string),
		funcRets: make(map[string]string),
	}
	return inferTypesWalk(root, ctx)
}

func inferTypesWalk(n *Node, ctx *TypeContext) *Node {
	if n == nil {
		return nil
	}

	// First pass: infer types for all children.
	for i, ch := range n.Children {
		n.Children[i] = inferTypesWalk(ch, ctx)
	}

	// Second pass: infer type for this node.
	switch n.Kind {
	case NodeSetVar:
		// set X as TYPE to EXPR: infer TYPE from EXPR if not given
		if n.TypeHint == "" && len(n.Children) > 0 {
			n.TypeHint = inferExprType(n.Children[0], ctx)
		}
		ctx.varTypes[n.SVal] = n.TypeHint
		if n.TypeHint != "" && len(n.Children) > 0 {
			n.Children[0] = coerceExpr(n.Children[0], n.TypeHint, ctx)
		}

	case NodeDefineTask:
		// define task "name" [returns TYPE] as BODY: infer returns from body if present
		if n.Returns == "" {
			// Scan body for NodeReturn and infer from its expression.
			n.Returns = inferReturnType(n)
		}
		if n.Returns != "" {
			ctx.funcRets[n.SVal] = n.Returns
		}

	case NodeListNew:
		n.TypeHint = "list"

	case NodeMapNew:
		n.TypeHint = "map"

	case NodeListAppend, NodeListPop:
		n.TypeHint = "list"

	case NodeMapSet:
		n.TypeHint = "map"

	case NodeSimpleCond, NodeCondition:
		// Conditions don't have a type in the output, but we can infer element types.
		if n.Kind == NodeSimpleCond && len(n.Children) > 0 {
			// Both sides of comparison should be same type.
			lhsType := inferExprType(n, ctx)
			if lhsType != "" && len(n.Children) > 0 {
				n.Children[0] = coerceExpr(n.Children[0], lhsType, ctx)
			}
		}

	case NodeArith:
		// Arithmetic: infer that both operands are numbers.
		if len(n.Children) >= 2 {
			n.Children[0] = coerceExpr(n.Children[0], "number", ctx)
			n.Children[1] = coerceExpr(n.Children[1], "number", ctx)
			n.TypeHint = "number"
		}

	case NodeStringOp:
		// String operations: infer that operands are text.
		switch n.SVal {
		case "length":
			if len(n.Children) > 0 {
				n.Children[0] = coerceExpr(n.Children[0], "text", ctx)
			}
			n.TypeHint = "number"
		case "upper", "lower":
			if len(n.Children) > 0 {
				n.Children[0] = coerceExpr(n.Children[0], "text", ctx)
			}
			n.TypeHint = "text"
		case "concat", "substr":
			for i := range n.Children {
				n.Children[i] = coerceExpr(n.Children[i], "text", ctx)
			}
			n.TypeHint = "text"
		}

	case NodeCount:
		n.TypeHint = "number"

	case NodeRunTask:
		// Infer task return type from definition.
		if funcType, ok := ctx.funcRets[n.SVal]; ok {
			n.TypeHint = funcType
		}

	case NodeExpr:
		// This case is for standalone expressions; infer their type.
		if n.TypeHint == "" {
			n.TypeHint = inferExprType(n, ctx)
		}
	}

	return n
}

// inferExprType returns the inferred type of an expression node.
func inferExprType(n *Node, ctx *TypeContext) string {
	if n == nil {
		return ""
	}

	if n.TypeHint != "" {
		return n.TypeHint
	}

	switch n.Kind {
	case NodeExpr:
		// Literal string: "..."
		if strings.HasPrefix(n.SVal, "\"") {
			return "text"
		}
		// Literal number: 123, 3.14
		if n.NVal != 0 || (n.SVal != "" && isNumericLiteral(n.SVal)) {
			return "number"
		}
		// Boolean literals
		if n.SVal == "true" || n.SVal == "false" {
			return "bool"
		}
		// Variable reference: look up in context
		if varType, ok := ctx.varTypes[n.SVal]; ok {
			return varType
		}
		return ""

	case NodeArith:
		return "number"

	case NodeStringOp:
		if n.SVal == "length" {
			return "number"
		}
		return "text"

	case NodeCount:
		return "number"

	case NodeListNew:
		return "list"

	case NodeMapNew:
		return "map"

	case NodeRunTask:
		if funcType, ok := ctx.funcRets[n.SVal]; ok {
			return funcType
		}
		return ""

	case NodeListGet:
		if len(n.Children) > 0 && n.Children[0].TypeHint == "list" {
			return "text" // list elements are always strings
		}
		return ""

	case NodeMapGet:
		return "text" // map values are always strings

	default:
		return ""
	}
}

// coerceExpr attempts to coerce an expression to a target type, returning
// the expression (possibly wrapped or modified). In practice, English-SQL
// doesn't have explicit coercion operators, so this mainly tags the expr
// with the expected type for validation.
func coerceExpr(expr *Node, targetType string, ctx *TypeContext) *Node {
	if expr == nil {
		return nil
	}
	exprType := inferExprType(expr, ctx)
	// Warn if types clearly mismatch (this would be caught by checker later).
	// For now, just return the expression as-is.
	_ = exprType
	_ = targetType
	return expr
}

// inferReturnType walks the task body and infers return type from NodeReturn
// statements. If multiple return statements exist with conflicting types,
// returns "". If no returns exist, returns "".
func inferReturnType(taskNode *Node) string {
	if len(taskNode.Children) == 0 {
		return ""
	}
	body := taskNode.Children[len(taskNode.Children)-1]
	if body == nil {
		return ""
	}

	ctx := &TypeContext{varTypes: make(map[string]string), funcRets: make(map[string]string)}
	returnType := ""
	walkForReturnType(body, ctx, &returnType)
	return returnType
}

func walkForReturnType(n *Node, ctx *TypeContext, resultType *string) {
	if n == nil {
		return
	}

	if n.Kind == NodeReturn && len(n.Children) > 0 {
		returnedType := inferExprType(n.Children[0], ctx)
		if returnedType != "" {
			if *resultType == "" {
				*resultType = returnedType
			} else if *resultType != returnedType {
				// Type conflict: mark as ambiguous by setting to empty
				*resultType = ""
			}
		}
	}

	for _, ch := range n.Children {
		walkForReturnType(ch, ctx, resultType)
	}
}

// isNumericLiteral returns true if s looks like a number (e.g. "123", "3.14").
func isNumericLiteral(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if !((r >= '0' && r <= '9') || r == '.' || (i == 0 && (r == '+' || r == '-'))) {
			return false
		}
	}
	return true
}

// SuggestType returns a user-friendly suggestion for what type a variable
// *should* be based on its usage patterns. Used in diagnostics.
func SuggestType(varName string, usageCtx *TypeContext) string {
	if typeHint, ok := usageCtx.varTypes[varName]; ok && typeHint != "" {
		return typeHint
	}
	return "" // Can't suggest
}
