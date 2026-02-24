// Package esql – emitter_llvm.go
// Emits LLVM IR (text format, .ll) for the English-SQL AST.
//
// Architecture:
//   - Variables are stack-allocated (alloca) → avoids full SSA phi nodes.
//   - String literals are interned as private unnamed_addr globals.
//   - All I/O helpers are declared as `extern` and provided by out_llvm_rt.c
//     which is written alongside out.ll.
//   - Arithmetic uses fadd/fsub/fmul/fdiv/frem on double.
//   - Conditionals use fcmp + br.
//   - Loops use backward-edge br with a counter.
//
// Compile pipeline (automatic via main_driver.go):
//
//	clang -O<N> out.ll out_llvm_rt.c -lm [-lpthread] -o program
//
// For maximum LLVM passes (--opt-level max):
//
//	opt -O3 -march=native out.ll -o out_opt.bc
//	clang out_opt.bc out_llvm_rt.c -lm -o program
//
// JIT mode (--target llvm-jit):
//
//	clang -O1 out.ll out_llvm_rt.c -lm -shared -fPIC -o /tmp/esql_jit.so
//	then dlopen / run (handled by jit_compiler.go)
//	-OR- simply: lli out.ll (if no external calls needed)
package esql

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// -----------------------------------------------------------------------
// LLVM Runtime C helpers (written to out_llvm_rt.c alongside out.ll)
// -----------------------------------------------------------------------

const llvmRuntimeC = `/* out_llvm_rt.c – English-SQL LLVM runtime helpers
 * Compiled alongside out.ll: clang out.ll out_llvm_rt.c -lm -o program
 */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <errno.h>
#include <math.h>
#include <time.h>
#ifdef _WIN32
#  include <windows.h>
#  include <io.h>
#  include <direct.h>
#  define RT_UNLINK(p) _unlink(p)
#  define RT_MKDIR(p)  _mkdir(p)
#else
#  include <unistd.h>
#  include <dirent.h>
#  include <sys/stat.h>
#  define RT_UNLINK(p)  unlink(p)
#  define RT_MKDIR(p)   mkdir((p),0755)
#endif
#define RT_SMAX 4096
#define RT_BUF  65536

void esql_copy_file(const char *src, const char *dst) {
    char buf[RT_BUF]; FILE*i=fopen(src,"rb"); if(!i) return;
    FILE*o=fopen(dst,"wb"); if(!o){fclose(i);return;}
    size_t n; while((n=fread(buf,1,sizeof(buf),i))>0) fwrite(buf,1,n,o);
    fclose(i); fclose(o);
}
void esql_move_file(const char *src, const char *dst) {
    if(rename(src,dst)==0) return;
    esql_copy_file(src,dst); RT_UNLINK(src);
}
void esql_delete_path(const char *p) { RT_UNLINK(p); }
void esql_ensure_dir(const char *path) {
    char tmp[RT_SMAX]; snprintf(tmp,sizeof(tmp),"%s",path);
    for(char*q=tmp+1;*q;q++) if(*q=='/'||*q=='\\'){char c=*q;*q='\0';RT_MKDIR(tmp);*q=c;} RT_MKDIR(tmp);
}
void esql_list_dir(const char *path) {
#ifdef _WIN32
    char pat[RT_SMAX]; snprintf(pat,sizeof(pat),"%s\\*",path);
    WIN32_FIND_DATAA fd; HANDLE h=FindFirstFileA(pat,&fd); if(h==INVALID_HANDLE_VALUE)return;
    do{if(fd.cFileName[0]!='.') printf("%s\n",fd.cFileName);}while(FindNextFileA(h,&fd)); FindClose(h);
#else
    DIR*d=opendir(path); if(!d) return; struct dirent*e;
    while((e=readdir(d))) if(e->d_name[0]!='.') printf("%s\n",e->d_name); closedir(d);
#endif
}
void esql_write_file(const char *path, const char *text) {
    FILE*f=fopen(path,"w"); if(f){fputs(text,f);fclose(f);}
}
void esql_append_file(const char *path, const char *text) {
    FILE*f=fopen(path,"a"); if(f){fputs(text,f);fclose(f);}
}
void esql_fetch_url(const char *url, const char *file) {
    char cmd[RT_SMAX*2]; snprintf(cmd,sizeof(cmd),"curl -fsSL -o \"%s\" \"%s\"",file,url); system(cmd);
}
void esql_compress(const char *src, const char *arc) {
    char cmd[RT_SMAX*2];
#ifdef _WIN32
    snprintf(cmd,sizeof(cmd),"powershell -Command \"Compress-Archive -Path '%s' -DestinationPath '%s' -Force\"",src,arc);
#else
    snprintf(cmd,sizeof(cmd),"zip -r \"%s\" \"%s\" >/dev/null 2>&1",arc,src);
#endif
    system(cmd);
}
void esql_print_num(double v) { printf("%g\n", v); }
void esql_print_str(const char *s) { puts(s); }
double esql_str_to_num(const char *s) { return atof(s); }
void esql_num_to_str(double v, char *buf, int sz) { snprintf(buf, sz, "%g", v); }
`

