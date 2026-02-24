// playground_runner.go – `english-sql playground` / `english-sql serve`
//
// Starts a local HTTP server that compiles and runs .esql snippets sent by
// the browser.  The browser UI lives in playground/index.html.
//
// Usage:
//
//	english-sql playground            # listen on :8421, auto-open browser
//	english-sql playground --port 9000
//	english-sql playground --no-open  # don't open the browser automatically

package esql

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const playgroundDefaultPort = 8421

// RunPlayground is the entry point for `english-sql playground`.
func RunPlayground(args []string) int {
	port := playgroundDefaultPort
	autoOpen := true

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--port", "-p":
			if i+1 < len(args) {
				i++
				p, err := strconv.Atoi(args[i])
				if err != nil || p < 1 || p > 65535 {
					fmt.Fprintf(os.Stderr, "playground: invalid port %q\n", args[i])
					return 1
				}
				port = p
			}
		case "--no-open":
			autoOpen = false
		case "--help", "-h":
			fmt.Println("usage: english-sql playground [--port N] [--no-open]")
			return 0
		}
	}

	htmlPath := playgroundHTMLPath()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, htmlPath)
	})
	mux.HandleFunc("/run", playgroundHandleRun)
	mux.HandleFunc("/check", playgroundHandleCheck)
	mux.HandleFunc("/fmt", playgroundHandleFmt)

	addr := fmt.Sprintf(":%d", port)
	url := fmt.Sprintf("http://localhost%s", addr)
	fmt.Fprintf(os.Stderr, "English-SQL Playground → %s\n", url)
	fmt.Fprintf(os.Stderr, "Press Ctrl+C to stop.\n")

	if autoOpen {
		go func() {
			time.Sleep(300 * time.Millisecond)
			openBrowser(url)
		}()
	}

	if err := http.ListenAndServe(addr, playgroundCORS(mux)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// playgroundHTMLPath finds playground/index.html relative to the executable
// or current working directory.
func playgroundHTMLPath() string {
	// Candidates in order of preference
	exe, _ := os.Executable()
	exeDir := filepath.Dir(exe)
	candidates := []string{
		filepath.Join(exeDir, "playground", "index.html"),
		"playground/index.html",
		filepath.Join(exeDir, "index.html"),
		"index.html",
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	// Return the most likely path even if not found — http.ServeFile will 404
	return "playground/index.html"
}

// openBrowser opens a URL in the default browser.
func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

// playgroundCORS wraps a handler with permissive CORS headers.
func playgroundCORS(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// -----------------------------------------------------------------------
// Request / response types
// -----------------------------------------------------------------------

type pgRequest struct {
	Code   string `json:"code"`
	Mode   string `json:"mode"`
	Target string `json:"target"`
}

type pgResponse struct {
	Output string `json:"output"`
	Stderr string `json:"stderr"`
	Error  bool   `json:"error"`
	TimeMs int64  `json:"time_ms"`
}

func decodePlaygroundReq(r *http.Request) (pgRequest, error) {
	var req pgRequest
	if r.Method != http.MethodPost {
		return req, fmt.Errorf("POST only")
	}
	return req, json.NewDecoder(r.Body).Decode(&req)
}

func pgJSONError(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(pgResponse{Error: true, Stderr: msg}) //nolint:errcheck
}

// -----------------------------------------------------------------------
// Handlers
// -----------------------------------------------------------------------

func playgroundHandleRun(w http.ResponseWriter, r *http.Request) {
	req, err := decodePlaygroundReq(r)
	if err != nil {
		pgJSONError(w, err.Error())
		return
	}
	resp := pgRunSource(req, false)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp) //nolint:errcheck
}

func playgroundHandleCheck(w http.ResponseWriter, r *http.Request) {
	req, err := decodePlaygroundReq(r)
	if err != nil {
		pgJSONError(w, err.Error())
		return
	}
	resp := pgRunSource(req, true)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp) //nolint:errcheck
}

func playgroundHandleFmt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req pgRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		pgJSONError(w, err.Error())
		return
	}

	// Use in-process formatter — no subprocess needed.
	formatted, err := FormatSource(req.Code)
	resp := pgResponse{}
	if err != nil {
		resp.Error = true
		resp.Stderr = err.Error()
	} else {
		resp.Output = formatted
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp) //nolint:errcheck
}

// -----------------------------------------------------------------------
// Compile + run
// -----------------------------------------------------------------------

