package loader

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/desugar"
	"github.com/dalurness/clank/internal/lexer"
	"github.com/dalurness/clank/internal/parser"
	"github.com/dalurness/clank/internal/pkg"
	"github.com/dalurness/clank/internal/token"
)

// A linked program is one flat list of definitions, so two files that both
// define `helper` would overwrite each other. To keep them apart, every
// function outside the entry file is linked under a name no source file can
// spell, such as `strx::pad` for a package or `utils.clk::pad` for a local
// module, and references are rewritten to match while each file's own
// imports and local variables are still known. Types, constructors, effects
// and interfaces get such a name only when theirs is taken; see
// declareTypes. ast.SourceName recovers the written name for output.

// loadedPackage is an external package whose files have been read.
type loadedPackage struct {
	dep        *pkg.ResolvedDep
	label      string
	pubs       map[string]bool              // everything the package exports
	types      map[string][]string          // exported type → constructors
	funcs      map[string]string            // exported function → linked name
	fileFuncs  map[string]map[string]string // file → its exported functions → linked names
	typeNames  map[symbol]string            // exported type, constructor, effect... → linked name
	shared     map[symbol]string            // type-like names its files see → linked names
	exportedBy map[string]string            // export → the file that defines it
	imported   bool                         // another file already relies on typeNames
}

// importPackage loads the package that from (nil for the project itself)
// imports as name.
func (l *linker) importPackage(name string, from *loadedPackage) (*loadedPackage, error) {
	if l.resolution == nil {
		if l.packageSource == nil {
			return nil, fmt.Errorf(
				"external package '%s' not resolved: no dependencies are installed, because there is no clank.pkg here or in a parent directory\nhint: run `clank pkg init`, then `clank pkg add <user/repo or ./path>`", name)
		}
		res, err := l.packageSource()
		if err != nil {
			return nil, fmt.Errorf("cannot load the packages of this project (importing '%s'): %w", name, err)
		}
		l.resolution = res
	}
	imports := l.resolution.Imports
	if from != nil {
		imports = from.dep.Imports
	}
	id, ok := imports[name]
	if !ok {
		return nil, l.undeclaredPackageError(name, from, imports)
	}
	if p := l.packages[id]; p != nil {
		return p, nil
	}
	return l.loadPackage(l.resolution.Find(id))
}

// undeclaredPackageError explains an import that the importing manifest
// doesn't declare.
func (l *linker) undeclaredPackageError(name string, from *loadedPackage, imports map[string]string) error {
	if from != nil {
		return fmt.Errorf("package '%s' uses '&%s', but its clank.pkg doesn't declare that dependency\nhint: this has to be fixed in '%s' itself", from.dep.Name, name, from.dep.Name)
	}
	if l.resolution.DevOnly[name] {
		return fmt.Errorf("external package '%s' is declared in [dev-deps], which only `clank test` can use\nhint: move it to [deps] if the program itself needs it", name)
	}
	for _, p := range l.resolution.Packages {
		if p.Name != name {
			continue
		}
		target := p.Path
		if p.Commit != "" {
			target = strings.TrimPrefix(p.ID, "github.com/")
		}
		if names := l.importedAs(p.ID); names != "" {
			return fmt.Errorf("external package '%s' is imported under another name in clank.pkg\nhint: write `use &%s`", name, names)
		}
		return fmt.Errorf("external package '%s' is not declared in clank.pkg; it is only present because another dependency uses it\nhint: run `clank pkg add %s` to depend on it directly", name, target)
	}
	available := sortedNames(imports)
	if len(available) == 0 {
		return fmt.Errorf("external package '%s' not resolved: no dependencies are installed\nhint: run `clank pkg add <user/repo or ./path>`", name)
	}
	return fmt.Errorf("external package '%s' not found\n  available: %s\nhint: run `clank pkg add <user/repo or ./path>` to add it, or check the spelling", name, strings.Join(available, ", "))
}

func (l *linker) importedAs(id string) string {
	for _, name := range sortedNames(l.resolution.Imports) {
		if l.resolution.Imports[name] == id {
			return name
		}
	}
	return ""
}

