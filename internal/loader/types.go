package loader

import (
	"fmt"
	"strings"
	"sync"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/checker"
	"github.com/dalurness/clank/internal/token"
)

// Type-like names are those of types, constructors, effects, effect
// operations, interfaces and interface methods. The linked program has one
// global namespace for them.

// symbol is a type-like name in one of its two roles. `type Token =
// Str(Str)` declares a constructor Str and still means the builtin type by
// the second one.
type symbol struct {
	name  string
	value bool // a constructor, effect operation or interface method
}

// symbolsOf pairs the names of typeNamesOf with their roles.
func symbolsOf(names []string) []symbol {
	out := make([]symbol, len(names))
	for i, name := range names {
		out[i] = symbol{name, i > 0}
	}
	return out
}

// declNode is a type-like declaration on its way into the linked program.
type declNode struct {
	file   *sourceFile
	tl     ast.TopLevel
	names  []string // as typeNamesOf
	prefix string   // of its own linked names

	// Earlier declarations of the same name that this one may repeat. While
	// there is one, the first lends its linked names.
	candidates []*declNode

	linked ast.TopLevel // rewritten, once its group is decided
}

func (n *declNode) linkedPrefix() string {
	if len(n.candidates) > 0 {
		return n.candidates[0].linkedPrefix()
	}
	return n.prefix
}

// rewritten is the declaration as it would be linked now.
func (n *declNode) rewritten() ast.TopLevel {
	if n.linked != nil {
		return n.linked
	}
	return (&binder{scope: n.file.scope()}).declaration(n.tl)
}

// entryLabel can't be the name of a file or a package.
const entryLabel = "=program"

// freeLabel marks a name that a file uses but neither declares nor imports,
// which makes it a type parameter there, whatever the entry file calls so.
const freeLabel = "~"

// sharedNames belong to the language: the library returns these variants and
// raises with this operation. A file may repeat their declaration but not
// have a different one of its own.
var sharedNames = map[string]bool{
	"Option": true, "Some": true, "None": true,
	"Ordering": true, "Lt": true, "Eq_": true, "Gt": true, "raise": true,
}

// resultNames are built in too, but the library doesn't use them, so a file
// may give them another meaning of its own.
var resultNames = map[string]bool{"Result": true, "Ok": true, "Err": true}

// builtinResult is the declaration of Result, for files that repeat it.
var builtinResult = ast.TopTypeDecl{
	Name: "Result", TypeParams: []string{"T", "E"},
	Variants: []ast.Variant{
		{Name: "Ok", Fields: []ast.TypeExpr{ast.TypeName{Name: "T"}}},
		{Name: "Err", Fields: []ast.TypeExpr{ast.TypeName{Name: "E"}}},
	},
}

var builtinTypes = sync.OnceValue(checker.BuiltinTypes)

func isBuiltin(name string) bool {
	_, ok := builtinTypes()[name]
	return ok && !sharedNames[name]
}

func isUpper(name string) bool { return name != "" && name[0] >= 'A' && name[0] <= 'Z' }

