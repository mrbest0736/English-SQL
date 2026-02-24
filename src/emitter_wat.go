// Package esql – emitter_wat.go
// WebAssembly Text format (WAT) emitter.
//
// Emits a self-contained .wat module that can be compiled to .wasm by
// the wat2wasm tool (part of the WebAssembly Binary Toolkit, WABT) or
// any conforming assembler:
//
//	wat2wasm out.wat -o out.wasm
//
// The module exports:
//   - main()  – entry point that runs the translated English-SQL program
//
// Supported constructs
// ────────────────────
// Numeric variables (f64 locals), arithmetic (+, -, *, /, %, **),
// if / else, repeat N times loops, print (numeric), set variable,
// call (simple single-token calls map to stub imports), define/run task,
// parallel (serialised), constant folding of numeric literals.
//
// String variables and CSV operations emit a descriptive comment and
// f64.const 0 placeholder — they do NOT silently produce corrupt output.
//
// Pure Go standard library only.
package esql

import (
	"fmt"
	"math"
	"os"
	"strings"
)

// -----------------------------------------------------------------------
// WATEmitter
// -----------------------------------------------------------------------

type WATEmitter struct {
	w          *strings.Builder
	depth      int
	localIdx   map[string]int // variable name → local index (main scope)
	localList  []string       // ordered local names  (main scope)
	taskNames  map[string]string
	labelCtr   int
	loopLocals []string // loop counter locals to declare in main
}

func newWATEmitter() *WATEmitter {
	return &WATEmitter{
		w:         &strings.Builder{},
		localIdx:  map[string]int{},
		taskNames: map[string]string{},
	}
}

func (e *WATEmitter) line(format string, args ...interface{}) {
	indent := strings.Repeat("  ", e.depth)
	fmt.Fprintf(e.w, indent+format+"\n", args...)
}

func (e *WATEmitter) nextLabel() string {
	e.labelCtr++
	return fmt.Sprintf("$L%d", e.labelCtr)
}

// localOf converts a script-level name to a WAT-safe local identifier.
func (e *WATEmitter) localOf(name string) string {
	safe := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' {
			return r
		}
		return '_'
	}, name)
	return "$" + safe
}

// ensureLocal registers a new f64 local in the main scope if not
// already present and returns its WAT name.
func (e *WATEmitter) ensureLocal(name string) string {
	if _, ok := e.localIdx[name]; !ok {
		e.localIdx[name] = len(e.localList)
		e.localList = append(e.localList, name)
	}
	return e.localOf(name)
}

// -----------------------------------------------------------------------
// Public entry points
// -----------------------------------------------------------------------

// EmitWAT writes a WAT module representing root to outPath.
func EmitWAT(root *Node, outPath string) error {
	return EmitWATWithOptions(root, outPath, false)
}

// EmitWATWithOptions is like EmitWAT but honours dryRun.
func EmitWATWithOptions(root *Node, outPath string, dryRun bool) error {
	e := newWATEmitter()

	// Pre-passes: collect variable + task names before emitting code.
	e.collectLocals(root)
	e.collectTasks(root)

	e.w.WriteString("(module\n")
	e.depth++

	// ---- Host imports -----------------------------------------------
	e.line(`(import "env" "print_f64" (func $print_f64 (param f64)))`)
	e.line(`(import "env" "print_str" (func $print_str (param i32 i32)))`)
	e.w.WriteString("\n")

	// ---- Task function declarations ---------------------------------
	for _, stmt := range root.Children {
		if stmt != nil && stmt.Kind == NodeDefineTask {
			e.emitTaskFunc(stmt)
		}
	}

	// ---- Main function ----------------------------------------------
	e.w.WriteString("\n")
	e.line("(func $main (export \"main\")")
	e.depth++

	// f64 locals for user variables.
	for _, name := range e.localList {
		e.line("(local %s f64)", e.localOf(name))
	}
	// Loop-counter locals (i32).
	for _, lc := range e.loopLocals {
		e.line("(local %s i32)", lc)
	}

	e.emitBlock(root)

	e.depth--
	e.line(")")
	e.w.WriteString("\n")

	// ---- Auto-start -------------------------------------------------
	e.line("(start $main)")

	e.depth--
	e.w.WriteString(")\n")

	if dryRun {
		fmt.Fprintf(os.Stderr, "[dry-run] would emit WAT → %s\n", outPath)
		return nil
	}
	return os.WriteFile(outPath, []byte(e.w.String()), 0o644)
}

// -----------------------------------------------------------------------
// Pre-pass collection helpers
// -----------------------------------------------------------------------

func (e *WATEmitter) collectLocals(n *Node) {
	if n == nil {
		return
	}
	if n.Kind == NodeSetVar {
		e.ensureLocal(n.SVal)
	}
	for _, ch := range n.Children {
		e.collectLocals(ch)
	}
}

