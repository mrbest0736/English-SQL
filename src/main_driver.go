// Package esql – main_driver.go
// REPL / script driver: reads an English-SQL file, runs the full
// Lexer → Parser → Optimizer → PatternCompile → Emitter pipeline, invokes the
// selected compiler on the generated source, and executes the resulting binary.
// Supports --dry-run, --debug, --watch, --emit-only, --ast, --target,
// --opt-level, --use-cache, --inline-asm, --strict, --beginner, --advanced, --deny-all.
// Uses only the Go standard library.
package esql

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// -----------------------------------------------------------------------
// RunOptions configures the pipeline for a single source file.
// -----------------------------------------------------------------------

// RunOptions holds flags that modify pipeline behaviour.
type RunOptions struct {
	DryRun     bool   // print actions without compiling or running
	Debug      bool   // emit [debug] fprintf statements in generated code
	EmitOnly   bool   // write source file but do not compile or run
	PrintAST   bool   // pretty-print the AST and exit
	Check      bool   // lex + parse + static analysis only (no codegen)
	NoWarn     bool   // suppress unused-variable and other lint warnings
	Explain    bool   // print optimizer and pattern-compile decisions, then stop
	Watch      bool   // watch the source file for changes, re-run on modify
	OutDir     string // directory for source and program binary
	InlineASM  bool   // wrap hot arithmetic in inline ASM (cpp / rust targets)
	UseCache   bool   // enable parse + binary result caching
	OptLevel   int    // optimisation level: 0-3 (default 2); passed to compiler + opt
	DenyAll    bool   // enforce capability model: every operation needs an explicit 'allow'
	Hot        bool   // hot-reload mode: watch file + imports, restart on change
	HotClear   bool   // clear screen before each hot-reload
	Bytecode   bool   // compile to .esqlbc bytecode file instead of C
	VMRun      string // path to a .esqlbc file to run directly in the VM
	VMDump     bool   // disassemble the .esqlbc file (use with --vm-run)
	ProfileGen bool   // instrument generated C with PGO counters
	ProfileUse string // path to .esqlprof file to apply PGO hints
	DebugSrv   bool   // start DAP debug server after compilation
	DebugPort  int    // DAP server port (default 4711)
	// Mode controls verbosity and strictness.
	//   ModeDefault  – standard concise output (default)
	//   ModeBeginner – verbose friendly errors + syntax examples
	//   ModeAdvanced – terse output + per-stage timing + optimizer stats
	//   ModeStrict   – extra grammar rules (type hints required, etc.)
	Mode CompileMode
	// Target selects the output language/platform:
	//   "c"        – C11 via gcc (default)
	//   "cpp"      – C++17 via g++
	//   "asm"      – x86-64 NASM Intel syntax via nasm + gcc
	//   "cuda"     – CUDA via nvcc
	//   "opencl"   – OpenCL host C via gcc -lOpenCL
	//   "rust"     – Rust 2021 via rustc
	//   "llvm"     – LLVM IR (.ll) compiled via clang (+ opt when available)
	//   "llvm-jit" – LLVM IR compiled and executed immediately via JITCompile
	Target string
}

// -----------------------------------------------------------------------
// Pipeline driver
// -----------------------------------------------------------------------

// RunPipeline executes the full compile-and-run pipeline for srcPath
// with default options.
func RunPipeline(srcPath string) int {
	return RunPipelineOpts(srcPath, RunOptions{})
}

// RunPipelineOpts runs the pipeline with explicit options.
func RunPipelineOpts(srcPath string, opts RunOptions) int {
	if opts.Hot {
		hrOpts := DefaultHotReloadOptions()
		hrOpts.ClearScreen = opts.HotClear
		return RunHotReload(srcPath, opts, hrOpts)
	}
	if opts.Watch {
		return runWatch(srcPath, opts)
	}
	if opts.UseCache {
		cacheDir := CacheDir(opts.OutDir)
		cache, err := NewParseCache(cacheDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "english-sql: cache init: %v\n", err)
			return runOnce(srcPath, opts)
		}
		reg := NewPreparedRegistry(filepath.Join(cacheDir, "prepared.json"))
		return CacheAwareRunPipeline(srcPath, opts, cache, reg)
	}
	return runOnce(srcPath, opts)
}

