// Package loader resolves module imports and links them into a flat program
// suitable for single-pass compilation to the VM.
package loader

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/desugar"
	"github.com/dalurness/clank/internal/lexer"
	"github.com/dalurness/clank/internal/parser"
	"github.com/dalurness/clank/internal/pkg"
)

// ResolveModulePath resolves a module path (e.g. ["utils", "strings"]) to an
// absolute file path, relative to the given base directory.
// Tries: baseDir/utils/strings.clk (directory-based), then baseDir/utils.strings.clk (flat).
func ResolveModulePath(modPath []string, baseDir string) (string, error) {
	// Directory-based: utils/strings.clk
	parts := append(modPath[:len(modPath)-1:len(modPath)-1], modPath[len(modPath)-1]+".clk")
	dirBased := filepath.Join(append([]string{baseDir}, parts...)...)
	if _, err := os.Stat(dirBased); err == nil {
		abs, _ := filepath.Abs(dirBased)
		return abs, nil
	}

	// Flat file: utils.strings.clk
	flatBased := filepath.Join(baseDir, strings.Join(modPath, ".")+".clk")
	if _, err := os.Stat(flatBased); err == nil {
		abs, _ := filepath.Abs(flatBased)
		return abs, nil
	}

	tried := dirBased
	if flatBased != dirBased {
		tried += " and " + flatBased
	}
	return "", fmt.Errorf("module '%s' not found (tried %s)", strings.Join(modPath, "."), tried)
}

// LinkResult is the output of linking: a flat program with all imports resolved.
type LinkResult struct {
	Program  *ast.Program
	Error    error
	Packages map[string]*pkg.ResolvedDep // by the label that starts their files' names in locations
}

// PackageOf returns the package a location's file belongs to, or nil when it
// is one of the project's own.
func (r LinkResult) PackageOf(file string) *pkg.ResolvedDep {
	label, _, _ := strings.Cut(file, ":")
	return r.Packages[label]
}

// Link resolves all `use` declarations in a program by loading imported modules
// and merging their top-levels into a single flat program. The baseDir is used
// to resolve relative module paths.
func Link(program *ast.Program, baseDir string) LinkResult {
	return LinkWithPackages(program, baseDir, nil)
}

// PackageSource resolves the project's external packages. The loader calls
// it at most once, and only when the program imports an external package, so
// programs without such imports never touch the lock file or the network.
type PackageSource func() (*pkg.PackageResolution, error)

// LinkWithPackages is like Link but also resolves `use &name` imports from
// external packages. Each package's source files share one flat namespace,
// reached through the import name (or a user-supplied alias), and each
// package sees only the packages its own manifest declares. A nil source
// means the program doesn't belong to a project.
func LinkWithPackages(program *ast.Program, baseDir string, packages PackageSource) LinkResult {
	l := &linker{
		baseDir:       baseDir,
		loaded:        make(map[string]bool),
		loading:       make(map[string]bool),
		pubMap:        make(map[string]map[string]bool),
		typeMap:       make(map[string]map[string][]string),
		funcMap:       make(map[string]map[string]string),
		packageSource: packages,
		packages:      make(map[string]*loadedPackage),
		labels:        make(map[string]*pkg.ResolvedDep),
		typeNames:     make(map[string]map[symbol]string),
		decls:         make(map[string][]*declNode),
		fixed:         make(map[string]*declNode),
		entryTypes:    make(map[symbol]bool),
		entryFuncs:    make(map[string]bool),
	}

	result, err := l.link(program, baseDir)
	if err != nil {
		return LinkResult{Error: err}
	}
	return LinkResult{Program: result, Packages: l.labels}
}

type linker struct {
	baseDir       string
	loaded        map[string]bool                // absolute path → fully loaded (local files)
	loading       map[string]bool                // absolute path → currently being loaded (cycle detection)
	loadChain     []string                       // current import chain for error messages
	pubMap        map[string]map[string]bool     // absolute path → pub names (per local file)
	typeMap       map[string]map[string][]string // absolute path → type → ctors (per local file)
	funcMap       map[string]map[string]string   // absolute path → exported function → linked name (per local file)
	packageSource PackageSource
	resolution    *pkg.PackageResolution       // result of packageSource, once called
	packages      map[string]*loadedPackage    // package ID → loaded external package
	labels        map[string]*pkg.ResolvedDep  // prefixes given to packages' private names
	typeNames     map[string]map[symbol]string // absolute path → type-like name it declares → linked name
	decls         map[string][]*declNode       // type-like declarations so far, by written name
	fixed         map[string]*declNode         // who declared each of sharedNames
	entryTypes    map[symbol]bool              // types and constructors of the entry file
	entryFuncs    map[string]bool              // functions of the entry file
	collected     []ast.TopLevel               // top-levels collected from all modules
}

