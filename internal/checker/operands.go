package checker

import (
	"fmt"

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
		if v, ok := f.Object.(ast.ExprVar); ok && !env.isLocal(v.Name) {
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
	switch {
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
	"math.abs": true, "math.min": true, "math.max": true,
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
		row, tail := s.applyEffectRowSubst(at.Effects)
		others, otherTail := s.applyEffectRowSubst(bt.Effects)
		row = append(row, others...) // duplicates are harmless in a row
		if tail < 0 {
			tail = otherTail
		}
		if tail >= 0 {
			row = append(row, EVar{ID: tail})
		}
		return TFn{Param: at.Param, Result: s.mergeFnEffect(at.Result, bt.Result), Effects: row}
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
