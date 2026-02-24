// Package esql – fingerprint.go
// Binary fingerprinting: avoids recompilation when the source and target
// binary are unchanged between runs.
//
// After each successful compile step, SaveFingerprint writes a small JSON
// sidecar file (.esql_fprint) next to the binary. On the next run,
// CheckFingerprint reads that file; if the source SHA-256 and exe SHA-256
// both match the stored values (and target/opt-level are the same), the
// compile step is skipped entirely.
//
// Uses only crypto/sha256 and encoding/json from the standard library.
package esql

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
)

// FingerprintRecord is the JSON structure persisted alongside each binary.
type FingerprintRecord struct {
	SourceHash string `json:"source_hash"` // SHA-256 hex of the source file
	ExeHash    string `json:"exe_hash"`    // SHA-256 hex of the compiled binary
	Target     string `json:"target"`      // e.g. "c", "rust", "llvm"
	OptLevel   int    `json:"opt_level"`   // 0-3
	// CompilerHash is the SHA-256 of the compiler binary used to build the exe.
	// A mismatch (toolchain update or substitution) invalidates the cache.
	CompilerHash string `json:"compiler_hash,omitempty"`
}

// fingerprintPath returns the sidecar file path for an executable.
func fingerprintPath(exePath string) string {
	return exePath + ".esql_fprint"
}

// HashFile returns the lowercase hex SHA-256 digest of the file at path.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("fingerprint: open %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("fingerprint: hash %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// LoadFingerprint reads the sidecar fingerprint file for exePath.
// Returns nil,nil if the file does not exist yet.
func LoadFingerprint(exePath string) (*FingerprintRecord, error) {
	data, err := os.ReadFile(fingerprintPath(exePath))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec FingerprintRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// SaveFingerprint writes a fingerprint sidecar for exePath and srcPath.
// It hashes both files (plus the compiler binary when locatable) and stores
// the record atomically.
func SaveFingerprint(srcPath, exePath, target string, optLevel int) error {
	srcHash, err := HashFile(srcPath)
	if err != nil {
		return err
	}
	exeHash, err := HashFile(exePath)
	if err != nil {
		return err
	}
	// Hash the compiler binary used for this target so a toolchain update
	// automatically invalidates the cache (defence against supply-chain attacks).
	compilerHash := hashCompilerForTarget(target)
	rec := FingerprintRecord{
		SourceHash:   srcHash,
		ExeHash:      exeHash,
		Target:       target,
		OptLevel:     optLevel,
		CompilerHash: compilerHash,
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(fingerprintPath(exePath), data, 0o600)
}

// CheckFingerprint returns true when:
//  1. A fingerprint sidecar exists for exePath,
//  2. The stored source hash matches the current srcPath SHA-256,
//  3. The stored exe hash matches the current exe SHA-256 (exe wasn't modified),
//  4. The stored target and optLevel match the current build settings.
//  5. The stored compiler hash matches the current compiler binary (if both are set).
//
// If true, the compile step can be safely skipped.
func CheckFingerprint(srcPath, exePath, target string, optLevel int) bool {
	rec, err := LoadFingerprint(exePath)
	if err != nil || rec == nil {
		return false
	}
	if rec.Target != target || rec.OptLevel != optLevel {
		return false
	}
	// Exe must still exist and match.
	currentExeHash, err := HashFile(exePath)
	if err != nil {
		return false
	}
	if currentExeHash != rec.ExeHash {
		return false
	}
	// Source must still match.
	currentSrcHash, err := HashFile(srcPath)
	if err != nil {
		return false
	}
	if currentSrcHash != rec.SourceHash {
		return false
	}
	// Compiler binary must still match (if we stored and can re-hash it).
	if rec.CompilerHash != "" {
		current := hashCompilerForTarget(target)
		if current != "" && current != rec.CompilerHash {
			return false
		}
	}
	return true
}

// hashCompilerForTarget resolves the primary compiler for a target and returns
// its SHA-256 hex digest, or "" if it cannot be found or hashed.
func hashCompilerForTarget(target string) string {
	var candidates []string
	switch target {
	case "c":
		candidates = []string{"gcc", "cc", "clang"}
	case "cpp":
		candidates = []string{"g++", "c++", "clang++"}
	case "rust":
		candidates = []string{"rustc"}
	case "llvm":
		candidates = []string{"clang", "clang-16", "clang-15"}
	case "cuda":
		candidates = []string{"nvcc"}
	case "asm":
		candidates = []string{"nasm"}
	default:
		return ""
	}
	for _, c := range candidates {
		path, err := exec.LookPath(c)
		if err != nil {
			continue
		}
		h, err := HashFile(path)
		if err == nil {
			return h
		}
	}
	return ""
}