func (l *linker) link(program *ast.Program, currentDir string) (*ast.Program, error) {
	entry := &sourceFile{dir: currentDir, label: entryLabel, owner: "your program", names: map[string]string{}, tops: program.TopLevels}
	imports := false
	for _, tl := range program.TopLevels {
		switch d := tl.(type) {
		case ast.TopUseDecl:
			imports = true
			if d.Loc.File != "" {
				entry.file, _ = filepath.Abs(d.Loc.File)
			}
		case ast.TopDefinition:
			if isBuiltin(d.Name) {
				// Other files still mean the builtin.
				entry.names[d.Name] = entry.label + "::" + d.Name
			} else {
				l.entryFuncs[d.Name] = true
				entry.names[d.Name] = d.Name
			}
		}
	}
	if !imports {
		return program, nil
	}
	// The entry file comes first, so that its types keep their names.
	if err := l.declareTypes([]*sourceFile{entry}, nil); err != nil {
		return nil, err
	}

	// Recursively load all imported modules
	for _, tl := range program.TopLevels {
		useDecl, ok := tl.(ast.TopUseDecl)
		if !ok {
			continue
		}
		if useDecl.External {
			if _, err := l.importPackage(useDecl.Path[0], nil); err != nil {
				return nil, err
			}
			continue
		}
		if err := l.loadModule(useDecl.Path, entry.file, currentDir); err != nil {
			return nil, err
		}
	}

	// Expand use declarations: importing a type name also imports its constructors
	expanded, err := l.expandImports(program.TopLevels, l.modulesFor(entry.file, currentDir))
	if err != nil {
		return nil, err
	}
	entry.tops = expanded
	if err := l.resolveUses(entry); err != nil {
		return nil, err
	}
	if err := entry.checkImports(); err != nil {
		return nil, err
	}
	if expanded, err = l.bindImports(entry); err != nil {
		return nil, err
	}
	if err := l.checkEntryTypes(expanded); err != nil {
		return nil, err
	}

	// Build the flat program: imported module top-levels first, then original program
	var merged []ast.TopLevel
	merged = append(merged, l.collected...)
	merged = append(merged, expanded...)

	return &ast.Program{TopLevels: merged}, nil
}

// expandImports rewrites use declarations:
//  1. For qualified imports (no parens), fills in the import list with all
//     pub names from the resolved module.
//  2. For any import, if a type name is imported, adds its constructors.
//
// Imports of external packages are left for bindImports. find locates the
// file of a local module.
func (l *linker) expandImports(topLevels []ast.TopLevel, find func(modPath []string) (string, error)) ([]ast.TopLevel, error) {
	result := make([]ast.TopLevel, 0, len(topLevels))
	for _, tl := range topLevels {
		useDecl, ok := tl.(ast.TopUseDecl)
		if !ok {
			result = append(result, tl)
			continue
		}

		if useDecl.External {
			result = append(result, tl) // handled by bindImports
			continue
		}
		absPath, err := find(useDecl.Path)
		if err != nil {
			result = append(result, tl)
			continue
		}
		pubNames := l.pubMap[absPath]
		typeCtors := l.typeMap[absPath]
		origin := "module '" + strings.Join(useDecl.Path, ".") + "'"

		// Selective imports must name actual exports — catching this here
		// beats an opaque failure at runtime.
		if pubNames != nil {
			for _, imp := range useDecl.Imports {
				if !pubNames[imp.Name] {
					return nil, noExportError(origin, imp.Name, pubNames)
				}
			}
		}

		// For qualified imports, populate the import list with all pub names
		if useDecl.Qualified && len(useDecl.Imports) == 0 {
			for name := range pubNames {
				useDecl.Imports = append(useDecl.Imports, ast.ImportItem{Name: name})
			}
		}

		// Expand type imports: importing a type name includes its constructors
		if typeCtors != nil {
			existing := make(map[string]bool)
			for _, imp := range useDecl.Imports {
				existing[imp.Name] = true
			}

			var expanded []ast.ImportItem
			for _, imp := range useDecl.Imports {
				expanded = append(expanded, imp)
				if ctors, ok := typeCtors[imp.Name]; ok {
					for _, ctor := range ctors {
						if !existing[ctor] {
							expanded = append(expanded, ast.ImportItem{Name: ctor})
							existing[ctor] = true
						}
					}
				}
			}
			useDecl.Imports = expanded
		}

		result = append(result, useDecl)
	}
	return result, nil
}