func runOnce(srcPath string, opts RunOptions) int {
	// ---- 1. Read source file -----------------------------------------------
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "english-sql: cannot read %s: %v\n", srcPath, err)
		return -1
	}
	src := string(raw)

	// Build a pipeline trace bound to this source file.
	pt := NewPipelineTrace(srcPath, src, opts.Mode)

	// ---- 2. Lex ---------------------------------------------------------------
	t0 := time.Now()
	tokens, lexErr := TokenizeSource(src)
	if opts.Mode == ModeAdvanced {
		pt.AddTiming("lex", time.Since(t0))
	}
	if lexErr != nil {
		pt.AddError("lex", lexErr.Error())
		fmt.Fprint(os.Stderr, pt.Render())
		return -1
	}

	// ---- 3. Parse ------------------------------------------------------------
	dir := filepath.Dir(srcPath)
	p := NewParserWithDir(tokens, dir)
	t0 = time.Now()
	ast, parseErrs := p.ParseAll()
	if opts.Mode == ModeAdvanced {
		pt.AddTiming("parse", time.Since(t0))
	}
	if len(parseErrs) > 0 {
		pt.AddErrorList("parse", parseErrs)
		fmt.Fprint(os.Stderr, pt.Render())
		if !opts.Check {
			return -1
		}
	}

	// ---- 3a. Type Inference --------------------------------------------------
	// Automatically infer types for variables and expressions.
	ast = InferTypes(ast)

	// ---- 3a2. Profile-Guided Optimization ------------------------------------
	// Load profile data if --profile-use was specified; apply hints to AST.
	if opts.ProfileUse != "" {
		pgo, pgoErr := BuildPGOProfile(opts.ProfileUse)
		if pgoErr != nil {
			fmt.Fprintf(os.Stderr, "pgo: %v\n", pgoErr)
		} else {
			ApplyPGOToAST(ast, pgo)
			if opts.Mode == ModeAdvanced && len(pgo.Hints) > 0 {
				fmt.Fprintf(os.Stderr, "pgo: %d hint(s) applied:\n", len(pgo.Hints))
				PrintPGOHints(pgo.Hints)
			}
		}
	}

	// ---- 3b. Generics specialisation -----------------------------------------
	// Monomorphise all generic task calls into concrete copies.
	{
		specialised, specErrs := SpecializeAST(ast)
		if len(specErrs) > 0 {
			pt.AddErrorList("generics", specErrs)
			fmt.Fprint(os.Stderr, pt.Render())
			if !opts.Check {
				return -1
			}
		} else {
			ast = specialised
		}
	}

	// ---- 3c. Resolve first-class task references -----------------------------
	// Constant-propagate task variable bindings before codegen.
	ast = ResolveTaskVia(ast)

	// ---- 3d. CSV schema validation -------------------------------------------
	// Build schema registry and check column usage across the AST.
	{
		schemaReg := BuildSchemaRegistry(ast)
		if len(schemaReg) > 0 {
			schemaDiags := CheckCSVSchema(ast, schemaReg)
			for _, sd := range schemaDiags {
				entry := TraceEntry{Stage: "schema", Message: sd.Message, Line: sd.Line, Col: sd.Col}
				sm := NewSourceMapFile(srcPath)
				fmt.Fprint(os.Stderr, formatTraceEntry(entry, sm))
			}
		}
	}

	// ---- 3b. Print AST and stop if requested ---------------------------------
	if opts.PrintAST {
		printAST(ast, 0)
		return 0
	}

	// ---- 3b2. Bytecode compilation -------------------------------------------
	if opts.Bytecode {
		bcPath := strings.TrimSuffix(srcPath, ".esql") + ".esqlbc"
		chunk, bcErr := CompileToVM(ast)
		if bcErr != nil {
			fmt.Fprintf(os.Stderr, "bytecode: %v\n", bcErr)
			return -1
		}
		if err := WriteChunk(bcPath, chunk); err != nil {
			fmt.Fprintf(os.Stderr, "bytecode write %q: %v\n", bcPath, err)
			return -1
		}
		fmt.Fprintf(os.Stderr, "bytecode: wrote %q (%d bytes, %d strings, %d tasks)\n",
			bcPath, len(chunk.Code), len(chunk.Strings), len(chunk.Tasks))
		return 0
	}

	// ---- 3c. Static analysis (--check) ---------------------------------------
	if opts.Check {
		t0 = time.Now()
		var diags []Diagnostic
		if opts.Mode == ModeStrict {
			diags = CheckASTStrict(ast, srcPath)
		} else {
			diags = CheckASTPath(ast, srcPath)
		}
		// Always run capability check, taint tracking, generic validation, and first-class function check.
		diags = append(diags, CheckCapabilities(ast, opts.DenyAll)...)
		diags = append(diags, CheckTaintPropagation(ast)...)
		diags = append(diags, CheckGenerics(ast)...)
		diags = append(diags, CheckFirstClass(ast)...)
		diags = append(diags, CheckStructuredConcurrency(ast)...)
		diags = append(diags, CheckModuleDeclarations(ast)...)
		if opts.Mode == ModeAdvanced {
			pt.AddTiming("check", time.Since(t0))
		}
		if len(diags) == 0 {
			fmt.Fprintf(os.Stderr, "%s: %s\n",
				srcPath, colour.green(colour.bold("OK (no issues found)")))
			if opts.Mode == ModeAdvanced {
				fmt.Fprint(os.Stderr, pt.Render())
			}
			return 0
		}
		cntErr, cntWarn := 0, 0
		sm := NewSourceMapFile(srcPath)
		for _, d := range diags {
			stage := "check"
			if d.Severity == DiagWarning {
				stage = "warning"
			}
			e := TraceEntry{Stage: stage, Message: d.Message, Line: d.Line, Col: d.Col}
			fmt.Fprint(os.Stderr, formatTraceEntry(e, sm))
			if hint, _ := HintForMessage(d.Message); hint != "" {
				fmt.Fprintf(os.Stderr, "  %s %s\n", colour.cyan("hint:"), hint)
			}
			if d.Severity == DiagError {
				cntErr++
			} else {
				cntWarn++
			}
		}
		fmt.Fprintf(os.Stderr, "%s: %s %s\n",
			srcPath,
			colour.red(fmt.Sprintf("%d error(s)", cntErr)),
			colour.yellow(fmt.Sprintf("%d warning(s)", cntWarn)))
		if opts.Mode == ModeAdvanced {
			fmt.Fprint(os.Stderr, pt.Render())
		}
		if cntErr > 0 {
			return 1
		}
		return 0
	}

	// ---- 3d. Always-on strict check in ModeStrict (outside --check) ----------
	if opts.Mode == ModeStrict || opts.DenyAll {
		sm := NewSourceMapFile(srcPath)
		var extraDiags []Diagnostic
		if opts.Mode == ModeStrict {
			extraDiags = CheckASTStrict(ast, srcPath)
		}
		extraDiags = append(extraDiags, CheckCapabilities(ast, opts.DenyAll)...)
		extraDiags = append(extraDiags, CheckTaintPropagation(ast)...)
		hardErr := false
		for _, d := range extraDiags {
			if d.Severity == DiagError {
				hardErr = true
				fmt.Fprint(os.Stderr, FormatError("check", fmt.Sprintf("L%d:C%d: %s", d.Line, d.Col, d.Message), sm, opts.Mode))
			} else if !opts.NoWarn {
				fmt.Fprint(os.Stderr, FormatError("warning", fmt.Sprintf("L%d:C%d: %s", d.Line, d.Col, d.Message), sm, opts.Mode))
			}
		}
		if hardErr {
			return 1
		}
	}

	// ---- 4. Optimize + pattern pre-compile -----------------------------------
	t0 = time.Now()
	ast, optLog := Optimize(ast)
	patAst, patLog := PatternCompile(ast)
	if patAst != nil {
		ast = patAst
	}
	if opts.Mode == ModeAdvanced {
		pt.AddTiming("optimize", time.Since(t0))
	}

	// ---- 4a. --explain: print decisions table, then stop ---------------------
	if opts.Explain {
		printExplain(srcPath, optLog, patLog)
		return 0
	}

	// In advanced mode, emit a compact optimizer summary instead of individual lines.
	if opts.Mode == ModeAdvanced {
		if len(optLog)+len(patLog) > 0 {
			fmt.Fprintf(os.Stderr, "%s\n", colour.dim(SummariseOptLog(optLog)))
		}
	} else {
		for _, msg := range optLog {
			fmt.Fprintln(os.Stderr, msg)
		}
		for _, msg := range patLog {
			fmt.Fprintln(os.Stderr, msg)
		}
	}

	// ---- 4b. Unused-variable lint (always on unless --no-warn) ---------------
	if !opts.NoWarn {
		sm := NewSourceMapFile(srcPath)
		for _, d := range LintUnusedVars(ast) {
			e := TraceEntry{Stage: "warning", Message: d.Message, Line: d.Line, Col: d.Col}
			fmt.Fprint(os.Stderr, formatTraceEntry(e, sm))
		}
	}

	return runOnceAST(ast, srcPath, opts)
}