// linkLabel makes a file or package address usable as the prefix of linked
// names: without characters that delimit a name in a message.
func linkLabel(address string) string {
	var b strings.Builder
	for _, r := range address {
		if strings.ContainsRune(" \t'\"`<>()[]{},|&%", r) {
			fmt.Fprintf(&b, "%%%02x", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// typeNamesOf lists the type-like names a declaration introduces, its own
// name first.
func typeNamesOf(tl ast.TopLevel) []string {
	var names []string
	switch d := tl.(type) {
	case ast.TopTypeDecl:
		names = append(names, d.Name)
		for _, v := range d.Variants {
			names = append(names, v.Name)
		}
	case ast.TopEffectDecl:
		names = append(names, d.Name)
		for _, op := range d.Ops {
			names = append(names, op.Name)
		}
	case ast.TopEffectAlias:
		names = append(names, d.Name)
	case ast.TopInterfaceDecl:
		names = append(names, d.Name)
		for _, m := range d.Methods {
			names = append(names, m.Name)
		}
	}
	return names
}

// newNode decides how a declaration's names are linked if it shares them
// with no other. The entry file's names stay as written, so ordinary
// programs link to what their author wrote, and so do names with a fixed
// meaning. All others are private to their file.
func newNode(f *sourceFile, tl ast.TopLevel, names []string) (n *declNode, fixed bool) {
	n = &declNode{file: f, tl: tl, names: names}
	if sameDeclaration(tl, builtinResult) {
		return n, true
	}
	hidesBuiltin := false
	for _, name := range names {
		fixed = fixed || sharedNames[name]
		hidesBuiltin = hidesBuiltin || resultNames[name] || (!isUpper(name) && isBuiltin(name))
	}
	if !fixed && (f.path != "" || hidesBuiltin) {
		n.prefix = f.label + "::"
	}
	return n, fixed
}

// declareTypes decides the linked names of everything type-like that a group
// of files (one local file, or all files of a package) declares.
//
// Two files may repeat one declaration, commonly `type Option<A> = None |
// Some(a)`, and then share it. That is judged after rewriting, because the
// same text can refer to different types in each file. So every declaration
// starts out sharing the names of an earlier one that looks alike, until
// the rewritten forms turn out to differ, which can make others differ too.
func (l *linker) declareTypes(files []*sourceFile, p *loadedPackage) error {
	var nodes, fixed []*declNode
	for _, f := range files {
		if f.types == nil {
			f.types = map[symbol]string{}
		}
		if f.path != "" {
			f.foreign = l.entryTypes
		}
		l.typeNames[f.path] = f.types
		for _, tl := range f.tops {
			names := typeNamesOf(tl)
			if len(names) == 0 {
				continue
			}
			n, isFixed := newNode(f, tl, names)
			switch {
			case isFixed:
				fixed = append(fixed, n)
			case p != nil && p.imported:
				// Part of an import cycle: a package has been linked against
				// the private names already.
			default:
				n.candidates = append(n.candidates, l.decls[names[0]]...)
				for _, other := range nodes {
					if other.file != f && other.names[0] == names[0] {
						n.candidates = append(n.candidates, other)
					}
				}
			}
			nodes = append(nodes, n)
		}
	}
	for again := true; again; {
		again = false
		for _, n := range nodes {
			for _, sym := range symbolsOf(n.names) {
				n.file.types[sym] = n.linkedPrefix() + sym.name
			}
		}
		if p != nil {
			p.shareTypes(files)
		}
		for _, n := range nodes {
			if len(n.candidates) > 0 && !sameDeclaration(n.candidates[0].rewritten(), n.rewritten()) {
				n.candidates = n.candidates[1:]
				again = true
			}
		}
	}
	for _, f := range files {
		if err := f.checkImports(); err != nil {
			return err
		}
	}
	for _, n := range nodes {
		n.linked = n.rewritten()
	}
	for _, n := range nodes {
		l.decls[n.names[0]] = append(l.decls[n.names[0]], n)
	}
	for _, n := range fixed {
		for _, name := range n.names {
			if !sharedNames[name] {
				continue
			}
			if prev := l.fixed[name]; prev != nil && prev.file != n.file && !sameDeclaration(prev.linked, n.linked) {
				return clashError(name, prev.file.owner, n.file.owner)
			}
			l.fixed[name] = n
		}
	}
	if files[0].path == "" {
		for sym := range files[0].types {
			l.entryTypes[sym] = isUpper(sym.name) && !sharedNames[sym.name] && !resultNames[sym.name]
		}
	}
	return nil
}

// checkEntryTypes compares the entry file's declarations with the ones
// other files share with them. The entry file was declared before its
// imports were known, so a type that mentions an imported one was compared
// as written.
func (l *linker) checkEntryTypes(entry []ast.TopLevel) error {
	declared := map[string]ast.TopLevel{}
	for _, tl := range entry {
		for _, name := range typeNamesOf(tl) {
			declared[name] = tl
		}
	}
	for _, tl := range l.collected {
		for _, name := range typeNamesOf(tl) {
			if own, ok := declared[name]; ok && !sameDeclaration(own, tl) {
				return clashError(name, "your program", "the file "+tl.TopLoc().File)
			}
		}
	}
	return nil
}

func clashError(name, a, b string) error {
	if a > b {
		a, b = b, a
	}
	return fmt.Errorf("'%s' is defined by both %s and %s, in different ways\nhint: rename one of them", name, a, b)
}

// shareTypes refreshes what the package exports and what its files see of
// each other.
func (p *loadedPackage) shareTypes(files []*sourceFile) {
	p.shared = map[symbol]string{}
	for _, f := range files {
		for sym, linked := range f.types {
			if p.pubs[sym.name] && p.exportedBy[sym.name] == f.path {
				p.typeNames[sym] = linked
				p.shared[sym] = linked
			} else if _, ok := p.shared[sym]; !ok && !p.pubs[sym.name] {
				p.shared[sym] = linked
			}
		}
	}
}

// ── Scope ──

// typeScope is what type-like names mean in one file. Names it doesn't hold
// mean what they say.
type typeScope struct {
	names map[symbol]string
	// From `use mod` without a list. Values are written `mod.name`, but
	// types, patterns and handler arms have no such form, so there the bare
	// name works when only one module offers it. Types that a list leaves
	// out work too, except one-letter names, which read as type parameters.
	loose     map[symbol]string
	ambiguous map[symbol]string    // loose name → the modules that offer it
	modules   map[string]qualifier // `name.` prefix → what it refers to
	foreign   map[symbol]bool      // names the entry file gave to its own types
}

func (f *sourceFile) scope() *typeScope {
	s := &typeScope{names: map[symbol]string{}, loose: map[symbol]string{}, ambiguous: map[symbol]string{}, modules: map[string]qualifier{}, foreign: f.foreign}
	from := map[symbol]string{}
	for _, u := range f.uses {
		if u.use.Qualified {
			s.modules[qualifierName(u.use)] = qualifier{u.origin, u.pubs, u.funcs, u.types}
		}
		for sym, linked := range u.types {
			if !u.pubs[sym.name] || (!u.use.Qualified && (len(sym.name) == 1 || (sym.value && !isUpper(sym.name)))) {
				continue
			}
			if prev, ok := s.loose[sym]; ok && prev != linked {
				s.ambiguous[sym] = from[sym] + " and " + u.origin
			}
			s.loose[sym], from[sym] = linked, u.origin
		}
		if u.use.Qualified {
			continue
		}
		for _, imp := range u.use.Imports {
			for _, value := range []bool{false, true} {
				if linked, ok := u.types[symbol{imp.Name, value}]; ok && (linked != imp.Name || isUpper(imp.Name)) {
					s.names[symbol{localName(imp), value}] = linked
				}
			}
		}
	}
	if f.own != nil {
		for sym, linked := range f.own.shared {
			if _, ok := s.names[sym]; !ok {
				s.names[sym] = linked
			}
		}
	}
	for sym, linked := range f.types {
		s.names[sym] = linked
	}
	return s
}

// checkImports reports a name that two imports bind to different things.
func (f *sourceFile) checkImports() error {
	type source struct{ linked, origin string }
	seen := map[symbol]source{}
	for _, u := range f.uses {
		if u.use.Qualified {
			continue
		}
		for _, imp := range u.use.Imports {
			local := localName(imp)
			for _, value := range []bool{false, true} {
				linked, ok := u.types[symbol{imp.Name, value}]
				if fn, isFunc := u.funcs[imp.Name]; isFunc && value {
					linked, ok = fn, true
				}
				sym := symbol{local, value}
				if !ok || f.types[sym] != "" || (value && f.names[local] != "") {
					continue // the file's own definitions win
				}
				if prev, dup := seen[sym]; dup && prev.linked != linked {
					alias := "other"
					if isUpper(imp.Name) {
						alias = "Other"
					}
					return fmt.Errorf("line %d: '%s' is imported from both %s and %s, which define it differently\nhint: import one under another name, as in `%s as %s`",
						u.use.Loc.Line, local, prev.origin, u.origin, imp.Name, alias)
				}
				seen[sym] = source{linked, u.origin}
			}
		}
	}
	return nil
}

func (s *typeScope) declares(name string) bool {
	_, ok := s.names[symbol{name, true}]
	return ok
}

// ── Rewriting types ──

// typeName resolves a name written where a type, effect or interface
// stands. Only the file's own declarations and what it imports by name can
// hide a builtin.
func (b *binder) typeName(name string) string {
	if module, member, ok := strings.Cut(name, "."); ok {
		return b.memberType(module, member)
	}
	sym := symbol{name, false}
	if linked, ok := b.scope.names[sym]; ok {
		return linked
	}
	// A module's own Result goes with its constructors, which are found
	// loosely too.
	if checker.BuiltinTypeNames[name] && !resultNames[name] {
		return name
	}
	if linked, ok := b.loose(sym); ok {
		return linked
	}
	// A constructor is no type, but it is no type parameter either.
	if linked, ok := b.scope.names[symbol{name, true}]; ok && isUpper(name) {
		return linked
	}
	if b.scope.foreign[sym] || b.scope.foreign[symbol{name, true}] {
		return freeLabel + "::" + name
	}
	return name
}

// memberType resolves a type written `module.Type`. What isn't a module of
// this file is left as it is, for the checker to report.
func (b *binder) memberType(module, member string) string {
	q, ok := b.scope.modules[module]
	if !ok {
		return module + "." + member
	}
	if linked, ok := q.types[symbol{member, false}]; ok && q.pubs[member] {
		return linked
	}
	if b.err == nil {
		b.err = noExportError(q.origin, member, q.pubs)
		if q.pubs[member] {
			b.err = fmt.Errorf("'%s.%s' is not a type: %s exports it as a function or constructor", module, member, q.origin)
		}
	}
	return module + "." + member
}

func (b *binder) loose(sym symbol) (string, bool) {
	if origins := b.scope.ambiguous[sym]; origins != "" && b.err == nil {
		b.err = fmt.Errorf("'%s' could come from %s, which define it differently\nhint: import the one you mean by name, as in `use mod (%s)`", sym.name, origins, sym.name)
	}
	linked, ok := b.scope.loose[sym]
	return linked, ok
}

// member resolves a constructor in a pattern or an operation in a handler.
func (b *binder) member(name string) string {
	sym := symbol{name, true}
	if linked, ok := b.scope.names[sym]; ok {
		return linked
	}
	if linked, ok := b.loose(sym); ok {
		return linked
	}
	if b.scope.foreign[sym] {
		return freeLabel + "::" + name
	}
	return name
}

// value resolves a name used as an expression. An operation or method of a
// module imported whole is written `mod.name`, so only constructors match
// loosely.
func (b *binder) value(name string) (string, bool) {
	if b.scope.declares(name) || isUpper(name) {
		linked := b.member(name)
		return linked, linked != name || b.scope.declares(name)
	}
	return "", false
}

// without hides type parameters, which stand for themselves.
func (b *binder) without(params []string) *binder {
	hides := false
	for _, p := range params {
		hides = hides || b.typeName(p) != p
	}
	if !hides {
		return b
	}
	scope := *b.scope
	scope.names = map[symbol]string{}
	for sym, linked := range b.scope.names {
		scope.names[sym] = linked
	}
	for _, p := range params {
		scope.names[symbol{p, false}] = p
	}
	return &binder{scope: &scope}
}

// adopt takes over an error found under a binder that without returned.
func (b *binder) adopt(inner *binder) {
	if b.err == nil {
		b.err = inner.err
	}
}

func (b *binder) effects(refs []ast.EffectRef) []ast.EffectRef {
	out := make([]ast.EffectRef, len(refs))
	for i, r := range refs {
		out[i] = ast.EffectRef{Name: b.typeName(r.Name), Args: b.typeExprs(r.Args)}
		if r.Raises != nil {
			out[i].Raises = b.typeExpr(r.Raises)
		}
	}
	return out
}

func (b *binder) nameList(names []string) []string {
	if names == nil {
		return nil
	}
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = b.typeName(n)
	}
	return out
}

func (b *binder) typeExprs(list []ast.TypeExpr) []ast.TypeExpr {
	if list == nil {
		return nil
	}
	out := make([]ast.TypeExpr, len(list))
	for i, t := range list {
		out[i] = b.typeExpr(t)
	}
	return out
}

// typeNameAt is typeName for a name with a position of its own.
func (b *binder) typeNameAt(name string, loc token.Loc) string {
	clean := b.err == nil
	linked := b.typeName(name)
	if clean && b.err != nil && strings.Contains(name, ".") {
		b.err = fmt.Errorf("line %d: %w", loc.Line, b.err)
	}
	return linked
}

func (b *binder) typeExpr(te ast.TypeExpr) ast.TypeExpr {
	switch t := te.(type) {
	case ast.TypeName:
		t.Name = b.typeNameAt(t.Name, t.Loc)
		return t
	case ast.TypeGeneric:
		t.Name = b.typeNameAt(t.Name, t.Loc)
		te = t
	}
	return ast.MapType(te, b.typeExpr, b.effects)
}

func (b *binder) sig(s ast.TypeSig) ast.TypeSig { return ast.MapSig(s, b.typeExpr, b.effects) }

func (b *binder) params(params []ast.Param) []ast.Param {
	out := make([]ast.Param, len(params))
	for i, p := range params {
		if p.Type != nil {
			p.Type = b.typeExpr(p.Type)
		}
		out[i] = p
	}
	return out
}

func (b *binder) constraints(list []ast.Constraint) []ast.Constraint {
	out := make([]ast.Constraint, len(list))
	for i, c := range list {
		c.Interface, c.TypeArgs, c.TypeParam = b.typeName(c.Interface), b.typeExprs(c.TypeArgs), b.typeName(c.TypeParam)
		out[i] = c
	}
	return out
}

func (b *binder) pattern(pat ast.Pattern) ast.Pattern {
	list := func(ps []ast.Pattern) []ast.Pattern {
		out := make([]ast.Pattern, len(ps))
		for i, p := range ps {
			out[i] = b.pattern(p)
		}
		return out
	}
	switch p := pat.(type) {
	case ast.PatVariant:
		p.Name, p.Args = b.member(p.Name), list(p.Args)
		return p
	case ast.PatOr:
		p.Alts = list(p.Alts)
		return p
	case ast.PatTuple:
		p.Elements = list(p.Elements)
		return p
	case ast.PatList:
		p.Elements = list(p.Elements)
		return p
	case ast.PatRecord:
		fields := make([]ast.PatField, len(p.Fields))
		for i, f := range p.Fields {
			if f.Pattern != nil {
				f.Pattern = b.pattern(f.Pattern)
			}
			fields[i] = f
		}
		p.Fields = fields
		return p
	}
	return pat
}

// declaration rewrites a type-like declaration, including its own names.
func (b *binder) declaration(tl ast.TopLevel) ast.TopLevel {
	switch d := tl.(type) {
	case ast.TopTypeDecl:
		inner := b.without(d.TypeParams)
		defer func() { b.adopt(inner) }()
		variants := make([]ast.Variant, len(d.Variants))
		for i, v := range d.Variants {
			variants[i] = ast.Variant{Name: b.member(v.Name), Fields: inner.typeExprs(v.Fields)}
		}
		if d.Record != nil {
			d.Record = inner.typeExpr(d.Record)
		}
		d.Name, d.Variants, d.Deriving = b.typeName(d.Name), variants, b.nameList(d.Deriving)
		return d
	case ast.TopEffectDecl:
		ops := make([]ast.OpSig, len(d.Ops))
		for i, op := range d.Ops {
			ops[i] = ast.OpSig{Name: b.member(op.Name), Sig: b.sig(op.Sig)}
		}
		d.Name, d.Ops = b.typeName(d.Name), ops
		return d
	case ast.TopEffectAlias:
		inner := b.without(d.Params)
		defer func() { b.adopt(inner) }()
		d.Effects, d.Subtracted = inner.effects(d.Effects), inner.effects(d.Subtracted)
		d.Name = b.typeName(d.Name)
		return d
	case ast.TopInterfaceDecl:
		inner := b.without(d.TypeParams)
		defer func() { b.adopt(inner) }()
		methods := make([]ast.MethodSig, len(d.Methods))
		for i, m := range d.Methods {
			methods[i] = ast.MethodSig{Name: b.member(m.Name), Sig: inner.sig(m.Sig)}
		}
		d.Name, d.Supers, d.Methods = b.typeName(d.Name), b.nameList(d.Supers), methods
		return d
	}
	return tl
}

// topLevel rewrites one top-level form of the file.
func (b *binder) topLevel(tl ast.TopLevel) ast.TopLevel {
	switch d := tl.(type) {
	case ast.TopDefinition:
		var params []string
		for _, p := range d.Sig.Params {
			params = append(params, p.Name)
		}
		d.Sig, d.Constraints = b.sig(d.Sig), b.constraints(d.Constraints)
		d.Body = b.expr(d.Body, (*locals)(nil).bind(params...))
		if linked, ok := b.names[d.Name]; ok {
			d.Name = linked
		}
		return d
	case ast.TopTestDecl:
		d.Body = b.expr(d.Body, nil)
		return d
	case ast.TopImplBlock:
		d.Interface = b.typeName(d.Interface)
		// Method names follow the interface's, wherever it was renamed.
		prefix := strings.TrimSuffix(d.Interface, ast.SourceName(d.Interface))
		methods := make([]ast.ImplMethod, len(d.Methods))
		for i, m := range d.Methods {
			methods[i] = ast.ImplMethod{Name: prefix + m.Name, Body: b.expr(m.Body, nil)}
		}
		d.Methods = methods
		d.TypeArgs, d.ForType, d.Constraints = b.typeExprs(d.TypeArgs), b.typeExpr(d.ForType), b.constraints(d.Constraints)
		return d
	}
	return b.declaration(tl)
}