// localModule finds a local module's file for the file importer in currentDir.
// A file never imports itself: test/dates.clk that imports dates means
// src/dates.clk.
func (l *linker) localModule(modPath []string, importer, currentDir string) (string, error) {
	var self string
	for _, dir := range append([]string{currentDir}, moduleDirs(l.baseDir)...) {
		if path, err := ResolveModulePath(modPath, dir); err == nil {
			if path != importer {
				return path, nil
			}
			self = path
		}
	}
	if self != "" {
		return "", fmt.Errorf("circular import detected: %s imports itself", filepath.Base(self))
	}
	return ResolveLocalModule(modPath, l.baseDir)
}

func (l *linker) modulesFor(importer, currentDir string) func([]string) (string, error) {
	return func(modPath []string) (string, error) { return l.localModule(modPath, importer, currentDir) }
}

// moduleDirs lists where a local module may be: the entry file's directory,
// then the src/ directory and the root of the project (where clank.pkg is),
// so that a file under test/ can import what it tests.
func moduleDirs(baseDir string) []string {
	dirs := []string{baseDir}
	if manifest := pkg.FindManifest(baseDir); manifest != "" {
		root := filepath.Dir(manifest)
		dirs = append(dirs, filepath.Join(root, "src"), root)
	}
	return dirs
}

// ResolveLocalModule finds a module in the first of moduleDirs that has it.
func ResolveLocalModule(modPath []string, baseDir string) (string, error) {
	for _, dir := range moduleDirs(baseDir) {
		if path, err := ResolveModulePath(modPath, dir); err == nil {
			return path, nil
		}
	}
	return ResolveModulePath(modPath, baseDir)
}

