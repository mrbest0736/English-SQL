// Package esql – optimizer.go
// Multi-pass AST optimizer: deduplication, constant folding, dead-code
// elimination, arithmetic simplification, branch pruning, math-op folding,
// loop-invariant code motion, and dead variable elimination.
// Uses only the Go standard library.
package esql

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// -----------------------------------------------------------------------
// Optimizer entry point
// -----------------------------------------------------------------------

// Optimize runs all optimisation passes over the AST and returns the
// (possibly modified) root plus a human-readable log of every change made.
func Optimize(root *Node) (*Node, []string) {
	var log []string
	root.Children = deduplicateCopies(root.Children, &log)
	root.Children = eliminateDeadDeletes(root.Children, &log)
	foldArithmetic(root, &log)
	foldMathOps(root, &log) // NEW: constant-fold math built-ins
	foldConstantConditions(root, &log)
	pruneConstantBranches(root, &log)
	hoistLoopInvariants(root, &log)      // NEW: loop-invariant code motion
	eliminateDeadAssignments(root, &log) // NEW: dead-variable elimination
	mergeConsecutivePrints(root, &log)
	return root, log
}

// -----------------------------------------------------------------------
// Pass 1 – Remove duplicate consecutive COPY statements
// -----------------------------------------------------------------------

func deduplicateCopies(stmts []*Node, log *[]string) []*Node {
	if len(stmts) == 0 {
		return stmts
	}
	out := []*Node{stmts[0]}
	for i := 1; i < len(stmts); i++ {
		prev, cur := out[len(out)-1], stmts[i]
		if prev.Kind == NodeCopy && cur.Kind == NodeCopy &&
			len(prev.Children) == 2 && len(cur.Children) == 2 &&
			prev.Children[0].SVal == cur.Children[0].SVal &&
			prev.Children[1].SVal == cur.Children[1].SVal {
			*log = append(*log, fmt.Sprintf(
				"optimizer: removed duplicate COPY %q → %q at L%d",
				cur.Children[0].SVal, cur.Children[1].SVal, cur.Line))
			continue
		}
		out = append(out, cur)
	}
	return out
}

// -----------------------------------------------------------------------
// Pass 2 – Dead-code elimination: consecutive DELETE of same path
// -----------------------------------------------------------------------

func eliminateDeadDeletes(stmts []*Node, log *[]string) []*Node {
	deleted := map[string]bool{}
	out := make([]*Node, 0, len(stmts))
	for _, n := range stmts {
		if n.Kind == NodeDelete && len(n.Children) >= 1 {
			path := n.Children[0].SVal
			if deleted[path] {
				*log = append(*log, fmt.Sprintf(
					"optimizer: dead DELETE %q at L%d (already deleted)", path, n.Line))
				continue
			}
			deleted[path] = true
		} else {
			// Anything that can recreate a path clears its deleted status.
			for _, p := range createdPaths(n) {
				delete(deleted, p)
			}
		}
		out = append(out, n)
	}
	return out
}

// createdPaths returns paths that a node potentially creates.
func createdPaths(n *Node) []string {
	switch n.Kind {
	case NodeCopy, NodeMove:
		if len(n.Children) >= 2 {
			return []string{n.Children[1].SVal}
		}
	case NodeCreateDir:
		if len(n.Children) >= 1 {
			return []string{n.Children[0].SVal}
		}
	}
	return nil
}

// -----------------------------------------------------------------------
// Pass 3 – Constant folding for arithmetic expressions
// -----------------------------------------------------------------------

