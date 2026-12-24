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
	if key := s.badDictKey(name, argTypes); key != nil {
		*errors = append(*errors, TypeError{
			Code:     "E304",
			Message:  fmt.Sprintf("%s: dict keys are Str or Int, got %s", name, showTypeWith(key, make(map[int]string))),
			Location: call.Loc,
		})
	}
	switch {
	case name == "http.req" && len(argTypes) == 1:
		s.checkRequest(argTypes[0], call.Args[0], errors)
	case name == "col.sort-by" && len(argTypes) == 2:
		if f, ok := s.applyTypeSubst(argTypes[1]).(TFn); ok && containsFn(f.Result) {
			*errors = append(*errors, TypeError{
				Code:     "E205",
				Message:  "col.sort-by takes a function from an item to its sort key, as in col.sort-by(xs, fn(x) => x.age); to compare two items use col.sortby",
				Location: call.Args[1].ExprLoc(),
			})
		}
	case orderedBuiltins[name]:
		for i, t := range argTypes {
			if t = s.applyTypeSubst(t); containsFn(t) {
				s.reportUnordered(name, t, call.Args[i], errors)
				return
			}
		}
	case orderedListBuiltins[name]:
		if t, ok := elem(); ok && containsFn(t) {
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
			Message:  fmt.Sprintf("argument 2: the comparator must return an Int or an Ordering, got %s (compare two keys with cmp(a, b))", showTypeWith(t, make(map[int]string))),
			Location: call.Args[1].ExprLoc(),
		})
	case numericListBuiltins[name]:
		t, ok := elem()
		if !ok || isAnyType(t) || isUnresolvedVar(s, t) || numCompatible(t, TInt) {
			return
		}
		*errors = append(*errors, TypeError{
			Code:     "E304",
			Message:  fmt.Sprintf("argument 1: %s needs a list of Int or Rat, got [%s]", name, showTypeWith(t, make(map[int]string))),
			Location: call.Args[0].ExprLoc(),
		})
	}
}

// badDictKey returns the key type of a dict builtin's arguments if it is
// known to be something other than Str or Int.
func (s *checkerState) badDictKey(name string, argTypes []Type) Type {
	var keys []Type
	switch name {
	case "dict.of":
		if len(argTypes) > 0 {
			if l, ok := s.applyTypeSubst(argTypes[0]).(TList); ok {
				if pair, ok := l.Element.(TTuple); ok && len(pair.Elements) == 2 {
					keys = pair.Elements[:1]
				}
			}
		}
	case "dict.get", "dict.get-or", "dict.has", "dict.set", "dict.del", "dict.update":
		if len(argTypes) > 1 {
			keys = argTypes[1:2]
		}
	case "col.count-by":
		if len(argTypes) > 1 {
			if f, ok := s.applyTypeSubst(argTypes[1]).(TFn); ok {
				keys = []Type{f.Result}
			}
		}
	}
	for _, key := range keys {
		key = s.applyTypeSubst(key)
		if b, ok := key.(TBorrow); ok {
			key = b.Inner
		}
		switch t := key.(type) {
		case TVar:
		case TGeneric:
			if t.Name == "Option" || t.Name == "Dict" || s.knownTypes[t.Name] {
				return key
			}
		default:
			if key != TStr && key != TInt {
				return key
			}
		}
	}
	return nil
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
		report("expected a record such as {url: \"...\"}, got " + showTypeWith(t, make(map[int]string)))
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
		Message:  fmt.Sprintf("%s cannot order values of type %s: functions have no ordering", name, showTypeWith(t, make(map[int]string))),
		Location: at.ExprLoc(),
	})
}

func containsFn(t Type) bool {
	switch t := t.(type) {
	case TFn:
		return true
	case TList:
		return containsFn(t.Element)
	case TTuple:
		for _, e := range t.Elements {
			if containsFn(e) {
				return true
			}
		}
	case TRecord:
		for _, f := range t.Fields {
			if containsFn(f.Type) {
				return true
			}
		}
	case TBorrow:
		return containsFn(t.Inner)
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
		if _, isVariant := registry[t.Name]; !isVariant {
			return
		}
		hint = "; match on it first"
	default:
		return
	}
	*errors = append(*errors, TypeError{
		Code:     "E301",
		Message:  fmt.Sprintf("cannot read field '%s' of a value of type %s%s", e.Field, showTypeWith(t, make(map[int]string)), hint),
		Location: e.Loc,
	})
}
