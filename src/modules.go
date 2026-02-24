// Package esql – modules.go
// Module System: named modules, version declarations, local module registry,
// and a package manager skeleton for installing/resolving external modules.
//
// Module declaration (in any .esql source file):
//
//	module "mylib" version "1.2.0"
//
// Importing a module:
//
//	import "mylib.esql"          ← path-based (existing behaviour)
//	import module "mylib"        ← not yet parsed but resolved here
//
// Module search order:
//  1. Directory of the importing file (relative path)
//  2. $ESQL_PATH directories (colon/semicolon-separated env var)
//  3. ~/.esql/packages/<modname>/<version>/
//
// Package manager commands (CLI driven):
//
//	english-sql --pkg install <name>@<version> <url>
//	english-sql --pkg list
//	english-sql --pkg remove <name>
package esql

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// RegistryURL is the default package registry endpoint.
// Override with $ESQL_REGISTRY environment variable.
const RegistryURL = "https://esql-pkg.dev/api/v1"

func registryURL() string {
	if v := os.Getenv("ESQL_REGISTRY"); v != "" {
		return strings.TrimRight(v, "/")
	}
	return RegistryURL
}

// RegistryPackage is one record returned by the registry search/info API.
type RegistryPackage struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Author      string   `json:"author"`
	Keywords    []string `json:"keywords"`
	DownloadURL string   `json:"download_url"`
	UpdatedAt   string   `json:"updated_at"`
}

// PkgManifest is the local esql.pkg.json manifest format.
type PkgManifest struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Author      string   `json:"author"`
	Keywords    []string `json:"keywords"`
	Main        string   `json:"main"` // entry-point file, default "<name>.esql"
	License     string   `json:"license"`
	Homepage    string   `json:"homepage"`
}

// -----------------------------------------------------------------------
// Module descriptor
// -----------------------------------------------------------------------

// ModuleMeta describes a module declaration found in source.
type ModuleMeta struct {
	Name    string // declared module name
	Version string // declared version string (may be "")
	Path    string // absolute file path where module was found
}

// ModuleRegistry maps module name → metadata for all known modules.
type ModuleRegistry struct {
	mods map[string]ModuleMeta
}

// NewModuleRegistry creates an empty registry.
func NewModuleRegistry() *ModuleRegistry {
	return &ModuleRegistry{mods: make(map[string]ModuleMeta)}
}

// Register adds a module to the registry.  Duplicate registrations update the
// entry (last-wins, matching standard import override semantics).
func (r *ModuleRegistry) Register(m ModuleMeta) {
	r.mods[m.Name] = m
}

// Lookup returns the metadata for the given module name.
func (r *ModuleRegistry) Lookup(name string) (ModuleMeta, bool) {
	m, ok := r.mods[name]
	return m, ok
}

// List returns all registered modules sorted by name.
func (r *ModuleRegistry) List() []ModuleMeta {
	out := make([]ModuleMeta, 0, len(r.mods))
	for _, m := range r.mods {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// -----------------------------------------------------------------------
// BuildModuleRegistry – scan AST for module declarations
// -----------------------------------------------------------------------

// BuildModuleRegistry walks the AST and registers every NodeModule found.
func BuildModuleRegistry(root *Node, srcPath string) *ModuleRegistry {
	reg := NewModuleRegistry()
	walkForModules(root, srcPath, reg)
	return reg
}

func walkForModules(n *Node, srcPath string, reg *ModuleRegistry) {
	if n == nil {
		return
	}
	if n.Kind == NodeModule {
		reg.Register(ModuleMeta{
			Name:    n.SVal,
			Version: n.SVal2,
			Path:    srcPath,
		})
	}
	for _, c := range n.Children {
		walkForModules(c, srcPath, reg)
	}
}

// -----------------------------------------------------------------------
// Module resolver
// -----------------------------------------------------------------------

// ModuleResolver finds a module file by name using the search path.
type ModuleResolver struct {
	BaseDirs []string // search order: file dir, ESQL_PATH entries, package dir
}

// NewModuleResolver constructs a resolver with sensible defaults.
// baseDir should be the directory of the importing file.
func NewModuleResolver(baseDir string) *ModuleResolver {
	r := &ModuleResolver{}
	if baseDir != "" {
		r.BaseDirs = append(r.BaseDirs, baseDir)
	}
	// $ESQL_PATH  (OS-native path separator)
	if env := os.Getenv("ESQL_PATH"); env != "" {
		for _, dir := range filepath.SplitList(env) {
			r.BaseDirs = append(r.BaseDirs, dir)
		}
	}
	// ~/.esql/packages
	if home, err := os.UserHomeDir(); err == nil {
		r.BaseDirs = append(r.BaseDirs, filepath.Join(home, ".esql", "packages"))
	}
	return r
}

// Resolve returns the absolute path of the module file or an error.
// It tries <modname>.esql and <modname>/main.esql in each base directory.
func (r *ModuleResolver) Resolve(modName string) (string, error) {
	candidates := []string{
		modName + ".esql",
		filepath.Join(modName, "main.esql"),
		filepath.Join(modName, modName+".esql"),
	}
	for _, base := range r.BaseDirs {
		for _, cand := range candidates {
			p := filepath.Join(base, cand)
			if _, err := os.Stat(p); err == nil {
				abs, _ := filepath.Abs(p)
				return abs, nil
			}
		}
	}
	return "", fmt.Errorf("module %q not found in search path: %v", modName, r.BaseDirs)
}

// -----------------------------------------------------------------------
// Package manager
// -----------------------------------------------------------------------

// PackageEntry is one entry in the local package index.
type PackageEntry struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	SourceURL string `json:"source_url"`
	LocalPath string `json:"local_path"` // resolved absolute path
}

// PackageIndex is the package store on disk (~/.esql/packages/index.json).
type PackageIndex struct {
	Packages []PackageEntry `json:"packages"`
	path     string
}

// packageDir returns the default package storage directory.
func packageDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".esql", "packages"), nil
}

