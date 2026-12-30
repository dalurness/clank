package checker

import (
	"fmt"
	"slices"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/token"
)

// `type User = {name: Str}` names a record type without making a new one:
// before anything is checked, the name is replaced by the record wherever a
// type is written.

type recordTypes struct {
	s        *checkerState
	decls    map[string]ast.TopTypeDecl
	broken   map[string]bool // reported already; stands for Any
	open     []string        // names being expanded, to stop at a cycle
	imported map[string]bool
	ownTypes map[string]bool
	errors   *[]TypeError
	// inDecl is the record type whose declaration is being read, which has
	// to name its type parameters.
	inDecl string
}

// newRecordTypes collects the program's record types and reports those that
// can't be expanded.
func newRecordTypes(s *checkerState, program *ast.Program, errors *[]TypeError) *recordTypes {
	r := &recordTypes{
		s: s, decls: map[string]ast.TopTypeDecl{}, broken: map[string]bool{},
		imported: map[string]bool{}, ownTypes: map[string]bool{}, errors: errors,
	}
	for _, tl := range program.TopLevels {
		switch d := tl.(type) {
		case ast.TopTypeDecl:
			r.ownTypes[d.Name] = true
			if d.Record != nil {
				r.decls[d.Name] = d
			}
		case ast.TopUseDecl:
			for _, imp := range d.Imports {
				r.imported[imp.Name], r.imported[imp.Alias] = true, true
			}
		}
	}
	for _, tl := range program.TopLevels {
		if d, ok := tl.(ast.TopTypeDecl); ok && d.Record != nil && !r.broken[d.Name] {
			r.inDecl = d.Name
			r.open = []string{d.Name}
			r.typ(d.Record, own(d.TypeParams))
		}
	}
	r.inDecl, r.open = "", nil
	return r
}

func (r *recordTypes) report(code string, loc token.Loc, format string, args ...any) {
	*r.errors = append(*r.errors, TypeError{Code: code, Message: fmt.Sprintf(format, args...), Location: loc})
}

// own binds type parameters to themselves.
func own(params []string) map[string]ast.TypeExpr {
	bound := make(map[string]ast.TypeExpr, len(params))
	for _, p := range params {
		bound[p] = ast.TypeName{Name: p}
	}
	return bound
}

// typ expands one type expression. bound holds what the names of type
// parameters stand for, already expanded.
func (r *recordTypes) typ(te ast.TypeExpr, bound map[string]ast.TypeExpr) ast.TypeExpr {
	switch t := te.(type) {
	case nil:
		return nil
	case ast.TypeName:
		if arg, ok := bound[t.Name]; ok {
			return arg
		}
		return r.name(t, t.Name, nil, t.Loc)
	case ast.TypeGeneric:
		args := make([]ast.TypeExpr, len(t.Args))
		for i, a := range t.Args {
			args[i] = r.typ(a, bound)
		}
		t.Args = args
		return r.name(t, t.Name, args, t.Loc)
	}
	return ast.MapType(te,
		func(t ast.TypeExpr) ast.TypeExpr { return r.typ(t, bound) },
		func(row []ast.EffectRef) []ast.EffectRef { return r.effects(row, bound) })
}

func (r *recordTypes) name(te ast.TypeExpr, name string, args []ast.TypeExpr, loc token.Loc) ast.TypeExpr {
	unknown := ast.TypeName{Name: "Any", Loc: loc}
	if module, member, ok := cutModule(name); ok {
		r.report("E300", loc, "unknown type '%s': '%s' is no module this file uses as a whole — add `use %s`, or write '%s' if you import it by name", name, module, module, member)
		return unknown
	}
	d, ok := r.decls[name]
	if !ok {
		if name == "Result" && !r.ownTypes[name] && !r.imported[name] && len(args) != 2 {
			r.report("E314", loc, "type 'Result' takes 2 type parameters, Result<value, error>, got %d", len(args))
			return unknown
		}
		if r.inDecl != "" && args == nil && r.s.isTypeParam(name) && !BuiltinTypeNames[name] && !r.imported[name] {
			r.report("E300", loc, "unknown type '%s' in record type '%s'; if it is a type parameter, declare it: `type %s<%s> = ...`", name, r.inDecl, r.inDecl, name)
			return unknown
		}
		return te
	}
	if r.broken[name] {
		return unknown
	}
	if slices.Contains(r.open, name) {
		r.broken[name] = true
		r.report("E315", loc, "record type '%s' contains itself; a type that refers to itself needs a constructor, as in `type %s = %s({...})`", name, name, name)
		return unknown
	}
	if len(args) != len(d.TypeParams) {
		r.report("E314", loc, "type '%s' takes %d type parameter(s), got %d", name, len(d.TypeParams), len(args))
		return unknown
	}
	bound := make(map[string]ast.TypeExpr, len(args))
	for i, p := range d.TypeParams {
		bound[p] = args[i]
	}
	r.open = append(r.open, name)
	record := r.typ(d.Record, bound)
	r.open = r.open[:len(r.open)-1]
	if rec, ok := record.(ast.TypeRecord); ok {
		rec.Loc = loc
		return rec
	}
	return record
}