// -----------------------------------------------------------------------
// LLVMEmitter
// -----------------------------------------------------------------------

// LLVMEmitter emits LLVM IR text format (.ll files).
type LLVMEmitter struct {
	// final output
	w   *os.File
	err error

	// accumulators
	globalsBuf strings.Builder // @.str.N = ...
	declsBuf   strings.Builder // declare i32 @printf(...)
	tasksBuf   strings.Builder // define ... @task_N()
	mainBuf    strings.Builder // define i32 @main()

	// register / label / string tracking
	reg      int
	labelCnt int
	strPool  []string
	strSizes []int

	// symbol table
	symTable  map[string]SymKind
	taskNames map[string]string

	// options
	debugMode bool
	dryRun    bool

	// the current instruction writer (points to tasksBuf or mainBuf)
	cur *strings.Builder
	// current alloca map (varname → %alloca_name)
	allocas map[string]string
}

func newLLVMEmitter(outFile *os.File) *LLVMEmitter {
	e := &LLVMEmitter{
		w:         outFile,
		symTable:  map[string]SymKind{},
		taskNames: map[string]string{},
		allocas:   map[string]string{},
	}
	e.emitExternDecls()
	return e
}

// nextReg returns a new SSA temp name.
func (e *LLVMEmitter) nextReg() string {
	v := fmt.Sprintf("%%t%d", e.reg)
	e.reg++
	return v
}

// nextLabel returns a new basic block label.
func (e *LLVMEmitter) nextLabel(prefix string) string {
	v := fmt.Sprintf("%s%d", prefix, e.labelCnt)
	e.labelCnt++
	return v
}

// inst writes one IR instruction (indented) to the current buffer.
func (e *LLVMEmitter) inst(f string, args ...any) {
	fmt.Fprintf(e.cur, "  "+f+"\n", args...)
}

// bb writes a basic block label.
func (e *LLVMEmitter) bb(name string) {
	fmt.Fprintf(e.cur, "%s:\n", name)
}

// -----------------------------------------------------------------------
// String pool
// -----------------------------------------------------------------------

// internStr adds s to the string pool (with \n appended) and returns its global name.
func (e *LLVMEmitter) internStr(s string) (name string, size int) {
	full := s + "\n"
	for i, existing := range e.strPool {
		if existing == full {
			return fmt.Sprintf(".str.%d", i), e.strSizes[i]
		}
	}
	idx := len(e.strPool)
	e.strPool = append(e.strPool, full)
	sz := len(full) + 1 // +1 for \0
	e.strSizes = append(e.strSizes, sz)
	return fmt.Sprintf(".str.%d", idx), sz
}

