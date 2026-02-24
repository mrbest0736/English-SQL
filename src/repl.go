package esql

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// REPLSession holds the mutable state across REPL commands.
type REPLSession struct {
	parser      *Parser
	ast         *Node
	vars        map[string]string // variable storage (all text-based)
	history     []string          // command history
	mode        CompileMode
	outDir      string
	tmpCounter  int
	lastResult  string
	workDir     string // working directory for file ops
	codeBuffer  string // for multi-line input
	inMultiLine bool
}

// NewREPLSession creates a fresh REPL state.
func NewREPLSession(mode CompileMode, outDir string) *REPLSession {
	if outDir == "" {
		outDir = "."
	}
	wd, _ := os.Getwd()
	return &REPLSession{
		ast:        &Node{Kind: NodeProgram},
		vars:       make(map[string]string),
		history:    make([]string, 0),
		mode:       mode,
		outDir:     outDir,
		workDir:    wd,
		codeBuffer: "",
	}
}

// RunREPL starts an interactive session.
func RunREPL(mode CompileMode, outDir string) int {
	session := NewREPLSession(mode, outDir)
	return session.Loop()
}

// Loop runs the main REPL interaction loop.
func (s *REPLSession) Loop() int {
	fmt.Println("English-SQL REPL v1.0")
	fmt.Println(`Type 'help' for commands, 'exit' to quit.`)
	fmt.Println()

	isTerminal := isStdinTerminal()
	var lineBuf []byte

	flushLine := func() string {
		line := strings.TrimRight(string(lineBuf), "\r\n")
		lineBuf = lineBuf[:0]
		return line
	}

	prompt := func() { fmt.Print(colour.cyan("> ")) }
	promptContinue := func() { fmt.Print(colour.cyan("... ")) }

	prompt()

	for {
		var line string

		if isTerminal {
			// Read one byte at a time to intercept Tab.
			b := make([]byte, 1)
			n, err := os.Stdin.Read(b)
			if n == 0 || err != nil {
				fmt.Println("\nBye!")
				return 0
			}
			ch := b[0]
			switch ch {
			case 0x09: // Tab – complete current word
				current := string(lineBuf)
				lastSpace := strings.LastIndexAny(current, " \t")
				prefix := current[lastSpace+1:]
				matches := replComplete(prefix)
				if len(matches) == 1 {
					lineBuf = []byte(current[:lastSpace+1] + matches[0] + " ")
					fmt.Printf("\r%s%s", colour.cyan("> "), string(lineBuf))
				} else if len(matches) > 1 {
					fmt.Printf("\n  [%s]\n%s", strings.Join(matches, "  "), colour.cyan("> "))
					fmt.Print(string(lineBuf))
				}
				continue
			case 0x0D, 0x0A: // CR or LF – commit line
				fmt.Println()
				lineBuf = append(lineBuf, '\n')
			case 0x7F, 0x08: // Backspace / DEL
				if len(lineBuf) > 0 {
					lineBuf = lineBuf[:len(lineBuf)-1]
					fmt.Print("\b \b")
				}
				continue
			case 0x04: // Ctrl-D
				fmt.Println("\nBye!")
				return 0
			default:
				lineBuf = append(lineBuf, ch)
				fmt.Printf("%c", ch)
				continue
			}
			line = flushLine()
		} else {
			// Piped / non-terminal input: read a full line at once.
			readBuf := make([]byte, 4096)
			n, err := os.Stdin.Read(readBuf)
			if n == 0 || err != nil {
				fmt.Println("\nBye!")
				return 0
			}
			lineBuf = readBuf[:n]
			line = flushLine()
		}

		if line == "" {
			if isTerminal {
				prompt()
			}
			continue
		}

		line = strings.TrimSpace(line)
		if line == "" {
			if isTerminal {
				prompt()
			}
			continue
		}

		// Handle multi-line input (blocks end with 'end').
		if s.inMultiLine {
			s.codeBuffer += "\n" + line
			if strings.HasPrefix(strings.TrimSpace(line), "end") {
				s.inMultiLine = false
				line = s.codeBuffer
				s.codeBuffer = ""
			} else {
				if isTerminal {
					promptContinue()
				}
				continue
			}
		} else if strings.HasPrefix(line, "if ") || strings.HasPrefix(line, "define task") ||
			strings.HasPrefix(line, "repeat ") || strings.HasPrefix(line, "for ") ||
			strings.HasPrefix(line, "try ") {
			s.inMultiLine = true
			s.codeBuffer = line
			if isTerminal {
				promptContinue()
			}
			continue
		}

		// Dispatch built-in commands.
		if s.handleCommand(line) {
			if isTerminal {
				prompt()
			}
			continue
		}

		// Otherwise parse and execute as English-SQL.
		if err := s.Execute(line); err != nil {
			fmt.Fprintf(os.Stderr, "%s %s\n", colour.red("error:"), err)
		}
		s.history = append(s.history, line)
		if isTerminal {
			prompt()
		}
	}
}