// runOnceAST runs the emit+compile+execute pipeline using a pre-built AST.
// This is called by both runOnce and CacheAwareRunPipeline.
func runOnceAST(ast *Node, srcPath string, opts RunOptions) int {
	// srcPath is used for fingerprinting and error messages.

	// ---- 5. Emit source -------------------------------------------------------
	outDir := opts.OutDir
	if outDir == "" {
		outDir = "."
	}
	// #8 – Sanitise outDir before using it in any exec argument.
	if err := sanitiseOutDir(outDir); err != nil {
		fmt.Fprintf(os.Stderr, "english-sql: invalid --out-dir %q: %v\n", outDir, err)
		return 1
	}
	target := strings.ToLower(strings.TrimSpace(opts.Target))
	if target == "" {
		target = "c"
	}

	var outSrc string
	var emitErr error
	switch target {
	case "c":
		outSrc = filepath.Join(outDir, "out.c")
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "[dry-run] would emit C → %s\n", outSrc)
		}
		emitErr = EmitCWithOptions(ast, outSrc, opts.DryRun)
	case "cpp":
		outSrc = filepath.Join(outDir, "out.cpp")
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "[dry-run] would emit C++ → %s\n", outSrc)
		}
		if opts.InlineASM {
			emitErr = EmitCPPWithInlineASM(ast, outSrc, opts.DryRun)
		} else {
			emitErr = EmitCPPWithOptions(ast, outSrc, opts.DryRun)
		}
	case "asm":
		outSrc = filepath.Join(outDir, "out.asm")
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "[dry-run] would emit NASM → %s\n", outSrc)
		}
		emitErr = EmitASMWithOptions(ast, outSrc, opts.DryRun)
	case "cuda":
		outSrc = filepath.Join(outDir, "out.cu")
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "[dry-run] would emit CUDA → %s\n", outSrc)
		}
		emitErr = EmitCUDAWithOptions(ast, outSrc, opts.DryRun)
	case "opencl":
		outSrc = filepath.Join(outDir, "out_opencl.c")
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "[dry-run] would emit OpenCL host → %s\n", outSrc)
		}
		emitErr = EmitOpenCLWithOptions(ast, outSrc, opts.DryRun)
	case "rust":
		outSrc = filepath.Join(outDir, "out.rs")
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "[dry-run] would emit Rust → %s\n", outSrc)
		}
		emitErr = EmitRustWithOptions(ast, outSrc, opts.DryRun, opts.InlineASM)
	case "llvm":
		outSrc = filepath.Join(outDir, "out.ll")
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "[dry-run] would emit LLVM IR → %s\n", outSrc)
		}
		emitErr = EmitLLVMWithOptions(ast, outSrc, opts.DryRun, opts.OptLevel)
	case "wat":
		outSrc = filepath.Join(outDir, "out.wat")
		if opts.DryRun {
			fmt.Fprintf(os.Stderr, "[dry-run] would emit WAT → %s\n", outSrc)
		}
		emitErr = EmitWATWithOptions(ast, outSrc, opts.DryRun)
	case "llvm-jit":
		// JIT: emit + compile + run in a single pipeline
		outDir2 := opts.OutDir
		if outDir2 == "" {
			outDir2 = "."
		}
		return JITCompile(ast, JITOptions{
			OptLevel: opts.OptLevel,
			WorkDir:  filepath.Join(outDir2, ".esql_jit"),
			Debug:    opts.Debug,
		})
	default:
		fmt.Fprintf(os.Stderr, "english-sql: unknown target %q (valid: c, cpp, asm, cuda, opencl, rust, llvm, llvm-jit, wat)\n", target)
		return 1
	}
	if emitErr != nil {
		fmt.Fprintf(os.Stderr, FormatError("emit", emitErr.Error(), nil, opts.Mode))
		return -1
	}
	if opts.EmitOnly || opts.DryRun {
		fmt.Fprintf(os.Stderr, "english-sql: emitted %s\n", outSrc)
		return 0
	}

	// ---- 6. Compile ----------------------------------------------------------
	exeName := filepath.Join(outDir, "program")
	if runtime.GOOS == "windows" {
		exeName += ".exe"
	}

	// Fingerprint check: skip compilation when source + binary are unchanged.
	if opts.UseCache && srcPath != "" && CheckFingerprint(srcPath, exeName, target, opts.OptLevel) {
		fmt.Fprintf(os.Stderr, "english-sql: [fingerprint] binary up-to-date, skipping compilation\n")
	} else {
		var compileErr error
		switch target {
		case "c":
			extraFlags := []string{fmt.Sprintf("-O%d", opts.OptLevel)}
			if opts.Debug {
				extraFlags = append(extraFlags, "-DESQL_DEBUG=1")
			}
			if runtime.GOOS != "windows" {
				extraFlags = append(extraFlags, "-lpthread")
			}
			if runtime.GOOS == "linux" {
				extraFlags = append(extraFlags, "-lm")
			}
			compileErr = compileC(outSrc, exeName, extraFlags)
		case "cpp":
			compileErr = compileCPP(outSrc, exeName, opts.Debug, opts.OptLevel)
		case "asm":
			compileErr = compileASM(outSrc, exeName)
		case "cuda":
			compileErr = compileCUDA(outSrc, exeName, opts.Debug, opts.OptLevel)
		case "opencl":
			compileErr = compileOpenCL(outSrc, exeName)
		case "rust":
			compileErr = compileRust(outSrc, exeName, opts.OptLevel)
		case "llvm":
			compileErr = compileLLVM(outSrc, exeName, opts.OptLevel)
		case "wat":
			compileErr = compileWAT(outSrc, exeName)
		}
		if compileErr != nil {
			fmt.Fprint(os.Stderr, FormatError("compile", compileErr.Error(), nil, opts.Mode))
			return -1
		}
		// ---- Debug Server (DAP) ----------------------------------------------
		if opts.DebugSrv {
			port := opts.DebugPort
			if port == 0 {
				port = 4711
			}
			dapOpts := DefaultDebugServerOptions()
			dapOpts.Port = port
			go func() {
				if err := RunDebugServer(srcPath, outSrc, exeName, dapOpts); err != nil {
					fmt.Fprintf(os.Stderr, "debug-server: %v\n", err)
				}
			}()
			// Allow the DAP client a moment to connect before the binary starts.
			time.Sleep(200 * time.Millisecond)
		}
		// Save fingerprint after a successful compile.
		if opts.UseCache && srcPath != "" {
			if err := SaveFingerprint(srcPath, exeName, target, opts.OptLevel); err != nil {
				// Non-fatal: just warn.
				fmt.Fprintf(os.Stderr, "english-sql: [fingerprint] could not save: %v\n", err)
			}
		}
		// #7 – Remove intermediate source to avoid leaking generated code on disk.
		// Keep it only when --debug is set (for inspection) or in dry-run.
		if !opts.Debug && !opts.DryRun {
			_ = os.Remove(outSrc)
		}
	}

	// ---- 7. Execute ----------------------------------------------------------
	return runProgram(exeName)
}