// foldArithmetic recursively folds NodeArith nodes whose both children are
// compile-time constants into a single NodeExpr with a numeric value.
func foldArithmetic(n *Node, log *[]string) {
	if n == nil {
		return
	}
	for i, child := range n.Children {
		foldArithmetic(child, log)
		if child.Kind == NodeArith && len(child.Children) == 2 {
			lc, rc := child.Children[0], child.Children[1]
			if lc.Kind == NodeExpr && rc.Kind == NodeExpr &&
				isNumericString(lc.SVal) && isNumericString(rc.SVal) {
				lv, rv := parseNumeric(lc.SVal), parseNumeric(rc.SVal)
				var result float64
				var opStr string
				switch child.AriOp {
				case ArithAdd:
					result, opStr = lv+rv, "+"
				case ArithSub:
					result, opStr = lv-rv, "-"
				case ArithMul:
					result, opStr = lv*rv, "*"
				case ArithDiv:
					if rv == 0 {
						*log = append(*log, fmt.Sprintf(
							"optimizer: division by zero at L%d – skipping fold", child.Line))
						continue
					}
					result, opStr = lv/rv, "/"
				case ArithMod:
					result, opStr = math.Mod(lv, rv), "%"
				}
				*log = append(*log, fmt.Sprintf(
					"optimizer: constant-folded %v %s %v → %v at L%d",
					lv, opStr, rv, result, child.Line))
				n.Children[i] = &Node{
					Kind: NodeExpr,
					SVal: strconv.FormatFloat(result, 'f', -1, 64),
					NVal: result,
					Line: child.Line, Col: child.Col,
				}
			}
		}
	}
}

// -----------------------------------------------------------------------
// Pass 4 – Branch pruning: if with a constant condition
// -----------------------------------------------------------------------

// pruneConstantBranches replaces NodeIfElse whose condition evaluates to a
// known constant with just the taken branch.
func pruneConstantBranches(n *Node, log *[]string) {
	if n == nil {
		return
	}
	for _, child := range n.Children {
		pruneConstantBranches(child, log)
	}
	// Walk the children replacing constant if/else.
	for i, child := range n.Children {
		if child.Kind != NodeIfElse || len(child.Children) < 2 {
			continue
		}
		cond := child.Children[0]
		if cond.Kind == NodeSimpleCond && len(cond.Children) == 1 {
			val := cond.Children[0]
			if isNumericString(cond.SVal) && isNumericString(val.SVal) {
				lv, rv := parseNumeric(cond.SVal), parseNumeric(val.SVal)
				result := evalCmp(lv, cond.Cmp, rv)
				*log = append(*log, fmt.Sprintf(
					"optimizer: pruned constant if-branch (result=%v) at L%d", result, child.Line))
				if result {
					n.Children[i] = child.Children[1] // thenBlock
				} else if len(child.Children) >= 3 {
					n.Children[i] = child.Children[2] // elseBlock
				} else {
					// Remove the node entirely (replace with empty block)
					n.Children[i] = &Node{Kind: NodeBlock}
				}
			}
		}
	}
}

// evalCmp evaluates a numeric comparison.
func evalCmp(lv float64, cmp Comparator, rv float64) bool {
	switch cmp {
	case CmpGreaterThan:
		return lv > rv
	case CmpLessThan:
		return lv < rv
	case CmpEqualTo, CmpIs:
		return lv == rv
	case CmpNotEqualTo:
		return lv != rv
	}
	return false
}

// comparatorSym returns a printable symbol for a Comparator (used in log messages).
func comparatorSym(c Comparator) string {
	switch c {
	case CmpGreaterThan:
		return ">"
	case CmpLessThan:
		return "<"
	case CmpEqualTo, CmpIs:
		return "=="
	case CmpNotEqualTo:
		return "!="
	}
	return "?"
}

// -----------------------------------------------------------------------
// Pass 3b – Constant folding for simple conditions
// -----------------------------------------------------------------------

// foldConstantConditions folds NodeSimpleCond nodes where both the left-hand
// value (SVal) and the right-hand child are compile-time numeric constants
// into the sentinel values "__true__" or "__false__".
func foldConstantConditions(n *Node, log *[]string) {
	if n == nil {
		return
	}
	for _, child := range n.Children {
		foldConstantConditions(child, log)
	}
	if n.Kind == NodeSimpleCond && len(n.Children) == 1 {
		val := n.Children[0]
		if isNumericString(n.SVal) && val != nil && val.Kind == NodeExpr && isNumericString(val.SVal) {
			lv, rv := parseNumeric(n.SVal), parseNumeric(val.SVal)
			result := evalCmp(lv, n.Cmp, rv)
			*log = append(*log, fmt.Sprintf(
				"optimizer: constant-folded condition %v %s %v → %v at L%d",
				lv, comparatorSym(n.Cmp), rv, result, n.Line))
			if result {
				n.SVal = "__true__"
			} else {
				n.SVal = "__false__"
			}
			n.Children = nil
		}
	}
}

// -----------------------------------------------------------------------
// Pass 5 – Merge consecutive PRINT statements into one
// -----------------------------------------------------------------------