// packageDisplayPath renders a package source file as "pkg:src/file.clk" —
// the absolute cache path would be noise in error locations.
func packageDisplayPath(dep *pkg.ResolvedDep, label, absPath string) string {
	return label + ":" + packageRelPath(dep, absPath)
}

func packageRelPath(dep *pkg.ResolvedDep, absPath string) string {
	if rel, err := filepath.Rel(dep.Path, absPath); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(absPath)
}

// newLabel picks the prefix for a package's linked names: its own name, or
// its full address when another package already took that.
func (l *linker) newLabel(dep *pkg.ResolvedDep) string {
	label := dep.Name
	if l.labels[label] {
		label = linkLabel(dep.ID)
	}
	l.labels[label] = true
	return label
}

// fileLabel is the prefix for names private to one file of the package.
func (p *loadedPackage) fileLabel(absPath string) string {
	return linkLabel(packageDisplayPath(p.dep, p.label, absPath))
}

// loadPackage reads every .clk file of a package and merges their exports
// into one flat namespace.
//
// Two passes: first parse every file and register its symbols, then resolve
// each file's own imports. The split matters because package files may
// import each other in any order, and may import other external packages
// that import this one back.
func (l *linker) loadPackage(dep *pkg.ResolvedDep) (*loadedPackage, error) {
	p := &loadedPackage{
		dep: dep, label: l.newLabel(dep),
		pubs: map[string]bool{}, types: map[string][]string{},
		funcs: map[string]string{}, fileFuncs: map[string]map[string]string{}, typeNames: map[symbol]string{},
	}
	l.packages[dep.ID] = p // before recursing, so mutual imports terminate

	type parsedFile struct {
		path    string
		program *ast.Program
		names   map[string]string // functions this file can see → linked names
	}
	var parsed []*parsedFile
	pubOrigin := map[string]string{} // export → the file that defines it
	p.exportedBy = pubOrigin
	definedIn := map[string][]string{} // function → files that define it

	// ── Pass 1: parse, desugar, and register every file's symbols ──
	for _, absPath := range dep.Files {
		program, err := parsePackageFile(dep, p.label, absPath)
		if err != nil {
			return nil, err
		}
		filePubs, fileTypes := exportsOf(program)
		for _, name := range sortedNames(filePubs) {
			if other, exists := pubOrigin[name]; exists {
				return nil, fmt.Errorf(
					"duplicate export '%s' in package '%s'\n  first:  %s\n  second: %s\nhint: rename one, mark it private, or choose a more specific name",
					name, dep.Name, other, absPath)
			}
			pubOrigin[name] = absPath
			p.pubs[name] = true
		}
		for name, ctors := range fileTypes {
			p.types[name] = ctors
		}
		// A package that is imported by one it imports itself needs these
		// before declareTypes gets to them.
		file := &sourceFile{path: absPath, label: p.fileLabel(absPath)}
		for _, tl := range program.TopLevels {
			names := typeNamesOf(tl)
			n, _ := newNode(file, tl, names)
			for _, sym := range symbolsOf(names) {
				if filePubs[sym.name] {
					p.typeNames[sym] = n.prefix + sym.name
				}
			}
		}
		for _, tl := range program.TopLevels {
			if d, ok := tl.(ast.TopDefinition); ok {
				definedIn[d.Name] = append(definedIn[d.Name], absPath)
			}
		}
		// Register per-file maps so imports between package files expand
		// normally.
		l.pubMap[absPath] = filePubs
		l.typeMap[absPath] = fileTypes
		l.loaded[absPath] = true
		parsed = append(parsed, &parsedFile{path: absPath, program: program})
	}

	// Files of one package see each other's functions. When several files
	// have a private function of the same name, each gets its own.
	shared := map[string]string{}
	perFile := map[string]map[string]string{}
	for name, files := range definedIn {
		for _, file := range files {
			linked := p.label + "::" + name
			exported := pubOrigin[name] == file
			if len(files) > 1 && !exported {
				linked = p.fileLabel(file) + "::" + name
			} else {
				shared[name] = linked
			}
			if perFile[file] == nil {
				perFile[file] = map[string]string{}
			}
			perFile[file][name] = linked
			if exported {
				p.funcs[name] = linked
				if p.fileFuncs[file] == nil {
					p.fileFuncs[file] = map[string]string{}
				}
				p.fileFuncs[file][name] = linked
			}
		}
	}
	for _, pf := range parsed {
		pf.names = map[string]string{}
		for name, linked := range shared {
			pf.names[name] = linked
		}
		for name, linked := range perFile[pf.path] {
			pf.names[name] = linked
		}
	}

	// ── Pass 2: resolve each file's own imports, then collect ──
	var files []*sourceFile
	for _, pf := range parsed {
		fileDir := filepath.Dir(pf.path)
		srcRoot := packageSrcRoot(pf.path)
		for _, tl := range pf.program.TopLevels {
			useDecl, ok := tl.(ast.TopUseDecl)
			if !ok {
				continue
			}
			if useDecl.External {
				if _, err := l.importPackage(useDecl.Path[0], p); err != nil {
					return nil, err
				}
				continue
			}
			if p.moduleFile(useDecl.Path, pf.path) == "" {
				return nil, fmt.Errorf("package file '%s' imports module '%s', which is not part of package '%s'",
					packageDisplayPath(dep, p.label, pf.path), strings.Join(useDecl.Path, "."), dep.Name)
			}
		}

		tops, err := l.expandImports(pf.program.TopLevels, func(modPath []string) (string, error) {
			if path, err := ResolveModulePath(modPath, fileDir); err == nil {
				return path, nil
			}
			return ResolveModulePath(modPath, srcRoot)
		})
		if err != nil {
			return nil, err
		}
		files = append(files, &sourceFile{
			path: pf.path, dir: fileDir, own: p, names: pf.names, tops: tops,
			label: p.fileLabel(pf.path), owner: "package '" + p.label + "'",
		})
	}
	for _, f := range files {
		// Filled by declareTypes; files that import f hold on to it.
		f.types = map[symbol]string{}
		l.typeNames[f.path] = f.types
	}
	for _, f := range files {
		if err := l.resolveUses(f); err != nil {
			return nil, err
		}
	}
	if err := l.declareTypes(files, p); err != nil {
		return nil, err
	}
	for _, f := range files {
		tops, err := l.bindImports(f)
		if err != nil {
			return nil, err
		}
		for _, tl := range tops {
			switch tl.(type) {
			case ast.TopModDecl, ast.TopTestDecl:
				continue
			default:
				l.collected = append(l.collected, tl)
			}
		}
	}
	return p, nil
}