// runWatch polls srcPath every second; re-runs the pipeline whenever the
// file's modification time changes.
func runWatch(srcPath string, opts RunOptions) int {
	watchOpts := opts
	watchOpts.Watch = false

	var lastMod time.Time
	fmt.Fprintf(os.Stderr, "[watch] monitoring %s – press Ctrl-C to stop\n", srcPath)
	for {
		info, err := os.Stat(srcPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[watch] stat error: %v\n", err)
		} else if info.ModTime() != lastMod {
			if !lastMod.IsZero() {
				fmt.Fprintf(os.Stderr, "[watch] change detected – rebuilding...\n")
			}
			lastMod = info.ModTime()
			runOnce(srcPath, watchOpts)
		}
		time.Sleep(1 * time.Second)
	}
}

// compileC invokes gcc (or clang) to compile a C11 source into exeName.
func compileC(outC, exeName string, extra []string) error {
	compiler := findExe("gcc", "cc", "clang")
	if compiler == "" {
		return fmt.Errorf("no C compiler found (tried: gcc, cc, clang)")
	}
	args := []string{"-O2", "-std=c11", "-Wall", "-Wextra", "-Wno-unused-parameter",
		outC, "-o", exeName}
	args = append(args, extra...)
	if runtime.GOOS != "windows" {
		args = append(args, "-lm")
	}
	return runCmd(compiler, args)
}