// pgRunSource compiles and optionally runs an .esql snippet in a temp dir.
func pgRunSource(req pgRequest, checkOnly bool) pgResponse {
	tmpDir, err := os.MkdirTemp("", "esql_pg_*")
	if err != nil {
		return pgResponse{Error: true, Stderr: "cannot create temp dir: " + err.Error()}
	}
	defer os.RemoveAll(tmpDir)

	srcPath := filepath.Join(tmpDir, "play.esql")
	if err := os.WriteFile(srcPath, []byte(req.Code), 0644); err != nil {
		return pgResponse{Error: true, Stderr: "cannot write source: " + err.Error()}
	}

	// Build the RunOptions and invoke in-process compiler + runner.
	// We compile to C and run via gcc/cc to give real execution.
	opts := RunOptions{
		Mode:     ModeDefault,
		OptLevel: 2,
		OutDir:   tmpDir,
		Target:   "c",
	}
	switch strings.ToLower(req.Mode) {
	case "beginner":
		opts.Mode = ModeBeginner
	case "strict":
		opts.Mode = ModeStrict
	case "advanced":
		opts.Mode = ModeAdvanced
	}
	switch strings.ToLower(req.Target) {
	case "cpp", "c++":
		opts.Target = "cpp"
	case "rust":
		opts.Target = "rust"
	}

	start := time.Now()

	if checkOnly {
		// Parse + type-check only, no compilation
		src, rerr := os.ReadFile(srcPath)
		if rerr != nil {
			return pgResponse{Error: true, Stderr: rerr.Error()}
		}
		tokens, lerr := TokenizeSource(string(src))
		if lerr != nil {
			return pgResponse{Error: true, Stderr: lerr.Error(), TimeMs: time.Since(start).Milliseconds()}
		}
		p := NewParser(tokens)
		_, parseErrs := p.ParseAll()
		if len(parseErrs) == 0 {
			return pgResponse{Output: "No issues found.", TimeMs: time.Since(start).Milliseconds()}
		}
		var sb strings.Builder
		for _, perr := range parseErrs {
			sb.WriteString(perr.Error())
			sb.WriteByte('\n')
		}
		return pgResponse{Error: true, Stderr: sb.String(), TimeMs: time.Since(start).Milliseconds()}
	}

	// Full compile + run using the in-process pipeline.
	// Capture stdout/stderr via pipe by redirecting os.Stdout/os.Stderr would
	// be too invasive, so we invoke the compiler as a subprocess (the current
	// binary with a tmp file argument).
	exe, exeErr := os.Executable()
	if exeErr != nil {
		exe = "english-sql"
	}

	args := pgBuildArgs(req, srcPath, tmpDir, opts)
	cmd := exec.Command(exe, args...)
	cmd.Dir = tmpDir

	var outBuf, errBuf strings.Builder
	cmd.Stdout = &pgLimitWriter{w: &outBuf, limit: 65536}
	cmd.Stderr = &pgLimitWriter{w: &errBuf, limit: 65536}

	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()

	var cmdErr error
	select {
	case cmdErr = <-done:
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		return pgResponse{
			Error:  true,
			Stderr: "execution timed out (15s limit)",
			TimeMs: time.Since(start).Milliseconds(),
		}
	}

	return pgResponse{
		Output: outBuf.String(),
		Stderr: errBuf.String(),
		Error:  cmdErr != nil,
		TimeMs: time.Since(start).Milliseconds(),
	}
}

func pgBuildArgs(_ pgRequest, srcPath, outDir string, opts RunOptions) []string {
	args := []string{}
	switch opts.Mode {
	case ModeBeginner:
		args = append(args, "--beginner")
	case ModeStrict:
		args = append(args, "--strict")
	case ModeAdvanced:
		args = append(args, "--advanced")
	}
	args = append(args, "--out-dir", outDir)
	if opts.Target != "" && opts.Target != "c" {
		args = append(args, "--target", opts.Target)
	}
	args = append(args, srcPath)
	return args
}

// pgLimitWriter caps writes at limit bytes to prevent abuse.
type pgLimitWriter struct {
	w     *strings.Builder
	limit int
}

func (l *pgLimitWriter) Write(p []byte) (int, error) {
	rem := l.limit - l.w.Len()
	if rem <= 0 {
		return len(p), nil
	}
	if len(p) > rem {
		p = p[:rem]
	}
	return l.w.Write(p)
}