// internStrRaw interns a string without appending \n.
func (e *LLVMEmitter) internStrRaw(s string) (name string, size int) {
	full := s + "\x00"
	key := s
	for i, existing := range e.strPool {
		if existing == key {
			return fmt.Sprintf(".str.%d", i), e.strSizes[i]
		}
	}
	idx := len(e.strPool)
	e.strPool = append(e.strPool, key)
	sz := len(full)
	e.strSizes = append(e.strSizes, sz)
	_ = full
	return fmt.Sprintf(".str.%d", idx), sz
}

// -----------------------------------------------------------------------
// External declarations
// -----------------------------------------------------------------------

func (e *LLVMEmitter) emitExternDecls() {
	decls := []string{
		`declare i32 @printf(i8* noundef, ...)`,
		`declare i32 @puts(i8* noundef)`,
		`declare void @esql_copy_file(i8*, i8*)`,
		`declare void @esql_move_file(i8*, i8*)`,
		`declare void @esql_delete_path(i8*)`,
		`declare void @esql_ensure_dir(i8*)`,
		`declare void @esql_list_dir(i8*)`,
		`declare void @esql_write_file(i8*, i8*)`,
		`declare void @esql_append_file(i8*, i8*)`,
		`declare void @esql_fetch_url(i8*, i8*)`,
		`declare void @esql_compress(i8*, i8*)`,
		`declare void @esql_print_num(double)`,
		`declare void @esql_print_str(i8*)`,
		`declare void @esql_show_csv(i8*)`,
		`declare void @esql_foreach_dir(i8*, [4096 x i8]*)`,
		`declare void @esql_throw(i8*)`,
		`declare void @exit(i32)`,
		`declare double @fmod(double, double)`,
		`declare double @pow(double, double)`,
		`declare void @llvm.memcpy.p0i8.p0i8.i32(i8* noalias nocapture writeonly, i8* noalias nocapture readonly, i32, i1 immarg)`,
	}
	for _, d := range decls {
		e.declsBuf.WriteString(d + "\n")
	}
}

// -----------------------------------------------------------------------
// EmitLLVM – entry points
// -----------------------------------------------------------------------

// EmitLLVM writes out.ll + out_llvm_rt.c to outDir.
func EmitLLVM(root *Node, outPath string) error {
	return EmitLLVMWithOptions(root, outPath, false, 3)
}

// EmitLLVMWithOptions is like EmitLLVM but respects dryRun and optLevel (0-3).
func EmitLLVMWithOptions(root *Node, outPath string, dryRun bool, optLevel int) error {
	f, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("llvm emitter: cannot create %s: %w", outPath, err)
	}
	defer f.Close()

	// Write the companion C runtime file.
	rtPath := strings.TrimSuffix(outPath, ".ll") + "_rt.c"
	if err := os.WriteFile(rtPath, []byte(llvmRuntimeC), 0644); err != nil {
		return fmt.Errorf("llvm emitter: cannot write runtime %s: %w", rtPath, err)
	}

	em := newLLVMEmitter(f)
	em.dryRun = dryRun

	em.collectSymbols(root)

	// ---- task functions ------------------------------------------------
	for _, stmt := range root.Children {
		if stmt.Kind == NodeDefineTask {
			em.taskNames[stmt.SVal] = "task_" + toCSym(stmt.SVal)
		}
	}
	for _, stmt := range root.Children {
		if stmt.Kind == NodeDefineTask {
			em.emitTaskFn(stmt)
		}
	}

	// ---- main ----------------------------------------------------------
	em.cur = &em.mainBuf
	em.allocas = map[string]string{}
	em.mainBuf.WriteString("define dso_local i32 @main() #0 {\n")
	em.bb("entry")
	em.emitAllocas(root, &em.mainBuf)
	for _, stmt := range root.Children {
		if stmt.Kind != NodeDefineTask {
			em.llStmt(stmt)
		}
	}
	em.inst("ret i32 0")
	em.mainBuf.WriteString("}\n\n")

	// ---- assemble final .ll file ---------------------------------------
	fmt.Fprintf(f, "; ModuleID = 'english-sql'\n")
	fmt.Fprintf(f, "; Generated by English-SQL compiler – DO NOT EDIT\n")
	fmt.Fprintf(f, `target datalayout = "e-m:e-p270:32:32-p271:32:32-p272:64:64-i64:64-f80:128-n8:16:32:64-S128"`+"\n")
	fmt.Fprintf(f, `target triple = "x86_64-unknown-linux-gnu"`+"\n\n")

	// String globals
	for i, s := range em.strPool {
		escaped := llvmEscapeStr(s)
		size := em.strSizes[i]
		fmt.Fprintf(f, "@.str.%d = private unnamed_addr constant [%d x i8] c\"%s\\00\", align 1\n",
			i, size, escaped)
	}

	// Format strings
	fmt.Fprintf(f, "@.fmt_f = private unnamed_addr constant [4 x i8] c\"%%g\\0A\\00\", align 1\n")
	fmt.Fprintf(f, "@.fmt_s = private unnamed_addr constant [4 x i8] c\"%%s\\0A\\00\", align 1\n\n")

	// Declarations
	fmt.Fprint(f, em.declsBuf.String())
	fmt.Fprintln(f)

	// Attribute set
	fmt.Fprintf(f, `attributes #0 = { nounwind "frame-pointer"="all" "no-trapping-math"="true" }`+"\n\n")

	// Task functions
	fmt.Fprint(f, em.tasksBuf.String())

	// Main
	fmt.Fprint(f, em.mainBuf.String())

	return em.err
}