// handleCommand processes REPL-specific commands (not English-SQL).
// Returns true if a command was handled, false otherwise.
func (s *REPLSession) handleCommand(line string) bool {
	parts := strings.Fields(line)
	if len(parts) == 0 {
		return true
	}

	cmd := parts[0]
	switch cmd {
	case "exit", "quit":
		fmt.Println("Goodbye!")
		os.Exit(0)
		return true

	case "help":
		fmt.Print(`
REPL Commands:
  exit, quit        Leave the REPL
  help              Show this help
  history           Print command history
  vars              List defined variables
  set NAME VALUE    Assign a text variable
  show NAME         Print variable value
  clear             Clear all variables
  cd DIR            Change working directory
  pwd               Print working directory
  define task ...   Define a task (multi-line)
  set ... to ...    Assign a variable
  csv FILE          Show CSV file contents
  time COMMAND      Measure execution time
`)
		return true

	case "history":
		for i, h := range s.history {
			fmt.Printf("%3d: %s\n", i+1, h)
		}
		return true

	case "vars":
		if len(s.vars) == 0 {
			fmt.Println("(no variables)")
		} else {
			for k, v := range s.vars {
				abbreviated := v
				if len(v) > 60 {
					abbreviated = v[:60] + "..."
				}
				fmt.Printf("  %s = %q\n", colour.cyan(k), abbreviated)
			}
		}
		return true

	case "set":
		if len(parts) < 3 {
			fmt.Println("usage: set NAME VALUE")
			return true
		}
		name := parts[1]
		value := strings.Join(parts[2:], " ")
		s.vars[name] = value
		fmt.Printf("%s = %q\n", colour.green(name), value)
		return true

	case "show":
		if len(parts) != 2 {
			fmt.Println("usage: show NAME")
			return true
		}
		if val, ok := s.vars[parts[1]]; ok {
			fmt.Println(val)
		} else {
			fmt.Printf("undefined: %s\n", parts[1])
		}
		return true

	case "clear":
		s.vars = make(map[string]string)
		fmt.Println("all variables cleared")
		return true

	case "cd":
		if len(parts) != 2 {
			fmt.Println("usage: cd DIR")
			return true
		}
		if err := os.Chdir(parts[1]); err != nil {
			fmt.Fprintf(os.Stderr, "cd: %v\n", err)
		} else {
			wd, _ := os.Getwd()
			s.workDir = wd
			fmt.Printf("working directory: %s\n", colour.yellow(wd))
		}
		return true

	case "pwd":
		fmt.Println(s.workDir)
		return true

	case "csv":
		if len(parts) != 2 {
			fmt.Println("usage: csv FILE")
			return true
		}
		s.showCSV(parts[1])
		return true

	case "time":
		if len(parts) < 2 {
			fmt.Println("usage: time COMMAND...")
			return true
		}
		cmd := strings.Join(parts[1:], " ")
		t0 := time.Now()
		if err := s.Execute(cmd); err != nil {
			fmt.Fprintf(os.Stderr, "%s %s\n", colour.red("error:"), err)
		}
		fmt.Printf("  [%s]\n", colour.dim(fmt.Sprintf("%.3f ms", time.Since(t0).Seconds()*1000)))
		return true

	default:
		return false
	}
}