func parsePackageFile(dep *pkg.ResolvedDep, label, absPath string) (*ast.Program, error) {
	source, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("cannot read package file '%s': %v", absPath, err)
	}
	tokens, lexErr := lexer.LexNamed(string(source), packageDisplayPath(dep, label, absPath))
	if lexErr != nil {
		return nil, fmt.Errorf("lex error in package file '%s': %s", absPath, lexErr.Message)
	}
	program, parseErr := parser.Parse(tokens)
	if parseErr != nil {
		return nil, fmt.Errorf("parse error in package file '%s': %s", absPath, parseErr.Message)
	}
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
		}
	}
	return program, nil
}

// exportsOf collects a file's pub names, and its pub types' constructors.
func exportsOf(program *ast.Program) (pubs map[string]bool, types map[string][]string) {
	pubs = map[string]bool{}
	types = map[string][]string{}
	for _, tl := range program.TopLevels {
		switch d := tl.(type) {
		case ast.TopDefinition:
			if d.Pub {
				pubs[d.Name] = true
			}
		case ast.TopTypeDecl:
			if d.Pub {
				pubs[d.Name] = true
				var ctors []string
				for _, v := range d.Variants {
					pubs[v.Name] = true
					ctors = append(ctors, v.Name)
				}
				types[d.Name] = ctors
			}
		case ast.TopEffectDecl:
			if d.Pub {
				pubs[d.Name] = true
				var ops []string
				for _, op := range d.Ops {
					pubs[op.Name] = true
					ops = append(ops, op.Name)
				}
				types[d.Name] = ops
			}
		case ast.TopEffectAlias:
			if d.Pub {
				pubs[d.Name] = true
			}
		case ast.TopInterfaceDecl:
			if d.Pub {
				pubs[d.Name] = true
				var methods []string
				for _, m := range d.Methods {
					pubs[m.Name] = true
					methods = append(methods, m.Name)
				}
				types[d.Name] = methods
			}
		}
	}
	return pubs, types
}

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// moduleFile resolves a `use a.b` between files of the package. It returns
// "" when no file of the package matches.
func (p *loadedPackage) moduleFile(modPath []string, fromFile string) string {
	for _, dir := range []string{filepath.Dir(fromFile), packageSrcRoot(fromFile)} {
		if abs, err := ResolveModulePath(modPath, dir); err == nil {
			for _, f := range p.dep.Files {
				if f == abs {
					return abs
				}
			}
		}
	}
	return ""
}

