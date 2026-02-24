// Playground server for English-SQL
// Usage: go run playground/server.go
//
//	Then open http://localhost:8421 in your browser.
//
// The server compiles and runs .esql code sent by the browser.
// Results (stdout + stderr) are returned as JSON.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const defaultPort = "8421"

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = defaultPort
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", serveIndex)
	mux.HandleFunc("/run", handleRun)
	mux.HandleFunc("/check", handleCheck)
	mux.HandleFunc("/fmt", handleFmt)

	addr := ":" + port
	fmt.Fprintf(os.Stderr, "English-SQL Playground listening on http://localhost%s\n", addr)
	if err := http.ListenAndServe(addr, withCORS(mux)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// withCORS wraps a handler with permissive CORS headers for development.
func withCORS(h http.Handler) http.Handler {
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

// serveIndex serves the playground HTML from playground/index.html.
func serveIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, indexHTMLPath())
}

// PlaygroundRequest is the JSON body for /run and /check.
type PlaygroundRequest struct {
	Code   string `json:"code"`
	Mode   string `json:"mode"`   // "default", "beginner", "strict"
	Target string `json:"target"` // "c", "cpp", "rust", etc.
}

// PlaygroundResponse is the JSON response from /run, /check, and /fmt.
type PlaygroundResponse struct {
	Output string `json:"output"`
	Stderr string `json:"stderr"`
	Error  bool   `json:"error"`
	TimeMs int64  `json:"time_ms"`
}

func handleRun(w http.ResponseWriter, r *http.Request) {
	req, err := decodeRequest(r)
	if err != nil {
		jsonError(w, "bad request: "+err.Error())
		return
	}
	result := runESQL(req, false)
	json.NewEncoder(w).Encode(result)
}

func handleCheck(w http.ResponseWriter, r *http.Request) {
	req, err := decodeRequest(r)
	if err != nil {
		jsonError(w, "bad request: "+err.Error())
		return
	}
	result := runESQL(req, true)
	json.NewEncoder(w).Encode(result)
}

func handleFmt(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req PlaygroundRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, err.Error())
		return
	}
	exe := esqlExe()
	cmd := exec.Command(exe, "fmt", "--stdin")
	cmd.Stdin = strings.NewReader(req.Code)
	out, cmdErr := cmd.Output()
	resp := PlaygroundResponse{}
	if cmdErr != nil {
		resp.Error = true
		resp.Stderr = cmdErr.Error()
	} else {
		resp.Output = string(out)
	}
	json.NewEncoder(w).Encode(resp)
}

func decodeRequest(r *http.Request) (PlaygroundRequest, error) {
	var req PlaygroundRequest
	if r.Method != http.MethodPost {
		return req, fmt.Errorf("POST only")
	}
	err := json.NewDecoder(r.Body).Decode(&req)
	return req, err
}

func runESQL(req PlaygroundRequest, checkOnly bool) PlaygroundResponse {
	// Write code to a temp file
	tmpDir, err := os.MkdirTemp("", "esql_playground_*")
	if err != nil {
		return PlaygroundResponse{Error: true, Stderr: "cannot create temp dir: " + err.Error()}
	}
	defer os.RemoveAll(tmpDir)

	srcPath := filepath.Join(tmpDir, "playground.esql")
	if err := os.WriteFile(srcPath, []byte(req.Code), 0644); err != nil {
		return PlaygroundResponse{Error: true, Stderr: "cannot write source: " + err.Error()}
	}

	exe := esqlExe()
	args := []string{}
	if req.Mode != "" && req.Mode != "default" {
		args = append(args, "--"+req.Mode)
	}
	if checkOnly {
		args = append(args, "--check")
	} else {
		args = append(args, "--out-dir", tmpDir)
		if req.Target != "" && req.Target != "c" {
			args = append(args, "--target", req.Target)
		}
	}
	args = append(args, srcPath)

	start := time.Now()
	cmd := exec.Command(exe, args...)
	cmd.Dir = tmpDir
	// Cap output to 64 KB to prevent abuse
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &limitedWriter{w: &outBuf, limit: 65536}
	cmd.Stderr = &limitedWriter{w: &errBuf, limit: 65536}

	// Hard timeout: 10 seconds
	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()

	var cmdErr error
	select {
	case cmdErr = <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		return PlaygroundResponse{
			Error:  true,
			Stderr: "execution timed out (10s limit)",
			TimeMs: time.Since(start).Milliseconds(),
		}
	}

	resp := PlaygroundResponse{
		Output: outBuf.String(),
		Stderr: errBuf.String(),
		TimeMs: time.Since(start).Milliseconds(),
		Error:  cmdErr != nil,
	}
	return resp
}

// esqlExe returns the path to the english-sql executable.
// Prefers a local ./english-sql (or .exe on Windows) before PATH.
func esqlExe() string {
	local := "english-sql"
	if runtime.GOOS == "windows" {
		local += ".exe"
	}
	if _, err := os.Stat(local); err == nil {
		abs, _ := filepath.Abs(local)
		return abs
	}
	// Try ../ (running from playground/)
	parent := filepath.Join("..", local)
	if _, err := os.Stat(parent); err == nil {
		abs, _ := filepath.Abs(parent)
		return abs
	}
	return "english-sql"
}

func indexHTMLPath() string {
	// When run as `go run playground/server.go` the CWD is the project root.
	// The HTML file lives next to the server.go in playground/.
	candidates := []string{
		"playground/index.html",
		"index.html",
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "playground/index.html"
}

func jsonError(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(PlaygroundResponse{Error: true, Stderr: msg})
}

// limitedWriter caps writes at limit bytes.
type limitedWriter struct {
	w     *strings.Builder
	limit int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	remaining := l.limit - l.w.Len()
	if remaining <= 0 {
		return len(p), nil
	}
	if len(p) > remaining {
		p = p[:remaining]
	}
	return l.w.Write(p)
}