// LoadPackageIndex reads the package index, creating it if missing.
func LoadPackageIndex() (*PackageIndex, error) {
	dir, err := packageDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("package dir: %w", err)
	}
	idxPath := filepath.Join(dir, "index.json")
	idx := &PackageIndex{path: idxPath}
	data, err := os.ReadFile(idxPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return idx, nil // empty index is fine
		}
		return nil, fmt.Errorf("read index: %w", err)
	}
	if err := json.Unmarshal(data, idx); err != nil {
		return nil, fmt.Errorf("parse index: %w", err)
	}
	idx.path = idxPath
	return idx, nil
}

// Save writes the package index to disk.
func (idx *PackageIndex) Save() error {
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(idx.path, data, 0o644)
}

// Find returns the package entry for the given name, or nil.
func (idx *PackageIndex) Find(name string) *PackageEntry {
	for i := range idx.Packages {
		if strings.EqualFold(idx.Packages[i].Name, name) {
			return &idx.Packages[i]
		}
	}
	return nil
}

// Install records or updates a package entry and creates the package directory.
// The actual file download/copy is the caller's responsibility (or can be done
// with the future `--pkg install <name>@<ver> <url>` sub-command).
func (idx *PackageIndex) Install(name, version, sourceURL, esqlContent string) error {
	dir, err := packageDir()
	if err != nil {
		return err
	}
	pkgDir := filepath.Join(dir, name)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		return fmt.Errorf("create package dir: %w", err)
	}
	mainFile := filepath.Join(pkgDir, name+".esql")
	if esqlContent != "" {
		if err := os.WriteFile(mainFile, []byte(esqlContent), 0o644); err != nil {
			return fmt.Errorf("write package file: %w", err)
		}
	}
	entry := PackageEntry{
		Name:      name,
		Version:   version,
		SourceURL: sourceURL,
		LocalPath: mainFile,
	}
	for i, p := range idx.Packages {
		if strings.EqualFold(p.Name, name) {
			idx.Packages[i] = entry
			return idx.Save()
		}
	}
	idx.Packages = append(idx.Packages, entry)
	sort.Slice(idx.Packages, func(i, j int) bool {
		return idx.Packages[i].Name < idx.Packages[j].Name
	})
	return idx.Save()
}

// Remove deletes a package and its directory.
func (idx *PackageIndex) Remove(name string) error {
	dir, err := packageDir()
	if err != nil {
		return err
	}
	pkgDir := filepath.Join(dir, name)
	_ = os.RemoveAll(pkgDir)

	newPkgs := idx.Packages[:0]
	for _, p := range idx.Packages {
		if !strings.EqualFold(p.Name, name) {
			newPkgs = append(newPkgs, p)
		}
	}
	idx.Packages = newPkgs
	return idx.Save()
}