// -----------------------------------------------------------------------
// Symbol collection
// -----------------------------------------------------------------------

func (e *LLVMEmitter) collectSymbols(root *Node) {
	seen := map[string]bool{}
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeSetVar && !seen[n.SVal] {
			seen[n.SVal] = true
			k := SymText
			if n.TypeHint == "number" {
				k = SymNum
			} else if len(n.Children) > 0 {
				v := n.Children[0]
				if v.Kind == NodeArith || (v.Kind == NodeExpr && isNumericString(v.SVal)) {
					k = SymNum
				}
			}
			e.symTable[n.SVal] = k
		}
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(root)
}

// emitAllocas writes alloca instructions for all variables for a function scope.
func (e *LLVMEmitter) emitAllocas(root *Node, buf *strings.Builder) {
	seen := map[string]bool{}
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Kind == NodeSetVar && !seen[n.SVal] {
			seen[n.SVal] = true
			allocaName := "%" + toCSym(n.SVal) + "_ptr"
			e.allocas[n.SVal] = allocaName
			if e.symTable[n.SVal] == SymNum {
				fmt.Fprintf(buf, "  %s = alloca double, align 8\n", allocaName)
				fmt.Fprintf(buf, "  store double 0.0, double* %s, align 8\n", allocaName)
			} else {
				fmt.Fprintf(buf, "  %s = alloca [4096 x i8], align 16\n", allocaName)
			}
		}
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(root)
}

// -----------------------------------------------------------------------
// Task functions
// -----------------------------------------------------------------------

func (e *LLVMEmitter) emitTaskFn(n *Node) {
	sym := "task_" + toCSym(n.SVal)
	e.cur = &e.tasksBuf
	old := e.allocas
	e.allocas = map[string]string{}

	e.tasksBuf.WriteString(fmt.Sprintf("define dso_local void @%s() #0 {\n", sym))
	e.bb("entry")
	if len(n.Children) > 0 {
		e.emitAllocas(n.Children[0], &e.tasksBuf)
		for _, stmt := range n.Children[0].Children {
			e.llStmt(stmt)
		}
	}
	e.inst("ret void")
	e.tasksBuf.WriteString("}\n\n")

	e.allocas = old
}

// -----------------------------------------------------------------------
// Statements
// -----------------------------------------------------------------------