// sourceFile is one file on its way into the linked program.
type sourceFile struct {
	path  string            // empty for the entry file
	dir   string            // where its local imports are resolved from
	label string            // prefix of its private linked names
	owner string            // who it belongs to, for messages
	own   *loadedPackage    // the package it is part of, nil for the project
	names map[string]string // its own (or its package's) functions → linked names
	tops  []ast.TopLevel
	uses  []boundUse
	types map[symbol]string // every type-like name it declares → linked name

	foreign map[symbol]bool // as typeScope.foreign
}

// boundUse is a use declaration connected to the file or package it names.
type boundUse struct {
	use    ast.TopUseDecl
	origin string
	pubs   map[string]bool
	funcs  map[string]string // exported functions → linked names
	types  map[symbol]string // exported type-like names → linked names
}

// resolveUses connects a file's use declarations to their targets and lists
// everything they import.
func (l *linker) resolveUses(f *sourceFile) error {
	f.uses = nil
	for _, tl := range f.tops {
		use, ok := tl.(ast.TopUseDecl)
		if !ok {
			continue
		}
		u := boundUse{use: use, origin: "module '" + strings.Join(use.Path, ".") + "'"}
		switch {
		case use.External:
			target, err := l.importPackage(use.Path[0], f.own)
			if err != nil {
				return err
			}
			u.origin = "package '" + use.Path[0] + "'"
			u.pubs, u.funcs, u.types = target.pubs, target.funcs, target.typeNames
			target.imported = true
			if u.use, err = expandPackageUse(use, target, u.origin); err != nil {
				return err
			}
		case f.own != nil:
			path := f.own.moduleFile(use.Path, f.path)
			u.pubs, u.funcs, u.types = l.pubMap[path], f.own.fileFuncs[path], l.typeNames[path]
		default:
			path, err := l.localModule(use.Path, f.dir)
			if err != nil {
				return err
			}
			u.pubs, u.funcs, u.types = l.pubMap[path], l.funcMap[path], l.typeNames[path]
		}
		f.uses = append(f.uses, u)
	}
	return nil
}

// bindImports connects one file's references to what they mean: its own
// definitions, then its imports, then builtins. Imported functions and
// renamed types are bound directly to their linked names and leave the use
// declaration; what remains in it is handled by the checker and compiler.
func (l *linker) bindImports(f *sourceFile) ([]ast.TopLevel, error) {
	b := &binder{names: map[string]string{}, scope: f.scope()}
	for _, u := range f.uses {
		for _, imp := range u.use.Imports {
			if linked, isFunc := u.funcs[imp.Name]; isFunc && !u.use.Qualified {
				b.names[localName(imp)] = linked
			}
		}
	}
	// The file's own definitions win over imported names.
	for name, linked := range f.names {
		b.names[name] = linked
	}
	if f.path != "" {
		// The entry file's functions keep their names, so a reference to
		// one from another file has to be made to miss.
		b.hidden, b.hiddenLabel = l.entryFuncs, f.label
	}

	var out []ast.TopLevel
	next := 0
	for _, tl := range f.tops {
		if _, ok := tl.(ast.TopUseDecl); !ok {
			out = append(out, b.topLevel(tl))
			continue
		}
		u := f.uses[next]
		next++
		var rest []ast.ImportItem
		for _, imp := range u.use.Imports {
			_, isFunc := u.funcs[imp.Name]
			renamed := false
			for _, value := range []bool{false, true} {
				linked := u.types[symbol{imp.Name, value}]
				renamed = renamed || (linked != "" && linked != imp.Name)
			}
			if !isFunc && !renamed {
				rest = append(rest, imp)
			}
		}
		if u.use.Imports = rest; len(rest) > 0 {
			out = append(out, u.use)
		}
	}
	return out, b.err
}

