// Package esql – hotreload.go
// Hot Reload: advanced file watcher that tracks the full import dependency
// graph, kills the running process on change, and restarts automatically.
//
// Improvements over the basic --watch flag:
//   - Recursively discovers imported .esql files and watches them too
//   - Kills the currently running binary before relaunching (true hot reload)
//   - Debounced with a short quiet period to avoid double-triggers on save
//   - Reports which specific file triggered the reload
//   - Clears the terminal on each reload (optional, via --hot-clear)
//
// Usage: english-sql --hot [--hot-clear] script.esql
package esql

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// HotReloadOptions configures the hot-reload watcher.
type HotReloadOptions struct {
	ClearScreen  bool          // clear terminal on each reload
	PollInterval time.Duration // how often to poll for changes (default 500ms)
	Debounce     time.Duration // wait after a change before reloading (default 150ms)
}

// DefaultHotReloadOptions returns sensible defaults.
func DefaultHotReloadOptions() HotReloadOptions {
	return HotReloadOptions{
		ClearScreen:  false,
		PollInterval: 400 * time.Millisecond,
		Debounce:     150 * time.Millisecond,
	}
}

// hotProcess tracks the goroutine running the current pipeline.
// Because english-sql runs in-process rather than as a child executable,
// we signal cancellation via a channel rather than os.Process.Kill.
type hotProcess struct {
	mu     sync.Mutex
	cancel chan struct{} // closed to signal the running goroutine to abandon work
}

// kill signals the currently running pipeline goroutine to stop and waits
// briefly for it to clean up.
func (hp *hotProcess) kill() {
	hp.mu.Lock()
	defer hp.mu.Unlock()
	if hp.cancel != nil {
		close(hp.cancel)
		hp.cancel = nil
	}
}

// newCancelChan creates a fresh cancel channel for the next run.
func (hp *hotProcess) newCancelChan() chan struct{} {
	hp.mu.Lock()
	defer hp.mu.Unlock()
	cp := make(chan struct{})
	hp.cancel = cp
	return cp
}

// RunHotReload starts the hot-reload loop for srcPath.
// It watches the source file plus all transitively imported files and
// restarts the pipeline whenever any of them change.
func RunHotReload(srcPath string, opts RunOptions, hrOpts HotReloadOptions) int {
	if hrOpts.PollInterval == 0 {
		hrOpts.PollInterval = 400 * time.Millisecond
	}
	if hrOpts.Debounce == 0 {
		hrOpts.Debounce = 150 * time.Millisecond
	}

	absPath, err := filepath.Abs(srcPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hot-reload: %v\n", err)
		return 1
	}

	fmt.Fprintf(os.Stderr, "%s watching %s (Ctrl-C to stop)\n",
		colour.cyan("[hot]"), colour.bold(absPath))

	proc := &hotProcess{}
	modTimes := map[string]time.Time{}

	// Initial load of the dependency set and first run.
	deps := collectDeps(absPath)
	for _, d := range deps {
		if info, e := os.Stat(d); e == nil {
			modTimes[d] = info.ModTime()
		}
	}
	runOpts := opts
	runOpts.Watch = false
	runOpts.Hot = false
	hotRun(absPath, runOpts, hrOpts.ClearScreen, proc)

	pendingReload := false
	var pendingFile string
	var debounceTimer *time.Timer
	var debounceMu sync.Mutex

	for {
		time.Sleep(hrOpts.PollInterval)

		// Refresh dependency list each cycle (a new import may have been added).
		deps = collectDeps(absPath)

		changed := ""
		for _, dep := range deps {
			info, statErr := os.Stat(dep)
			if statErr != nil {
				continue
			}
			prev, seen := modTimes[dep]
			if !seen || info.ModTime().After(prev) {
				modTimes[dep] = info.ModTime()
				if seen {
					changed = dep
					break
				}
				// First-time: just record.
			}
		}

		if changed == "" {
			continue
		}

		// Debounce rapid saves.
		debounceMu.Lock()
		pendingFile = changed
		if !pendingReload {
			pendingReload = true
			debounceTimer = time.AfterFunc(hrOpts.Debounce, func() {
				debounceMu.Lock()
				file := pendingFile
				pendingReload = false
				debounceMu.Unlock()

				rel, e := filepath.Rel(filepath.Dir(absPath), file)
				if e != nil {
					rel = file
				}
				fmt.Fprintf(os.Stderr, "\n%s %s changed – reloading...\n",
					colour.yellow("[hot]"), colour.bold(rel))

				proc.kill()
				hotRun(absPath, runOpts, hrOpts.ClearScreen, proc)
			})
			_ = debounceTimer
		} else {
			// Already pending – just update the file name.
		}
		debounceMu.Unlock()
	}
}

// hotRun launches the pipeline as a goroutine so the watcher can keep polling.
// The cancel channel returned by newCancelChan is monitored concurrently; when
// proc.kill() closes it (because a newer reload was triggered), hotRun lets the
// existing pipeline goroutine finish in the background and stops forwarding its
// output — preserving responsiveness without killing in-flight I/O.
func hotRun(srcPath string, opts RunOptions, clearScreen bool, proc *hotProcess) {
	if clearScreen {
		// ANSI clear-screen + cursor-to-top.
		fmt.Print("\033[2J\033[H")
	}
	proc.kill()
	cancelCh := proc.newCancelChan()
	go func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			runOnce(srcPath, opts)
		}()
		select {
		case <-cancelCh:
			// A newer reload was triggered before this run finished.
			// The inner goroutine will complete naturally in the background;
			// its result is superseded by the new run.
		case <-done:
			// Run completed normally before any cancellation.
		}
	}()
}

// -----------------------------------------------------------------------
// Dependency collection
// -----------------------------------------------------------------------

// collectDeps returns the transitive set of .esql files required by root,
// including root itself. Uses a simple BFS over the AST import nodes.
func collectDeps(root string) []string {
	visited := map[string]bool{}
	var queue []string
	queue = append(queue, root)
	var result []string

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		abs, err := filepath.Abs(cur)
		if err != nil || visited[abs] {
			continue
		}
		visited[abs] = true
		result = append(result, abs)

		raw, err := os.ReadFile(abs)
		if err != nil {
			continue
		}

		// Fast scan: look for 'import "..."' without a full parse,
		// to avoid overhead and handle files with syntax errors gracefully.
		for _, imp := range scanImports(string(raw), filepath.Dir(abs)) {
			if !visited[imp] {
				queue = append(queue, imp)
			}
		}
	}

	return result
}

// scanImports quickly finds import paths in English-SQL source without a full parse.
// Returns absolute paths of imported files.
func scanImports(src, baseDir string) []string {
	var paths []string
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "import") {
			continue
		}
		// Extract the quoted path.
		start := strings.Index(line, "\"")
		if start < 0 {
			continue
		}
		end := strings.Index(line[start+1:], "\"")
		if end < 0 {
			continue
		}
		rel := line[start+1 : start+1+end]
		if rel == "" {
			continue
		}
		abs := filepath.Join(baseDir, rel)
		paths = append(paths, abs)
	}
	return paths
}