// compileCPP invokes g++ with C++17.
func compileCPP(outCPP, exeName string, debug bool, optLevel int) error {
	comp := findExe("g++", "c++", "clang++")
	if comp == "" {
		return fmt.Errorf("no C++ compiler found (tried: g++, c++, clang++)")
	}
	args := []string{fmt.Sprintf("-O%d", optLevel), "-std=c++17", "-Wall", "-Wno-unused-parameter",
		outCPP, "-o", exeName, "-lpthread"}
	if debug {
		args = append(args, "-DESQL_DEBUG=1")
	}
	if runtime.GOOS != "windows" {
		args = append(args, "-lm")
	}
	if runtime.GOOS == "windows" {
		args = append(args, "-lstdc++fs")
	}
	return runCmd(comp, args)
}

// compileASM assembles NASM source then links with gcc.
func compileASM(outASM, exeName string) error {
	nasm := findExe("nasm")
	if nasm == "" {
		return fmt.Errorf("nasm not found in PATH; install NASM to use --target asm")
	}

	// Choose output format.
	var fmtFlag string
	switch runtime.GOOS {
	case "windows":
		fmtFlag = "win64"
	case "darwin":
		fmtFlag = "macho64"
	default:
		fmtFlag = "elf64"
	}

	objFile := strings.TrimSuffix(outASM, ".asm") + ".o"
	if err := runCmd(nasm, []string{"-f", fmtFlag, "-o", objFile, outASM}); err != nil {
		return fmt.Errorf("nasm: %w", err)
	}

	linker := findExe("gcc", "cc", "clang")
	if linker == "" {
		return fmt.Errorf("no C linker found for ASM target (tried: gcc, cc, clang)")
	}
	linkArgs := []string{objFile, "-o", exeName}
	if runtime.GOOS != "windows" {
		linkArgs = append(linkArgs, "-lm")
	}
	return runCmd(linker, linkArgs)
}

// compileCUDA invokes nvcc.
func compileCUDA(outCU, exeName string, debug bool, optLevel int) error {
	nvcc := findExe("nvcc")
	if nvcc == "" {
		return fmt.Errorf("nvcc not found in PATH; install CUDA Toolkit to use --target cuda")
	}
	args := []string{fmt.Sprintf("-O%d", optLevel), "-std=c++14", outCU, "-o", exeName}
	if debug {
		args = append(args, "-DESQL_DEBUG=1")
	}
	if runtime.GOOS != "windows" {
		args = append(args, "-lm")
	}
	return runCmd(nvcc, args)
}

// compileOpenCL compiles an OpenCL host C file with gcc + -lOpenCL.
func compileOpenCL(outC, exeName string) error {
	comp := findExe("gcc", "cc", "clang")
	if comp == "" {
		return fmt.Errorf("no C compiler found for OpenCL target (tried: gcc, cc, clang)")
	}
	var clLib string
	switch runtime.GOOS {
	case "darwin":
		clLib = "-framework OpenCL"
	default:
		clLib = "-lOpenCL"
	}
	args := []string{"-O2", "-std=c11", outC, "-o", exeName}
	if runtime.GOOS != "windows" {
		args = append(args, "-lm")
	}
	args = append(args, clLib)
	return runCmd(comp, args)
}

// compileRust invokes rustc.
func compileRust(outRS, exeName string, optLevel int) error {
	rustc := findExe("rustc")
	if rustc == "" {
		return fmt.Errorf("rustc not found in PATH; install Rust to use --target rust")
	}
	level := []string{"0", "1", "2", "3"}
	ol := fmt.Sprintf("-C opt-level=%s", level[clampOpt(optLevel)])
	return runCmd(rustc, []string{ol, outRS, "-o", exeName})
}

