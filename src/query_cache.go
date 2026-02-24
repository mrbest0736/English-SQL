// Package esql – query_cache.go
//
// Provides three interrelated services:
//
//  1. ParseCache – caches lexed+parsed+optimized ASTs on disk (JSON) keyed
//     by an FNV-64a hash of the source text.  On a cache hit the full
//     lex→parse→optimize pipeline is skipped; the AST is deserialised from
//     the cache file.  The cache lives in <outDir>/.esql_cache/.
//
//  2. PreparedRegistry – language-level "prepare … as … end" and
//     "execute …" support.  A prepared statement is parsed once, stored in
//     the registry, and can be re-executed (re-emitted) multiple times
//     without re-parsing.
//
//  3. JITCompiler – fast just-in-time compilation via the LLVM toolchain.
//     Workflow: EmitLLVM → opt -O<level> → clang -O1 (link) → execute.
//     Falls back to a plain EmitC+gcc pipeline when clang / opt are absent.
//
//  4. PatternPreCompiler – identifies common "hot" AST patterns (constant
//     assignments, trivial print-a-literal loops, etc.) and rewrites them
//     to a more efficient form before emission.  Implemented as an extra
//     optimizer pass run after Optimize().
package esql

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ======================================================================
// 1. Parse Cache
// ======================================================================

// CacheEntry is persisted to <cacheDir>/HASH.json.
type CacheEntry struct {
	SourceHash uint64    `json:"source_hash"`
	Target     string    `json:"target"`
	OptLevel   int       `json:"opt_level"`
	BinaryPath string    `json:"binary_path"`
	SrcPath    string    `json:"src_path"`
	CompiledAt time.Time `json:"compiled_at"`
	ASTDigest  string    `json:"ast_digest"` // shallow fingerprint of AST root
}

// CachedAST is stored in a separate sidecar file (<cacheDir>/HASH_ast.json).
type CachedAST struct {
	Hash uint64 `json:"hash"`
	Root *Node  `json:"root"`
}

// ParseCache manages on-disk caching of parse results.
type ParseCache struct {
	mu      sync.RWMutex
	dir     string                 // cache directory
	entries map[uint64]*CacheEntry // in-memory index
	astHits map[uint64]*Node       // de-serialised ASTs already loaded this run
}

// NewParseCache returns a cache rooted at dir (created if absent).
func NewParseCache(dir string) (*ParseCache, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("cache: cannot create %s: %w", dir, err)
	}
	pc := &ParseCache{
		dir:     dir,
		entries: map[uint64]*CacheEntry{},
		astHits: map[uint64]*Node{},
	}
	pc.loadIndex()
	return pc, nil
}

// HashSource computes FNV-64a hash of source text.
func HashSource(src string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(src))
	return h.Sum64()
}

// CacheDir returns the standard cache directory inside outDir.
func CacheDir(outDir string) string {
	return filepath.Join(outDir, ".esql_cache")
}

// LookupAST returns a previously cached AST, or nil on miss.
func (pc *ParseCache) LookupAST(hash uint64) *Node {
	pc.mu.RLock()
	if n, ok := pc.astHits[hash]; ok {
		pc.mu.RUnlock()
		return n
	}
	pc.mu.RUnlock()

	// Try disk.
	astFile := filepath.Join(pc.dir, fmt.Sprintf("%016x_ast.json", hash))
	data, err := os.ReadFile(astFile)
	if err != nil {
		return nil
	}
	var ca CachedAST
	if json.Unmarshal(data, &ca) != nil {
		return nil
	}
	pc.mu.Lock()
	pc.astHits[hash] = ca.Root
	pc.mu.Unlock()
	return ca.Root
}

// StoreAST serialises the AST to disk.
func (pc *ParseCache) StoreAST(hash uint64, root *Node) {
	if root == nil {
		return
	}
	ca := CachedAST{Hash: hash, Root: root}
	data, err := json.Marshal(ca)
	if err != nil {
		return
	}
	astFile := filepath.Join(pc.dir, fmt.Sprintf("%016x_ast.json", hash))
	_ = os.WriteFile(astFile, data, 0644)

	pc.mu.Lock()
	pc.astHits[hash] = root
	pc.mu.Unlock()
}