// Execute parses and runs an English-SQL command in the REPL context.
func (s *REPLSession) Execute(code string) error {
	tokens, err := TokenizeSource(code)
	if err != nil {
		return err
	}

	parser := NewParserWithDir(tokens, s.workDir)
	stmts, errs := parser.ParseAll()
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintf(os.Stderr, "  %s\n", e)
		}
		if stmts == nil || len(stmts.Children) == 0 {
			return fmt.Errorf("parse failed")
		}
	}

	// Append to the session AST
	for _, stmt := range stmts.Children {
		if stmt == nil {
			continue
		}
		s.ast.Children = append(s.ast.Children, stmt)
		s.execStmt(stmt)
	}

	return nil
}

// execStmt executes a single statement in the REPL context.
// For simple operations (print, set), execute immediately.
// For complex ones (define task), just record them.
func (s *REPLSession) execStmt(stmt *Node) {
	if stmt == nil {
		return
	}

	switch stmt.Kind {
	case NodePrint:
		// Evaluate and print expression
		if len(stmt.Children) > 0 {
			expr := stmt.Children[0]
			if expr.Kind == NodeExpr {
				// Look up variable or use literal
				val := expr.SVal
				if _, ok := s.vars[val]; ok {
					val = s.vars[val]
				}
				fmt.Println(colour.green(val))
				s.lastResult = val
			}
		}

	case NodeSetVar:
		// Set variable in REPL store
		if len(stmt.Children) > 0 {
			rhs := stmt.Children[0]
			var needInfo string
			if rhs.Kind == NodeExpr {
				// Resolve identifier or use literal
				needInfo = rhs.SVal
				if _, ok := s.vars[needInfo]; ok {
					needInfo = s.vars[needInfo]
				}
				s.vars[stmt.SVal] = needInfo
				fmt.Printf("%s = %q\n", colour.cyan(stmt.SVal), needInfo)
				s.lastResult = needInfo
			}
		}

	case NodeDefineTask:
		// Just record task in AST; it's now available
		fmt.Printf("task %q defined\n", colour.cyan(stmt.SVal))

	case NodeShow, NodeCount, NodeGroupBy, NodeJoin:
		// CSV operations: for brevity, just report them
		file := ""
		if len(stmt.Children) > 0 && stmt.Children[0].Kind == NodeExpr {
			file = stmt.Children[0].SVal
		}
		fmt.Printf("→ %s from %q\n", colour.yellow(stmt.Kind.String()), file)

	case NodeCopy, NodeMove, NodeWrite, NodeAppend, NodeDelete, NodeCreateDir:
		// File ops: brief notification
		fmt.Printf("→ %s (file operation)\n", colour.yellow(stmt.Kind.String()))

	case NodeFetch:
		// Network op
		fmt.Printf("→ fetch (network operation)\n")

	case NodeCompress:
		fmt.Printf("→ compress (archiving)\n")

	default:
		fmt.Printf("→ %s\n", colour.dim(stmt.Kind.String()))
	}
}

// showCSV reads and pretty-prints a CSV file in the REPL.
func (s *REPLSession) showCSV(path string) {
	// Resolve relative paths in workDir
	if !filepath.IsAbs(path) {
		path = filepath.Join(s.workDir, path)
	}

	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "csv: %v\n", err)
		return
	}
	defer f.Close()

	reader := bufio.NewReader(f)
	lineCount := 0
	maxLines := 20 // Show first 20 lines in REPL

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			break
		}
		if lineCount == 0 {
			// Header row
			fmt.Println(colour.cyan(strings.TrimSpace(line)))
		} else {
			fmt.Println(strings.TrimSpace(line))
		}
		lineCount++
		if lineCount >= maxLines {
			if lineCount > maxLines {
				fmt.Printf("... (%d more lines)\n", lineCount-maxLines)
			}
			break
		}
	}

	if lineCount == 0 {
		fmt.Println("(empty file)")
	}
}
