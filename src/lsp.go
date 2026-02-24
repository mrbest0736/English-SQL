// Package esql – lsp.go
// Language Server Protocol (LSP) server for English-SQL.
//
// Implements the JSON-RPC 2.0 / LSP 3.17 subset needed for a useful IDE
// integration:
//   - initialize / initialized / shutdown / exit lifecycle
//   - textDocument/didOpen, didChange, didClose  ← document sync
//   - textDocument/completion                    ← keyword + symbol completion
//   - textDocument/hover                         ← type/docs on hover
//   - textDocument/definition                    ← jump to task / variable
//   - textDocument/publishDiagnostics            ← push errors on every change
//
// Start with: english-sql --lsp  (communicates over stdin/stdout)
//
// No external dependencies – only the Go standard library.
package esql

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// -----------------------------------------------------------------------
// JSON-RPC 2.0 framing
// -----------------------------------------------------------------------

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  interface{}     `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcNotification struct {
	JSONRPC string      `json:"jsonrpc"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// -----------------------------------------------------------------------
// LSP types (minimal subset)
// -----------------------------------------------------------------------

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

type location struct {
	URI   string   `json:"uri"`
	Range lspRange `json:"range"`
}

type diagnostic struct {
	Range    lspRange `json:"range"`
	Severity int      `json:"severity"` // 1=Error 2=Warning 3=Info 4=Hint
	Message  string   `json:"message"`
	Source   string   `json:"source"`
}

type completionItem struct {
	Label         string `json:"label"`
	Kind          int    `json:"kind"` // 1=Text 14=Keyword 3=Function 6=Variable
	Detail        string `json:"detail,omitempty"`
	Documentation string `json:"documentation,omitempty"`
	InsertText    string `json:"insertText,omitempty"`
}

type hoverResult struct {
	Contents markedString `json:"contents"`
	Range    *lspRange    `json:"range,omitempty"`
}

type markedString struct {
	Language string `json:"language"`
	Value    string `json:"value"`
}

// -----------------------------------------------------------------------
// LSP server state
// -----------------------------------------------------------------------

// LSPServer holds session state for the language server.
type LSPServer struct {
	docs     map[string]string   // uri → source text
	taskDefs map[string]location // task name → definition location
	varDefs  map[string]location // variable name → definition location
	writer   *bufio.Writer
	shutdown bool
}

// NewLSPServer creates a fresh server.
func NewLSPServer() *LSPServer {
	return &LSPServer{
		docs:     make(map[string]string),
		taskDefs: make(map[string]location),
		varDefs:  make(map[string]location),
		writer:   bufio.NewWriter(os.Stdout),
	}
}

// -----------------------------------------------------------------------
// Entry point
// -----------------------------------------------------------------------

// RunLSP starts the language server, reading from stdin and writing to
// stdout using the LSP stdio transport.
func RunLSP() {
	srv := NewLSPServer()
	srv.serve(os.Stdin)
}

// serve is the main read-decode-dispatch loop.
func (s *LSPServer) serve(r io.Reader) {
	reader := bufio.NewReader(r)
	for {
		msg, err := readLSPMessage(reader)
		if err != nil {
			if err != io.EOF {
				fmt.Fprintf(os.Stderr, "lsp: read error: %v\n", err)
			}
			return
		}
		s.dispatch(msg)
		if s.shutdown {
			return
		}
	}
}

// readLSPMessage reads one LSP frame: headers + body.
func readLSPMessage(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if strings.HasPrefix(line, "Content-Length:") {
			v := strings.TrimSpace(line[len("Content-Length:"):])
			contentLength, _ = strconv.Atoi(v)
		}
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("missing Content-Length header")
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return body, nil
}

// writeLSPMessage frames and writes one LSP message to stdout.
func (s *LSPServer) writeLSPMessage(v interface{}) {
	body, err := json.Marshal(v)
	if err != nil {
		return
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	s.writer.WriteString(header)
	s.writer.Write(body)
	s.writer.Flush()
}

// sendResponse sends an RPC response with the given ID.
func (s *LSPServer) sendResponse(id json.RawMessage, result interface{}) {
	s.writeLSPMessage(rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	})
}

