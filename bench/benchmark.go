// Package main – benchmark.go
// Benchmarks the English-SQL pipeline vs. native C by copying 10 000
// small files and measuring elapsed wall-clock time.
// Uses only the Go standard library.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	esql "english-sql/src"
)

const (
	numFiles = 10_000
	fileSize = 1024 // bytes
)

func main() {
	// ---- Create a temp source directory with numFiles × 1 KB files --------
	srcDir, err := os.MkdirTemp("", "esql-bench-src-*")
	if err != nil {
		die("MkdirTemp src:", err)
	}
	defer os.RemoveAll(srcDir)

	dstDir, err := os.MkdirTemp("", "esql-bench-dst-*")
	if err != nil {
		die("MkdirTemp dst:", err)
	}
	defer os.RemoveAll(dstDir)

	fmt.Printf("Creating %d × %d-byte files in %s …\n", numFiles, fileSize, srcDir)
	payload := make([]byte, fileSize)
	for i := range payload {
		payload[i] = 0x41 // 'A'
	}
	for i := 0; i < numFiles; i++ {
		name := filepath.Join(srcDir, fmt.Sprintf("file_%05d.dat", i))
		if err := os.WriteFile(name, payload, 0644); err != nil {
			die("write file:", err)
		}
	}

	// ---- Write the English-SQL script that copies all files ---------------
	scriptPath := filepath.Join(os.TempDir(), "esql-bench-script.txt")
	script := buildScript(srcDir, dstDir)
	if err := os.WriteFile(scriptPath, []byte(script), 0644); err != nil {
		die("write script:", err)
	}
	defer os.Remove(scriptPath)

	// ---- Run the English-SQL pipeline (lex → parse → optimize → emit → gcc → exec)
	fmt.Println("Running English-SQL pipeline …")
	wallStart := time.Now()
	if code := esql.RunPipeline(scriptPath); code != 0 {
		fmt.Fprintf(os.Stderr, "pipeline exited with code %d\n", code)
	}
	elapsed := time.Since(wallStart)
	fmt.Printf("\n=== English-SQL → C binary: %.3f s ===\n\n", elapsed.Seconds())

	// Clean out dst for the Python baseline.
	os.RemoveAll(dstDir)
	os.MkdirAll(dstDir, 0755)

	// ---- Python baseline -------------------------------------------------
	fmt.Println("Running Python baseline …")
	pyScript := fmt.Sprintf(`
import shutil, os, time
src="%s"
dst="%s"
start=time.perf_counter()
for f in os.listdir(src):
    shutil.copy(os.path.join(src,f), os.path.join(dst,f))
elapsed=time.perf_counter()-start
print(f"=== Python shutil.copy: {elapsed:.3f} s ===")
`, srcDir, dstDir)

	pyFile := filepath.Join(os.TempDir(), "esql-bench-py.py")
	os.WriteFile(pyFile, []byte(pyScript), 0644)
	defer os.Remove(pyFile)

	cmd := exec.Command("python3", pyFile)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Run()

	// ---- Clean up --------------------------------------------------------
	os.Remove("out.c")
	os.Remove("program")
}

// buildScript generates an English-SQL script that copies all numFiles.
func buildScript(src, dst string) string {
	var sb []byte
	for i := 0; i < numFiles; i++ {
		line := fmt.Sprintf("copy \"%s/file_%05d.dat\" to \"%s/file_%05d.dat\"\n",
			src, i, dst, i)
		sb = append(sb, []byte(line)...)
	}
	return string(sb)
}

func die(msg string, err error) {
	fmt.Fprintln(os.Stderr, "bench:", msg, err)
	os.Exit(1)
}