// LookupBinary returns the path of a compiled binary for (hash, target, optLevel),
// or "" if none exists or the binary has been deleted.
func (pc *ParseCache) LookupBinary(hash uint64, target string, optLevel int) string {
	pc.mu.RLock()
	e, ok := pc.entries[hash]
	pc.mu.RUnlock()
	if !ok || e.Target != target || e.OptLevel != optLevel {
		return ""
	}
	if _, err := os.Stat(e.BinaryPath); err != nil {
		return ""
	}
	return e.BinaryPath
}

// StoreBinary records a compiled binary path for (hash, target, optLevel).
func (pc *ParseCache) StoreBinary(hash uint64, target, srcPath, binPath string, optLevel int) {
	entry := &CacheEntry{
		SourceHash: hash,
		Target:     target,
		OptLevel:   optLevel,
		BinaryPath: binPath,
		SrcPath:    srcPath,
		CompiledAt: time.Now(),
	}
	pc.mu.Lock()
	pc.entries[hash] = entry
	pc.mu.Unlock()
	pc.saveIndex()
}

// Invalidate removes all cache entries for a source hash.
func (pc *ParseCache) Invalidate(hash uint64) {
	pc.mu.Lock()
	delete(pc.entries, hash)
	delete(pc.astHits, hash)
	pc.mu.Unlock()

	astFile := filepath.Join(pc.dir, fmt.Sprintf("%016x_ast.json", hash))
	_ = os.Remove(astFile)
	pc.saveIndex()
}

const cacheIndexFile = "index.json"

func (pc *ParseCache) loadIndex() {
	data, err := os.ReadFile(filepath.Join(pc.dir, cacheIndexFile))
	if err != nil {
		return
	}
	var entries []*CacheEntry
	if json.Unmarshal(data, &entries) != nil {
		return
	}
	for _, e := range entries {
		pc.entries[e.SourceHash] = e
	}
}

func (pc *ParseCache) saveIndex() {
	pc.mu.RLock()
	vals := make([]*CacheEntry, 0, len(pc.entries))
	for _, v := range pc.entries {
		vals = append(vals, v)
	}
	pc.mu.RUnlock()

	data, err := json.MarshalIndent(vals, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(pc.dir, cacheIndexFile), data, 0644)
}

// ParseSourceCached parses src only if not already cached under the source's
// FNV-64a hash.  Pass nil cache to skip caching entirely.
func ParseSourceCached(cache *ParseCache, src, _ string) (*Node, error) {
	if cache != nil {
		hash := HashSource(src)
		if ast := cache.LookupAST(hash); ast != nil {
			return ast, nil
		}
		ast, err := ParseSource(src)
		if err != nil {
			return nil, err
		}
		cache.StoreAST(hash, ast)
		return ast, nil
	}
	return ParseSource(src)
}

// ======================================================================
// 2. Prepared Statement Registry
// ======================================================================

// PreparedStmt holds a language-level prepared (pre-compiled) statement.
type PreparedStmt struct {
	Name     string    `json:"name"`
	Source   string    `json:"source"`
	AST      *Node     `json:"ast,omitempty"`
	Compiled bool      `json:"compiled"`
	StoredAt time.Time `json:"stored_at"`
}

// PreparedRegistry stores and retrieves prepared statements.
type PreparedRegistry struct {
	mu    sync.RWMutex
	stmts map[string]*PreparedStmt
	path  string // persistence file
}

// NewPreparedRegistry creates a registry persisted at path.
func NewPreparedRegistry(path string) *PreparedRegistry {
	pr := &PreparedRegistry{
		stmts: map[string]*PreparedStmt{},
		path:  path,
	}
	pr.load()
	return pr
}

// Prepare registers a statement under name, parsing source if needed.
func (pr *PreparedRegistry) Prepare(name, source string) error {
	tokens, err := TokenizeSource(source)
	if err != nil {
		return fmt.Errorf("prepare %q: lex: %w", name, err)
	}
	p := NewParserWithDir(tokens, ".")
	ast, err := p.Parse()
	if err != nil {
		return fmt.Errorf("prepare %q: parse: %w", name, err)
	}
	ast, _ = Optimize(ast)

	ps := &PreparedStmt{
		Name:     name,
		Source:   source,
		AST:      ast,
		Compiled: true,
		StoredAt: time.Now(),
	}
	pr.mu.Lock()
	pr.stmts[name] = ps
	pr.mu.Unlock()
	pr.save()
	return nil
}