func localName(imp ast.ImportItem) string {
	if imp.Alias != "" {
		return imp.Alias
	}
	return imp.Name
}

func qualifierName(use ast.TopUseDecl) string {
	if use.Qualifier != "" {
		return use.Qualifier
	}
	return use.Path[len(use.Path)-1]
}

// expandPackageUse checks a use declaration's names against a package's
// exports, lists all of them for a qualified import, and adds the
// constructors of imported types.
func expandPackageUse(use ast.TopUseDecl, target *loadedPackage, origin string) (ast.TopUseDecl, error) {
	if use.Qualified {
		use.Imports = nil
		for _, name := range sortedNames(target.pubs) {
			use.Imports = append(use.Imports, ast.ImportItem{Name: name})
		}
		return use, nil
	}
	listed := map[string]bool{}
	for _, imp := range use.Imports {
		listed[imp.Name] = true
		if !target.pubs[imp.Name] {
			return use, noExportError(origin, imp.Name, target.pubs)
		}
	}
	var items []ast.ImportItem
	for _, imp := range use.Imports {
		items = append(items, imp)
		for _, ctor := range target.types[imp.Name] {
			if !listed[ctor] {
				listed[ctor] = true
				items = append(items, ast.ImportItem{Name: ctor})
			}
		}
	}
	use.Imports = items
	return use, nil
}

func noExportError(origin, name string, pubs map[string]bool) error {
	return fmt.Errorf("%s has no export '%s'\navailable: %s", origin, name, strings.Join(sortedNames(pubs), ", "))
}

// sameDeclaration reports whether two type or effect declarations mean the
// same thing: equal apart from position, visibility and the names of their
// type parameters.
func sameDeclaration(a, b ast.TopLevel) bool {
	switch x := a.(type) {
	case ast.TopTypeDecl:
		y, ok := b.(ast.TopTypeDecl)
		return ok && x.Name == y.Name && x.Affine == y.Affine && len(x.TypeParams) == len(y.TypeParams) &&
			sameSyntax(reflect.ValueOf(&x.Record).Elem(), reflect.ValueOf(&y.Record).Elem(), x.TypeParams, y.TypeParams) &&
			sameSyntax(reflect.ValueOf(x.Variants), reflect.ValueOf(y.Variants), x.TypeParams, y.TypeParams)
	case ast.TopEffectDecl:
		y, ok := b.(ast.TopEffectDecl)
		return ok && x.Name == y.Name && sameSyntax(reflect.ValueOf(x.Ops), reflect.ValueOf(y.Ops), nil, nil)
	}
	return false
}

// sameSyntax compares syntax trees, ignoring source positions and matching
// type parameters by position.
func sameSyntax(a, b reflect.Value, paramsA, paramsB []string) bool {
	if a.IsValid() != b.IsValid() {
		return false
	}
	if !a.IsValid() {
		return true
	}
	if a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Interface:
		return sameSyntax(a.Elem(), b.Elem(), paramsA, paramsB)
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !sameSyntax(a.Index(i), b.Index(i), paramsA, paramsB) {
				return false
			}
		}
		return true
	case reflect.Struct:
		if a.Type() == reflect.TypeOf(token.Loc{}) {
			return true
		}
		for i := 0; i < a.NumField(); i++ {
			if !sameSyntax(a.Field(i), b.Field(i), paramsA, paramsB) {
				return false
			}
		}
		return true
	case reflect.String:
		i, j := slices.Index(paramsA, a.String()), slices.Index(paramsB, b.String())
		return i == j && (i >= 0 || a.String() == b.String())
	}
	return a.Equal(b)
}