// sendError sends an RPC error response.
func (s *LSPServer) sendError(id json.RawMessage, code int, msg string) {
	s.writeLSPMessage(rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: msg},
	})
}

// sendNotification sends an unsolicited notification to the client.
func (s *LSPServer) sendNotification(method string, params interface{}) {
	s.writeLSPMessage(rpcNotification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
}

// -----------------------------------------------------------------------
// Dispatch
// -----------------------------------------------------------------------

func (s *LSPServer) dispatch(raw []byte) {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return
	}

	switch req.Method {
	case "initialize":
		s.handleInitialize(req)
	case "initialized":
		// no-op notification
	case "shutdown":
		s.shutdown = true
		s.sendResponse(req.ID, nil)
	case "exit":
		os.Exit(0)
	case "textDocument/didOpen":
		s.handleDidOpen(req)
	case "textDocument/didChange":
		s.handleDidChange(req)
	case "textDocument/didClose":
		s.handleDidClose(req)
	case "textDocument/completion":
		s.handleCompletion(req)
	case "textDocument/hover":
		s.handleHover(req)
	case "textDocument/definition":
		s.handleDefinition(req)
	default:
		if req.ID != nil {
			s.sendError(req.ID, -32601, "method not found: "+req.Method)
		}
	}
}

// -----------------------------------------------------------------------
// Lifecycle
// -----------------------------------------------------------------------

func (s *LSPServer) handleInitialize(req rpcRequest) {
	result := map[string]interface{}{
		"capabilities": map[string]interface{}{
			"textDocumentSync": map[string]interface{}{
				"openClose": true,
				"change":    1, // 1 = full content sync
			},
			"completionProvider": map[string]interface{}{
				"triggerCharacters": []string{" ", "\""},
				"resolveProvider":   false,
			},
			"hoverProvider":      true,
			"definitionProvider": true,
		},
		"serverInfo": map[string]interface{}{
			"name":    "english-sql-lsp",
			"version": "1.0.0",
		},
	}
	s.sendResponse(req.ID, result)
}

// -----------------------------------------------------------------------
// Document sync
// -----------------------------------------------------------------------

type didOpenParams struct {
	TextDocument struct {
		URI  string `json:"uri"`
		Text string `json:"text"`
	} `json:"textDocument"`
}

type didChangeParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	ContentChanges []struct {
		Text string `json:"text"`
	} `json:"contentChanges"`
}

type didCloseParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
}

func (s *LSPServer) handleDidOpen(req rpcRequest) {
	var p didOpenParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return
	}
	s.docs[p.TextDocument.URI] = p.TextDocument.Text
	s.indexDoc(p.TextDocument.URI, p.TextDocument.Text)
	s.publishDiagnostics(p.TextDocument.URI, p.TextDocument.Text)
}

func (s *LSPServer) handleDidChange(req rpcRequest) {
	var p didChangeParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return
	}
	if len(p.ContentChanges) == 0 {
		return
	}
	text := p.ContentChanges[len(p.ContentChanges)-1].Text
	s.docs[p.TextDocument.URI] = text
	s.indexDoc(p.TextDocument.URI, text)
	s.publishDiagnostics(p.TextDocument.URI, text)
}

func (s *LSPServer) handleDidClose(req rpcRequest) {
	var p didCloseParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return
	}
	delete(s.docs, p.TextDocument.URI)
	// Clear diagnostics
	s.sendNotification("textDocument/publishDiagnostics", map[string]interface{}{
		"uri":         p.TextDocument.URI,
		"diagnostics": []interface{}{},
	})
}

// -----------------------------------------------------------------------
// Diagnostics
// -----------------------------------------------------------------------