// compileLLVM compiles LLVM IR via clang (+ opt when available).
func compileLLVM(outLL, exeName string, optLevel int) error {
	clang := findExe("clang", "clang-16", "clang-15", "clang-14", "clang-13")
	if clang == "" {
		return fmt.Errorf("clang not found; install LLVM/Clang to use --target llvm")
	}
	// Derive runtime C file path.
	rtC := strings.TrimSuffix(outLL, ".ll") + "_rt.c"
	args := []string{fmt.Sprintf("-O%d", optLevel), outLL, rtC, "-lm", "-o", exeName}
	if runtime.GOOS != "windows" {
		args = append(args, "-lpthread")
	}
	return runCmd(clang, args)
}

// compileWAT invokes wat2wasm (WABT) to produce a .wasm binary.
// If wat2wasm is not available a helpful error is returned.
func compileWAT(watFile, outExe string) error {
	wat2wasm, err := exec.LookPath("wat2wasm")
	if err != nil {
		return fmt.Errorf("wat2wasm not found in PATH; install WABT (https://github.com/WebAssembly/wabt) to compile --target wat")
	}
	// Output file: replace .exe suffix if present, use .wasm extension.
	wasm := strings.TrimSuffix(outExe, ".exe") + ".wasm"
	out, cerr := exec.Command(wat2wasm, watFile, "-o", wasm).CombinedOutput()
	if cerr != nil {
		return fmt.Errorf("wat2wasm: %v\n%s", cerr, out)
	}
	fmt.Fprintf(os.Stderr, "english-sql: compiled WAT → %s\n", wasm)
	return nil
}

func clampOpt(v int) int {
	if v < 0 {
		return 0
	}
	if v > 3 {
		return 3
	}
	return v
}

// sanitiseOutDir validates outDir to prevent path injection into compiler args.
// Rejects shell-special chars, path traversal, and sensitive system directories.
func sanitiseOutDir(dir string) error {
	const dangerous = "&;|<>\"'`$(){}"
	for _, r := range dir {
		if strings.ContainsRune(dangerous, r) {
			return fmt.Errorf("contains shell-unsafe character %q", string(r))
		}
	}
	clean := filepath.ToSlash(filepath.Clean(dir))
	if strings.Contains(clean, "/../") || strings.HasSuffix(clean, "/..") {
		return fmt.Errorf("path traversal (..) not allowed in output directory")
	}
	// Reject writes directly to known sensitive POSIX system directories.
	blocked := []string{"/etc", "/sys", "/proc", "/boot", "/bin", "/sbin", "/usr/bin", "/usr/sbin"}
	abs, err := filepath.Abs(dir)
	if err == nil {
		absSlash := filepath.ToSlash(abs)
		for _, b := range blocked {
			if absSlash == b || strings.HasPrefix(absSlash, b+"/") {
				return fmt.Errorf("output to system directory %q is not allowed", abs)
			}
		}
	}
	return nil
}

// findExe returns the first executable found in PATH from the candidates list.
func findExe(candidates ...string) string {
	for _, c := range candidates {
		if _, err := exec.LookPath(c); err == nil {
			return c
		}
	}
	return ""
}

// runCmd runs a command and returns a formatted error on failure.
func runCmd(prog string, args []string) error {
	cmd := exec.Command(prog, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s:\n%s", prog, strings.Join(args, " "), string(out))
	}
	return nil
}

// runProgram executes exeName in the current directory and streams its
// stdout/stderr to the parent process. Returns the process exit code.
func runProgram(exeName string) int {
	absExe, err := filepath.Abs(exeName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "english-sql: abs path error: %v\n", err)
		return -1
	}
	cmd := exec.Command(absExe)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "english-sql: run error: %v\n", err)
		return -1
	}
	return 0
}

// printAST pretty-prints an AST node tree for --ast debugging.
func printAST(n *Node, depth int) {
	if n == nil {
		return
	}
	indent := strings.Repeat("  ", depth)
	fmt.Printf("%s[%s] SVal=%q SVal2=%q NVal=%g Op=%q\n",
		indent, n.Kind, n.SVal, n.SVal2, n.NVal, n.Op)
	for _, child := range n.Children {
		printAST(child, depth+1)
	}
}

// -----------------------------------------------------------------------
// REPL
// -----------------------------------------------------------------------

// printExplain formats the optimizer and pattern-compile decisions as a
// human-readable table and writes them to stdout.
func printExplain(srcPath string, optLog, patLog []string) {
	total := len(optLog) + len(patLog)
	fmt.Printf("english-sql --explain: %s\n", srcPath)
	fmt.Printf("%-6s %-22s %s\n", "Pass", "Type", "Decision")
	fmt.Println(strings.Repeat("-", 72))
	if total == 0 {
		fmt.Println("  (no optimizations or transformations applied)")
	}
	for _, msg := range optLog {
		fmt.Printf("%-6s %-22s %s\n", "opt", "optimizer", msg)
	}
	for _, msg := range patLog {
		fmt.Printf("%-6s %-22s %s\n", "pat", "pattern-compile", msg)
	}
	fmt.Println(strings.Repeat("-", 72))
	fmt.Printf("%d decision(s) total\n", total)
}