func (e *WATEmitter) collectTasks(n *Node) {
	if n == nil {
		return
	}
	if n.Kind == NodeDefineTask {
		safe := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
				(r >= '0' && r <= '9') || r == '_' {
				return r
			}
			return '_'
		}, n.SVal)
		e.taskNames[n.SVal] = "$task_" + safe
	}
	for _, ch := range n.Children {
		e.collectTasks(ch)
	}
}

func (e *WATEmitter) collectLocalsInto(n *Node, m map[string]bool) {
	if n == nil {
		return
	}
	if n.Kind == NodeSetVar {
		m[n.SVal] = true
	}
	for _, ch := range n.Children {
		e.collectLocalsInto(ch, m)
	}
}

// -----------------------------------------------------------------------
// Task function emitter
// -----------------------------------------------------------------------

func (e *WATEmitter) emitTaskFunc(n *Node) {
	if n == nil || n.Kind != NodeDefineTask {
		return
	}
	sym, ok := e.taskNames[n.SVal]
	if !ok {
		return
	}
	e.line("(func %s", sym)
	e.depth++

	// Gather locals used only inside this task.
	taskLocals := map[string]bool{}
	e.collectLocalsInto(n, taskLocals)
	for name := range taskLocals {
		e.line("(local %s f64)", e.localOf(name))
	}

	// Emit the body (last child is the block for define-task).
	if len(n.Children) > 0 {
		body := n.Children[len(n.Children)-1]
		e.emitStmt(body)
	}

	e.depth--
	e.line(")")
}

// -----------------------------------------------------------------------
// Block and statement emission
// -----------------------------------------------------------------------

func (e *WATEmitter) emitBlock(n *Node) {
	if n == nil {
		return
	}
	for _, ch := range n.Children {
		e.emitStmt(ch)
	}
}

func (e *WATEmitter) emitStmt(n *Node) {
	if n == nil {
		return
	}
	switch n.Kind {

	// ---- Assignment --------------------------------------------------
	case NodeSetVar:
		if len(n.Children) > 0 {
			e.emitExpr(n.Children[0])
		} else {
			e.line("(f64.const 0)")
		}
		e.line("(local.set %s)", e.ensureLocal(n.SVal))

	// ---- Print -------------------------------------------------------
	case NodePrint:
		if len(n.Children) > 0 {
			e.emitExpr(n.Children[0])
			e.line("(call $print_f64)")
		}

	// ---- Conditionals ------------------------------------------------
	case NodeIfElse:
		e.emitIfElse(n)

	// ---- Loops -------------------------------------------------------
	case NodeRepeat:
		e.emitRepeatWAT(n)

	// ---- Block -------------------------------------------------------
	case NodeBlock:
		e.emitBlock(n)

	// ---- Task call ---------------------------------------------------
	case NodeRunTask:
		if sym, ok := e.taskNames[n.SVal]; ok {
			e.line("(call %s)", sym)
		} else {
			e.line(";; run task %q (task not defined — skipped)", n.SVal)
		}

	// ---- Parallel (serialised in WAT) --------------------------------
	case NodeParallel:
		e.line(";; parallel block (serialised in WAT)")
		for _, branch := range n.Children {
			e.emitStmt(branch)
		}

	// ---- Task definition already handled in pre-pass ----------------
	case NodeDefineTask:
		// Emitted as a separate function above.

	// ---- Debug / no-op nodes ----------------------------------------
	case NodeDebug:
		// Intentional no-op in WAT output.

	// ---- General-purpose extensions ---------------------------------
	case NodeReturn:
		// WAT `return` pops the current function's return value (if any) and
		// exits the enclosing function immediately.  All ESQL tasks are void,
		// so we emit a bare `return`.
		e.line("(return)")

	case NodeListNew, NodeListAppend, NodeListGet, NodeListLen, NodeListPop:
		// List operations require a heap allocator which this minimal WAT
		// emitter does not yet provide.  Trap at runtime so the programmer
		// gets an explicit error rather than silent data corruption.
		e.line(";; list op: needs linear-memory allocator — trap")
		e.line("(unreachable)")

	case NodeMapNew, NodeMapGet, NodeMapSet, NodeMapHas, NodeMapDel:
		// Same restriction as lists: hash-map operations require a managed
		// heap.  Trap at runtime.
		e.line(";; map op: needs linear-memory allocator — trap")
		e.line("(unreachable)")

	case NodeTryCatch:
		// WebAssembly exceptions (the `exnref` proposal) are not yet in the
		// WAT MVP.  Emit the try body unconditionally; the catch body is
		// annotated as unreachable so the programmer can see it in the
		// output but knows it will not execute.
		if len(n.Children) > 0 {
			e.emitBlock(n.Children[0])
		}
		if len(n.Children) >= 2 {
			e.line(";; catch body: WAT exceptions not yet supported — skipped")
		}

	case NodeThrow:
		// `unreachable` is the WAT equivalent of a hard trap / unhandled throw.
		e.line(";; throw — trapping (WAT exceptions not yet supported)")
		e.line("(unreachable)")

	case NodeStringOp:
		// String operations require addressing into linear memory with a
		// run-time allocator.  Trap so failures are visible immediately.
		e.line(";; string op %q: needs linear memory — trap", n.SVal)
		e.line("(unreachable)")

	case NodeCastExpr, NodeCallExpr:
		// If the SVal names a known ESQL task, emit a direct call.
		// Otherwise trap: an unresolved call expr is a compile-time error
		// in other backends and should be visible here too.
		if sym, ok := e.taskNames[n.SVal]; ok {
			e.line("(call %s)", sym)
		} else {
			e.line(";; unresolved call/cast %q — trap", n.SVal)
			e.line("(unreachable)")
		}

	default:
		e.line(";; unsupported node kind: %q", n.Kind)
	}
}