// -----------------------------------------------------------------------
// CLI sub-command dispatcher
// -----------------------------------------------------------------------

// RunPackageManager handles `english-sql --pkg <cmd> [args...]` commands.
// Returns an exit code (0 = success).
func RunPackageManager(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: english-sql pkg <install|list|remove|search|info|update|publish|init> ...")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "  install <name>[@<version>] [url]  Install a package")
		fmt.Fprintln(os.Stderr, "  list                              List installed packages")
		fmt.Fprintln(os.Stderr, "  remove  <name>                    Remove a package")
		fmt.Fprintln(os.Stderr, "  search  <query>                   Search the registry")
		fmt.Fprintln(os.Stderr, "  info    <name>                    Show registry info for a package")
		fmt.Fprintln(os.Stderr, "  update  [name]                    Update one or all packages")
		fmt.Fprintln(os.Stderr, "  publish [manifest.json]           Publish the current package")
		fmt.Fprintln(os.Stderr, "  init                              Create a starter esql.pkg.json")
		return 1
	}
	switch args[0] {
	case "list", "ls":
		return pkgList()
	case "install", "add":
		return pkgInstall(args[1:])
	case "remove", "rm", "uninstall":
		return pkgRemove(args[1:])
	case "search":
		return pkgSearch(args[1:])
	case "info", "show":
		return pkgInfo(args[1:])
	case "update", "upgrade":
		return pkgUpdate(args[1:])
	case "publish":
		return pkgPublish(args[1:])
	case "init":
		return pkgInit(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "pkg: unknown command %q\n", args[0])
		return 1
	}
}

func pkgList() int {
	idx, err := LoadPackageIndex()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pkg list: %v\n", err)
		return 1
	}
	if len(idx.Packages) == 0 {
		fmt.Println("No packages installed.")
		return 0
	}
	fmt.Printf("%-20s %-12s %s\n", "Name", "Version", "Source")
	fmt.Printf("%-20s %-12s %s\n", "────────────────────", "────────────", "──────")
	for _, p := range idx.Packages {
		fmt.Printf("%-20s %-12s %s\n", p.Name, p.Version, p.SourceURL)
	}
	return 0
}

func pkgInstall(args []string) int {
	// Expects: <name>[@<version>] [url-or-content]
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "pkg install: usage: <name>[@<version>] [source-url]")
		return 1
	}
	nameVer := args[0]
	parts := strings.SplitN(nameVer, "@", 2)
	name := parts[0]
	version := ""
	if len(parts) == 2 {
		version = parts[1]
	}
	sourceURL := ""
	if len(args) >= 2 {
		sourceURL = args[1]
	}

	// If no explicit URL, look up in the registry
	if sourceURL == "" {
		regURL := fmt.Sprintf("%s/packages/%s", registryURL(), url.PathEscape(name))
		pkgs, err := registryGET(regURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "pkg install: registry lookup failed: %v\n", err)
			fmt.Fprintln(os.Stderr, "  (provide an explicit URL to install without registry)")
			return 1
		}
		if len(pkgs) == 0 {
			fmt.Fprintf(os.Stderr, "pkg install: package %q not found in registry\n", name)
			return 1
		}
		remote := pkgs[0]
		if version == "" {
			version = remote.Version
		}
		sourceURL = remote.DownloadURL
		fmt.Printf("Found %s@%s in registry\n", remote.Name, remote.Version)
	}
	if version == "" {
		version = "0.1.0"
	}

	// Download content if source is a URL
	esqlContent := ""
	if strings.HasPrefix(sourceURL, "http://") || strings.HasPrefix(sourceURL, "https://") {
		fmt.Printf("Downloading %s@%s ...\n", name, version)
		content, err := downloadURL(sourceURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "pkg install: download failed: %v\n", err)
			return 1
		}
		esqlContent = string(content)
	}

	idx, err := LoadPackageIndex()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pkg install: %v\n", err)
		return 1
	}
	if err := idx.Install(name, version, sourceURL, esqlContent); err != nil {
		fmt.Fprintf(os.Stderr, "pkg install: %v\n", err)
		return 1
	}
	fmt.Printf("Installed %s@%s\n", name, version)
	return 0
}

func pkgRemove(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "pkg remove: usage: <name>")
		return 1
	}
	idx, err := LoadPackageIndex()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pkg remove: %v\n", err)
		return 1
	}
	if err := idx.Remove(args[0]); err != nil {
		fmt.Fprintf(os.Stderr, "pkg remove: %v\n", err)
		return 1
	}
	fmt.Printf("Removed %s\n", args[0])
	return 0
}

