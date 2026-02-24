// Package esql – emitter_asm.go
// Emits NASM x86-64 assembly (Intel syntax) for the English-SQL AST.
//
// The generated .asm file can be assembled and linked with:
//
//	nasm -f elf64 out.asm -o out.o && gcc -no-pie out.o -o program    (Linux)
//	nasm -f macho64 out.asm -o out.o && gcc out.o -o program           (macOS)
//	nasm -f win64 out.asm -o out.o && gcc out.o -o program             (Windows)
//
// The generated code calls into the C runtime (libc) for I/O and file
// operations so no special runtime library is needed.
package esql

import (
	"fmt"
	"os"
	"strings"
)

// -----------------------------------------------------------------------
// ASM Emitter
// -----------------------------------------------------------------------

// AsmEmitter writes x86-64 NASM assembly to an output file.
type AsmEmitter struct {
	w         *os.File
	err       error
	strLits   []string // interned string literals → indices
	fltLits   []string // interned float literals → indices
	symTable  map[string]SymKind
	taskNames map[string]string
	labelCtr  int
	debugMode bool
	dryRun    bool
}

// NewAsmEmitter creates an AsmEmitter writing to w.
func NewAsmEmitter(w *os.File) *AsmEmitter {
	return &AsmEmitter{
		w:         w,
		symTable:  map[string]SymKind{},
		taskNames: map[string]string{},
	}
}

func (a *AsmEmitter) emit(format string, args ...any) {
	if a.err != nil {
		return
	}
	_, a.err = fmt.Fprintf(a.w, format, args...)
}
func (a *AsmEmitter) line(format string, args ...any) { a.emit("    "+format+"\n", args...) }
func (a *AsmEmitter) label(name string)               { a.emit("%s:\n", name) }
func (a *AsmEmitter) comment(s string)                { a.emit("    ; %s\n", s) }
func (a *AsmEmitter) newLabel() string {
	a.labelCtr++
	return fmt.Sprintf(".L%d", a.labelCtr)
}

// internStr stores a string in the .data pool and returns its label.
func (a *AsmEmitter) internStr(s string) string {
	for i, v := range a.strLits {
		if v == s {
			return fmt.Sprintf("_str%d", i)
		}
	}
	idx := len(a.strLits)
	a.strLits = append(a.strLits, s)
	return fmt.Sprintf("_str%d", idx)
}

// internFlt stores a float64 constant and returns its label.
func (a *AsmEmitter) internFlt(s string) string {
	for i, v := range a.fltLits {
		if v == s {
			return fmt.Sprintf("_flt%d", i)
		}
	}
	idx := len(a.fltLits)
	a.fltLits = append(a.fltLits, s)
	return fmt.Sprintf("_flt%d", idx)
}

// nasmBytes converts a Go string to a NASM db byte sequence.
func nasmBytes(s string) string {
	if s == "" {
		return "0"
	}
	var parts []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			parts = append(parts, fmt.Sprintf("%q", cur.String()))
			cur.Reset()
		}
	}
	for _, c := range s {
		if c < 0x20 || c == '\\' || c == '"' {
			flush()
			parts = append(parts, fmt.Sprintf("%d", c))
		} else {
			cur.WriteRune(c)
		}
	}
	flush()
	parts = append(parts, "0")
	return strings.Join(parts, ", ")
}

// -----------------------------------------------------------------------
// EmitASM – main entry point
// -----------------------------------------------------------------------

// EmitASM walks the AST and writes x86-64 NASM assembly to outPath.
func EmitASM(root *Node, outPath string) error {
	return EmitASMWithOptions(root, outPath, false)
}