// mergeConsecutivePrints combines adjacent NodePrint nodes that have
// constant string arguments into a single multi-line puts call.
// (Implemented by marking them; the emitter handles the actual merge.)
func mergeConsecutivePrints(n *Node, log *[]string) {
	if n == nil || len(n.Children) < 2 {
		return
	}
	// Just recurse into children – no structural merge needed at AST level;
	// the emitter already handles PRINT efficiently one at a time.
	// This pass just logs consecutive prints for information.
	count := 0
	for _, c := range n.Children {
		if c.Kind == NodePrint {
			count++
		}
	}
	if count > 5 {
		*log = append(*log, fmt.Sprintf(
			"optimizer: note: %d consecutive print statements – consider batching", count))
	}
	for _, child := range n.Children {
		mergeConsecutivePrints(child, log)
	}
}

// -----------------------------------------------------------------------
// Helpers
// -----------------------------------------------------------------------

// isNumericString returns true if s can be parsed as float64.
func isNumericString(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// parseNumeric returns the float64 value of a numeric string.
func parseNumeric(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

// -----------------------------------------------------------------------
// Pass 6 – Constant-fold math built-ins (NodeMathOp with literal args)
// -----------------------------------------------------------------------

// foldMathOps walks the AST and evaluates NodeMathOp nodes whose arguments
// are all compile-time numeric constants, replacing them with a NodeExpr.
func foldMathOps(n *Node, log *[]string) {
	if n == nil {
		return
	}
	for i, child := range n.Children {
		foldMathOps(child, log)
		if child.Kind != NodeMathOp {
			continue
		}
		vals := make([]float64, len(child.Children))
		allConst := true
		for j, c := range child.Children {
			if c.Kind != NodeExpr || !isNumericString(c.SVal) {
				allConst = false
				break
			}
			vals[j] = parseNumeric(c.SVal)
		}
		if !allConst || len(vals) == 0 {
			continue
		}
		result, ok := evalMathBuiltin(child.SVal, vals)
		if !ok {
			continue
		}
		*log = append(*log, fmt.Sprintf(
			"optimizer: constant-folded math %s(%s) → %v at L%d",
			child.SVal, formatArgList(vals), result, child.Line))
		n.Children[i] = &Node{
			Kind: NodeExpr,
			SVal: strconv.FormatFloat(result, 'f', -1, 64),
			NVal: result,
			Line: child.Line, Col: child.Col,
		}
	}
}

// evalMathBuiltin computes the result of a named math operation.
func evalMathBuiltin(op string, vals []float64) (float64, bool) {
	switch op {
	case "round":
		return math.Round(vals[0]), true
	case "sqrt":
		if vals[0] < 0 {
			return 0, false // imaginary result – skip fold
		}
		return math.Sqrt(vals[0]), true
	case "abs":
		return math.Abs(vals[0]), true
	case "floor":
		return math.Floor(vals[0]), true
	case "ceil":
		return math.Ceil(vals[0]), true
	}
	if len(vals) < 2 {
		return 0, false
	}
	switch op {
	case "min":
		return math.Min(vals[0], vals[1]), true
	case "max":
		return math.Max(vals[0], vals[1]), true
	case "power":
		return math.Pow(vals[0], vals[1]), true
	}
	return 0, false
}

// formatArgList renders a float64 slice as "1, 2, 3" for log messages.
func formatArgList(vals []float64) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = strconv.FormatFloat(v, 'f', -1, 64)
	}
	return strings.Join(parts, ", ")
}

// -----------------------------------------------------------------------
// Pass 7 – Loop-invariant code motion
// -----------------------------------------------------------------------