func (e *LLVMEmitter) llStmt(n *Node) {
	if n == nil {
		return
	}
	switch n.Kind {
	case NodeBlock:
		for _, ch := range n.Children {
			e.llStmt(ch)
		}
	case NodePrint:
		e.llPrint(n)
	case NodeSetVar:
		e.llSetVar(n)
	case NodeIfElse:
		e.llIfElse(n)
	case NodeRepeat:
		e.llRepeat(n)
	case NodeRunTask:
		e.inst("call void @%s()", "task_"+toCSym(n.SVal))
	case NodeCopy:
		e.llCallTwoStr("esql_copy_file", n)
	case NodeMove:
		e.llCallTwoStr("esql_move_file", n)
	case NodeDelete:
		e.llCallOneStr("esql_delete_path", n)
	case NodeCreateDir:
		e.llCallOneStr("esql_ensure_dir", n)
	case NodeList:
		e.llCallOneStr("esql_list_dir", n)
	case NodeWrite:
		if len(n.Children) >= 2 {
			e.llCallStrPair("esql_write_file", n.Children[1].SVal, n.Children[0].SVal)
		}
	case NodeAppend:
		if len(n.Children) >= 2 {
			e.llCallStrPair("esql_append_file", n.Children[1].SVal, n.Children[0].SVal)
		}
	case NodeFetch:
		if len(n.Children) >= 2 {
			e.llCallStrPair("esql_fetch_url", n.Children[0].SVal, n.Children[1].SVal)
		}
	case NodeCompress:
		if len(n.Children) >= 2 {
			e.llCallStrPair("esql_compress", n.Children[0].SVal, n.Children[1].SVal)
		}
	case NodeDebug:
		e.debugMode = n.DebugOn
	case NodeDefineTask:
		// already emitted

	// ---- Directive-only nodes (no runtime emission) -----------------
	case NodeAllow, NodeSchema, NodeModule:
		// Checked at compile time; nothing to emit.

	// ---- CSV display ------------------------------------------------
	case NodeShow:
		if len(n.Children) >= 1 {
			src := n.Children[0].SVal
			gname, sz := e.internStr(src)
			gepReg := e.nextReg()
			e.inst("%s = getelementptr inbounds [%d x i8], [%d x i8]* @%s, i64 0, i64 0",
				gepReg, sz, sz, gname)
			e.inst("call void @esql_show_csv(i8* %s)", gepReg)
		}

	// ---- Parallel (serialised at LLVM IR level) ----------------------
	case NodeParallel:
		// Serialise branches: LLVM IR multi-threading requires pthreads
		// linkage which is handled when the backend links with -lpthread.
		// The C emitter does the same at compile time.
		for _, branch := range n.Children {
			e.llStmt(branch)
		}

	// ---- ForEach (call host lib, then run body) ----------------------
	case NodeForEach:
		// ForEach iterates over directory entries.  In LLVM IR we call the
		// runtime helper `esql_foreach_dir` which invokes a callback.
		// For simplicity we serialise by emitting the body with a static
		// string alloca that the helper would populate at run-time.
		if len(n.Children) >= 2 {
			dir := n.Children[0].SVal
			dirName, dirSz := e.internStr(dir)
			dirGep := e.nextReg()
			e.inst("%s = getelementptr inbounds [%d x i8], [%d x i8]* @%s, i64 0, i64 0",
				dirGep, dirSz, dirSz, dirName)
			// Allocate a buffer for the loop variable.
			loopBuf := e.nextReg()
			e.inst("%s = alloca [4096 x i8], align 16", loopBuf)
			if n.SVal != "" {
				e.allocas[n.SVal] = loopBuf
			}
			e.inst("call void @esql_foreach_dir(i8* %s, [4096 x i8]* %s)",
				dirGep, loopBuf)
			// Body: emit statements inside the loop scope.
			e.llStmt(n.Children[1])
		}

	// ---- Return from task -------------------------------------------
	case NodeReturn:
		e.inst("ret void")
		// A new basic block is needed so subsequent instructions are reachable.
		e.bb(e.nextLabel("after_ret"))

	// ---- Prepared statements (compile-time only) --------------------
	case NodePrepare:
		fmt.Fprintf(e.cur, "  ; prepare: %q — compile-time only\n", n.SVal)
	case NodeExecute:
		fmt.Fprintf(e.cur, "  ; execute prepared: %q\n", n.SVal)

	// ---- Exception handling -----------------------------------------
	case NodeTryCatch:
		// LLVM IR supports `invoke`/`landingpad` for exceptions but they
		// require personality functions and C++ ABI linkage.  Serialise the
		// try body; annotate the catch body as unsupported.
		if len(n.Children) >= 1 {
			e.llStmt(n.Children[0])
		}
		if len(n.Children) >= 2 {
			fmt.Fprintf(e.cur, "  ; catch %q: exception landing pad not emitted\n", n.SVal)
		}
	case NodeThrow:
		if len(n.Children) > 0 {
			msgName, msgSz := e.internStr(n.Children[0].SVal)
			msgGep := e.nextReg()
			e.inst("%s = getelementptr inbounds [%d x i8], [%d x i8]* @%s, i64 0, i64 0",
				msgGep, msgSz, msgSz, msgName)
			e.inst("call void @esql_throw(i8* %s)", msgGep)
		} else {
			e.inst("call void @exit(i32 1)")
		}

	// ---- Structured concurrency (serialised at IR level) ------------
	case NodeConcurrently:
		for _, branch := range n.Children {
			e.llStmt(branch)
		}

	default:
		// Truly unsupported node kind for the LLVM IR backend.
		fmt.Fprintf(e.cur, "  ; esql: node kind %q not supported in LLVM target\n", n.Kind)
	}
}

