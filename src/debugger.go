// Package esql – debugger.go
// Debugger Integration: a Debug Adapter Protocol (DAP) server that bridges
// VS Code (or any DAP client) to the running English-SQL program.
//
// Architecture:
//
//	english-sql --debug-server [--debug-port PORT] <file.esql>
//	│
//	├─ Compiles file.esql to C with debug annotations (#line directives)
//	├─ Starts the DAP server on localhost:PORT (default 4711)
//	└─ Launches gdb/lldb as the real debugger backend
//
// DAP messages implemented:
//
//	initialize, launch, setBreakpoints, configurationDone
//	threads, stackTrace, scopes, variables
//	continue, next (step-over), stepIn, stepOut, pause, disconnect
//	output (reverse: sent to client for console output)
//
// Source mapping: every English-SQL line maps to one or more C lines via
// #line directives.  We store a LineMap that translates DAP breakpoints
// from .esql line numbers to C line numbers.
package esql

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// -----------------------------------------------------------------------
// DAP protocol types (minimal subset)
// -----------------------------------------------------------------------

// dapMessage is the outer envelope for every DAP message.
type dapMessage struct {
	Seq  int    `json:"seq"`
	Type string `json:"type"` // "request" | "response" | "event"
}

// dapRequest is an incoming request from the client.
type dapRequest struct {
	dapMessage
	Command   string          `json:"command"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// dapResponse is an outgoing reply to a request.
type dapResponse struct {
	dapMessage
	RequestSeq int         `json:"request_seq"`
	Success    bool        `json:"success"`
	Command    string      `json:"command"`
	Message    string      `json:"message,omitempty"`
	Body       interface{} `json:"body,omitempty"`
}

// dapEvent is an outgoing notification.
type dapEvent struct {
	dapMessage
	Event string      `json:"event"`
	Body  interface{} `json:"body,omitempty"`
}

// -----------------------------------------------------------------------
// Line map: English-SQL source line → generated C line
// -----------------------------------------------------------------------

// LineMap translates source line numbers between .esql and the generated C.
type LineMap struct {
	// EsqlToC maps 1-based .esql line number to the corresponding C line.
	EsqlToC map[int]int
	// CToEsql maps C line number back to .esql.
	CToEsql map[int]int
}

// NewLineMap builds a LineMap by scanning a generated C file for
// `#line N "*.esql"` directives emitted by the code generator.
func NewLineMap(cPath string) (*LineMap, error) {
	data, err := os.ReadFile(cPath)
	if err != nil {
		return nil, fmt.Errorf("line map: read %q: %w", cPath, err)
	}
	lm := &LineMap{
		EsqlToC: make(map[int]int),
		CToEsql: make(map[int]int),
	}
	cLine := 0
	for _, rawLine := range strings.Split(string(data), "\n") {
		cLine++
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "#line ") {
			// Format: #line N "file.esql"
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				if esqlLine, err2 := strconv.Atoi(parts[1]); err2 == nil && esqlLine > 0 {
					lm.EsqlToC[esqlLine] = cLine + 1
					lm.CToEsql[cLine+1] = esqlLine
				}
			}
		}
	}
	return lm, nil
}

// -----------------------------------------------------------------------
// Debug server
// -----------------------------------------------------------------------

// DebugServerOptions configures the debug server.
type DebugServerOptions struct {
	Port       int    // TCP port (default 4711)
	Backend    string // "gdb" or "lldb" (auto-detected)
	LaunchArgs []string
}

// DefaultDebugServerOptions returns sensible defaults.
func DefaultDebugServerOptions() DebugServerOptions {
	return DebugServerOptions{Port: 4711, Backend: "gdb"}
}

// DebugServer is the DAP server state.
type DebugServer struct {
	opts        DebugServerOptions
	lineMap     *LineMap
	srcPath     string
	cPath       string
	exePath     string
	seq         int32 // atomic counter for outgoing message sequence numbers
	mu          sync.Mutex
	conn        net.Conn
	writer      *bufio.Writer
	gdbProc     *exec.Cmd
	gdbIn       io.WriteCloser
	gdbOut      *bufio.Reader
	breakpoints map[int]int // esql line → gdb breakpoint number
	launched    bool
}

