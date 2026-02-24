// Package esql – esqlrc.go
// Loads default flag values from a .esqlrc file in the current working
// directory (or home directory as fallback). The file uses simple key=value
// syntax, one per line. Lines starting with # are comments.
//
// Recognised keys  →  RunOptions field
//
//	target         →  Target       (string)
//	opt-level      →  OptLevel     (int 0-3)
//	out-dir        →  OutDir       (string)
//	inline-asm     →  InlineASM    (bool: "true"/"1"/"yes")
//	use-cache      →  UseCache     (bool)
//	no-warn        →  NoWarn       (bool)
//	debug          →  Debug        (bool)
//
// CLI flags always take precedence over .esqlrc values. The file is loaded
// BEFORE flag parsing so that flags can override it.
package esql

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const rcFileName = ".esqlrc"

// RCConfig holds the raw key→value pairs read from .esqlrc.
type RCConfig map[string]string

// LoadRC searches for .esqlrc starting in the current working directory,
// then the user home directory. Returns the first one found, or an empty
// map if neither exists.
func LoadRC() RCConfig {
	cfg := RCConfig{}

	cwd, err := os.Getwd()
	if err == nil {
		if loaded, ok := tryLoadRC(filepath.Join(cwd, rcFileName)); ok {
			return loaded
		}
	}

	home, err := os.UserHomeDir()
	if err == nil {
		if loaded, ok := tryLoadRC(filepath.Join(home, rcFileName)); ok {
			return loaded
		}
	}

	return cfg
}

// tryLoadRC parses path as a .esqlrc file. Returns (cfg, true) on success.
func tryLoadRC(path string) (RCConfig, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	cfg := RCConfig{}
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue // blank or comment
		}
		// Split on first '='.
		idx := strings.IndexByte(line, '=')
		if idx < 0 {
			fmt.Fprintf(os.Stderr, "%s:%d: warning: expected key=value, got %q\n", path, lineNo, line)
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		// Strip inline comment.
		if ci := strings.IndexByte(val, '#'); ci >= 0 {
			val = strings.TrimSpace(val[:ci])
		}
		cfg[key] = val
	}
	return cfg, true
}

// ApplyRC merges cfg key-value defaults into opts.
// Only fields that haven't been explicitly set (i.e. are still at zero value)
// are updated, so that CLI flags always win.
func ApplyRC(cfg RCConfig, opts *RunOptions) {
	if v, ok := cfg["target"]; ok && opts.Target == "" {
		opts.Target = v
	}
	if v, ok := cfg["opt-level"]; ok && opts.OptLevel == 2 {
		// OptLevel defaults to 2; only override if explicitly set in rc.
		if n := parseRCInt(v); n >= 0 && n <= 3 {
			opts.OptLevel = n
		}
	}
	if v, ok := cfg["out-dir"]; ok && opts.OutDir == "" {
		opts.OutDir = v
	}
	if v, ok := cfg["inline-asm"]; ok && !opts.InlineASM {
		opts.InlineASM = parseRCBool(v)
	}
	if v, ok := cfg["use-cache"]; ok && !opts.UseCache {
		opts.UseCache = parseRCBool(v)
	}
	if v, ok := cfg["no-warn"]; ok && !opts.NoWarn {
		opts.NoWarn = parseRCBool(v)
	}
	if v, ok := cfg["debug"]; ok && !opts.Debug {
		opts.Debug = parseRCBool(v)
	}
}

// parseRCBool accepts "true", "1", "yes" (case-insensitive) as true.
func parseRCBool(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "true" || s == "1" || s == "yes"
}

// parseRCInt parses s as an int, returning -1 on error.
func parseRCInt(s string) int {
	n := -1
	fmt.Sscanf(strings.TrimSpace(s), "%d", &n)
	return n
}
