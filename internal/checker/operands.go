package checker

import (
	"fmt"
	"slices"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/token"
)

// ── Builtins whose rules a type signature cannot express ──

// builtinCallee returns the name of the builtin fn refers to, or "" if it
// is not one (including when the program defines something over the name).
func builtinCallee(fn ast.Expr, env *typeEnv) string {
	name := ""
	switch f := fn.(type) {
	case ast.ExprVar:
		if f.Builtin {
			return f.Name
		}
		name = f.Name
	case ast.ExprFieldAccess:
		if v, ok := f.Object.(ast.ExprVar); ok {
			name = v.Name + "." + f.Field
		}
	}
	if name != "" && env.isBuiltin(name) {
		return name
	}
	return ""
}

// orderedBuiltins compare values; orderedListBuiltins compare the elements
// of the list they take.
var (
	orderedBuiltins     = map[string]bool{"lt": true, "gt": true, "lte": true, "gte": true, "cmp": true}
	orderedListBuiltins = map[string]bool{"col.sort": true, "col.min": true, "col.max": true}
	numericListBuiltins = map[string]bool{"col.sum": true, "col.prod": true}
)

// checkBuiltinOperands reports operands a builtin can never handle: ordering
// functions, or summing something other than numbers. Types that merely
// might lack an ordering (a variant without an Ord impl, an unknown type)
// are left to the VM.
func (s *checkerState) checkBuiltinOperands(name string, argTypes []Type, call ast.ExprApply, errors *[]TypeError) {
	elem := func() (Type, bool) {
		if len(argTypes) == 0 {
			return nil, false
		}
		l, ok := s.applyTypeSubst(argTypes[0]).(TList)
		return l.Element, ok
	}
	switch name {
	case "dict.get", "dict.get-or", "dict.has", "dict.set", "dict.del", "dict.update":
		// Int and Rat unify, so the dict's own type doesn't show a Rat key.
		if len(argTypes) > 1 {
			s.noteDict(dictOf(argTypes[1], TAny), call.Loc)
		}
	}
	switch {
	case name == "show" && len(argTypes) == 1:
		if f, ok := s.applyTypeSubst(argTypes[0]).(TFn); ok {
			missing := "it"
			if inner, ok := call.Args[0].(ast.ExprApply); ok {
				missing = "the call"
				switch fn := inner.Fn.(type) {
				case ast.ExprVar:
					missing = "'" + fn.Name + "'"
				case ast.ExprFieldAccess:
					if v, ok := fn.Object.(ast.ExprVar); ok {
						missing = "'" + v.Name + "." + fn.Field + "'"
					}
				}
			}
			*errors = append(*errors, TypeError{
				Code:     "E304",
				Message:  fmt.Sprintf("this is a function, not a value to show: %s still needs %s", missing, neededArg(f.Param)),
				Location: call.Args[0].ExprLoc(),
			})
		}
	case name == "http.req" && len(argTypes) == 1:
		s.checkRequest(argTypes[0], call.Args[0], errors)
	case name == "col.sort-by" && len(argTypes) == 2:
		f, ok := s.applyTypeSubst(argTypes[1]).(TFn)
		if !ok || !hasNoOrder(f.Result) {
			return
		}
		if _, fn := f.Result.(TFn); !fn {
			s.reportUnordered(name, f.Result, call.Args[1], errors)
		} else {
			*errors = append(*errors, TypeError{
				Code:     "E205",
				Message:  "col.sort-by takes a function from an item to its sort key, as in col.sort-by(xs, fn(x) => x.age); to compare two items use col.sortby",
				Location: call.Args[1].ExprLoc(),
			})
		}
	case orderedBuiltins[name]:
		for i, t := range argTypes {
			if t = s.applyTypeSubst(t); hasNoOrder(t) {
				s.reportUnordered(name, t, call.Args[i], errors)
				return
			}
		}
	case orderedListBuiltins[name]:
		if t, ok := elem(); ok && hasNoOrder(t) {
			s.reportUnordered(name, t, call.Args[0], errors)
		}
	case name == "col.sortby" && len(argTypes) == 2:
		t := s.applyTypeSubst(argTypes[1])
		for range 2 {
			f, ok := t.(TFn)
			if !ok {
				return
			}
			t = f.Result
		}
		if g, ok := t.(TGeneric); ok && (g.Name == "Ordering" || isAnyType(g)) || isUnresolvedVar(s, t) || numCompatible(t, TInt) {
			return
		}
		*errors = append(*errors, TypeError{
			Code:     "E304",
			Message:  fmt.Sprintf("argument 2: the comparator must return an Int or an Ordering, got %s (compare two keys with cmp(a, b))", showTypeWith(t, s.varNames())),
			Location: call.Args[1].ExprLoc(),
		})
	case numericListBuiltins[name]:
		t, ok := elem()
		if !ok || isAnyType(t) || isUnresolvedVar(s, t) || numCompatible(t, TInt) {
			return
		}
		*errors = append(*errors, TypeError{
			Code:     "E304",
			Message:  fmt.Sprintf("argument 1: %s needs a list of Int or Rat, got [%s]", name, showTypeWith(t, s.varNames())),
			Location: call.Args[0].ExprLoc(),
		})
	}
}