// NewDebugServer creates a server for the given source / binary pair.
func NewDebugServer(srcPath, cPath, exePath string, opts DebugServerOptions) *DebugServer {
	return &DebugServer{
		opts:        opts,
		srcPath:     srcPath,
		cPath:       cPath,
		exePath:     exePath,
		breakpoints: make(map[int]int),
	}
}

func (s *DebugServer) nextSeq() int {
	return int(atomic.AddInt32(&s.seq, 1))
}

// Listen starts the DAP TCP listener and accepts one client connection.
func (s *DebugServer) Listen() error {
	addr := fmt.Sprintf("127.0.0.1:%d", s.opts.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("debug server: listen %s: %w", addr, err)
	}
	fmt.Fprintf(os.Stderr, "[debug] DAP server listening on %s\n", addr)
	conn, err := ln.Accept()
	if err != nil {
		return fmt.Errorf("debug server: accept: %w", err)
	}
	_ = ln.Close()
	s.conn = conn
	s.writer = bufio.NewWriter(conn)
	return s.serve(conn)
}

// serve reads DAP messages from the client and dispatches them.
func (s *DebugServer) serve(conn net.Conn) error {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for {
		msg, err := readDAPMessage(reader)
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		var req dapRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			continue
		}
		s.dispatch(&req)
	}
}

// dispatch handles one DAP request.
func (s *DebugServer) dispatch(req *dapRequest) {
	switch req.Command {
	case "initialize":
		s.sendResponse(req, true, "", map[string]interface{}{
			"supportsConfigurationDoneRequest": true,
			"supportsFunctionBreakpoints":      false,
			"supportsEvaluateForHovers":        true,
		})
		s.sendEvent("initialized", nil)

	case "launch":
		s.handleLaunch(req)

	case "setBreakpoints":
		s.handleSetBreakpoints(req)

	case "configurationDone":
		s.sendResponse(req, true, "", nil)
		if s.launched {
			s.gdbContinue()
		}

	case "threads":
		s.sendResponse(req, true, "", map[string]interface{}{
			"threads": []map[string]interface{}{{"id": 1, "name": "main"}},
		})

	case "stackTrace":
		s.handleStackTrace(req)

	case "scopes":
		s.sendResponse(req, true, "", map[string]interface{}{
			"scopes": []map[string]interface{}{
				{"name": "Locals", "variablesReference": 1, "expensive": false},
			},
		})

	case "variables":
		s.handleVariables(req)

	case "continue":
		s.sendResponse(req, true, "", map[string]interface{}{"allThreadsContinued": true})
		s.gdbCommand("continue")

	case "next":
		s.sendResponse(req, true, "", nil)
		s.gdbCommand("next")

	case "stepIn":
		s.sendResponse(req, true, "", nil)
		s.gdbCommand("step")

	case "stepOut":
		s.sendResponse(req, true, "", nil)
		s.gdbCommand("finish")

	case "pause":
		s.sendResponse(req, true, "", nil)
		s.gdbCommand("interrupt")

	case "evaluate":
		s.handleEvaluate(req)

	case "disconnect", "terminate":
		s.sendResponse(req, true, "", nil)
		if s.gdbProc != nil {
			_ = s.gdbIn.Close()
			_ = s.gdbProc.Wait()
		}
		_ = s.conn.Close()

	default:
		s.sendResponse(req, false, fmt.Sprintf("unknown command %q", req.Command), nil)
	}
}