// -----------------------------------------------------------------------
// Print
// -----------------------------------------------------------------------

func (e *LLVMEmitter) llPrint(n *Node) {
	if len(n.Children) == 0 {
		return
	}
	val := n.Children[0]
	switch val.Kind {
	case NodeExpr:
		if kind, ok := e.symTable[val.SVal]; ok && kind == SymNum {
			ptr := e.allocas[val.SVal]
			loadReg := e.nextReg()
			e.inst("%s = load double, double* %s, align 8", loadReg, ptr)
			e.inst("call void @esql_print_num(double %s)", loadReg)
		} else if ok {
			// text var: get pointer to first element
			ptr := e.allocas[val.SVal]
			gepReg := e.nextReg()
			e.inst("%s = getelementptr inbounds [4096 x i8], [4096 x i8]* %s, i64 0, i64 0", gepReg, ptr)
			e.inst("call void @esql_print_str(i8* %s)", gepReg)
		} else {
			// string literal
			gname, sz := e.internStr(val.SVal)
			gepReg := e.nextReg()
			e.inst("%s = getelementptr inbounds [%d x i8], [%d x i8]* @%s, i64 0, i64 0",
				gepReg, sz, sz, gname)
			e.inst("call i32 @puts(i8* %s)", gepReg)
		}
	case NodeArith:
		result := e.llArithExpr(val)
		e.inst("call void @esql_print_num(double %s)", result)
	}
}

// -----------------------------------------------------------------------
// SetVar
// -----------------------------------------------------------------------

func (e *LLVMEmitter) llSetVar(n *Node) {
	if len(n.Children) == 0 {
		return
	}
	ptr := e.allocas[n.SVal]
	if ptr == "" {
		return
	}
	val := n.Children[0]
	kind := e.symTable[n.SVal]
	if kind == SymNum {
		result := e.llArithExpr(val)
		e.inst("store double %s, double* %s, align 8", result, ptr)
	} else {
		if val.Kind == NodeExpr {
			if optr, ok := e.allocas[val.SVal]; ok && e.symTable[val.SVal] == SymText {
				srcGep := e.nextReg()
				dstGep := e.nextReg()
				e.inst("%s = getelementptr inbounds [4096 x i8], [4096 x i8]* %s, i64 0, i64 0", srcGep, optr)
				e.inst("%s = getelementptr inbounds [4096 x i8], [4096 x i8]* %s, i64 0, i64 0", dstGep, ptr)
				e.inst("call i8* @llvm.memcpy.p0i8.p0i8.i32(i8* %s, i8* %s, i32 4096, i1 false)", dstGep, srcGep)
			} else {
				// literal string
				gname, sz := e.internStrRaw(val.SVal)
				srcGep := e.nextReg()
				dstGep := e.nextReg()
				e.inst("%s = getelementptr inbounds [%d x i8], [%d x i8]* @%s, i64 0, i64 0",
					srcGep, sz, sz, gname)
				e.inst("%s = getelementptr inbounds [4096 x i8], [4096 x i8]* %s, i64 0, i64 0", dstGep, ptr)
				e.inst("call i8* @llvm.memcpy.p0i8.p0i8.i32(i8* %s, i8* %s, i32 %d, i1 false)", dstGep, srcGep, sz)
			}
		}
	}
}