// RunREPL starts an interactive read-eval-print loop. Each line entered
// by the user is wrapped in a mini-program, compiled, and executed.
// replKeywords is the sorted list of English-SQL keywords used for tab completion.
var replKeywords = []string{
	"all", "and", "append", "as", "by", "call", "compress", "copy",
	"count", "create", "debug", "define", "delete", "directory", "do",
	"each", "else", "end", "execute", "false", "fetch", "file", "for",
	"from", "group", "if", "import", "in", "into", "join", "list",
	"move", "not", "number", "off", "on", "or", "parallel", "prepare",
	"print", "repeat", "returns", "rows", "run", "set", "show", "sorted",
	"task", "text", "then", "times", "to", "top", "true", "when",
	"while", "with", "write",
}

// replComplete returns all keywords that start with the given prefix.
func replComplete(prefix string) []string {
	prefix = strings.ToLower(prefix)
	var out []string
	for _, kw := range replKeywords {
		if strings.HasPrefix(kw, prefix) {
			out = append(out, kw)
		}
	}
	return out
}

// RunREPL starts an interactive read-eval-print loop.
// When stdin is a terminal, the tab key (0x09) completes the current word
// against the keyword list. Lines are read byte-by-byte to enable this
// on any platform without external libraries.
// The actual implementation is in repl.go

// isStdinTerminal reports whether os.Stdin is connected to a real terminal.
func isStdinTerminal() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// -----------------------------------------------------------------------
// Main entry point
// -----------------------------------------------------------------------

// Main is the top-level entry point; called by cmd/main.go.
func Main(args []string) int {
	// Subcommands that bypass the normal flag/file pipeline
	if len(args) > 0 {
		switch args[0] {
		case "--pkg", "pkg":
			return RunPackageManager(args[1:])
		case "fmt", "format":
			return RunFmt(args[1:])
		case "test":
			return RunTests(args[1:])
		case "playground", "serve":
			return RunPlayground(args[1:])
		}
	}

	// Default to REPL if no arguments provided
	opts := RunOptions{OptLevel: 2}
	if len(args) == 0 {
		ApplyRC(LoadRC(), &opts)
		return RunREPL(opts.Mode, opts.OutDir)
	}

	// Parse flags.
	// Load .esqlrc defaults first; CLI flags set below will override them.
	ApplyRC(LoadRC(), &opts)
	var scripts []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--help", "-h":
			PrintUsage()
			return 0
		case "--dry-run", "-n":
			opts.DryRun = true
		case "--debug":
			opts.Debug = true
		case "--emit-only":
			opts.EmitOnly = true
		case "--ast":
			opts.PrintAST = true
		case "--check":
			opts.Check = true
		case "--no-warn":
			opts.NoWarn = true
		case "--explain":
			opts.Explain = true
		case "--watch", "-w":
			opts.Watch = true
		case "--out-dir":
			if i+1 < len(args) {
				i++
				opts.OutDir = args[i]
			} else {
				fmt.Fprintln(os.Stderr, "english-sql: --out-dir requires a directory argument")
				return 1
			}
		case "--target":
			if i+1 < len(args) {
				i++
				opts.Target = args[i]
			} else {
				fmt.Fprintln(os.Stderr, "english-sql: --target requires a value (c, cpp, asm, cuda, opencl, rust, llvm, llvm-jit, wat)")
				return 1
			}
		case "--opt-level", "-O":
			if i+1 < len(args) {
				i++
				level := 2
				fmt.Sscanf(args[i], "%d", &level)
				opts.OptLevel = clampOpt(level)
			} else {
				fmt.Fprintln(os.Stderr, "english-sql: --opt-level requires a numeric argument (0-3)")
				return 1
			}
		case "--use-cache":
			opts.UseCache = true
		case "--inline-asm":
			opts.InlineASM = true
		case "--strict":
			opts.Mode = ModeStrict
		case "--beginner":
			opts.Mode = ModeBeginner
		case "--advanced":
			opts.Mode = ModeAdvanced
		case "--deny-all":
			opts.DenyAll = true
		case "--hot":
			opts.Hot = true
		case "--hot-clear":
			opts.Hot = true
			opts.HotClear = true
		case "--bytecode":
			opts.Bytecode = true
		case "--vm-dump":
			opts.VMDump = true
		case "--profile-gen":
			opts.ProfileGen = true
		case "--debug-server":
			opts.DebugSrv = true
		case "--lsp":
			RunLSP()
			return 0
		default:
			if strings.HasPrefix(args[i], "--vm-run=") {
				opts.VMRun = strings.TrimPrefix(args[i], "--vm-run=")
			} else if strings.HasPrefix(args[i], "--profile-use=") {
				opts.ProfileUse = strings.TrimPrefix(args[i], "--profile-use=")
			} else if strings.HasPrefix(args[i], "--debug-port=") {
				if p, err := strconv.Atoi(strings.TrimPrefix(args[i], "--debug-port=")); err == nil {
					opts.DebugPort = p
				}
			} else if strings.HasPrefix(args[i], "-") {
				fmt.Fprintf(os.Stderr, "english-sql: unknown flag %q\n", args[i])
				PrintUsage()
				return 1
			} else {
				scripts = append(scripts, args[i])
			}
		}
	}

	if opts.VMRun != "" {
		if err := RunBytecodeFile(opts.VMRun, opts.VMDump); err != nil {
			fmt.Fprintf(os.Stderr, "vm: %v\n", err)
			return 1
		}
		return 0
	}

	if len(scripts) == 0 {
		return RunREPL(opts.Mode, opts.OutDir)
	}

	exitCode := 0
	for _, script := range scripts {
		code := RunPipelineOpts(script, opts)
		if code != 0 {
			exitCode = code
		}
	}
	return exitCode
}

