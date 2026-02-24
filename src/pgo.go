// Package esql – pgo.go
// Profile-Guided Optimization (PGO): collect runtime hit-count profiles,
// persist them as JSON, and feed the data back to the compiler as
// per-task inlining hints and loop-unroll suggestions.
//
// Profile data file: <srcname>.esqlprof  (JSON, human-readable)
//
// Workflow:
//  1. Compile with --profile-gen  → inserts counter increments into generated C
//  2. Run the binary  (counters written to <name>.esqlprof)
//  3. Compile again with --profile-use <name.esqlprof>  → optimizer uses hints
//
// Even without a real C compiler, the Go-side optimizer benefits from hints:
//   - Hot tasks (call count > threshold) are inlining candidates
//   - Hot loops (iteration count > threshold) get unroll hints
//   - Cold branches get the C `__builtin_expect(0)` annotation
package esql

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// -----------------------------------------------------------------------
// Public types
// -----------------------------------------------------------------------

// ProfileRecord is one profiled entity (task, loop, branch).
type ProfileRecord struct {
	Kind      string `json:"kind"`       // "task", "loop", "branch"
	Name      string `json:"name"`       // task name or loop label
	Line      int    `json:"line"`       // source line
	HitCount  int64  `json:"hit_count"`  // total invocations
	TotalTime int64  `json:"total_time"` // nanoseconds (instrumented binary only)
}

// ProfileData is the full profile for one source file.
type ProfileData struct {
	SourceFile string          `json:"source_file"`
	Records    []ProfileRecord `json:"records"`
}

// PGOHint is a compiler hint derived from profile analysis.
type PGOHint struct {
	Kind    PGOHintKind
	Name    string // task or loop name
	Line    int
	Message string
}

// PGOHintKind classifies a PGO hint.
type PGOHintKind int

const (
	PGOHintInline     PGOHintKind = iota // mark task as inline candidate
	PGOHintUnroll                        // suggest loop unrolling
	PGOHintColdBranch                    // mark branch as cold
	PGOHintNoOpt                         // task rarely called, skip optimisation
)

// -----------------------------------------------------------------------
// Profile data I/O
// -----------------------------------------------------------------------

// ProfilePath returns the default profile file path for a given source.
func ProfilePath(srcPath string) string {
	return strings.TrimSuffix(srcPath, ".esql") + ".esqlprof"
}

// LoadProfile reads a profile data file, returning an empty ProfileData
// if the file does not exist.
func LoadProfile(path string) (*ProfileData, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &ProfileData{SourceFile: path}, nil
		}
		return nil, fmt.Errorf("load profile %q: %w", path, err)
	}
	pd := &ProfileData{}
	if err := json.Unmarshal(data, pd); err != nil {
		return nil, fmt.Errorf("parse profile %q: %w", path, err)
	}
	return pd, nil
}