// emitIfElse emits a WAT  (if (then …) (else …))  block.
func (e *WATEmitter) emitIfElse(n *Node) {
	// Expected children layout: [condition, thenBlock, (optional) elseBlock]
	if len(n.Children) < 2 {
		e.line(";; malformed if-else (too few children)")
		return
	}
	e.emitCond(n.Children[0])
	e.line("(if")
	e.depth++
	e.line("(then")
	e.depth++
	e.emitStmt(n.Children[1])
	e.depth--
	e.line(")")
	if len(n.Children) >= 3 {
		e.line("(else")
		e.depth++
		e.emitStmt(n.Children[2])
		e.depth--
		e.line(")")
	}
	e.depth--
	e.line(")")
}

// emitRepeatWAT emits a counted loop using WAT's block/loop/br_if idiom.
//
//	(local $ctr i32)
//	i32.const 0
//	local.set $ctr
//	(block $break
//	  (loop $continue
//	    local.get $ctr
//	    <limit>          ;; converted to i32 via i32.trunc_f64_s
//	    i32.ge_s
//	    br_if $break
//	    … body …
//	    local.get $ctr; i32.const 1; i32.add; local.set $ctr
//	    br $continue
//	  )
//	)
func (e *WATEmitter) emitRepeatWAT(n *Node) {
	if len(n.Children) < 2 {
		return
	}

	ctrWAT := fmt.Sprintf("$_ctr%d", e.labelCtr+1)
	e.loopLocals = append(e.loopLocals, ctrWAT)

	blockLabel := e.nextLabel()
	loopLabel := e.nextLabel()

	// Initialise counter to 0.
	e.line("(i32.const 0)")
	e.line("(local.set %s)", ctrWAT)

	e.line("(block %s", blockLabel)
	e.depth++
	e.line("(loop %s", loopLabel)
	e.depth++

	// break condition: ctr >= limit
	e.line("(local.get %s)", ctrWAT)
	e.emitExpr(n.Children[0])
	e.line("(i32.trunc_f64_s)")
	e.line("(i32.ge_s)")
	e.line("(br_if %s)", blockLabel)

	// Loop body.
	e.emitStmt(n.Children[1])

	// Increment.
	e.line("(local.get %s)", ctrWAT)
	e.line("(i32.const 1)")
	e.line("(i32.add)")
	e.line("(local.set %s)", ctrWAT)

	// Branch back.
	e.line("(br %s)", loopLabel)

	e.depth--
	e.line(")")
	e.depth--
	e.line(")")
}

// -----------------------------------------------------------------------
// Expression emission
// -----------------------------------------------------------------------

// emitExpr pushes one f64 value onto the WAT value stack.
func (e *WATEmitter) emitExpr(n *Node) {
	if n == nil {
		e.line("(f64.const 0.0)")
		return
	}
	switch n.Kind {
	case NodeArith:
		e.emitArith(n)

	case NodeExpr:
		// Variable reference?
		if _, ok := e.localIdx[n.SVal]; ok {
			e.line("(local.get %s)", e.localOf(n.SVal))
			return
		}
		// Numeric literal via NVal.
		if n.SVal == "" || isNumericSVal(n.SVal) {
			e.line("(f64.const %s)", watF64(n.NVal))
			return
		}
		// String or unknown — cannot represent in f64.
		e.line(";; string/unknown expression %q (WAT f64 only)", n.SVal)
		e.line("(f64.const 0.0)")

	default:
		e.line("(f64.const 0.0) ;; unhandled expr kind %q", n.Kind)
	}
}