func neededArg(t Type) string {
	if _, unknown := t.(TVar); unknown || t == TUnit {
		return "to be called"
	}
	return "an argument of type " + showType(t)
}

// dictUse is a type with a dict in it, and the code it came up in.
type dictUse struct {
	t   Type
	loc token.Loc
}

func (s *checkerState) noteDict(t Type, loc token.Loc) {
	if containsType(s.applyTypeSubst(t), isDict) {
		s.dicts = append(s.dicts, dictUse{t, loc})
	}
}

// checkDictKeys reports dicts whose keys turned out to be something other
// than Str or Int, each such type where it first comes up.
func (s *checkerState) checkDictKeys() {
	reported := map[string]bool{}
	for _, use := range s.dicts {
		containsType(s.applyTypeSubst(use.t), func(t Type) bool {
			if !isDict(t) || s.canBeDictKey(t.(TGeneric).Args[0]) {
				return false
			}
			key := showTypeWith(t.(TGeneric).Args[0], s.varNames())
			if !reported[key] {
				reported[key] = true
				s.lateErrors = append(s.lateErrors, TypeError{
					Code: "E304", Message: "dict keys are Str or Int, got " + key, Location: use.loc,
				})
			}
			return false
		})
	}
}

func (s *checkerState) canBeDictKey(key Type) bool {
	switch key := key.(type) {
	case TBorrow:
		return s.canBeDictKey(key.Inner)
	case TVar:
		return true
	case TGeneric:
		// A name that isn't a type is a type parameter.
		return key.Name != "Option" && key.Name != "Ordering" && key.Name != "Dict" && !s.knownTypes[key.Name]
	}
	return key == TStr || key == TInt
}

// dictAsPairs is the type a for loop sees when it goes over a value of
// type t: a dict is a list of (key, value) pairs.
func (s *checkerState) dictAsPairs(t Type) Type {
	resolved := s.applyTypeSubst(t)
	if b, ok := resolved.(TBorrow); ok {
		resolved = b.Inner
	}
	if d, ok := resolved.(TGeneric); ok && d.Name == "Dict" && len(d.Args) == 2 {
		return TList{Element: TTuple{Elements: d.Args}}
	}
	return t
}

// dictHint says what to use where a dict was given and a list is needed.
func (s *checkerState) dictHint(want, got Type) string {
	_, isList := s.applyTypeSubst(want).(TList)
	if d, ok := s.applyTypeSubst(got).(TGeneric); ok && d.Name == "Dict" && isList {
		return " (dict.len counts its keys; dict.keys, dict.vals and dict.pairs give lists)"
	}
	return ""
}

// requestFields are what http.req takes; only url is required.
var requestFields = []RecordField{
	{Name: "url", Type: TStr}, {Name: "method", Type: TStr}, {Name: "body", Type: TStr}, {Name: "timeout", Type: TInt},
	{Name: "headers", Type: TList{Element: TTuple{Elements: []Type{TStr, TStr}}}},
}

func (s *checkerState) checkRequest(t Type, at ast.Expr, errors *[]TypeError) {
	report := func(message string) {
		*errors = append(*errors, TypeError{Code: "E304", Message: "http.req: " + message, Location: at.ExprLoc()})
	}
	t = s.applyTypeSubst(s.applyRowSubst(t))
	if isAnyType(t) || isUnresolvedVar(s, t) {
		return
	}
	req, ok := t.(TRecord)
	if !ok {
		report("expected a record such as {url: \"...\"}, got " + showTypeWith(t, s.varNames()))
		return
	}
	hasURL := req.RowVar >= 0
	for _, f := range req.Fields {
		hasURL = hasURL || f.Name == "url"
		i := slices.IndexFunc(requestFields, func(known RecordField) bool { return known.Name == f.Name })
		if i < 0 {
			report(fmt.Sprintf("unknown field '%s'; it takes url, method, headers, body and timeout (ms)", f.Name))
			continue
		}
		got := f.Type
		if f.Name == "headers" {
			got = s.dictAsPairs(got)
		}
		if !s.unifyTypes(got, requestFields[i].Type) {
			got, want := s.showT2(f.Type, requestFields[i].Type)
			report(fmt.Sprintf("field '%s' has type %s, expected %s", f.Name, got, want))
		}
	}
	if !hasURL {
		report("the field 'url' is missing")
	}
}