// SaveProfile writes profile data to disk.
func SaveProfile(pd *ProfileData, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(pd, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// -----------------------------------------------------------------------
// Profile analysis: generate PGO hints from data
// -----------------------------------------------------------------------

const (
	pgoInlineThreshold int64 = 100  // tasks called ≥ this many times → inline
	pgoUnrollThreshold int64 = 1000 // loops executed ≥ this many times → unroll
	pgoColdThreshold   int64 = 3    // entities called < this many times → cold
)

// AnalyseProfile converts raw profile data into actionable PGO hints.
func AnalyseProfile(pd *ProfileData) []PGOHint {
	var hints []PGOHint

	// Sort records by hit count descending for stable output.
	recs := make([]ProfileRecord, len(pd.Records))
	copy(recs, pd.Records)
	sort.Slice(recs, func(i, j int) bool {
		return recs[i].HitCount > recs[j].HitCount
	})

	for _, r := range recs {
		switch r.Kind {
		case "task":
			switch {
			case r.HitCount >= pgoInlineThreshold:
				hints = append(hints, PGOHint{
					Kind:    PGOHintInline,
					Name:    r.Name,
					Line:    r.Line,
					Message: fmt.Sprintf("task %q is hot (%d calls) — inline candidate", r.Name, r.HitCount),
				})
			case r.HitCount < pgoColdThreshold:
				hints = append(hints, PGOHint{
					Kind:    PGOHintNoOpt,
					Name:    r.Name,
					Line:    r.Line,
					Message: fmt.Sprintf("task %q is cold (%d calls) — skip optimisation", r.Name, r.HitCount),
				})
			}
		case "loop":
			if r.HitCount >= pgoUnrollThreshold {
				hints = append(hints, PGOHint{
					Kind:    PGOHintUnroll,
					Name:    r.Name,
					Line:    r.Line,
					Message: fmt.Sprintf("loop at L%d is hot (%d iters) — unroll candidate", r.Line, r.HitCount),
				})
			}
		case "branch":
			if r.HitCount < pgoColdThreshold {
				hints = append(hints, PGOHint{
					Kind:    PGOHintColdBranch,
					Name:    r.Name,
					Line:    r.Line,
					Message: fmt.Sprintf("branch at L%d is cold (%d hits) — mark __builtin_expect(0)", r.Line, r.HitCount),
				})
			}
		}
	}
	return hints
}

// -----------------------------------------------------------------------
// PGO integration with AST
// -----------------------------------------------------------------------

// PGOProfile pairs a ProfileData with its derived hints.
type PGOProfile struct {
	Data  *ProfileData
	Hints []PGOHint
	// HotTasks is the set of task names that should be inlined.
	HotTasks map[string]bool
	// UnrollLoops is the set of line numbers whose loops should be unrolled.
	UnrollLoops map[int]bool
}

// BuildPGOProfile loads profile data from disk and derives hints.
func BuildPGOProfile(srcPath string) (*PGOProfile, error) {
	profPath := ProfilePath(srcPath)
	pd, err := LoadProfile(profPath)
	if err != nil {
		return nil, err
	}
	hints := AnalyseProfile(pd)
	pgo := &PGOProfile{
		Data:        pd,
		Hints:       hints,
		HotTasks:    make(map[string]bool),
		UnrollLoops: make(map[int]bool),
	}
	for _, h := range hints {
		switch h.Kind {
		case PGOHintInline:
			pgo.HotTasks[h.Name] = true
		case PGOHintUnroll:
			pgo.UnrollLoops[h.Line] = true
		}
	}
	return pgo, nil
}

// ApplyPGOToAST walks the AST and annotates nodes using PGO hints.
// Currently adds TypeHint "pgo:inline" to hot DefineTask nodes and
// TypeHint "pgo:unroll" to hot Repeat/ForEach nodes so the emitter
// can act on them.
func ApplyPGOToAST(root *Node, pgo *PGOProfile) {
	if pgo == nil {
		return
	}
	walkPGO(root, pgo)
}

func walkPGO(n *Node, pgo *PGOProfile) {
	if n == nil {
		return
	}
	switch n.Kind {
	case NodeDefineTask:
		if pgo.HotTasks[n.SVal] {
			if n.TypeHint == "" {
				n.TypeHint = "pgo:inline"
			} else {
				n.TypeHint += ",pgo:inline"
			}
		}
	case NodeRepeat, NodeForEach:
		if pgo.UnrollLoops[n.Line] {
			if n.TypeHint == "" {
				n.TypeHint = "pgo:unroll"
			} else {
				n.TypeHint += ",pgo:unroll"
			}
		}
	}
	for _, c := range n.Children {
		walkPGO(c, pgo)
	}
}

// -----------------------------------------------------------------------
// Profile instrumentation: generate C counter initialisation + write-back
// -----------------------------------------------------------------------

// PGOInstrumentHeader returns C code that declares and initialises profile
// counters for all tasks and loops found in the AST.
// This should be emitted at the top of the generated C file when --profile-gen
// is active.
func PGOInstrumentHeader(root *Node, profPath string) string {
	tasks := collectTaskNames(root)
	var sb strings.Builder

	sb.WriteString("/* PGO instrumentation — generated by english-sql --profile-gen */\n")
	sb.WriteString("#include <stdio.h>\n")
	sb.WriteString("#include <stdint.h>\n\n")

	// Counter declarations
	for _, t := range tasks {
		safe := pgoSafeIdent(t)
		sb.WriteString(fmt.Sprintf("static int64_t __pgo_task_%s = 0;\n", safe))
	}
	sb.WriteString("\n")

	// atexit write-back
	sb.WriteString("static void __pgo_write_profile(void) {\n")
	sb.WriteString(fmt.Sprintf("    FILE *f = fopen(%q, \"w\");\n", profPath))
	sb.WriteString("    if (!f) return;\n")
	sb.WriteString("    fprintf(f, \"{\\\"source_file\\\":\\\"\",\");\n")
	sb.WriteString(fmt.Sprintf("    fprintf(f, \"%s\",\");\n", profPath))
	sb.WriteString("    fprintf(f, \"\\\",\\\"records\\\":[\");\n")
	first := true
	for _, t := range tasks {
		safe := pgoSafeIdent(t)
		comma := ","
		if first {
			comma = ""
			first = false
		}
		sb.WriteString(fmt.Sprintf("    fprintf(f, \"%s{\\\"kind\\\":\\\"task\\\",\\\"name\\\":\\\"%s\\\",\\\"line\\\":0,\\\"hit_count\\\":%%\" PRId64 \",\\\"total_time\\\":0}\", __pgo_task_%s);\n",
			comma, t, safe))
	}
	sb.WriteString("    fprintf(f, \"]}\");\n")
	sb.WriteString("    fclose(f);\n")
	sb.WriteString("}\n\n")
	sb.WriteString("static void __pgo_init(void) __attribute__((constructor));\n")
	sb.WriteString("static void __pgo_init(void) { atexit(__pgo_write_profile); }\n\n")

	return sb.String()
}

// collectTaskNames returns task names from all NodeDefineTask nodes.
func collectTaskNames(n *Node) []string {
	seen := make(map[string]bool)
	var out []string
	walkTaskNames(n, seen, &out)
	return out
}

func walkTaskNames(n *Node, seen map[string]bool, out *[]string) {
	if n == nil {
		return
	}
	if n.Kind == NodeDefineTask && !seen[n.SVal] {
		seen[n.SVal] = true
		*out = append(*out, n.SVal)
	}
	for _, c := range n.Children {
		walkTaskNames(c, seen, out)
	}
}

// pgoSafeIdent converts a task name to a C-safe identifier.
func pgoSafeIdent(name string) string {
	var sb strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
		} else {
			sb.WriteRune('_')
		}
	}
	return sb.String()
}

// -----------------------------------------------------------------------
// PrintPGOHints renders hints in human-readable form
// -----------------------------------------------------------------------

// PrintPGOHints writes PGO hints to stderr in the same format as compiler
// diagnostics.
func PrintPGOHints(hints []PGOHint) {
	for _, h := range hints {
		kindStr := "pgo-info"
		fmt.Fprintf(os.Stderr, "  [%s] L%d: %s\n", kindStr, h.Line, h.Message)
	}
}