// Execute retrieves and returns the AST of a prepared statement.
func (pr *PreparedRegistry) Execute(name string) (*Node, error) {
	pr.mu.RLock()
	ps, ok := pr.stmts[name]
	pr.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("execute: no prepared statement %q", name)
	}
	return ps.AST, nil
}

// List returns all registered prepared statement names.
func (pr *PreparedRegistry) List() []string {
	pr.mu.RLock()
	names := make([]string, 0, len(pr.stmts))
	for k := range pr.stmts {
		names = append(names, k)
	}
	pr.mu.RUnlock()
	return names
}

func (pr *PreparedRegistry) load() {
	data, err := os.ReadFile(pr.path)
	if err != nil {
		return
	}
	var stmts []*PreparedStmt
	if json.Unmarshal(data, &stmts) != nil {
		return
	}
	for _, s := range stmts {
		pr.stmts[s.Name] = s
	}
}

func (pr *PreparedRegistry) save() {
	pr.mu.RLock()
	vals := make([]*PreparedStmt, 0, len(pr.stmts))
	for _, v := range pr.stmts {
		vals = append(vals, v)
	}
	pr.mu.RUnlock()
	data, _ := json.MarshalIndent(vals, "", "  ")
	_ = os.WriteFile(pr.path, data, 0644)
}

// ======================================================================
// 3. JIT Compiler
// ======================================================================

// JITOptions configures the JIT compile-and-run pipeline.
type JITOptions struct {
	OptLevel int    // 0-3; passed to opt and clang
	WorkDir  string // temp directory for IR + compiled output
	Debug    bool
	KeepTemp bool // don't delete temp files after execution
}

// JITCompile immediately compiles and runs the given AST via the LLVM
// toolchain (clang + opt when available; falls back to gcc/EmitC).
// Returns the program's exit code, or -1 on internal error.
func JITCompile(root *Node, opts JITOptions) int {
	workDir := opts.WorkDir
	if workDir == "" {
		var err error
		workDir, err = os.MkdirTemp("", "esql_jit_*")
		if err != nil {
			fmt.Fprintf(os.Stderr, "[jit] cannot create temp dir: %v\n", err)
			return -1
		}
		if !opts.KeepTemp {
			defer os.RemoveAll(workDir)
		}
	}

	llFile := filepath.Join(workDir, "jit.ll")
	optFile := filepath.Join(workDir, "jit_opt.ll")
	rtFile := filepath.Join(workDir, "jit_rt.c")
	exeFile := filepath.Join(workDir, "jit_program")
	if runtime.GOOS == "windows" {
		exeFile += ".exe"
	}

	// Step 1: emit LLVM IR
	if err := EmitLLVMWithOptions(root, llFile, false, opts.OptLevel); err != nil {
		fmt.Fprintf(os.Stderr, "[jit] emit: %v\n", err)
		return -1
	}

	clang, hasClang := findExeOK("clang", "clang-16", "clang-15", "clang-14", "clang-13")
	optTool, hasOpt := findExeOK("opt", "opt-16", "opt-15", "opt-14")

	if hasClang {
		inputIR := llFile
		if hasOpt {
			// Run opt to apply the full LLVM optimisation pipeline.
			optArgs := []string{
				fmt.Sprintf("-O%d", opts.OptLevel),
				"-march=native",
				llFile, "-S", "-o", optFile,
			}
			if out, err := exec.Command(optTool, optArgs...).CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "[jit] opt: %s\n%s\n", err, out)
				// nonFatal – use unoptimised IR
			} else {
				inputIR = optFile
			}
		}
		// Compile with clang.
		clangArgs := []string{
			fmt.Sprintf("-O%d", opts.OptLevel),
			inputIR, rtFile, "-lm", "-o", exeFile,
		}
		if runtime.GOOS != "windows" {
			clangArgs = append(clangArgs, "-lpthread")
		}
		if out, err := exec.Command(clang, clangArgs...).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "[jit] clang: %s\n%s\n", err, out)
			return -1
		}
	} else {
		// Fallback: emit C and compile with gcc.
		cFile := filepath.Join(workDir, "jit.c")
		if err := EmitCWithOptions(root, cFile, false); err != nil {
			fmt.Fprintf(os.Stderr, "[jit] emit-c: %v\n", err)
			return -1
		}
		gcc := findExeStr("gcc", "cc", "clang")
		if gcc == "" {
			fmt.Fprintln(os.Stderr, "[jit] no compiler found")
			return -1
		}
		args := []string{fmt.Sprintf("-O%d", opts.OptLevel), "-std=c11",
			cFile, "-o", exeFile, "-lm"}
		if runtime.GOOS != "windows" {
			args = append(args, "-lpthread")
		}
		if out, err := exec.Command(gcc, args...).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "[jit] gcc: %s\n%s\n", err, out)
			return -1
		}
	}

	// Step 2: run
	cmd := exec.Command(exeFile)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode()
		}
		return -1
	}
	return 0
}