// publishDiagnostics lexes and parses the source and pushes any errors.
func (s *LSPServer) publishDiagnostics(uri, src string) {
	var diags []diagnostic

	tokens, lexErr := TokenizeSource(src)
	if lexErr != nil {
		diags = append(diags, lspDiagFromError(lexErr))
	} else {
		parser := NewParser(tokens)
		_, errs := parser.ParseAll()
		for _, e := range errs {
			diags = append(diags, lspDiagFromError(e))
		}
	}

	s.sendNotification("textDocument/publishDiagnostics", map[string]interface{}{
		"uri":         uri,
		"diagnostics": diags,
	})
}

// lspDiagFromError converts a Go error into an LSP diagnostic.
// Parser errors are formatted as "L{line}:C{col}: message"; this function
// parses that prefix to extract the source position.
func lspDiagFromError(e error) diagnostic {
	line, col := 0, 0
	msg := e.Error()
	var l, c int
	if n, _ := fmt.Sscanf(msg, "L%d:C%d:", &l, &c); n == 2 {
		line = l - 1
		col = c - 1
		// Strip the "L{n}:C{n}: " prefix from the display message.
		if idx := strings.Index(msg, ": "); idx >= 0 {
			if idx2 := strings.Index(msg[idx+2:], ": "); idx2 >= 0 {
				msg = msg[idx+2+idx2+2:]
			}
		}
	}
	if line < 0 {
		line = 0
	}
	if col < 0 {
		col = 0
	}
	return diagnostic{
		Range: lspRange{
			Start: position{line, col},
			End:   position{line, col + 1},
		},
		Severity: 1,
		Message:  msg,
		Source:   "english-sql",
	}
}

// -----------------------------------------------------------------------
// Symbol index
// -----------------------------------------------------------------------

// indexDoc walks the parsed AST and records task/variable definition
// locations for jump-to-definition support.
func (s *LSPServer) indexDoc(uri, src string) {
	tokens, err := TokenizeSource(src)
	if err != nil {
		return
	}
	parser := NewParser(tokens)
	root, _ := parser.ParseAll()
	if root == nil {
		return
	}
	s.walkIndex(uri, root)
}

func (s *LSPServer) walkIndex(uri string, n *Node) {
	if n == nil {
		return
	}
	switch n.Kind {
	case NodeDefineTask:
		lineNo := n.Line - 1
		if lineNo < 0 {
			lineNo = 0
		}
		col := n.Col - 1
		if col < 0 {
			col = 0
		}
		nameLen := len(n.SVal)
		s.taskDefs[n.SVal] = location{
			URI: uri,
			Range: lspRange{
				Start: position{lineNo, col},
				End:   position{lineNo, col + nameLen},
			},
		}
	case NodeSetVar:
		lineNo := n.Line - 1
		if lineNo < 0 {
			lineNo = 0
		}
		col := n.Col - 1
		if col < 0 {
			col = 0
		}
		nameLen := len(n.SVal)
		s.varDefs[n.SVal] = location{
			URI: uri,
			Range: lspRange{
				Start: position{lineNo, col},
				End:   position{lineNo, col + nameLen},
			},
		}
	}
	for _, child := range n.Children {
		s.walkIndex(uri, child)
	}
}

// -----------------------------------------------------------------------
// Completion
// -----------------------------------------------------------------------

var lspKeywordItems []completionItem