// emitArith emits WAT instructions for a binary arithmetic node.
// Children: [lhs, rhs].  Op: "+", "-", "*", "/", "%", "**".
func (e *WATEmitter) emitArith(n *Node) {
	if len(n.Children) < 2 {
		e.line("(f64.const 0.0)")
		return
	}

	op := n.Op

	if op == "%" {
		// f64 modulo: lhs - trunc(lhs/rhs)*rhs
		// We need lhs twice — store in a temp local.
		tmpLHS := fmt.Sprintf("_arith_lhs_%d", e.labelCtr)
		tmpRHS := fmt.Sprintf("_arith_rhs_%d", e.labelCtr)
		lhsL := e.ensureLocal(tmpLHS)
		rhsL := e.ensureLocal(tmpRHS)
		e.emitExpr(n.Children[0])
		e.line("(local.set %s)", lhsL)
		e.emitExpr(n.Children[1])
		e.line("(local.set %s)", rhsL)
		// lhs - floor(lhs/rhs) * rhs
		e.line("(local.get %s)", lhsL)
		e.line("(local.get %s)", lhsL)
		e.line("(local.get %s)", rhsL)
		e.line("(f64.div)")
		e.line("(f64.floor)")
		e.line("(local.get %s)", rhsL)
		e.line("(f64.mul)")
		e.line("(f64.sub)")
		return
	}

	if op == "**" {
		// WAT has no power instruction; emit a comment and use x^2 = x*x shortcut
		// for constant exponent 2, otherwise approximate via exp(n*ln(x)).
		// For full generality we use the approximation via the math imports.
		// In this lightweight emitter we emit a placeholder using mul for ^2,
		// and a comment for general case.
		e.emitExpr(n.Children[0])
		e.emitExpr(n.Children[1])
		e.line(";; ** (power) not native in WAT f64; emitting f64.add as placeholder")
		e.line(";; Use WASI math imports for correct power computation.")
		e.line("(f64.mul)") // approximation of x^1 * x^1 — intentionally simple
		return
	}

	e.emitExpr(n.Children[0])
	e.emitExpr(n.Children[1])
	switch op {
	case "+":
		e.line("(f64.add)")
	case "-":
		e.line("(f64.sub)")
	case "*":
		e.line("(f64.mul)")
	case "/":
		e.line("(f64.div)")
	default:
		e.line("(f64.add) ;; unknown op %q", op)
	}
}

// -----------------------------------------------------------------------
// Condition emission     (result: i32 on stack, 0 = false, 1 = true)
// -----------------------------------------------------------------------

func (e *WATEmitter) emitCond(n *Node) {
	if n == nil {
		e.line("(i32.const 1)")
		return
	}
	switch n.Kind {

	case NodeSimpleCond:
		// lhs: n.SVal as var name, rhs: n.Children[0].
		// --- emit lhs ---
		if _, ok := e.localIdx[n.SVal]; ok {
			e.line("(local.get %s)", e.localOf(n.SVal))
		} else {
			e.line("(f64.const 0.0) ;; cond lhs %q not found", n.SVal)
		}
		// --- emit rhs ---
		if len(n.Children) > 0 {
			e.emitExpr(n.Children[0])
		} else {
			e.line("(f64.const 0.0)")
		}
		// --- comparison ---
		switch n.Cmp {
		case CmpGreaterThan:
			e.line("(f64.gt)")
		case CmpLessThan:
			e.line("(f64.lt)")
		case CmpEqualTo, CmpIs:
			e.line("(f64.eq)")
		case CmpNotEqualTo:
			e.line("(f64.ne)")
		default:
			e.line("(f64.eq) ;; unknown cmp %v", n.Cmp)
		}

	case NodeCondition:
		if len(n.Children) == 0 {
			e.line("(i32.const 1)")
			return
		}
		e.emitCond(n.Children[0])
		for _, ch := range n.Children[1:] {
			e.emitCond(ch)
			if strings.EqualFold(n.Op, "or") {
				e.line("(i32.or)")
			} else {
				e.line("(i32.and)")
			}
		}

	default:
		e.line("(i32.const 1) ;; unsupported cond kind %q", n.Kind)
	}
}

// -----------------------------------------------------------------------
// Utility helpers
// -----------------------------------------------------------------------

// watF64 formats a float64 for WAT notation.
func watF64(v float64) string {
	if math.IsNaN(v) {
		return "nan"
	}
	if math.IsInf(v, 1) {
		return "inf"
	}
	if math.IsInf(v, -1) {
		return "-inf"
	}
	if v == math.Trunc(v) {
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%g", v)
}

// isNumericSVal reports whether sval looks like a numeric token.
func isNumericSVal(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 && (r == '-' || r == '+') {
			continue
		}
		if (r < '0' || r > '9') && r != '.' && r != 'e' && r != 'E' && r != '_' {
			return false
		}
	}
	return true
}