// ── Reference rewriting ──

type qualifier struct {
	origin string
	pubs   map[string]bool
	funcs  map[string]string
	types  map[symbol]string
}

// binder rewrites references to imported functions. Local variables shadow
// imports, so it tracks what is in scope.
type binder struct {
	names map[string]string // bare name → linked name
	scope *typeScope        // type-like names in this file
	err   error             // first problem found

	hidden      map[string]bool // functions that exist but can't be used here
	hiddenLabel string
}

// locals is an immutable chain of locally bound names.
type locals struct {
	names  []string
	parent *locals
}

func (s *locals) bind(names ...string) *locals {
	if len(names) == 0 {
		return s
	}
	return &locals{names, s}
}

func (s *locals) has(name string) bool {
	for ; s != nil; s = s.parent {
		for _, n := range s.names {
			if n == name {
				return true
			}
		}
	}
	return false
}

func patternNames(p ast.Pattern) []string {
	var out []string
	switch p := p.(type) {
	case ast.PatVar:
		out = append(out, p.Name)
	case ast.PatVariant:
		for _, a := range p.Args {
			out = append(out, patternNames(a)...)
		}
	case ast.PatTuple:
		for _, e := range p.Elements {
			out = append(out, patternNames(e)...)
		}
	case ast.PatList:
		for _, e := range p.Elements {
			out = append(out, patternNames(e)...)
		}
		if p.Rest != "" {
			out = append(out, p.Rest)
		}
	case ast.PatRecord:
		for _, f := range p.Fields {
			if f.Pattern == nil {
				out = append(out, f.Name)
			} else {
				out = append(out, patternNames(f.Pattern)...)
			}
		}
		if p.Rest != "" {
			out = append(out, p.Rest)
		}
	}
	return out
}

func paramNames(params []ast.Param) []string {
	names := make([]string, len(params))
	for i, p := range params {
		names[i] = p.Name
	}
	return names
}

func (b *binder) exprs(list []ast.Expr, s *locals) []ast.Expr {
	out := make([]ast.Expr, len(list))
	for i, e := range list {
		out[i] = b.expr(e, s)
	}
	return out
}