// cutModule splits `ledger.Account`. Linked names have dots too, but in
// front of a "::".
func cutModule(name string) (module, member string, ok bool) {
	for i := len(name) - 1; i >= 0 && name[i] != ':'; i-- {
		if name[i] == '.' {
			return name[:i], name[i+1:], true
		}
	}
	return "", "", false
}

func (r *recordTypes) effects(row []ast.EffectRef, bound map[string]ast.TypeExpr) []ast.EffectRef {
	if row == nil {
		return nil
	}
	out := make([]ast.EffectRef, len(row))
	for i, e := range row {
		if arg, ok := bound[e.Name].(ast.TypeName); ok {
			e.Name = arg.Name
		} else if r.inDecl != "" && r.s.isEffectRowVar(e.Name) && !r.imported[e.Name] {
			r.report("E300", r.decls[r.inDecl].Loc, "unknown effect '%s' in record type '%s'; if it stands for any effect, declare it: `type %s<%s> = ...`", e.Name, r.inDecl, r.inDecl, e.Name)
		}
		if e.Raises != nil {
			e.Raises = r.typ(e.Raises, bound)
		}
		out[i] = e
	}
	return out
}

// program expands the types in every declaration. Types in the bodies are
// expanded where the checker meets them. The record declarations themselves
// have served their purpose and are left out.
func (r *recordTypes) program(p *ast.Program) *ast.Program {
	out := make([]ast.TopLevel, 0, len(p.TopLevels))
	list := func(ts []ast.TypeExpr, bound map[string]ast.TypeExpr) []ast.TypeExpr {
		expanded := make([]ast.TypeExpr, len(ts))
		for i, t := range ts {
			expanded[i] = r.typ(t, bound)
		}
		return expanded
	}
	sig := func(s ast.TypeSig, bound map[string]ast.TypeExpr) ast.TypeSig {
		return ast.MapSig(s,
			func(t ast.TypeExpr) ast.TypeExpr { return r.typ(t, bound) },
			func(row []ast.EffectRef) []ast.EffectRef { return r.effects(row, bound) })
	}
	constraints := func(cs []ast.Constraint) []ast.Constraint {
		expanded := make([]ast.Constraint, len(cs))
		for i, c := range cs {
			c.TypeArgs = list(c.TypeArgs, nil)
			expanded[i] = c
		}
		return expanded
	}
	for _, tl := range p.TopLevels {
		switch d := tl.(type) {
		case ast.TopDefinition:
			d.Sig, d.Constraints = sig(d.Sig, nil), constraints(d.Constraints)
			tl = d
		case ast.TopTypeDecl:
			if d.Record != nil {
				continue
			}
			bound := own(d.TypeParams)
			variants := make([]ast.Variant, len(d.Variants))
			for i, v := range d.Variants {
				variants[i] = ast.Variant{Name: v.Name, Fields: list(v.Fields, bound)}
			}
			d.Variants = variants
			tl = d
		case ast.TopEffectDecl:
			ops := make([]ast.OpSig, len(d.Ops))
			for i, op := range d.Ops {
				ops[i] = ast.OpSig{Name: op.Name, Sig: sig(op.Sig, nil)}
			}
			d.Ops = ops
			tl = d
		case ast.TopEffectAlias:
			bound := own(d.Params)
			d.Effects, d.Subtracted = r.effects(d.Effects, bound), r.effects(d.Subtracted, bound)
			tl = d
		case ast.TopInterfaceDecl:
			bound := own(append([]string{"Self"}, d.TypeParams...))
			methods := make([]ast.MethodSig, len(d.Methods))
			for i, m := range d.Methods {
				methods[i] = ast.MethodSig{Name: m.Name, Sig: sig(m.Sig, bound)}
			}
			d.Methods = methods
			tl = d
		case ast.TopImplBlock:
			if name := typeHead(d.ForType); r.decls[name].Record != nil {
				r.report("E206", d.Loc, "'%s' names a record type, and records share their behaviour, so it can't have an impl of its own; give it a constructor, as in `type %s = %s({...})`", name, name, name)
				continue
			}
			d.ForType, d.TypeArgs, d.Constraints = r.typ(d.ForType, nil), list(d.TypeArgs, nil), constraints(d.Constraints)
			tl = d
		}
		out = append(out, tl)
	}
	return &ast.Program{TopLevels: out}
}

func typeHead(te ast.TypeExpr) string {
	switch t := te.(type) {
	case ast.TypeName:
		return t.Name
	case ast.TypeGeneric:
		return t.Name
	}
	return ""
}