// -----------------------------------------------------------------------
// Registry-backed commands: search, info, update, publish, init
// -----------------------------------------------------------------------

func pkgSearch(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "pkg search: usage: <query>")
		return 1
	}
	query := strings.Join(args, " ")
	regURL := fmt.Sprintf("%s/search?q=%s", registryURL(), url.QueryEscape(query))

	pkgs, err := registryGET(regURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pkg search: %v\n", err)
		return 1
	}
	if len(pkgs) == 0 {
		fmt.Printf("No packages found for %q\n", query)
		return 0
	}
	fmt.Printf("%-24s %-12s %s\n", "Name", "Version", "Description")
	fmt.Printf("%-24s %-12s %s\n", strings.Repeat("─", 24), strings.Repeat("─", 12), strings.Repeat("─", 40))
	for _, p := range pkgs {
		desc := p.Description
		if len(desc) > 50 {
			desc = desc[:47] + "..."
		}
		fmt.Printf("%-24s %-12s %s\n", p.Name, p.Version, desc)
	}
	return 0
}

func pkgInfo(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "pkg info: usage: <name>")
		return 1
	}
	name := args[0]
	regURL := fmt.Sprintf("%s/packages/%s", registryURL(), url.PathEscape(name))

	pkgs, err := registryGET(regURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pkg info: %v\n", err)
		return 1
	}
	if len(pkgs) == 0 {
		fmt.Fprintf(os.Stderr, "pkg info: package %q not found in registry\n", name)
		return 1
	}
	p := pkgs[0]
	fmt.Printf("Name:        %s\n", p.Name)
	fmt.Printf("Version:     %s\n", p.Version)
	fmt.Printf("Description: %s\n", p.Description)
	fmt.Printf("Author:      %s\n", p.Author)
	if len(p.Keywords) > 0 {
		fmt.Printf("Keywords:    %s\n", strings.Join(p.Keywords, ", "))
	}
	if p.UpdatedAt != "" {
		fmt.Printf("Updated:     %s\n", p.UpdatedAt)
	}
	fmt.Printf("Download:    %s\n", p.DownloadURL)
	return 0
}

func pkgUpdate(args []string) int {
	idx, err := LoadPackageIndex()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pkg update: %v\n", err)
		return 1
	}
	targets := idx.Packages
	if len(args) > 0 {
		name := args[0]
		entry := idx.Find(name)
		if entry == nil {
			fmt.Fprintf(os.Stderr, "pkg update: %q is not installed\n", name)
			return 1
		}
		targets = []PackageEntry{*entry}
	}
	updated := 0
	for _, pkg := range targets {
		regURL := fmt.Sprintf("%s/packages/%s", registryURL(), url.PathEscape(pkg.Name))
		pkgs, err := registryGET(regURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "pkg update: %s: %v\n", pkg.Name, err)
			continue
		}
		if len(pkgs) == 0 {
			fmt.Printf("  %s: not found in registry, skipping\n", pkg.Name)
			continue
		}
		remote := pkgs[0]
		if remote.Version == pkg.Version {
			fmt.Printf("  %s@%s is up to date\n", pkg.Name, pkg.Version)
			continue
		}
		// Download the updated package
		content, err := downloadURL(remote.DownloadURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  %s: download failed: %v\n", pkg.Name, err)
			continue
		}
		if err := idx.Install(remote.Name, remote.Version, remote.DownloadURL, string(content)); err != nil {
			fmt.Fprintf(os.Stderr, "  %s: install failed: %v\n", pkg.Name, err)
			continue
		}
		fmt.Printf("  %s: %s → %s\n", pkg.Name, pkg.Version, remote.Version)
		updated++
	}
	if updated == 0 {
		fmt.Println("All packages are up to date.")
	} else {
		fmt.Printf("Updated %d package(s).\n", updated)
	}
	return 0
}

