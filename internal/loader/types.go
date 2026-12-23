package loader

import (
	"fmt"
	"strings"
	"sync"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/checker"
)

// Type-like names are those of types, constructors, effects, effect
// operations, interfaces and interface methods. The linked program has one
// global namespace for them.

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
	hidesBuiltin := false
	for _, name := range names {
		fixed = fixed || sharedNames[name]
		hidesBuiltin = hidesBuiltin || (!isUpper(name) && isBuiltin(name))
	}
	if !fixed && (f.path != "" || hidesBuiltin) {
		n.prefix = f.label + "::"
	}
	return n, fixed
}

// declareTypes decides the linked names of everything type-like that a group
// of files (one local file, or all files of a package) declares.
//
// Two files may repeat one declaration, commonly `type Option<a> = None |
// Some(a)`, and then share it. That is judged after rewriting, because the
// same text can refer to different types in each file. So every declaration
// starts out sharing the names of an earlier one that looks alike, until
// the rewritten forms turn out to differ, which can make others differ too.
func (l *linker) declareTypes(files []*sourceFile, p *loadedPackage) error {
	var nodes, fixed []*declNode
	for _, f := range files {
		f.types = map[string]string{}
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
			for _, name := range n.names {
				n.file.types[name] = n.linkedPrefix() + name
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
		for name := range files[0].types {
			l.entryTypes[name] = isUpper(name) && !sharedNames[name]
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
	p.shared = map[string]string{}
	for _, f := range files {
		for name, linked := range f.types {
			if p.pubs[name] && p.exportedBy[name] == f.path {
				p.typeNames[name] = linked
				p.shared[name] = linked
			} else if _, ok := p.shared[name]; !ok && !p.pubs[name] {
				p.shared[name] = linked
			}
		}
	}
}

// ── Scope ──

// typeScope is what type-like names mean in one file. Names it doesn't hold
// mean what they say.
type typeScope struct {
	names map[string]string
	// From `use mod` without a list. Values are written `mod.name`, but
	// types, patterns and handler arms have no such form, so there the bare
	// name works when only one module offers it. Types that a list leaves
	// out work too, except one-letter names, which read as type parameters.
	loose     map[string]string
	ambiguous map[string]string // loose name → the modules that offer it
	foreign   map[string]bool   // names the entry file gave to its own types
}

func (f *sourceFile) scope() *typeScope {
	s := &typeScope{names: map[string]string{}, loose: map[string]string{}, ambiguous: map[string]string{}, foreign: f.foreign}
	from := map[string]string{}
	for _, u := range f.uses {
		for name, linked := range u.types {
			if !u.pubs[name] || (!u.use.Qualified && (len(name) == 1 || !isUpper(name))) {
				continue
			}
			if prev, ok := s.loose[name]; ok && prev != linked {
				s.ambiguous[name] = from[name] + " and " + u.origin
			}
			s.loose[name], from[name] = linked, u.origin
		}
		if u.use.Qualified {
			continue
		}
		for _, imp := range u.use.Imports {
			linked, ok := u.types[imp.Name]
			if ok && (linked != imp.Name || isUpper(imp.Name)) {
				s.names[localName(imp)] = linked
			}
		}
	}
	if f.own != nil {
		for name, linked := range f.own.shared {
			if _, ok := s.names[name]; !ok {
				s.names[name] = linked
			}
		}
	}
	for name, linked := range f.types {
		s.names[name] = linked
	}
	return s
}

// checkImports reports a name that two imports bind to different things.
func (f *sourceFile) checkImports() error {
	type source struct{ linked, origin string }
	seen := map[string]source{}
	for _, u := range f.uses {
		if u.use.Qualified {
			continue
		}
		for _, imp := range u.use.Imports {
			local := localName(imp)
			linked, ok := u.funcs[imp.Name]
			if !ok {
				linked, ok = u.types[imp.Name]
			}
			if !ok || f.types[local] != "" || f.names[local] != "" {
				continue // the file's own definitions win
			}
			if prev, dup := seen[local]; dup && prev.linked != linked {
				alias := "other"
				if isUpper(imp.Name) {
					alias = "Other"
				}
				return fmt.Errorf("line %d: '%s' is imported from both %s and %s, which define it differently\nhint: import one under another name, as in `%s as %s`",
					u.use.Loc.Line, local, prev.origin, u.origin, imp.Name, alias)
			}
			seen[local] = source{linked, u.origin}
		}
	}
	return nil
}

func (s *typeScope) declares(name string) bool {
	_, ok := s.names[name]
	return ok
}

// ── Rewriting types ──

// typeName resolves a name written where only a type-like name can stand.
func (b *binder) typeName(name string) string {
	if linked, ok := b.scope.names[name]; ok {
		return linked
	}
	if origins := b.scope.ambiguous[name]; origins != "" && b.err == nil {
		b.err = fmt.Errorf("'%s' could come from %s, which define it differently\nhint: import the one you mean by name, as in `use mod (%s)`", name, origins, name)
	}
	if linked, ok := b.scope.loose[name]; ok {
		return linked
	}
	if b.scope.foreign[name] {
		return freeLabel + "::" + name
	}
	return name
}

// value resolves a name used as an expression. An operation or method of a
// module imported whole is written `mod.name`, so only constructors match
// loosely.
func (b *binder) value(name string) (string, bool) {
	if linked, ok := b.scope.names[name]; ok {
		return linked, true
	}
	if _, ok := b.scope.loose[name]; ok && isUpper(name) {
		return b.typeName(name), true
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
	scope.names = map[string]string{}
	for name, linked := range b.scope.names {
		scope.names[name] = linked
	}
	for _, p := range params {
		scope.names[p] = p
	}
	return &binder{scope: &scope}
}

func (b *binder) effects(refs []ast.EffectRef) []ast.EffectRef {
	out := make([]ast.EffectRef, len(refs))
	for i, r := range refs {
		out[i] = ast.EffectRef{Name: b.typeName(r.Name), Args: b.nameList(r.Args)}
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

func (b *binder) typeExpr(te ast.TypeExpr) ast.TypeExpr {
	switch t := te.(type) {
	case ast.TypeName:
		t.Name = b.typeName(t.Name)
		return t
	case ast.TypeGeneric:
		t.Name, t.Args = b.typeName(t.Name), b.typeExprs(t.Args)
		return t
	case ast.TypeList:
		t.Element = b.typeExpr(t.Element)
		return t
	case ast.TypeTuple:
		t.Elements = b.typeExprs(t.Elements)
		return t
	case ast.TypeRecord:
		fields := make([]ast.RecordTypeField, len(t.Fields))
		for i, f := range t.Fields {
			f.Type = b.typeExpr(f.Type)
			fields[i] = f
		}
		t.Fields = fields
		return t
	case ast.TypeUnion:
		t.Left, t.Right = b.typeExpr(t.Left), b.typeExpr(t.Right)
		return t
	case ast.TypeFn:
		t.Param, t.Result = b.typeExpr(t.Param), b.typeExpr(t.Result)
		t.Effects, t.Subtracted = b.effects(t.Effects), b.effects(t.Subtracted)
		return t
	case ast.TypeRefined:
		t.Base = b.typeExpr(t.Base)
		return t
	case ast.TypeBorrow:
		t.Inner = b.typeExpr(t.Inner)
		return t
	case ast.TypeTagProject:
		t.Base = b.typeExpr(t.Base)
		return t
	case ast.TypeTypeFilter:
		t.Base, t.FilterType = b.typeExpr(t.Base), b.typeExpr(t.FilterType)
		return t
	case ast.TypePick:
		t.Base = b.typeExpr(t.Base)
		return t
	case ast.TypeOmit:
		t.Base = b.typeExpr(t.Base)
		return t
	}
	return te
}

func (b *binder) sig(s ast.TypeSig) ast.TypeSig {
	params := make([]ast.TypeSigParam, len(s.Params))
	for i, p := range s.Params {
		params[i] = ast.TypeSigParam{Name: p.Name, Type: b.typeExpr(p.Type)}
	}
	s.Params = params
	s.Effects, s.Subtracted = b.effects(s.Effects), b.effects(s.Subtracted)
	s.ReturnType = b.typeExpr(s.ReturnType)
	return s
}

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
		p.Name, p.Args = b.typeName(p.Name), list(p.Args)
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
		variants := make([]ast.Variant, len(d.Variants))
		for i, v := range d.Variants {
			variants[i] = ast.Variant{Name: b.typeName(v.Name), Fields: inner.typeExprs(v.Fields)}
		}
		d.Name, d.Variants, d.Deriving = b.typeName(d.Name), variants, b.nameList(d.Deriving)
		return d
	case ast.TopEffectDecl:
		ops := make([]ast.OpSig, len(d.Ops))
		for i, op := range d.Ops {
			ops[i] = ast.OpSig{Name: b.typeName(op.Name), Sig: b.sig(op.Sig)}
		}
		d.Name, d.Ops = b.typeName(d.Name), ops
		return d
	case ast.TopEffectAlias:
		inner := b.without(d.Params)
		d.Effects, d.Subtracted = inner.effects(d.Effects), inner.effects(d.Subtracted)
		d.Name = b.typeName(d.Name)
		return d
	case ast.TopInterfaceDecl:
		inner := b.without(d.TypeParams)
		methods := make([]ast.MethodSig, len(d.Methods))
		for i, m := range d.Methods {
			methods[i] = ast.MethodSig{Name: b.typeName(m.Name), Sig: inner.sig(m.Sig)}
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