func (s *checkerState) reportUnordered(name string, t Type, at ast.Expr, errors *[]TypeError) {
	*errors = append(*errors, TypeError{
		Code:     "E205",
		Message:  fmt.Sprintf("%s cannot order values of type %s: functions and dicts have no ordering", name, showTypeWith(t, s.varNames())),
		Location: at.ExprLoc(),
	})
}

// hasNoOrder reports whether values of a type can never be ordered because
// there is a function or a dict in it.
func hasNoOrder(t Type) bool {
	return containsType(t, func(t Type) bool {
		_, fn := t.(TFn)
		return fn || isDict(t)
	})
}

// containsType reports whether found holds for a type or one inside it, not
// looking into functions.
func containsType(t Type, found func(Type) bool) bool {
	if found(t) {
		return true
	}
	in := func(t Type) bool { return containsType(t, found) }
	switch t := t.(type) {
	case TList:
		return in(t.Element)
	case TTuple:
		return slices.ContainsFunc(t.Elements, in)
	case TGeneric:
		return slices.ContainsFunc(t.Args, in)
	case TRecord:
		return slices.ContainsFunc(t.Fields, func(f RecordField) bool { return in(f.Type) })
	case TBorrow:
		return in(t.Inner)
	}
	return false
}

// arithmeticBuiltins return a Rat as soon as one operand is a Rat.
var arithmeticBuiltins = map[string]bool{
	"add": true, "sub": true, "mul": true, "div": true, "negate": true,
	"math.abs": true, "math.min": true, "math.max": true, "math.pow": true,
}

// numericResult gives an arithmetic builtin applied to a Rat its Rat
// result; nil means the declared (Int) type stands.
func (s *checkerState) numericResult(name string, argTypes []Type, arity int) Type {
	if !arithmeticBuiltins[name] || len(argTypes) != arity || (arity == 1 && name != "negate" && name != "math.abs") {
		return nil
	}
	for _, t := range argTypes {
		if typeSame(s.applyTypeSubst(t), TRat) {
			return TRat
		}
	}
	return nil
}

// accumulatorCallbacks take the running result as their first parameter. A
// record seed such as {} is routinely grown by the callback, so its exact
// fields are not imposed on that parameter.
var accumulatorCallbacks = map[string]bool{
	"fold": true, "__for_fold": true, "iter.fold": true, "iter.scan": true, "col.scan": true,
}

// lambdaParamHint reads the parameter types a callee expects of a lambda
// argument out of the callee's (by now partly solved) parameter type.
func (s *checkerState) lambdaParamHint(lam ast.ExprLambda, param Type, callee string) []Type {
	hint := make([]Type, len(lam.Params))
	cur := s.applyTypeSubst(s.applyRowSubst(param))
	for i := range lam.Params {
		fn, ok := cur.(TFn)
		if !ok {
			break
		}
		cur = fn.Result
		if _, unknown := fn.Param.(TVar); unknown {
			continue
		}
		if _, isRecord := fn.Param.(TRecord); isRecord && i == 0 && accumulatorCallbacks[callee] {
			continue
		}
		hint[i] = fn.Param
	}
	return hint
}

// mergeFnEffects widens base, the type chosen for several alternatives (list
// elements, branches), so that a function in it admits the effects of every
// alternative rather than only the first's.
func (s *checkerState) mergeFnEffects(base Type, others ...Type) Type {
	for _, other := range others {
		base = s.mergeFnEffect(s.applyTypeSubst(base), s.applyTypeSubst(other))
	}
	return base
}

func (s *checkerState) mergeFnEffect(a, b Type) Type {
	switch at := a.(type) {
	case TFn:
		bt, ok := b.(TFn)
		if !ok {
			return a
		}
		row := append(append([]Effect{}, at.Effects...), bt.Effects...)
		return TFn{Param: at.Param, Result: s.mergeFnEffect(at.Result, bt.Result), Effects: s.applyEffectRowSubst(row)}
	case TList:
		if bt, ok := b.(TList); ok {
			return TList{Element: s.mergeFnEffect(at.Element, bt.Element)}
		}
	case TTuple:
		if bt, ok := b.(TTuple); ok && len(at.Elements) == len(bt.Elements) {
			elems := make([]Type, len(at.Elements))
			for i := range elems {
				elems[i] = s.mergeFnEffect(at.Elements[i], bt.Elements[i])
			}
			return TTuple{Elements: elems}
		}
	case TRecord:
		if bt, ok := b.(TRecord); ok {
			other := make(map[string]Type, len(bt.Fields))
			for _, f := range bt.Fields {
				other[f.Name] = f.Type
			}
			fields := append([]RecordField{}, at.Fields...)
			for i, f := range fields {
				if t, ok := other[f.Name]; ok {
					fields[i].Type = s.mergeFnEffect(f.Type, t)
				}
			}
			return TRecord{Fields: fields, RowVar: at.RowVar}
		}
	case TGeneric:
		if bt, ok := b.(TGeneric); ok && at.Name == bt.Name && len(at.Args) == len(bt.Args) && len(at.Args) > 0 {
			args := make([]Type, len(at.Args))
			for i := range args {
				args[i] = s.mergeFnEffect(at.Args[i], bt.Args[i])
			}
			return TGeneric{Name: at.Name, Args: args}
		}
	}
	return a
}