// -----------------------------------------------------------------------
// Arithmetic (returns LLVM IR value register)
// -----------------------------------------------------------------------

func (e *LLVMEmitter) llArithExpr(n *Node) string {
	if n == nil {
		return "0.0"
	}
	switch n.Kind {
	case NodeExpr:
		if isNumericString(n.SVal) {
			// parse to float64 and emit as LLVM double literal
			v, _ := strconv.ParseFloat(n.SVal, 64)
			return fmt.Sprintf("%g", v)
		}
		if ptr, ok := e.allocas[n.SVal]; ok && e.symTable[n.SVal] == SymNum {
			r := e.nextReg()
			e.inst("%s = load double, double* %s, align 8", r, ptr)
			return r
		}
		return "0.0"
	case NodeArith:
		if len(n.Children) < 2 {
			return "0.0"
		}
		l := e.llArithExpr(n.Children[0])
		r := e.llArithExpr(n.Children[1])
		res := e.nextReg()
		switch n.Op {
		case "+":
			e.inst("%s = fadd double %s, %s", res, l, r)
		case "-":
			e.inst("%s = fsub double %s, %s", res, l, r)
		case "*":
			e.inst("%s = fmul double %s, %s", res, l, r)
		case "/":
			e.inst("%s = fdiv double %s, %s", res, l, r)
		case "%":
			e.inst("%s = call double @fmod(double %s, double %s)", res, l, r)
		case "**", "^":
			e.inst("%s = call double @pow(double %s, double %s)", res, l, r)
		default:
			e.inst("%s = fadd double %s, 0.0  ; unknown op %s", res, l, n.Op)
		}
		return res
	}
	return "0.0"
}

// -----------------------------------------------------------------------
// Control flow
// -----------------------------------------------------------------------

func (e *LLVMEmitter) llIfElse(n *Node) {
	if len(n.Children) < 2 {
		return
	}
	cmpReg := e.llCondExpr(n.Children[0])
	thenLbl := e.nextLabel("then")
	elseLbl := e.nextLabel("else")
	afterLbl := e.nextLabel("endif")

	hasFalse := len(n.Children) >= 3
	if hasFalse {
		e.inst("br i1 %s, label %%%s, label %%%s", cmpReg, thenLbl, elseLbl)
	} else {
		e.inst("br i1 %s, label %%%s, label %%%s", cmpReg, thenLbl, afterLbl)
	}

	e.bb(thenLbl)
	e.llStmt(n.Children[1])
	e.inst("br label %%%s", afterLbl)

	if hasFalse {
		e.bb(elseLbl)
		e.llStmt(n.Children[2])
		e.inst("br label %%%s", afterLbl)
	}

	e.bb(afterLbl)
}