func init() {
	kws := []struct {
		label  string
		detail string
		insert string
	}{
		{"set", "Assign a variable", "set ${1:name} to ${2:value}"},
		{"print", "Print a value", "print ${1:value}"},
		{"define task", "Define a new task", "define task \"${1:name}\" as\n\t${2:end}\nend"},
		{"run task", "Execute a task", "run task \"${1:name}\""},
		{"if", "Conditional branch", "if ${1:condition} then\n\t${2}\nend"},
		{"repeat", "Loop N times", "repeat ${1:5} times do\n\t${2}\nend"},
		{"for each", "Iterate over files in a dir", "for each file in \"${1:dir/}\" do\n\t${2}\nend"},
		{"show", "Display CSV rows", "show all rows from \"${1:file.csv}\""},
		{"count", "Count CSV rows", "count rows from \"${1:file.csv}\""},
		{"group", "Group CSV rows by field", "group rows from \"${1:file.csv}\" by ${2:field}"},
		{"join", "Join two CSV files", "join \"${1:a.csv}\" with \"${2:b.csv}\" on ${3:id}"},
		{"copy", "Copy a file", "copy \"${1:src}\" to \"${2:dst}\""},
		{"move", "Move/rename a file", "move \"${1:src}\" to \"${2:dst}\""},
		{"delete", "Delete a file or directory", "delete \"${1:path}\""},
		{"write", "Write text to file", "write ${1:value} to \"${2:file}\""},
		{"append", "Append text to file", "append ${1:value} to \"${2:file}\""},
		{"fetch", "Download a URL", "fetch \"${1:url}\" into \"${2:output.txt}\""},
		{"compress", "Archive a directory", "compress \"${1:src}\" into \"${2:archive.zip}\""},
		{"import", "Import another script", "import \"${1:helpers.esql}\""},
		{"allow", "Grant capability", "allow ${1:network}"},
		{"try", "Handle errors", "try\n\t${1}\ncatch ${2:err}\n\t${3}\nend"},
		{"throw", "Raise an error", "throw \"${1:error message}\""},
		{"return", "Return a value from a task", "return ${1:value}"},
		{"new list", "Create an empty list", "new list"},
		{"new map", "Create an empty map", "new map"},
		{"push", "Append to a list", "push ${1:value} onto ${2:myList}"},
		{"parallel do", "Run tasks in parallel", "parallel do\n\t${1}\nand\n\t${2}\nend"},
		{"debug on", "Enable debug output", "debug on"},
		{"debug off", "Disable debug output", "debug off"},
	}
	for _, kw := range kws {
		lspKeywordItems = append(lspKeywordItems, completionItem{
			Label:      kw.label,
			Kind:       14, // Keyword
			Detail:     kw.detail,
			InsertText: kw.insert,
		})
	}
}

type completionParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Position position `json:"position"`
}

func (s *LSPServer) handleCompletion(req rpcRequest) {
	var p completionParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.sendError(req.ID, -32700, "parse error")
		return
	}

	src := s.docs[p.TextDocument.URI]
	prefix := wordAt(src, p.Position)

	// Start with all keyword items.
	items := make([]completionItem, 0, len(lspKeywordItems)+len(s.taskDefs)+len(s.varDefs))
	for _, item := range lspKeywordItems {
		if prefix == "" || strings.HasPrefix(strings.ToLower(item.Label), strings.ToLower(prefix)) {
			items = append(items, item)
		}
	}

	// Add task names defined in the current document.
	for name := range s.taskDefs {
		if prefix == "" || strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix)) {
			items = append(items, completionItem{
				Label:      name,
				Kind:       3, // Function
				Detail:     "task",
				InsertText: "run task \"" + name + "\"",
			})
		}
	}

	// Add variable names.
	for name := range s.varDefs {
		if prefix == "" || strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix)) {
			items = append(items, completionItem{
				Label:  name,
				Kind:   6, // Variable
				Detail: "variable",
			})
		}
	}

	s.sendResponse(req.ID, map[string]interface{}{
		"isIncomplete": false,
		"items":        items,
	})
}

// wordAt returns the partial word at (line, character) in src.
func wordAt(src string, pos position) string {
	lines := strings.Split(src, "\n")
	if pos.Line >= len(lines) {
		return ""
	}
	line := lines[pos.Line]
	col := pos.Character
	if col > len(line) {
		col = len(line)
	}
	start := col
	for start > 0 && isWordChar(line[start-1]) {
		start--
	}
	return line[start:col]
}

func isWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// -----------------------------------------------------------------------
// Hover
// -----------------------------------------------------------------------