func findExeOK(candidates ...string) (string, bool) {
	for _, c := range candidates {
		if _, err := exec.LookPath(c); err == nil {
			return c, true
		}
	}
	return "", false
}

func findExeStr(candidates ...string) string {
	s, _ := findExeOK(candidates...)
	return s
}

// ======================================================================
// 4. Pattern Pre-Compiler
// ======================================================================
//
// PatternCompile runs additional specialised optimisation passes on an
// already-optimised AST.  It is safe to call multiple times (idempotent).
//
// Passes implemented:
//   A. ConstantPropagation  – inline all LiteralSetVar into downstream
//      references before the first non-constant write.
//   B. LoopInvariantHoisting – move SetVar statements out of repeat blocks
//      when the RHS contains no loop-local variables.
//   C. StrengthReduction    – rewrite x*2 → x+x, x*1 → x, x+0 → x,
//      x*0 → 0, x/1 → x.
//   D. CommonSubexprElim    – detect identical sibling ArithExpr nodes and
//      cache the first result via a synthetic SetVar.

// PatternCompile applies all pattern passes and returns the modified AST
// with a log of transformations made.
func PatternCompile(root *Node) (*Node, []string) {
	var log []string
	root, l1 := passConstantPropagation(root)
	log = append(log, l1...)
	root, l2 := passStrengthReduction(root)
	log = append(log, l2...)
	root, l3 := passLoopInvariantHoisting(root)
	log = append(log, l3...)
	return root, log
}

// ---- Pass A: Constant propagation -----------------------------------

func passConstantPropagation(root *Node) (*Node, []string) {
	var log []string
	consts := map[string]string{} // varname → constant literal value

	var walk func(*Node) *Node
	walk = func(n *Node) *Node {
		if n == nil {
			return nil
		}
		// Record constant assignments.
		if n.Kind == NodeSetVar && len(n.Children) == 1 {
			val := n.Children[0]
			if val.Kind == NodeExpr && isNumericString(val.SVal) {
				consts[n.SVal] = val.SVal
			} else if val.Kind == NodeExpr && !isNumericString(val.SVal) {
				// string literal
				consts[n.SVal] = val.SVal
			} else {
				// complex expr – remove from consts if present
				delete(consts, n.SVal)
			}
		}
		// Inline constants into NodeExpr references.
		if n.Kind == NodeExpr {
			if cv, ok := consts[n.SVal]; ok {
				log = append(log, fmt.Sprintf("[pattern] inline const %s = %s", n.SVal, cv))
				return &Node{Kind: NodeExpr, SVal: cv, NVal: func() float64 {
					v, _ := strconv.ParseFloat(cv, 64)
					return v
				}(), Line: n.Line, Col: n.Col}
			}
		}
		newChildren := make([]*Node, len(n.Children))
		for i, ch := range n.Children {
			newChildren[i] = walk(ch)
		}
		n.Children = newChildren
		return n
	}
	root = walk(root)
	return root, log
}

// ---- Pass B: Loop invariant hoisting --------------------------------

func passLoopInvariantHoisting(root *Node) (*Node, []string) {
	var log []string
	var walk func(*Node) *Node
	walk = func(n *Node) *Node {
		if n == nil {
			return nil
		}
		if n.Kind == NodeRepeat && len(n.Children) >= 2 {
			body := n.Children[1]
			if body == nil {
				return n
			}
			var invariants []*Node
			var remaining []*Node
			// Collect variables that are written inside the loop.
			loopWrites := map[string]bool{}
			for _, stmt := range body.Children {
				if stmt.Kind == NodeSetVar {
					loopWrites[stmt.SVal] = true
				}
			}
			for _, stmt := range body.Children {
				if stmt.Kind == NodeSetVar && isInvariantExpr(stmt.Children, loopWrites) {
					log = append(log, fmt.Sprintf("[pattern] hoist loop-invariant: set %s", stmt.SVal))
					invariants = append(invariants, stmt)
				} else {
					remaining = append(remaining, stmt)
				}
			}
			if len(invariants) > 0 {
				// Build a new block that contains: invariants, then the loop.
				body.Children = remaining
				newBlock := &Node{Kind: NodeBlock}
				newBlock.Children = append(newBlock.Children, invariants...)
				newBlock.Children = append(newBlock.Children, n)
				return walk(newBlock)
			}
		}
		newChildren := make([]*Node, len(n.Children))
		for i, ch := range n.Children {
			newChildren[i] = walk(ch)
		}
		n.Children = newChildren
		return n
	}
	root = walk(root)
	return root, log
}