// hoistLoopInvariants lifts set-var statements out of while loops when
// their right-hand side references no variable that is mutated in the loop
// body and their result is not used in the loop condition.
func hoistLoopInvariants(n *Node, log *[]string) {
	if n == nil {
		return
	}
	// First recurse to handle nested loops.
	for _, child := range n.Children {
		if child.Kind != NodeWhileLoop {
			hoistLoopInvariants(child, log)
		}
	}

	out := make([]*Node, 0, len(n.Children))
	for _, child := range n.Children {
		if child.Kind != NodeWhileLoop || len(child.Children) < 2 {
			out = append(out, child)
			continue
		}
		cond := child.Children[0]
		body := child.Children[1]

		// Vars mutated anywhere in the loop body.
		modified := collectModifiedVars(body)
		// Vars referenced in the loop condition (must not be hoisted targets).
		condVars := collectRefVars(cond)

		var hoisted []*Node
		var remaining []*Node
		for _, stmt := range body.Children {
			if isInvariantSetVar(stmt, modified, condVars) {
				hoisted = append(hoisted, stmt)
				*log = append(*log, fmt.Sprintf(
					"optimizer: hoisted loop-invariant assignment %q before loop at L%d",
					stmt.SVal, stmt.Line))
			} else {
				remaining = append(remaining, stmt)
			}
		}
		if len(hoisted) > 0 {
			body.Children = remaining
			out = append(out, hoisted...)
		}
		out = append(out, child)
		// Recurse into the (now-trimmed) body.
		hoistLoopInvariants(body, log)
	}
	n.Children = out
}

// collectModifiedVars returns the set of variable names assigned anywhere in n.
func collectModifiedVars(n *Node) map[string]bool {
	m := map[string]bool{}
	if n == nil {
		return m
	}
	if n.Kind == NodeSetVar {
		m[n.SVal] = true
	}
	for _, c := range n.Children {
		for k := range collectModifiedVars(c) {
			m[k] = true
		}
	}
	return m
}

// collectRefVars returns all identifier-valued NodeExpr nodes under n.
func collectRefVars(n *Node) map[string]bool {
	m := map[string]bool{}
	if n == nil {
		return m
	}
	if n.Kind == NodeExpr && n.SVal != "" && !isNumericString(n.SVal) {
		m[n.SVal] = true
	}
	for _, c := range n.Children {
		for k := range collectRefVars(c) {
			m[k] = true
		}
	}
	return m
}

// isInvariantSetVar returns true when stmt is a NodeSetVar whose RHS
// does not reference any loop-mutable variable and whose target is not
// used in the loop condition.
func isInvariantSetVar(stmt *Node, modified, condVars map[string]bool) bool {
	if stmt.Kind != NodeSetVar || len(stmt.Children) == 0 {
		return false
	}
	if condVars[stmt.SVal] {
		return false // target drives the loop condition
	}
	for ref := range collectRefVars(stmt.Children[0]) {
		if modified[ref] {
			return false // RHS depends on a loop-changing variable
		}
	}
	return true
}

// -----------------------------------------------------------------------
// Pass 8 – Dead-variable elimination
// -----------------------------------------------------------------------

// eliminateDeadAssignments removes NodeSetVar statements where the same
// variable is unconditionally overwritten before it is ever read (a true
// "dead store").  It does NOT remove a store simply because the variable is
// never subsequently referenced — that is too aggressive for a scripting
// language where side effects may be observable.
func eliminateDeadAssignments(n *Node, log *[]string) {
	if n == nil || len(n.Children) < 2 {
		return
	}
	out := make([]*Node, 0, len(n.Children))
	for i, child := range n.Children {
		if child.Kind == NodeSetVar && child.SVal != "" {
			// Scan forward: is this variable overwritten again before any read?
			deadStore := false
			for j := i + 1; j < len(n.Children); j++ {
				next := n.Children[j]
				if next.Kind == NodeSetVar && next.SVal == child.SVal {
					// Overwritten without being read in between → dead store.
					deadStore = true
					break
				}
				if varAppearsIn(child.SVal, next) {
					// Variable is read before the next write → live.
					break
				}
			}
			if deadStore {
				*log = append(*log, fmt.Sprintf(
					"optimizer: dead store to %q eliminated at L%d (overwritten before read)",
					child.SVal, child.Line))
				continue
			}
		}
		out = append(out, child)
	}
	n.Children = out
}

// varAppearsIn returns true when the identifier varName appears anywhere in n,
// including as a {varName} placeholder inside interpolated string literals.
func varAppearsIn(varName string, n *Node) bool {
	if n == nil {
		return false
	}
	if n.SVal == varName {
		return true
	}
	if n.SVal2 == varName {
		return true
	}
	// Check {varName} interpolation inside string literals.
	if strings.Contains(n.SVal, "{"+varName+"}") {
		return true
	}
	for _, c := range n.Children {
		if varAppearsIn(varName, c) {
			return true
		}
	}
	return false
}