// EmitASMWithOptions is like EmitASM but respects dryRun.
func EmitASMWithOptions(root *Node, outPath string, dryRun bool) error {
	f, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("asm emitter: cannot create %s: %w", outPath, err)
	}
	defer f.Close()

	a := NewAsmEmitter(f)
	a.dryRun = dryRun

	// Pre-pass: build symbol table and task map.
	a.collectSymbols(root)

	// Write .data and .bss sections (deferred – we collect literals during
	// code generation, so we do two passes: first codegen into a buffer,
	// then write header + buffer).
	var codeBuf strings.Builder
	a.w = nil // redirect to codeBuf temporarily
	a.generateCode(root, &codeBuf)
	a.w = f

	a.writeHeader()
	a.emit("%s", codeBuf.String())
	return a.err
}

func (a *AsmEmitter) collectSymbols(root *Node) {
	seen := map[string]bool{}
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeSetVar && !seen[n.SVal] {
			seen[n.SVal] = true
			if n.TypeHint == "number" || (len(n.Children) > 0 && n.Children[0].Kind == NodeArith) {
				a.symTable[n.SVal] = SymNum
			} else if len(n.Children) > 0 && n.Children[0].Kind == NodeExpr &&
				isNumericString(n.Children[0].SVal) {
				a.symTable[n.SVal] = SymNum
			} else {
				a.symTable[n.SVal] = SymText
			}
		}
		if n.Kind == NodeDefineTask {
			a.taskNames[n.SVal] = "task_" + toCSym(n.SVal)
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
}

// generateCode emits the .text section into buf.
func (a *AsmEmitter) generateCode(root *Node, buf *strings.Builder) {
	// We write via a temporary string builder so that we can emit the data
	// section (which is populated during code generation) before the code.
	old := a.w
	a.w, _ = os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	defer func() {
		a.w.Close()
		a.w = old
	}()

	// Emit task functions first so they appear before main.
	var taskBuf, mainBuf strings.Builder
	a.emitTaskFuncs(root, &taskBuf)
	a.emitMain(root, &mainBuf)
	buf.WriteString(taskBuf.String())
	buf.WriteString(mainBuf.String())
}

// writeHeader writes the .data / .bss preamble and extern declarations.
func (a *AsmEmitter) writeHeader() {
	a.emit("; ================================================================\n")
	a.emit("; Generated by English-SQL compiler (target: x86-64 NASM)\n")
	a.emit("; ================================================================\n")
	a.emit("bits 64\n")
	a.emit("default rel\n\n")

	// extern C runtime symbols
	externs := []string{
		"puts", "printf", "fopen", "fclose", "fwrite", "fputs",
		"system", "exit", "malloc", "free", "memset", "strcpy", "strlen",
		"copy_file", "move_file", "delete_path", "ensure_dir", "list_dir",
		"write_file", "append_file", "compress_dir", "fetch_url",
		"csv_show", "csv_count", "csv_group_by", "csv_join",
	}
	for _, sym := range externs {
		a.emit("extern %s\n", sym)
	}
	a.emit("\n")

	// .data section
	a.emit("section .data\n")
	a.emit("    _fmt_g:   db \"%%g\", 10, 0\n")
	a.emit("    _fmt_d:   db \"%%d\", 10, 0\n")
	a.emit("    _fmt_s:   db \"%%s\", 10, 0\n")
	a.emit("    _fmt_dryrun: db \"[dry-run] %%s\", 10, 0\n")
	for i, s := range a.strLits {
		a.emit("    _str%d: db %s\n", i, nasmBytes(s))
	}
	a.emit("\n")

	// .rodata: float constants
	a.emit("section .rodata\n")
	for i, s := range a.fltLits {
		a.emit("    _flt%d: dq __float64__(%s)\n", i, s)
	}
	a.emit("\n")

	// .bss section: numeric and string variables
	a.emit("section .bss\n")
	a.emit("    _stkbuf: resb 256\n") // temporary printf buffer
	for varName, kind := range a.symTable {
		sym := toCSym(varName)
		if kind == SymNum {
			a.emit("    _var_%s: resq 1\n", sym)
		} else {
			a.emit("    _var_%s: resb 4096\n", sym)
		}
	}
	a.emit("\n")
}

// -----------------------------------------------------------------------
// Task / function emitters (write into a string builder)
// -----------------------------------------------------------------------

func (a *AsmEmitter) emitTaskFuncs(root *Node, buf *strings.Builder) {
	for _, stmt := range root.Children {
		if stmt.Kind == NodeDefineTask {
			sym := taskSym(stmt.SVal)
			buf.WriteString(fmt.Sprintf("\n; task: %s\n", stmt.SVal))
			buf.WriteString(fmt.Sprintf("global %s\n", sym))
			buf.WriteString(fmt.Sprintf("%s:\n", sym))
			buf.WriteString("    push rbp\n    mov rbp, rsp\n    sub rsp, 32\n")
			if len(stmt.Children) > 0 {
				stmts := a.stmtsToAsm(stmt.Children[0].Children)
				buf.WriteString(stmts)
			}
			buf.WriteString("    leave\n    ret\n")
		}
	}
}

func (a *AsmEmitter) emitMain(root *Node, buf *strings.Builder) {
	buf.WriteString("\nsection .text\n")
	buf.WriteString("global main\n\nmain:\n")
	buf.WriteString("    push rbp\n    mov rbp, rsp\n    sub rsp, 64\n\n")
	for _, stmt := range root.Children {
		if stmt.Kind != NodeDefineTask {
			buf.WriteString(a.stmtToAsm(stmt))
		}
	}
	buf.WriteString("\n    xor eax, eax\n    leave\n    ret\n")
}

// -----------------------------------------------------------------------
// Statement → assembly string helpers
// -----------------------------------------------------------------------

func (a *AsmEmitter) stmtsToAsm(stmts []*Node) string {
	var sb strings.Builder
	for _, s := range stmts {
		sb.WriteString(a.stmtToAsm(s))
	}
	return sb.String()
}

func (a *AsmEmitter) stmtToAsm(n *Node) string {
	if n == nil {
		return ""
	}
	var sb strings.Builder
	w := func(f string, args ...any) { sb.WriteString(fmt.Sprintf(f, args...)) }

	switch n.Kind {
	case NodePrint:
		a.asmPrint(n, w)
	case NodeSetVar:
		a.asmSetVar(n, w)
	case NodeCopy:
		a.asmCopy(n, w)
	case NodeMove:
		a.asmMove(n, w)
	case NodeDelete:
		a.asmDelete(n, w)
	case NodeCreateDir:
		a.asmCreateDir(n, w)
	case NodeList:
		a.asmList(n, w)
	case NodeWrite:
		a.asmWrite(n, w)
	case NodeAppend:
		a.asmAppend(n, w)
	case NodeFetch:
		a.asmFetch(n, w)
	case NodeCompress:
		a.asmCompress(n, w)
	case NodeRunTask:
		a.asmRunTask(n, w)
	case NodeRepeat:
		a.asmRepeat(n, w)
	case NodeIfElse:
		a.asmIfElse(n, w)
	case NodeBlock:
		for _, child := range n.Children {
			sb.WriteString(a.stmtToAsm(child))
		}
	case NodeDebug:
		onOff := "off"
		if n.DebugOn {
			onOff = "on"
		}
		w("    ; [debug %s]\n", onOff)

	// ---- Directive-only nodes (no runtime emission) -----------------
	case NodeAllow, NodeSchema, NodeModule:
		// Compile-time directives; nothing to emit.

	// ---- CSV display ------------------------------------------------
	case NodeShow:
		if len(n.Children) >= 1 {
			lbl := a.internStr(n.Children[0].SVal)
			w("%s", asmCallStr(lbl, "esql_show_csv"))
		}

	// ---- Parallel (serialised in ASM) --------------------------------
	case NodeParallel:
		w("    ; parallel block (serialised in ASM)\n")
		for _, branch := range n.Children {
			sb.WriteString(a.stmtToAsm(branch))
		}

	// ---- Return from task -------------------------------------------
	case NodeReturn:
		w("    leave\n    ret\n")

	// ---- Prepared statements (compile-time only) --------------------
	case NodePrepare:
		w("    ; prepare %q — compile-time only\n", n.SVal)
	case NodeExecute:
		w("    ; execute prepared %q\n", n.SVal)

	// ---- Exception handling (best-effort: try body only) ------------
	case NodeTryCatch:
		w("    ; try block\n")
		if len(n.Children) >= 1 {
			sb.WriteString(a.stmtsToAsm(n.Children[0].Children))
		}
		if len(n.Children) >= 2 {
			w("    ; catch block (ASM: exceptions not supported, skipped)\n")
		}
	case NodeThrow:
		if len(n.Children) > 0 {
			lbl := a.internStr(n.Children[0].SVal)
			w("%s", asmCallStr(lbl, "esql_throw"))
		}
		w("    ; abort after throw\n")
		w("%s", asmCallStr("0", "abort"))

	// ---- Structured concurrency (serialised) ------------------------
	case NodeConcurrently:
		w("    ; concurrently block (serialised in ASM)\n")
		for _, branch := range n.Children {
			sb.WriteString(a.stmtToAsm(branch))
		}

	default:
		// Truly unsupported node for ASM target; emit a comment so the
		// programmer can identify any gap.
		w("    ; esql: node kind %q not supported in ASM target\n", n.Kind)
	}
	return sb.String()
}

// asmCallStr emits the platform-correct call for a function that takes
// one const char* argument (first arg register).
func asmCallStr(label, sym string) string {
	return fmt.Sprintf(
		"    ; call %s(\"%s\")\n"+
			"%%ifdef WIN64\n"+
			"    lea rcx, [%s]\n"+
			"%%else\n"+
			"    lea rdi, [%s]\n"+
			"%%endif\n"+
			"    call %s\n",
		sym, label, label, label, sym)
}

// asmCallStr2 emits a 2-arg call (const char*, const char*).
func asmCallStr2(label1, label2, sym string) string {
	return fmt.Sprintf(
		"%%ifdef WIN64\n"+
			"    lea rcx, [%s]\n"+
			"    lea rdx, [%s]\n"+
			"%%else\n"+
			"    lea rdi, [%s]\n"+
			"    lea rsi, [%s]\n"+
			"%%endif\n"+
			"    call %s\n",
		label1, label2, label1, label2, sym)
}

func (a *AsmEmitter) asmPrint(n *Node, w func(string, ...any)) {
	if len(n.Children) == 0 {
		return
	}
	val := n.Children[0]
	w("    ; print\n")
	switch val.Kind {
	case NodeExpr:
		if kind, ok := a.symTable[val.SVal]; ok {
			sym := toCSym(val.SVal)
			if kind == SymNum {
				// printf("%g\n", x)
				w("    movsd xmm0, [_var_%s]\n", sym)
				w("%%ifdef WIN64\n    lea rcx, [_fmt_g]\n    movsd xmm1, xmm0\n%%else\n    lea rdi, [_fmt_g]\n%%endif\n")
				w("    mov al, 1\n    call printf\n")
			} else {
				w("%s", asmCallStr("_var_"+sym, "puts"))
			}
		} else if isNumericString(val.SVal) {
			flt := a.internFlt(val.SVal)
			w("    movsd xmm0, [%s]\n", flt)
			w("%%ifdef WIN64\n    lea rcx, [_fmt_g]\n    movsd xmm1, xmm0\n%%else\n    lea rdi, [_fmt_g]\n%%endif\n")
			w("    mov al, 1\n    call printf\n")
		} else {
			lbl := a.internStr(val.SVal)
			w("%s", asmCallStr(lbl, "puts"))
		}
	case NodeArith:
		asmExpr := a.asmArithExpr(val)
		w("%s", asmExpr)
		// result is in xmm0
		w("%%ifdef WIN64\n    lea rcx, [_fmt_g]\n    movsd xmm1, xmm0\n%%else\n    lea rdi, [_fmt_g]\n%%endif\n")
		w("    mov al, 1\n    call printf\n")
	}
}

func (a *AsmEmitter) asmSetVar(n *Node, w func(string, ...any)) {
	if len(n.Children) == 0 {
		return
	}
	sym := toCSym(n.SVal)
	val := n.Children[0]
	kind := a.symTable[n.SVal]
	w("    ; set %s\n", n.SVal)
	if kind == SymNum {
		switch val.Kind {
		case NodeExpr:
			if isNumericString(val.SVal) {
				flt := a.internFlt(val.SVal)
				w("    movsd xmm0, [%s]\n    movsd [_var_%s], xmm0\n", flt, sym)
			} else if k2, ok := a.symTable[val.SVal]; ok && k2 == SymNum {
				w("    movsd xmm0, [_var_%s]\n    movsd [_var_%s], xmm0\n", toCSym(val.SVal), sym)
			}
		case NodeArith:
			w("%s", a.asmArithExpr(val))
			w("    movsd [_var_%s], xmm0\n", sym)
		}
	} else {
		// String variable
		switch val.Kind {
		case NodeExpr:
			if _, ok := a.symTable[val.SVal]; ok {
				// copy from another variable's buffer
				w("%%ifdef WIN64\n    lea rcx, [_var_%s]\n    lea rdx, [_var_%s]\n%%else\n    lea rdi, [_var_%s]\n    lea rsi, [_var_%s]\n%%endif\n    call strcpy\n",
					sym, toCSym(val.SVal), sym, toCSym(val.SVal))
			} else {
				lbl := a.internStr(val.SVal)
				w("%%ifdef WIN64\n    lea rcx, [_var_%s]\n    lea rdx, [%s]\n%%else\n    lea rdi, [_var_%s]\n    lea rsi, [%s]\n%%endif\n    call strcpy\n",
					sym, lbl, sym, lbl)
			}
		}
	}
}

func (a *AsmEmitter) asmArithExpr(n *Node) string {
	if n == nil {
		return ""
	}
	var sb strings.Builder
	w := func(f string, args ...any) { sb.WriteString(fmt.Sprintf(f, args...)) }
	if n.Kind == NodeExpr {
		if isNumericString(n.SVal) {
			flt := a.internFlt(n.SVal)
			w("    movsd xmm0, [%s]\n", flt)
		} else if kind, ok := a.symTable[n.SVal]; ok && kind == SymNum {
			w("    movsd xmm0, [_var_%s]\n", toCSym(n.SVal))
		}
		return sb.String()
	}
	if n.Kind == NodeArith && len(n.Children) == 2 {
		// Evaluate left → xmm0, push; right → xmm0; pop xmm1; op xmm1, xmm0
		w("%s", a.asmArithExpr(n.Children[0]))       // left → xmm0
		w("    sub rsp, 8\n    movsd [rsp], xmm0\n") // push xmm0 on stack
		w("%s", a.asmArithExpr(n.Children[1]))       // right → xmm0
		w("    movsd xmm1, xmm0\n")                  // right → xmm1
		w("    movsd xmm0, [rsp]\n    add rsp, 8\n") // pop left → xmm0
		switch n.Op {
		case "+":
			w("    addsd xmm0, xmm1\n")
		case "-":
			w("    subsd xmm0, xmm1\n")
		case "*":
			w("    mulsd xmm0, xmm1\n")
		case "/":
			w("    divsd xmm0, xmm1\n")
		default: // modulo via C runtime fmod
			w("%%ifdef WIN64\n    movsd xmm0, xmm0\n    movsd xmm1, xmm1\n%%endif\n")
			w("    call fmod\n") // result in xmm0
		}
	}
	return sb.String()
}

func (a *AsmEmitter) asmCopy(n *Node, w func(string, ...any)) {
	if len(n.Children) < 2 {
		return
	}
	if a.dryRun {
		msg := fmt.Sprintf("[dry-run] copy %q to %q", n.Children[0].SVal, n.Children[1].SVal)
		lbl := a.internStr(msg)
		w("%s", asmCallStr(lbl, "puts"))
		return
	}
	l1 := a.internStr(n.Children[0].SVal)
	l2 := a.internStr(n.Children[1].SVal)
	w("%s", asmCallStr2(l1, l2, "copy_file"))
}

func (a *AsmEmitter) asmMove(n *Node, w func(string, ...any)) {
	if len(n.Children) < 2 {
		return
	}
	if a.dryRun {
		msg := fmt.Sprintf("[dry-run] move %q to %q", n.Children[0].SVal, n.Children[1].SVal)
		lbl := a.internStr(msg)
		w("%s", asmCallStr(lbl, "puts"))
		return
	}
	l1 := a.internStr(n.Children[0].SVal)
	l2 := a.internStr(n.Children[1].SVal)
	w("%s", asmCallStr2(l1, l2, "move_file"))
}

func (a *AsmEmitter) asmDelete(n *Node, w func(string, ...any)) {
	if len(n.Children) < 1 {
		return
	}
	if a.dryRun {
		msg := fmt.Sprintf("[dry-run] delete %q", n.Children[0].SVal)
		lbl := a.internStr(msg)
		w("%s", asmCallStr(lbl, "puts"))
		return
	}
	lbl := a.internStr(n.Children[0].SVal)
	w("%s", asmCallStr(lbl, "delete_path"))
}

func (a *AsmEmitter) asmCreateDir(n *Node, w func(string, ...any)) {
	if len(n.Children) < 1 {
		return
	}
	lbl := a.internStr(n.Children[0].SVal)
	w("%s", asmCallStr(lbl, "ensure_dir"))
}

func (a *AsmEmitter) asmList(n *Node, w func(string, ...any)) {
	if len(n.Children) < 1 {
		return
	}
	lbl := a.internStr(n.Children[0].SVal)
	w("%s", asmCallStr(lbl, "list_dir"))
}

func (a *AsmEmitter) asmWrite(n *Node, w func(string, ...any)) {
	if len(n.Children) < 2 {
		return
	}
	val := n.Children[0]
	file := a.internStr(n.Children[1].SVal)
	var content string
	if val.Kind == NodeExpr {
		if _, ok := a.symTable[val.SVal]; ok {
			// variable: call write_file with variable buffer
			sym := toCSym(val.SVal)
			w("%%ifdef WIN64\n    lea rcx, [%s]\n    lea rdx, [_var_%s]\n%%else\n    lea rdi, [%s]\n    lea rsi, [_var_%s]\n%%endif\n    call write_file\n",
				file, sym, file, sym)
			return
		}
		content = a.internStr(val.SVal)
	} else {
		content = a.internStr("")
	}
	w("%s", asmCallStr2(file, content, "write_file"))
}

func (a *AsmEmitter) asmAppend(n *Node, w func(string, ...any)) {
	if len(n.Children) < 2 {
		return
	}
	val := n.Children[0]
	file := a.internStr(n.Children[1].SVal)
	var content string
	if val.Kind == NodeExpr {
		if _, ok := a.symTable[val.SVal]; ok {
			sym := toCSym(val.SVal)
			w("%%ifdef WIN64\n    lea rcx, [%s]\n    lea rdx, [_var_%s]\n%%else\n    lea rdi, [%s]\n    lea rsi, [_var_%s]\n%%endif\n    call append_file\n",
				file, sym, file, sym)
			return
		}
		content = a.internStr(val.SVal)
	} else {
		content = a.internStr("")
	}
	w("%s", asmCallStr2(file, content, "append_file"))
}

func (a *AsmEmitter) asmFetch(n *Node, w func(string, ...any)) {
	if len(n.Children) < 2 {
		return
	}
	l1 := a.internStr(n.Children[0].SVal)
	l2 := a.internStr(n.Children[1].SVal)
	w("%s", asmCallStr2(l1, l2, "fetch_url"))
}

func (a *AsmEmitter) asmCompress(n *Node, w func(string, ...any)) {
	if len(n.Children) < 2 {
		return
	}
	l1 := a.internStr(n.Children[0].SVal)
	l2 := a.internStr(n.Children[1].SVal)
	w("%s", asmCallStr2(l1, l2, "compress_dir"))
}

func (a *AsmEmitter) asmRunTask(n *Node, w func(string, ...any)) {
	sym := taskSym(n.SVal)
	w("    call %s\n", sym)
}

func (a *AsmEmitter) asmRepeat(n *Node, w func(string, ...any)) {
	if len(n.Children) < 2 {
		return
	}
	a.labelCtr++
	loopStart := fmt.Sprintf(".repeat_start_%d", a.labelCtr)
	loopEnd := fmt.Sprintf(".repeat_end_%d", a.labelCtr)
	countVal := n.Children[0]
	var countReg string
	if countVal.Kind == NodeExpr && isNumericString(countVal.SVal) {
		flt := a.internFlt(countVal.SVal)
		w("    movsd xmm0, [%s]\n    cvttsd2si r15, xmm0\n", flt)
		countReg = "r15"
	} else {
		sym := toCSym(countVal.SVal)
		w("    movsd xmm0, [_var_%s]\n    cvttsd2si r15, xmm0\n", sym)
		countReg = "r15"
	}
	w("    xor r14, r14\n")
	w("%s:\n", loopStart)
	w("    cmp r14, %s\n    jge %s\n", countReg, loopEnd)
	if len(n.Children) > 1 {
		w("%s", a.stmtToAsm(n.Children[1]))
	}
	w("    inc r14\n    jmp %s\n", loopStart)
	w("%s:\n", loopEnd)
}

func (a *AsmEmitter) asmIfElse(n *Node, w func(string, ...any)) {
	if len(n.Children) < 2 {
		return
	}
	a.labelCtr++
	elseLabel := fmt.Sprintf(".if_else_%d", a.labelCtr)
	endLabel := fmt.Sprintf(".if_end_%d", a.labelCtr)

	cond := n.Children[0]
	w("    ; if condition\n")
	w("%s", a.asmCondEval(cond, elseLabel))
	w("%s", a.stmtToAsm(n.Children[1]))
	if len(n.Children) >= 3 {
		w("    jmp %s\n", endLabel)
		w("%s:\n", elseLabel)
		w("%s", a.stmtToAsm(n.Children[2]))
		w("%s:\n", endLabel)
	} else {
		w("%s:\n", elseLabel)
	}
}

// asmCondEval emits code that jumps to falseLabel if the condition is false.
func (a *AsmEmitter) asmCondEval(cond *Node, falseLabel string) string {
	var sb strings.Builder
	w := func(f string, args ...any) { sb.WriteString(fmt.Sprintf(f, args...)) }
	if cond == nil {
		return ""
	}
	if cond.Kind == NodeSimpleCond && len(cond.Children) > 0 {
		field := cond.SVal
		val := cond.Children[0]
		// Load LHS into xmm0
		if kind, ok := a.symTable[field]; ok && kind == SymNum {
			w("    movsd xmm0, [_var_%s]\n", toCSym(field))
		} else if isNumericString(field) {
			flt := a.internFlt(field)
			w("    movsd xmm0, [%s]\n", flt)
		}
		// Load RHS into xmm1
		if isNumericString(val.SVal) {
			flt := a.internFlt(val.SVal)
			w("    movsd xmm1, [%s]\n", flt)
		} else if kind, ok := a.symTable[val.SVal]; ok && kind == SymNum {
			w("    movsd xmm1, [_var_%s]\n", toCSym(val.SVal))
		}
		w("    ucomisd xmm0, xmm1\n")
		switch cond.Cmp {
		case CmpGreaterThan:
			w("    jbe %s\n", falseLabel)
		case CmpLessThan:
			w("    jae %s\n", falseLabel)
		case CmpEqualTo, CmpIs:
			w("    jne %s\n", falseLabel)
		case CmpNotEqualTo:
			w("    je %s\n", falseLabel)
		}
	}
	return sb.String()
}