// handleLaunch compiles (if needed) and launches the program under gdb.
func (s *DebugServer) handleLaunch(req *dapRequest) {
	// Load the line map from the generated C file.
	if s.cPath != "" {
		lm, err := NewLineMap(s.cPath)
		if err != nil {
			s.sendEvent("output", map[string]interface{}{
				"category": "stderr",
				"output":   fmt.Sprintf("warning: line map: %v\n", err),
			})
		} else {
			s.lineMap = lm
		}
	}

	// Start gdb / lldb
	backend := s.opts.Backend
	if backend == "" {
		backend = detectDebugBackend()
	}

	var gdbArgs []string
	switch backend {
	case "lldb":
		gdbArgs = []string{"--batch", s.exePath}
	default: // gdb
		gdbArgs = []string{"--interpreter=mi", "--quiet", s.exePath}
	}
	gdbArgs = append(gdbArgs, s.opts.LaunchArgs...)

	cmd := exec.Command(backend, gdbArgs...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		s.sendResponse(req, false, fmt.Sprintf("launch: stdin pipe: %v", err), nil)
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		s.sendResponse(req, false, fmt.Sprintf("launch: stdout pipe: %v", err), nil)
		return
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		s.sendResponse(req, false, fmt.Sprintf("launch: start %s: %v", backend, err), nil)
		return
	}
	s.gdbProc = cmd
	s.gdbIn = stdin
	s.gdbOut = bufio.NewReader(stdout)
	s.launched = true

	// Start goroutine to forward gdb output → DAP output events.
	go s.forwardGDBOutput()

	s.sendResponse(req, true, "", nil)
	s.sendEvent("output", map[string]interface{}{
		"category": "console",
		"output":   fmt.Sprintf("[debug] started %s for %s\n", backend, s.exePath),
	})
}

// handleSetBreakpoints translates English-SQL line numbers to C lines and
// sets breakpoints in gdb/lldb.
func (s *DebugServer) handleSetBreakpoints(req *dapRequest) {
	var args struct {
		Source struct {
			Path string `json:"path"`
		} `json:"source"`
		Breakpoints []struct {
			Line int `json:"line"`
		} `json:"breakpoints"`
	}
	if err := json.Unmarshal(req.Arguments, &args); err != nil {
		s.sendResponse(req, false, err.Error(), nil)
		return
	}

	// Clear existing breakpoints.
	if s.launched {
		for _, bpNum := range s.breakpoints {
			s.gdbCommand(fmt.Sprintf("delete breakpoint %d", bpNum))
		}
	}
	s.breakpoints = make(map[int]int)

	respBPs := make([]map[string]interface{}, 0, len(args.Breakpoints))
	for i, bp := range args.Breakpoints {
		esqlLine := bp.Line
		cLine := esqlLine
		if s.lineMap != nil {
			if mapped, ok := s.lineMap.EsqlToC[esqlLine]; ok {
				cLine = mapped
			}
		}
		verified := false
		if s.launched && s.cPath != "" {
			cmd := fmt.Sprintf("break %s:%d", s.cPath, cLine)
			s.gdbCommand(cmd)
			s.breakpoints[esqlLine] = i + 1
			verified = true
		}
		respBPs = append(respBPs, map[string]interface{}{
			"verified": verified,
			"line":     esqlLine,
		})
	}
	s.sendResponse(req, true, "", map[string]interface{}{"breakpoints": respBPs})
}

// handleStackTrace returns a simplified stack trace.
func (s *DebugServer) handleStackTrace(req *dapRequest) {
	// Ask gdb for the current frame.
	output := s.gdbQuery("frame")
	frames := []map[string]interface{}{
		{
			"id":     0,
			"name":   "main",
			"source": map[string]interface{}{"path": s.srcPath},
			"line":   1,
			"column": 0,
			"hint":   output,
		},
	}
	s.sendResponse(req, true, "", map[string]interface{}{
		"stackFrames": frames,
		"totalFrames": len(frames),
	})
}

// handleVariables returns local variables via gdb `info locals`.
func (s *DebugServer) handleVariables(req *dapRequest) {
	output := s.gdbQuery("info locals")
	vars := []map[string]interface{}{}
	for _, line := range strings.Split(output, "\n") {
		if idx := strings.Index(line, " = "); idx > 0 {
			name := strings.TrimSpace(line[:idx])
			value := strings.TrimSpace(line[idx+3:])
			vars = append(vars, map[string]interface{}{
				"name":               name,
				"value":              value,
				"variablesReference": 0,
				"type":               "auto",
			})
		}
	}
	s.sendResponse(req, true, "", map[string]interface{}{"variables": vars})
}