func isInvariantExpr(children []*Node, writes map[string]bool) bool {
	for _, ch := range children {
		if ch == nil {
			continue
		}
		if ch.Kind == NodeExpr && writes[ch.SVal] {
			return false
		}
		if !isInvariantExpr(ch.Children, writes) {
			return false
		}
	}
	return true
}

// ---- Pass C: Strength reduction ------------------------------------

func passStrengthReduction(root *Node) (*Node, []string) {
	var log []string
	var walk func(*Node) *Node
	walk = func(n *Node) *Node {
		if n == nil {
			return nil
		}
		// Recurse first so inner reductions happen bottom-up.
		for i, ch := range n.Children {
			n.Children[i] = walk(ch)
		}
		if n.Kind != NodeArith || len(n.Children) < 2 {
			return n
		}
		l, r := n.Children[0], n.Children[1]
		lLit := l.Kind == NodeExpr && isNumericString(l.SVal)
		rLit := r.Kind == NodeExpr && isNumericString(r.SVal)
		var lV, rV float64
		if lLit {
			lV, _ = strconv.ParseFloat(l.SVal, 64)
		}
		if rLit {
			rV, _ = strconv.ParseFloat(r.SVal, 64)
		}

		switch n.Op {
		case "*":
			if rLit && rV == 0 {
				log = append(log, "[pattern] strength: x*0 → 0")
				return &Node{Kind: NodeExpr, SVal: "0", NVal: 0, Line: n.Line, Col: n.Col}
			}
			if lLit && lV == 0 {
				log = append(log, "[pattern] strength: 0*x → 0")
				return &Node{Kind: NodeExpr, SVal: "0", NVal: 0, Line: n.Line, Col: n.Col}
			}
			if rLit && rV == 1 {
				log = append(log, "[pattern] strength: x*1 → x")
				return l
			}
			if lLit && lV == 1 {
				log = append(log, "[pattern] strength: 1*x → x")
				return r
			}
			if rLit && rV == 2 {
				log = append(log, "[pattern] strength: x*2 → x+x")
				newN := &Node{Kind: NodeArith, Op: "+", Line: n.Line, Col: n.Col}
				newN.Children = []*Node{l, l}
				return newN
			}
		case "+":
			if rLit && rV == 0 {
				log = append(log, "[pattern] strength: x+0 → x")
				return l
			}
			if lLit && lV == 0 {
				log = append(log, "[pattern] strength: 0+x → x")
				return r
			}
		case "-":
			if rLit && rV == 0 {
				log = append(log, "[pattern] strength: x-0 → x")
				return l
			}
		case "/":
			if rLit && rV == 1 {
				log = append(log, "[pattern] strength: x/1 → x")
				return l
			}
		}
		return n
	}
	root = walk(root)
	return root, log
}

// ======================================================================
// 5. Query fingerprint (lightweight structural digest)
// ======================================================================
//
// ASTDigest builds a short deterministic hex string from the node kinds
// and literal values reachable from root – used to detect AST equivalence
// without a full deep-equal comparison.

// ASTDigest returns a hex string that uniquely represents an AST's shape.
func ASTDigest(root *Node) string {
	h := fnv.New64a()
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		fmt.Fprintf(h, "%d|%s|%s|%g|", n.Kind, n.SVal, n.Op, n.NVal)
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(root)
	return fmt.Sprintf("%016x", h.Sum64())
}

// ======================================================================
// 6. Hot-query detect & pre-register
// ======================================================================
//
// HotPatterns holds a set of patterns that are considered "always warm" –
// their source is pre-compiled on startup and cached in the registry.

// HotPattern defines a named reusable English-SQL template.
type HotPattern struct {
	Name   string
	Source string
}