// expr rewrites one expression, given the local names in scope.
func (b *binder) expr(expr ast.Expr, s *locals) ast.Expr {
	switch e := expr.(type) {
	case nil:
		return nil
	case ast.ExprVar:
		if e.Builtin || s.has(e.Name) {
			return e
		}
		if linked, ok := b.names[e.Name]; ok {
			e.Name = linked
		} else if linked, ok := b.value(e.Name); ok {
			e.Name = linked
		} else if b.hidden[e.Name] && !b.scope.declares(e.Name) {
			e.Name = b.hiddenLabel + "::" + e.Name
		}
		return e
	case ast.ExprFieldAccess:
		if v, ok := e.Object.(ast.ExprVar); ok && !s.has(v.Name) {
			if q, ok := b.scope.modules[v.Name]; ok {
				if linked, ok := q.funcs[e.Field]; ok {
					return ast.ExprVar{Name: linked, Loc: e.Loc}
				}
				if linked := q.types[symbol{e.Field, true}]; linked != "" && !s.has(linked) {
					return ast.ExprVar{Name: linked, Loc: e.Loc}
				}
				if !q.pubs[e.Field] && b.err == nil {
					b.err = fmt.Errorf("line %d: %w", e.Loc.Line, noExportError(q.origin, e.Field, q.pubs))
				}
				return e
			}
		}
		e.Object = b.expr(e.Object, s)
		return e
	case ast.ExprLet:
		e.Value = b.expr(e.Value, s)
		e.Body = b.expr(e.Body, s.bind(e.Name))
		return e
	case ast.ExprLetPattern:
		e.Value = b.expr(e.Value, s)
		e.Pattern = b.pattern(e.Pattern)
		e.Body = b.expr(e.Body, s.bind(patternNames(e.Pattern)...))
		return e
	case ast.ExprIf:
		e.Cond, e.Then, e.Else = b.expr(e.Cond, s), b.expr(e.Then, s), b.expr(e.Else, s)
		return e
	case ast.ExprMatch:
		e.Subject = b.expr(e.Subject, s)
		arms := make([]ast.MatchArm, len(e.Arms))
		for i, a := range e.Arms {
			arms[i] = ast.MatchArm{Pattern: b.pattern(a.Pattern), Body: b.expr(a.Body, s.bind(patternNames(a.Pattern)...))}
		}
		e.Arms = arms
		return e
	case ast.ExprLambda:
		e.Params = b.params(e.Params)
		e.Body = b.expr(e.Body, s.bind(paramNames(e.Params)...))
		return e
	case ast.ExprApply:
		e.Fn, e.Args = b.expr(e.Fn, s), b.exprs(e.Args, s)
		return e
	case ast.ExprPipeline:
		e.Left, e.Right = b.expr(e.Left, s), b.expr(e.Right, s)
		return e
	case ast.ExprInfix:
		e.Left, e.Right = b.expr(e.Left, s), b.expr(e.Right, s)
		return e
	case ast.ExprUnary:
		e.Operand = b.expr(e.Operand, s)
		return e
	case ast.ExprBlock:
		// A let without a body binds for the rest of the block.
		out := make([]ast.Expr, len(e.Exprs))
		for i, x := range e.Exprs {
			out[i] = b.expr(x, s)
			switch let := x.(type) {
			case ast.ExprLet:
				if let.Body == nil {
					s = s.bind(let.Name)
				}
			case ast.ExprLetPattern:
				if let.Body == nil {
					s = s.bind(patternNames(let.Pattern)...)
				}
			}
		}
		e.Exprs = out
		return e
	case ast.ExprHandle:
		e.Expr = b.expr(e.Expr, s)
		arms := make([]ast.HandlerArm, len(e.Arms))
		for i, a := range e.Arms {
			bound := paramNames(a.Params)
			if a.ResumeName != "" {
				bound = append(bound, a.ResumeName)
			}
			if a.Name != "return" {
				a.Name = b.member(a.Name)
			}
			a.Params = b.params(a.Params)
			a.Body = b.expr(a.Body, s.bind(bound...))
			arms[i] = a
		}
		e.Arms = arms
		return e
	case ast.ExprPerform:
		e.Expr = b.expr(e.Expr, s)
		return e
	case ast.ExprList:
		e.Elements = b.exprs(e.Elements, s)
		return e
	case ast.ExprTuple:
		e.Elements = b.exprs(e.Elements, s)
		return e
	case ast.ExprRecord:
		fields := make([]ast.RecordField, len(e.Fields))
		for i, f := range e.Fields {
			f.Value = b.expr(f.Value, s)
			fields[i] = f
		}
		e.Fields = fields
		e.Spread = b.expr(e.Spread, s)
		return e
	case ast.ExprRecordUpdate:
		e.Base = b.expr(e.Base, s)
		fields := make([]ast.RecordUpdateField, len(e.Fields))
		for i, f := range e.Fields {
			f.Value = b.expr(f.Value, s)
			fields[i] = f
		}
		e.Fields = fields
		return e
	case ast.ExprFor:
		e.Collection = b.expr(e.Collection, s)
		e.Bind = b.pattern(e.Bind)
		inner := s.bind(patternNames(e.Bind)...)
		e.Guard = b.expr(e.Guard, inner)
		if e.Fold != nil {
			fold := *e.Fold
			fold.Init = b.expr(fold.Init, s)
			e.Fold = &fold
			inner = inner.bind(fold.Acc)
		}
		e.Body = b.expr(e.Body, inner)
		return e
	case ast.ExprRange:
		e.Start, e.End = b.expr(e.Start, s), b.expr(e.End, s)
		return e
	case ast.ExprBorrow:
		e.Expr = b.expr(e.Expr, s)
		return e
	case ast.ExprClone:
		e.Expr = b.expr(e.Expr, s)
		return e
	case ast.ExprDiscard:
		e.Expr = b.expr(e.Expr, s)
		return e
	}
	return expr
}