// handleEvaluate evaluates an expression via gdb `print`.
func (s *DebugServer) handleEvaluate(req *dapRequest) {
	var args struct {
		Expression string `json:"expression"`
		Context    string `json:"context"`
	}
	if err := json.Unmarshal(req.Arguments, &args); err != nil {
		s.sendResponse(req, false, err.Error(), nil)
		return
	}
	result := s.gdbQuery(fmt.Sprintf("print %s", args.Expression))
	s.sendResponse(req, true, "", map[string]interface{}{
		"result":             result,
		"variablesReference": 0,
	})
}

// -----------------------------------------------------------------------
// gdb/lldb helpers
// -----------------------------------------------------------------------

func (s *DebugServer) gdbCommand(cmd string) {
	if s.gdbIn == nil {
		return
	}
	_, _ = fmt.Fprintf(s.gdbIn, "%s\n", cmd)
}

func (s *DebugServer) gdbQuery(cmd string) string {
	if s.gdbIn == nil || s.gdbOut == nil {
		return ""
	}
	_, _ = fmt.Fprintf(s.gdbIn, "%s\n", cmd)
	// Read one line of output (simplified).
	line, _ := s.gdbOut.ReadString('\n')
	return strings.TrimSpace(line)
}

func (s *DebugServer) gdbContinue() {
	s.gdbCommand("run")
}

// forwardGDBOutput reads gdb MI output and emits DAP output events.
func (s *DebugServer) forwardGDBOutput() {
	if s.gdbOut == nil {
		return
	}
	for {
		line, err := s.gdbOut.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Detect stop events from GDB MI output.
		if strings.HasPrefix(line, "*stopped") {
			s.sendEvent("stopped", map[string]interface{}{
				"reason":            "breakpoint",
				"threadId":          1,
				"allThreadsStopped": true,
			})
		} else {
			s.sendEvent("output", map[string]interface{}{
				"category": "stdout",
				"output":   line + "\n",
			})
		}
	}
}

// -----------------------------------------------------------------------
// DAP message framing (Content-Length header + JSON body)
// -----------------------------------------------------------------------

// readDAPMessage reads one Content-Length framed message from reader.
func readDAPMessage(reader *bufio.Reader) ([]byte, error) {
	contentLen := -1
	for {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		header = strings.TrimSpace(header)
		if header == "" {
			break
		}
		if strings.HasPrefix(header, "Content-Length: ") {
			n, err := strconv.Atoi(strings.TrimPrefix(header, "Content-Length: "))
			if err == nil {
				contentLen = n
			}
		}
	}
	if contentLen < 0 {
		return nil, fmt.Errorf("DAP: no Content-Length header")
	}
	body := make([]byte, contentLen)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, err
	}
	return body, nil
}

func (s *DebugServer) sendJSON(v interface{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(s.writer, "Content-Length: %d\r\n\r\n", len(body))
	_, _ = s.writer.Write(body)
	_ = s.writer.Flush()
}

func (s *DebugServer) sendResponse(req *dapRequest, success bool, msg string, body interface{}) {
	s.sendJSON(dapResponse{
		dapMessage: dapMessage{Seq: s.nextSeq(), Type: "response"},
		RequestSeq: req.Seq,
		Success:    success,
		Command:    req.Command,
		Message:    msg,
		Body:       body,
	})
}

func (s *DebugServer) sendEvent(event string, body interface{}) {
	s.sendJSON(dapEvent{
		dapMessage: dapMessage{Seq: s.nextSeq(), Type: "event"},
		Event:      event,
		Body:       body,
	})
}

// -----------------------------------------------------------------------
// Backend auto-detection
// -----------------------------------------------------------------------

func detectDebugBackend() string {
	for _, name := range []string{"gdb", "lldb"} {
		if path, err := exec.LookPath(name); err == nil && path != "" {
			return name
		}
	}
	return "gdb" // default — will fail gracefully if not found
}

// -----------------------------------------------------------------------
// CLI entrypoint
// -----------------------------------------------------------------------

// RunDebugServer starts the DAP debug server for the given compiled binary.
// srcPath is the .esql source, cPath is the generated .c file,
// exePath is the compiled executable.
func RunDebugServer(srcPath, cPath, exePath string, opts DebugServerOptions) error {
	srv := NewDebugServer(srcPath, cPath, exePath, opts)
	return srv.Listen()
}