// PrintUsage writes CLI help text to stdout.
func PrintUsage() {
	fmt.Print(`Usage: english-sql [flags] [script.esql ...]

  With no arguments, starts an interactive REPL.
  With one or more script files, runs each in order.

Flags:
  -h, --help             show this help text
  -n, --dry-run          show what actions would be taken without executing them
      --check            lex + parse + static analysis only; no codegen
      --no-warn          suppress unused-variable and other lint warnings
      --explain          print optimizer + pattern-compile decisions and exit
      --debug            inject debug trace statements into the generated code
      --emit-only        write source file but do not compile or run
      --ast              print the parsed AST and exit
  -w, --watch            re-run script whenever the source file changes
      --out-dir DIR      write source and program binary into DIR
      --target TARGET    output target (default: c)
      --opt-level N      optimisation level 0-3 (default: 2)
      --use-cache        cache parsed ASTs and compiled binaries to disk
      --inline-asm       inject SSE2 inline asm for hot arithmetic (cpp/rust)
      --lsp              start Language Server Protocol server on stdio
      --bytecode         also emit a .esqlbc bytecode file alongside the binary
      --vm-run PATH      execute a .esqlbc bytecode file with the built-in VM
      --vm-dump          disassemble .esqlbc bytecode and print opcodes; use
                         together with --vm-run
      --profile-gen      emit profiling counter headers into generated C source
      --profile-use PATH load a .esqlprof file and apply PGO hints to the AST
      --debug-server     after compilation, start a DAP debug server and wait
                         for a debugger client (e.g. VS Code) to connect
      --debug-port N     TCP port for the DAP server (default: 4711)

Compiler modes (pick one):
      --beginner         beginner mode: verbose friendly errors + syntax examples
                         + "did you mean?" suggestions for every mistake
      --advanced         advanced mode: terse output + per-stage timing +
                         optimizer statistics summary
      --strict           strict grammar: requires type hints on all variables,
                         return types on tasks, warns on tautological conditions
                         and overly complex task bodies

Targets:
  c           C11 source compiled with gcc / clang
  cpp         C++17 source compiled with g++ / clang++
  asm         x86-64 NASM Intel syntax; assembled with nasm, linked with gcc
  cuda        CUDA .cu source compiled with nvcc (requires CUDA Toolkit)
  opencl      OpenCL host C source compiled with gcc -lOpenCL
  rust        Rust 2021 source compiled with rustc
  llvm        LLVM IR (.ll) compiled with clang (+ opt pass when available)
  llvm-jit    LLVM IR compiled and executed via JIT pipeline (clang/gcc)
  wat         WebAssembly Text format (.wat) assembled with wat2wasm (WABT)

Examples:
  english-sql examples/file_ops.esql
  english-sql --beginner examples/first_script.esql
  english-sql --strict --check examples/production.esql
  english-sql --advanced --opt-level 3 examples/big_query.esql
  english-sql --dry-run examples/file_ops.esql
  english-sql --emit-only --out-dir /tmp examples/query_employees.esql
  english-sql --watch examples/game_demo.esql
  english-sql --target cpp --inline-asm examples/my_script.esql
  english-sql --target rust --opt-level 3 examples/my_script.esql
  english-sql --target llvm --opt-level 3 examples/my_script.esql
  english-sql --target llvm-jit examples/my_script.esql
  english-sql --target wat --emit-only examples/my_script.esql
  english-sql --use-cache examples/query_employees.esql
  english-sql --bytecode examples/my_script.esql
  english-sql --vm-run my_script.esqlbc
  english-sql --profile-gen --target c examples/my_script.esql
  english-sql --profile-use my_script.esqlprof examples/my_script.esql
  english-sql --debug-server --debug-port 4711 examples/my_script.esql
  english-sql pkg list
  english-sql pkg install my-module

Shebang:
  Add #!/usr/bin/env english-sql as the first line of any .esql file,
  chmod +x it, and run it directly on Unix: ./myscript.esql

Config file (.esqlrc):
  Place a .esqlrc file in the working directory or home directory to set
  default values. CLI flags always override it. Example:
    target=cpp
    opt-level=3
    use-cache=true
    inline-asm=false

Compiler modes detail:
  --beginner  Each error includes:
                • the source line where the problem occurred
                • a ^ caret pointing to the exact column
                • a plain-English explanation of the error
                • a "did you mean?" suggestion when possible
                • a correct usage example

  --advanced  Enables:
                • per-stage timing (lex / parse / optimize / emit / compile)
                • optimizer transformation summary
                • terse single-line errors (no examples)

  --strict    Extra rules enforced:
                • every 'set' must include an explicit type (as number|text|…)
                • import paths must end in ".esql"
                • tautological conditions produce a warning
                • tasks with > 30 statements produce a complexity warning
`)
}