// forResultUnused reports whether a for loop's result list holds nothing
// worth typing: units, or values already Any. Such a loop is typed Any so it
// can stand in one branch with `()` in the other:
// `if ready then for x in xs do print(x) else ()`.
func (s *checkerState) forResultUnused(result Type) bool {
	l, ok := s.applyTypeSubst(result).(TList)
	return ok && (typeSame(l.Element, TUnit) || isAnyType(l.Element))
}

// markTailBranches records every if and match whose value is the value of
// body.
func markTailBranches(body ast.Expr, out map[token.Loc]bool) {
	switch e := body.(type) {
	case ast.ExprIf:
		out[e.Loc] = true
		markTailBranches(e.Then, out)
		markTailBranches(e.Else, out)
	case ast.ExprMatch:
		out[e.Loc] = true
		for _, arm := range e.Arms {
			markTailBranches(arm.Body, out)
		}
	case ast.ExprLet:
		if e.Body != nil {
			markTailBranches(e.Body, out)
		}
	}
}

// discardedLoop reports whether one of two alternatives is a loop run for its
// effects and the other is (): `if dry then print(x) else for f in fs do
// proc.sh(f)`. The loop's list of results is then not a type error, just
// unused.
func discardedLoop(a ast.Expr, at Type, b ast.Expr, bt Type) bool {
	return typeSame(at, TUnit) && endsInLoop(b) || typeSame(bt, TUnit) && endsInLoop(a)
}

func endsInLoop(e ast.Expr) bool {
	switch e := e.(type) {
	case ast.ExprLet:
		return e.Body != nil && endsInLoop(e.Body)
	case ast.ExprMatch: // what `let Entry(xs) = e` becomes
		return len(e.Arms) == 1 && endsInLoop(e.Arms[0].Body)
	case ast.ExprApply:
		v, ok := e.Fn.(ast.ExprVar)
		return ok && v.Name == "__for_each"
	}
	return false
}

// checkHiddenField reports X.f where X is a local record with a field f but
// the dotted name X.f also exists on its own. The name wins, so the field can
// only be reached after renaming the local.
func (s *checkerState) checkHiddenField(obj ast.ExprVar, e ast.ExprFieldAccess, env *typeEnv, errors *[]TypeError) {
	if !env.isLocal(obj.Name) {
		return
	}
	t, _ := env.get(obj.Name)
	rec, ok := s.applyRowSubst(s.applyTypeSubst(t)).(TRecord)
	if !ok {
		return
	}
	for _, f := range rec.Fields {
		if f.Name == e.Field {
			*errors = append(*errors, TypeError{
				Code:     "E312",
				Message:  fmt.Sprintf("'%s.%s' is a function of the module '%s', but the local variable '%s' has a field '%s' too; rename the variable to use the field", obj.Name, e.Field, obj.Name, obj.Name, e.Field),
				Location: e.Loc,
			})
			return
		}
	}
}

// checkHasFields reports field access on a value that certainly has no
// fields. Values of unknown type are left to the VM.
func (s *checkerState) checkHasFields(e ast.ExprFieldAccess, t Type, registry map[string][]string, errors *[]TypeError) {
	hint := ""
	switch t := t.(type) {
	case TPrimitive, TFn:
	case TList:
		hint = "; read elements with get, or a field of each with map(xs, fn(x) => x." + e.Field + ")"
	case TTuple:
		hint = "; take a tuple apart with a pattern"
	case TGeneric:
		if isDict(t) {
			hint = "; look up a key with dict.get(d, \"" + e.Field + "\")"
			break
		}
		if _, isVariant := registry[t.Name]; !isVariant {
			return
		}
		hint = "; match on it first"
	default:
		return
	}
	*errors = append(*errors, TypeError{
		Code:     "E301",
		Message:  fmt.Sprintf("cannot read field '%s' of a value of type %s%s", e.Field, showTypeWith(t, s.varNames()), hint),
		Location: e.Loc,
	})
}