func (e *LLVMEmitter) llCondExpr(n *Node) string {
	if n == nil {
		return "true"
	}
	if n.Kind == NodeSimpleCond && len(n.Children) > 0 {
		lptr := e.allocas[n.SVal]
		if lptr == "" {
			return "true"
		}
		loadReg := e.nextReg()
		e.inst("%s = load double, double* %s, align 8", loadReg, lptr)
		rval := e.llArithExpr(n.Children[0])
		res := e.nextReg()
		pred := "oeq"
		switch n.Cmp {
		case CmpGreaterThan:
			pred = "ogt"
		case CmpLessThan:
			pred = "olt"
		case CmpEqualTo, CmpIs:
			pred = "oeq"
		case CmpNotEqualTo:
			pred = "one"
		}
		e.inst("%s = fcmp %s double %s, %s", res, pred, loadReg, rval)
		return res
	}
	// non-numeric condition – just return true
	res := e.nextReg()
	e.inst("%s = add i1 0, 1  ; synthetic true", res)
	return res
}

func (e *LLVMEmitter) llRepeat(n *Node) {
	if len(n.Children) < 2 {
		return
	}
	cntVal := e.llArithExpr(n.Children[0])
	cntInt := e.nextReg()
	e.inst("%s = fptosi double %s to i64", cntInt, cntVal)

	iPtr := e.nextReg()
	e.inst("%s = alloca i64, align 8", iPtr)
	e.inst("store i64 0, i64* %s, align 8", iPtr)

	loopCheck := e.nextLabel("loop_check")
	loopBody := e.nextLabel("loop_body")
	loopEnd := e.nextLabel("loop_end")

	e.inst("br label %%%s", loopCheck)
	e.bb(loopCheck)
	iVal := e.nextReg()
	cmpReg := e.nextReg()
	e.inst("%s = load i64, i64* %s, align 8", iVal, iPtr)
	e.inst("%s = icmp slt i64 %s, %s", cmpReg, iVal, cntInt)
	e.inst("br i1 %s, label %%%s, label %%%s", cmpReg, loopBody, loopEnd)

	e.bb(loopBody)
	e.llStmt(n.Children[1])
	// increment
	incrReg := e.nextReg()
	iVal2 := e.nextReg()
	e.inst("%s = load i64, i64* %s, align 8", iVal2, iPtr)
	e.inst("%s = add i64 %s, 1", incrReg, iVal2)
	e.inst("store i64 %s, i64* %s, align 8", incrReg, iPtr)
	e.inst("br label %%%s", loopCheck)

	e.bb(loopEnd)
}

// -----------------------------------------------------------------------
// Helpers for calling external C functions
// -----------------------------------------------------------------------

func (e *LLVMEmitter) llStrLit(s string) (gepReg string) {
	gname, sz := e.internStrRaw(s)
	r := e.nextReg()
	e.inst("%s = getelementptr inbounds [%d x i8], [%d x i8]* @%s, i64 0, i64 0",
		r, sz, sz, gname)
	return r
}

func (e *LLVMEmitter) llCallOneStr(fn string, n *Node) {
	if len(n.Children) < 1 {
		return
	}
	r := e.llStrLit(n.Children[0].SVal)
	e.inst("call void @%s(i8* %s)", fn, r)
}

func (e *LLVMEmitter) llCallTwoStr(fn string, n *Node) {
	if len(n.Children) < 2 {
		return
	}
	r0 := e.llStrLit(n.Children[0].SVal)
	r1 := e.llStrLit(n.Children[1].SVal)
	e.inst("call void @%s(i8* %s, i8* %s)", fn, r0, r1)
}

func (e *LLVMEmitter) llCallStrPair(fn, a, b string) {
	r0 := e.llStrLit(a)
	r1 := e.llStrLit(b)
	e.inst("call void @%s(i8* %s, i8* %s)", fn, r0, r1)
}

// -----------------------------------------------------------------------
// llvmEscapeStr – convert a Go string to LLVM IR c"..." escape format.
// -----------------------------------------------------------------------

func llvmEscapeStr(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case c == '\n':
			b.WriteString(`\0A`)
		case c == '\r':
			b.WriteString(`\0D`)
		case c == '\t':
			b.WriteString(`\09`)
		case c == '"':
			b.WriteString(`\"`)
		case c == '\\':
			b.WriteString(`\\`)
		case c < 32 || c > 126:
			b.WriteString(fmt.Sprintf(`\%02X`, c))
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