var keywordDocs = map[string]string{
	"set":         "**set** *name* [as *type*] **to** *value*\n\nAssigns a value to a variable.",
	"print":       "**print** *value*\n\nPrints a value to standard output.",
	"define task": "**define task** *\"name\"* [**returns** *type*] **as** … **end**\n\nDefines a reusable named task.",
	"run task":    "**run task** *\"name\"* [**with** *arg1*, *arg2*]\n\nExecutes a previously defined task.",
	"show":        "**show** [**top** *N*] **all rows from** *\"file.csv\"* [**where** *cond*] [**sorted by** *field* **asc**|**desc**]\n\nDisplays rows from a CSV file.",
	"count":       "**count rows from** *\"file.csv\"* [**where** *cond*]\n\nCounts matching rows.",
	"group":       "**group rows from** *\"file.csv\"* **by** *field*\n\nGroups and counts CSV rows by a field.",
	"join":        "**join** *\"a.csv\"* **with** *\"b.csv\"* **on** *field* [**into** *\"out.csv\"*]\n\nJoins two CSV files on a common field.",
	"fetch":       "**fetch** *\"url\"* **into** *\"file\"*\n\nDownloads a URL to a local file.",
	"if":          "**if** *condition* **then** … [**else** …] **end**\n\nConditional execution.",
	"repeat":      "**repeat** *N* **times do** … **end**\n\nLoop a fixed number of times.",
	"for each":    "**for each file in** *\"dir/\"* **do** … **end**\n\nIterates over files matching a directory glob.",
	"try":         "**try** … **catch** *errvar* … **end**\n\nCatches runtime errors.",
	"throw":       "**throw** *expr*\n\nRaises an error.",
	"allow":       "**allow** *capability* [**and** *capability* …]\n\nGrants explicit capability under `--deny-all` mode.",
	"return":      "**return** *expr*\n\nReturns a value from a task.",
	"parallel do": "**parallel do** *stmt* **and** *stmt* … **end**\n\nRuns statements concurrently.",
	"compress":    "**compress** *\"src\"* **into** *\"archive.zip\"*\n\nCreates a zip/tar archive.",
	"import":      "**import** *\"path.esql\"*\n\nIncludes another English-SQL source file.",
}

type hoverParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Position position `json:"position"`
}

func (s *LSPServer) handleHover(req rpcRequest) {
	var p hoverParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.sendResponse(req.ID, nil)
		return
	}

	src := s.docs[p.TextDocument.URI]
	word := wordAt(src, p.Position)
	if word == "" {
		s.sendResponse(req.ID, nil)
		return
	}

	// Check keyword docs.
	if doc, ok := keywordDocs[strings.ToLower(word)]; ok {
		s.sendResponse(req.ID, hoverResult{
			Contents: markedString{Language: "markdown", Value: doc},
		})
		return
	}

	// Check task definitions.
	if _, ok := s.taskDefs[word]; ok {
		s.sendResponse(req.ID, hoverResult{
			Contents: markedString{Language: "markdown", Value: fmt.Sprintf("**task** `%s`\n\nUser-defined task.", word)},
		})
		return
	}

	// Check variable definitions.
	if loc, ok := s.varDefs[word]; ok {
		s.sendResponse(req.ID, hoverResult{
			Contents: markedString{Language: "markdown", Value: fmt.Sprintf("**variable** `%s`\n\nDefined at line %d.", word, loc.Range.Start.Line+1)},
		})
		return
	}

	s.sendResponse(req.ID, nil)
}

// -----------------------------------------------------------------------
// Definition
// -----------------------------------------------------------------------

type definitionParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Position position `json:"position"`
}

func (s *LSPServer) handleDefinition(req rpcRequest) {
	var p definitionParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.sendResponse(req.ID, nil)
		return
	}

	src := s.docs[p.TextDocument.URI]
	word := wordAt(src, p.Position)

	if loc, ok := s.taskDefs[word]; ok {
		s.sendResponse(req.ID, loc)
		return
	}
	if loc, ok := s.varDefs[word]; ok {
		s.sendResponse(req.ID, loc)
		return
	}

	s.sendResponse(req.ID, nil)
}