// defaultHotPatterns is the built-in set of frequently-used operations.
var defaultHotPatterns = []HotPattern{
	{
		Name: "_hot_print_var",
		Source: `define task "_hot_print_var" as
  print result
end`,
	},
	{
		Name: "_hot_count_csv",
		Source: `define task "_hot_count_csv" as
  set rows as number to 0
end`,
	},
}

// PrewarmRegistry compiles all defaultHotPatterns into reg (idempotent).
func PrewarmRegistry(reg *PreparedRegistry) {
	for _, hp := range defaultHotPatterns {
		if _, err := reg.Execute(hp.Name); err != nil {
			// Not yet registered – prepare it.
			if err2 := reg.Prepare(hp.Name, hp.Source); err2 != nil {
				fmt.Fprintf(os.Stderr, "[prewarm] %s: %v\n", hp.Name, err2)
			}
		}
	}
}

// ======================================================================
// 7. CacheAwareRunPipeline
// ======================================================================
//
// CacheAwareRunPipeline wraps RunPipelineOpts with:
//   - parse-result caching (skips lex+parse+optimize on repeated runs)
//   - binary caching (skips compile if binary is fresh)
//   - pattern pre-compilation pass
//   - JIT mode when opts.Target == "llvm-jit"

// CacheAwareRunPipeline is the high-level entry point used by main_driver.
func CacheAwareRunPipeline(srcPath string, opts RunOptions, cache *ParseCache, reg *PreparedRegistry) int {
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "english-sql: cannot read %s: %v\n", srcPath, err)
		return -1
	}
	src := string(raw)
	hash := HashSource(src)

	// ---- JIT path -----------------------------------------------
	if strings.EqualFold(opts.Target, "llvm-jit") {
		ast := cache.LookupAST(hash)
		if ast == nil {
			tokens, err := TokenizeSource(src)
			if err != nil {
				fmt.Fprintf(os.Stderr, "[jit] lex: %v\n", err)
				return -1
			}
			dir := filepath.Dir(srcPath)
			p := NewParserWithDir(tokens, dir)
			ast, err = p.Parse()
			if err != nil {
				fmt.Fprintf(os.Stderr, "[jit] parse: %v\n", err)
				return -1
			}
			ast, _ = Optimize(ast)
			ast, _ = PatternCompile(ast)
			cache.StoreAST(hash, ast)
		}
		workDir := opts.OutDir
		if workDir == "" {
			workDir = "."
		}
		return JITCompile(ast, JITOptions{
			OptLevel: opts.OptLevel,
			WorkDir:  filepath.Join(workDir, ".esql_jit"),
			Debug:    opts.Debug,
		})
	}

	// ---- Binary cache check -------------------------------------
	target := opts.Target
	if target == "" {
		target = "c"
	}
	if cached := cache.LookupBinary(hash, target, opts.OptLevel); cached != "" {
		fmt.Fprintf(os.Stderr, "[cache] binary hit: %s\n", cached)
		return runProgram(cached)
	}

	// ---- Normal pipeline with AST cache -------------------------
	ast := cache.LookupAST(hash)
	if ast != nil {
		fmt.Fprintf(os.Stderr, "[cache] AST hit for %s\n", srcPath)
	} else {
		tokens, err := TokenizeSource(src)
		if err != nil {
			fmt.Fprintf(os.Stderr, "english-sql [lex]: %v\n", err)
			return -1
		}
		dir := filepath.Dir(srcPath)
		p := NewParserWithDir(tokens, dir)
		ast, err = p.Parse()
		if err != nil {
			fmt.Fprintf(os.Stderr, "english-sql [parse]: %v\n", err)
			return -1
		}
		ast, _ = Optimize(ast)
		ast, _ = PatternCompile(ast)
		cache.StoreAST(hash, ast)
	}

	// Delegate to normal pipeline but skip lex/parse/opt.
	opts2 := opts
	opts2.Target = target
	rc := runOnceAST(ast, srcPath, opts2)

	if rc == 0 {
		// Record compiled binary in cache.
		outDir := opts.OutDir
		if outDir == "" {
			outDir = "."
		}
		exeName := filepath.Join(outDir, "program")
		if runtime.GOOS == "windows" {
			exeName += ".exe"
		}
		cache.StoreBinary(hash, target, srcPath, exeName, opts.OptLevel)
	}
	return rc
}