func pkgPublish(args []string) int {
	// Token required: $ESQL_REGISTRY_TOKEN
	token := os.Getenv("ESQL_REGISTRY_TOKEN")
	if token == "" {
		fmt.Fprintln(os.Stderr, "pkg publish: ESQL_REGISTRY_TOKEN environment variable is not set")
		fmt.Fprintln(os.Stderr, "  Get a token at https://esql-pkg.dev/account/tokens")
		return 1
	}
	manifestPath := "esql.pkg.json"
	if len(args) > 0 {
		manifestPath = args[0]
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pkg publish: cannot read %s: %v\n", manifestPath, err)
		return 1
	}
	var manifest PkgManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		fmt.Fprintf(os.Stderr, "pkg publish: parse %s: %v\n", manifestPath, err)
		return 1
	}
	if manifest.Name == "" || manifest.Version == "" {
		fmt.Fprintln(os.Stderr, "pkg publish: manifest must have name and version")
		return 1
	}

	// Read main entry file
	mainFile := manifest.Main
	if mainFile == "" {
		mainFile = manifest.Name + ".esql"
	}
	mainContent, err := os.ReadFile(mainFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pkg publish: cannot read main file %s: %v\n", mainFile, err)
		return 1
	}

	payload := map[string]string{
		"name":        manifest.Name,
		"version":     manifest.Version,
		"description": manifest.Description,
		"author":      manifest.Author,
		"license":     manifest.License,
		"source":      string(mainContent),
	}
	body, _ := json.Marshal(payload)

	client := &http.Client{Timeout: 30 * time.Second}
	reqURL := fmt.Sprintf("%s/packages", registryURL())
	req, _ := http.NewRequest(http.MethodPost, reqURL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pkg publish: request failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		fmt.Fprintf(os.Stderr, "pkg publish: registry returned %d: %s\n", resp.StatusCode, string(respBody))
		return 1
	}
	fmt.Printf("Published %s@%s to %s\n", manifest.Name, manifest.Version, registryURL())
	return 0
}

func pkgInit(_ []string) int {
	path := "esql.pkg.json"
	if _, err := os.Stat(path); err == nil {
		fmt.Fprintf(os.Stderr, "pkg init: %s already exists\n", path)
		return 1
	}
	manifest := PkgManifest{
		Name:        "my-package",
		Version:     "0.1.0",
		Description: "A brief description of my package",
		Author:      "",
		Keywords:    []string{"esql"},
		Main:        "my-package.esql",
		License:     "MIT",
	}
	data, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(path, append(data, '\n'), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "pkg init: %v\n", err)
		return 1
	}
	fmt.Printf("Created %s\n", path)
	fmt.Println("Edit the file, then run: english-sql pkg publish")
	return 0
}

// -----------------------------------------------------------------------
// Registry HTTP helpers
// -----------------------------------------------------------------------

func registryGET(rawURL string) ([]RegistryPackage, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Get(rawURL)
	if err != nil {
		return nil, fmt.Errorf("registry request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil // empty result
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("registry returned %d: %s", resp.StatusCode, string(body))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	// The registry may return either a single object or an array.
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] == '{' {
		var single RegistryPackage
		if err := json.Unmarshal(body, &single); err != nil {
			return nil, fmt.Errorf("parse response: %w", err)
		}
		return []RegistryPackage{single}, nil
	}
	var list []RegistryPackage
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	return list, nil
}

func downloadURL(rawURL string) ([]byte, error) {
	if rawURL == "" {
		return nil, fmt.Errorf("no download URL")
	}
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Get(rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 5<<20)) // 5 MB cap
}

// -----------------------------------------------------------------------
// Module validation
// -----------------------------------------------------------------------

// CheckModuleDeclarations validates that a file uses at most one module
// declaration and that module names are valid identifiers.
func CheckModuleDeclarations(root *Node) []Diagnostic {
	var diags []Diagnostic
	var count int
	walkModuleCheck(root, &count, &diags)
	return diags
}

func walkModuleCheck(n *Node, count *int, out *[]Diagnostic) {
	if n == nil {
		return
	}
	if n.Kind == NodeModule {
		*count++
		if *count > 1 {
			*out = append(*out, Diagnostic{
				Severity: DiagError,
				Line:     n.Line,
				Col:      n.Col,
				Message:  "duplicate module declaration",
			})
		}
		if strings.ContainsAny(n.SVal, "/\\.,;:!@#$%^&*()") {
			*out = append(*out, Diagnostic{
				Severity: DiagWarning,
				Line:     n.Line,
				Col:      n.Col,
				Message:  fmt.Sprintf("module name %q contains unusual characters", n.SVal),
			})
		}
	}
	for _, c := range n.Children {
		walkModuleCheck(c, count, out)
	}
}