func (l *linker) loadModule(modPath []string, importer, currentDir string) error {
	// No fallthrough to external packages — those require the `&` sigil.
	// This keeps local and external namespaces visually distinct at every
	// call site.
	absPath, err := l.localModule(modPath, importer, currentDir)
	if err != nil {
		return l.enrichNotFound(err, modPath)
	}

	// Already fully loaded — skip
	if l.loaded[absPath] {
		return nil
	}

	// Currently being loaded — circular import
	if l.loading[absPath] {
		chain := append(l.loadChain, filepath.Base(absPath))
		return fmt.Errorf("circular import detected: %s", strings.Join(chain, " → "))
	}

	// Mark as loading and track the chain
	l.loading[absPath] = true
	l.loadChain = append(l.loadChain, filepath.Base(absPath))

	// Read, lex, parse
	source, err := os.ReadFile(absPath)
	if err != nil {
		return fmt.Errorf("cannot read module '%s': %v", absPath, err)
	}

	tokens, lexErr := lexer.LexNamed(string(source), displayPath(absPath, l.baseDir))
	if lexErr != nil {
		return fmt.Errorf("lex error in module '%s': %d:%d: %s", absPath, lexErr.Location.Line, lexErr.Location.Col, lexErr.Message)
	}

	program, parseErr := parser.Parse(tokens)
	if parseErr != nil {
		return fmt.Errorf("parse error in module '%s': %d:%d: %s", absPath, parseErr.Location.Line, parseErr.Location.Col, parseErr.Message)
	}

	// Desugar definition bodies
	for i, tl := range program.TopLevels {
		switch decl := tl.(type) {
		case ast.TopDefinition:
			decl.Body = desugar.Desugar(decl.Body)
			program.TopLevels[i] = decl
		case ast.TopImplBlock:
			methods := make([]ast.ImplMethod, len(decl.Methods))
			for j, m := range decl.Methods {
				methods[j] = ast.ImplMethod{Name: m.Name, Body: desugar.Desugar(m.Body)}
			}
			decl.Methods = methods
			program.TopLevels[i] = decl
		case ast.TopTestDecl:
			decl.Body = desugar.Desugar(decl.Body)
			program.TopLevels[i] = decl
		}
	}

	modDir := filepath.Dir(absPath)

	// Track pub names and type→constructor mappings for this module
	pubNames, typeConstructors := exportsOf(program)
	names, exported := map[string]string{}, map[string]string{}
	for _, tl := range program.TopLevels {
		if d, ok := tl.(ast.TopDefinition); ok {
			names[d.Name] = linkLabel(displayPath(absPath, l.baseDir)) + "::" + d.Name
			if d.Pub {
				exported[d.Name] = names[d.Name]
			}
		}
	}
	l.funcMap[absPath] = exported
	l.pubMap[absPath] = pubNames
	l.typeMap[absPath] = typeConstructors

	// Recursively load this module's imports first
	for _, tl := range program.TopLevels {
		useDecl, ok := tl.(ast.TopUseDecl)
		if !ok {
			continue
		}
		if useDecl.External {
			if _, err := l.importPackage(useDecl.Path[0], nil); err != nil {
				return err
			}
			continue
		}
		if err := l.loadModule(useDecl.Path, absPath, modDir); err != nil {
			return err
		}
	}

	// Expand type imports in this module's use declarations
	expandedTLs, err := l.expandImports(program.TopLevels, l.modulesFor(absPath, modDir))
	if err != nil {
		return err
	}
	display := displayPath(absPath, l.baseDir)
	file := &sourceFile{
		path: absPath, file: absPath, dir: modDir, label: linkLabel(display), owner: "module '" + display + "'",
		names: names, tops: expandedTLs,
	}
	if err := l.resolveUses(file); err != nil {
		return err
	}
	if err := l.declareTypes([]*sourceFile{file}, nil); err != nil {
		return err
	}
	if expandedTLs, err = l.bindImports(file); err != nil {
		return err
	}

	// Add this module's top-levels (skip mod/test declarations)
	for _, tl := range expandedTLs {
		switch tl.(type) {
		case ast.TopModDecl:
			continue
		case ast.TopUseDecl:
			// Keep use declarations — the compiler handles name aliasing
			l.collected = append(l.collected, tl)
		case ast.TopTestDecl:
			continue
		default:
			l.collected = append(l.collected, tl)
		}
	}

	// Done loading — move from loading to loaded, pop the chain
	delete(l.loading, absPath)
	l.loadChain = l.loadChain[:len(l.loadChain)-1]
	l.loaded[absPath] = true

	return nil
}

// displayPath renders a source path relative to the project root when it
// lies inside it, for compact file names in error locations.
func displayPath(absPath, baseDir string) string {
	if baseDir != "" {
		if rel, err := filepath.Rel(baseDir, absPath); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(absPath)
}

// enrichNotFound wraps a plain "module not found" error with a list of
// available dep packages, so a user who meant `use &foo` gets a concrete
// hint instead of just "we tried these two files and neither existed."
func (l *linker) enrichNotFound(err error, modPath []string) error {
	if l.packageSource == nil {
		return err
	}
	if l.resolution == nil {
		// Best effort: this error is about the missing module, so problems
		// with the packages stay out of it.
		res, resErr := l.packageSource()
		if resErr != nil {
			return err
		}
		l.resolution = res
	}
	available := sortedNames(l.resolution.Imports)
	if len(available) == 0 {
		return err
	}
	enriched := fmt.Errorf("%v\n  available packages: %s", err, strings.Join(available, ", "))
	if slices.Contains(available, modPath[0]) {
		enriched = fmt.Errorf("%v\nhint: did you mean `use &%s`?", enriched, modPath[0])
	}
	return enriched
}

// packageSrcRoot walks up from a package source file to find the src/
// directory that contains it. Falls back to the file's own directory when
// no src/ segment exists (shouldn't happen for discovered package files).
func packageSrcRoot(file string) string {
	dir := filepath.Dir(file)
	for d := dir; ; {
		if filepath.Base(d) == "src" {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return dir
		}
		d = parent
	}
}
