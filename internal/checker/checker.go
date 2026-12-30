package checker

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/token"
)

// TypeError is a structured type error.
type TypeError struct {
	Code     string
	Message  string
	Location token.Loc
}

func (e TypeError) Error() string {
	return fmt.Sprintf("[%s] %s (at %s)", e.Code, e.Message, e.Location)
}

// ── Checker state ──

type checkerState struct {
	operators *typeEnv // builtins behind operators, whatever the program defines
	// Refinement tracking
	fnRefInfo       map[string]*fnRefInfo
	varRefinements  map[string]string
	pathConditions  []string
	fnConstraints   map[string]*fnConstraintInfo
	fnParamTypeExps map[string][]ast.TypeExpr

	// Row/type variable substitution
	rowSubst        map[int]*rowSubstEntry
	effectRowSubst  map[int]*effectRowSubstEntry
	namedRowVars    map[string]int
	namedEffectVars map[string]int
	// rigidEffects are the row variables of the signature being checked: they
	// stand for effects only the caller knows, so nothing may bind them.
	rigidEffects map[int]string
	// slackEffects are variables left at the end of a solved row only so that
	// a second callback can widen it. They stand for no effect.
	slackEffects  map[int]bool
	effectAliases map[string]*effectAliasEntry
	typeSubst     map[int]Type
	knownTypes    map[string]bool
	fnTypeParamVs map[string]map[string]Type

	// Registries
	variants      map[string][]string // variant type → constructors
	importedNames map[string]bool     // from use declarations nothing resolved
	lateErrors    []TypeError         // found where no error list is at hand
	implRegistry  map[string][]implEntry

	// Module resolution
	moduleResolver            ModuleTypeResolver
	moduleEffectAliasResolver ModuleEffectAliasResolver

	// Effect inference: opMap resolves an operation name to its effect
	// (user `effect` decls plus builtin `raise`→`exn`). effectScopes is a
	// stack of the effects performed by the function/lambda body currently
	// being inferred; the top scope accumulates effects from applications
	// and `perform`, and is checked against the declared row at the def
	// boundary. Empty stack = not inside a tracked body (effects ignored).
	opMap effectOpMap
	// partlyHandled maps an effect some handler covers in part to the
	// operations it leaves out.
	partlyHandled map[string]string
	// lambdaParams holds the parameter types of the lambdas being checked.
	lambdaParams []Type
	// dicts are the dict types met so far; their keys are checked once all
	// types are known.
	dicts []dictUse
	// sigLoc is the definition whose signature is being read.
	sigLoc token.Loc
	// callLoc is the call whose effects are being recorded.
	callLoc token.Loc
	// records expands the names of record types in annotations.
	records *recordTypes
	// widened and exnSources belong to inferred exn effects, see widen.
	widened    map[int]bool
	exnSources map[int][]int
	notWidened map[int]bool // what isWidened found since the last widen
	// sigTypeParams are the type parameters of the definition being checked.
	sigTypeParams map[string]Type
	effectScopes  []*effectScope

	// lambdaHint carries the parameter types the callee expects from the
	// application being checked to the lambda argument inferred next, which
	// uses them for its unannotated parameters. nil entries mean unknown.
	lambdaHint []Type

	// dynamicBranches holds the if/match expressions in tail position of a
	// function declared to return Any. Their branches may differ in type.
	dynamicBranches map[token.Loc]bool
}

// effectScope accumulates the effects performed by one function or lambda
// body during inference. `named` holds concrete effect labels (io, exn,
// async, or user effect names); `tails` holds the unsolved row variables of
// polymorphic functions it called.
type effectScope struct {
	named  map[string]bool
	tails  map[int]bool
	raises []raise // what makes up the exn in named
	// unknownRaise is set when the body runs a function whose effects are
	// known only to the caller, and may raise anything.
	unknownRaise bool
}

// pushEffectScope begins accumulating effects for a new body.
func (s *checkerState) pushEffectScope() {
	s.effectScopes = append(s.effectScopes, &effectScope{named: make(map[string]bool), tails: make(map[int]bool)})
}

// popEffectScope ends the current body's accumulation and returns it.
func (s *checkerState) popEffectScope() *effectScope {
	n := len(s.effectScopes)
	if n == 0 {
		return &effectScope{named: make(map[string]bool), tails: make(map[int]bool)}
	}
	sc := s.effectScopes[n-1]
	s.effectScopes = s.effectScopes[:n-1]
	return sc
}

// opsOf lists an effect's operations.
func (s *checkerState) opsOf(effect string) []string {
	var ops []string
	for op, eff := range s.opMap {
		if eff == effect {
			ops = append(ops, op)
		}
	}
	sort.Strings(ops)
	return ops
}

// uncoveredOps lists the operations of an effect that a handler has no arm
// for. An effect without operations, such as io, can't be handled and
// yields its own name.
func (s *checkerState) uncoveredOps(effect string, covered map[string]bool) []string {
	ops := s.opsOf(effect)
	if len(ops) == 0 {
		return []string{effect}
	}
	return slices.DeleteFunc(ops, func(op string) bool { return covered[op] })
}

// addEffectName records a single concrete effect in the current scope.
// No-op when not inside a tracked body.
func (s *checkerState) addEffectName(name string) {
	if n := len(s.effectScopes); n > 0 {
		s.effectScopes[n-1].named[name] = true
	}
}

// effectScopeToRow renders an accumulated scope as an effect row: its
// concrete effects (sorted for determinism) plus the row variables of the
// polymorphic functions it called.
func (s *checkerState) effectScopeToRow(sc *effectScope) []Effect {
	names := make([]string, 0, len(sc.named))
	for n := range sc.named {
		names = append(names, n)
	}
	sort.Strings(names)
	row := make([]Effect, 0, len(names)+1)
	for _, n := range names {
		if n == "exn" {
			row = append(row, s.inferExn(s.raisedIn(sc), sc.raises))
		} else {
			row = append(row, ENamed{Name: n})
		}
	}
	tails := make([]int, 0, len(sc.tails))
	for id := range sc.tails {
		tails = append(tails, id)
	}
	sort.Ints(tails)
	for _, id := range tails {
		row = append(row, EVar{ID: id})
	}
	return row
}

// addEffectRow records a resolved effect row (concrete effects plus row
// variables) in the current scope. No-op when not inside a tracked body.
func (s *checkerState) addEffectRow(effects []Effect) {
	n := len(s.effectScopes)
	if n == 0 {
		return
	}
	sc := s.effectScopes[n-1]
	row := s.resolveEffectRow(effects)
	_, saysWhatItRaises := exnIn(row)
	for _, e := range row {
		switch e := e.(type) {
		case ENamed:
			sc.named[e.Name] = true
			if e.Name == "exn" {
				sc.raises = append(sc.raises, raise{loc: s.callLoc})
			}
		case EExn:
			sc.named["exn"] = true
			sc.raises = append(sc.raises, raise{of: e.Raised, inferred: e.Inferred, loc: s.callLoc})
		case EVar:
			if !s.slackEffects[e.ID] {
				sc.tails[e.ID] = true
				if !saysWhatItRaises && (s.rigidEffects[e.ID] != "" || s.paramEffect(e.ID)) {
					sc.unknownRaise = true
				}
			}
		}
	}
}

// declaredEffectRow resolves a signature's declared effect row (expanding
// aliases and applying subtraction) into concrete effects and row
// variables. Attaching it to a function's type lets call sites propagate
// the callee's effects into the caller's inferred row. Alias-resolution
// errors are surfaced by the main pass, so they are discarded here. vars
// holds the type parameters that an `exn[T]` in the row may mention.
func (s *checkerState) declaredEffectRow(effects, subtracted []ast.EffectRef, aliases map[string]*effectAliasEntry, vars map[string]Type) []Effect {
	var ignore []TypeError
	expanded := expandEffects(effects, aliases, &ignore, token.Loc{})
	expandedSub := expandEffects(subtracted, aliases, &ignore, token.Loc{})
	resolved := resolveEffectSubtraction(expanded, expandedSub, &ignore, token.Loc{})
	unknown := map[string]bool{}
	for _, r := range slices.Concat(effects, subtracted) {
		if aliases[r.Name] == nil && !s.knownTypes[r.Name] && !BuiltinTypeNames[r.Name] && !s.importedNames[r.Name] && !s.isEffectRowVar(r.Name) {
			s.lateErrors = append(s.lateErrors, TypeError{
				Code:     "E402",
				Message:  fmt.Sprintf("unknown effect '%s'; %s", r.Name, unknownEffectHint(r.Name)),
				Location: s.sigLoc,
			})
			unknown[r.Name] = true
		}
	}
	var row []Effect
	for _, r := range resolved {
		if unknown[r.Name] {
			continue // reported above; callers need no second error
		}
		if s.isEffectRowVar(r.Name) {
			id, ok := s.namedEffectVars[r.Name]
			if !ok {
				id = FreshVar()
				s.namedEffectVars[r.Name] = id
			}
			row = append(row, EVar{ID: id})
		} else if r.Raises != nil {
			row = append(row, EExn{Raised: resolveTypeWithVars(r.Raises, vars, s)})
		} else {
			row = append(row, ENamed{Name: r.Name})
		}
	}
	return row
}

// unknownEffectHint tells a misspelt effect from a lowercase effect variable.
func unknownEffectHint(name string) string {
	if name = ast.SourceName(name); len(name) == 1 {
		return fmt.Sprintf("effect variables are uppercase: write <%s>", strings.ToUpper(name))
	}
	return "declare it with `effect`, import it, or use io, exn or async"
}

// ModuleTypeResolver resolves a module path to exported name → type.
// Used for cross-package type checking.
type ModuleTypeResolver func(modulePath []string) map[string]Type

// EffectAliasInfo describes an exported effect alias from a module.
type EffectAliasInfo struct {
	Params  []string
	Effects []ast.EffectRef
}

// ModuleEffectAliasResolver resolves a module path to exported effect aliases.
type ModuleEffectAliasResolver func(modulePath []string) map[string]*EffectAliasInfo

type fnRefInfo struct {
	paramPreds []string // "" means no predicate
	returnPred string   // "" means no predicate
}

type fnConstraintInfo struct {
	constraints   []ast.Constraint
	paramTypeExps []ast.TypeExpr
}

type rowSubstEntry struct {
	fields []RecordField
	tail   int // -1 if none
}

type effectRowSubstEntry struct {
	effects []Effect
}

type implEntry struct {
	interface_ string
	forType    string
	typeArgs   []string
	loc        token.Loc
}

// ── Integer literal extraction ──

func intLiteralValue(expr ast.Expr) (int64, bool) {
	switch e := expr.(type) {
	case ast.ExprLiteral:
		if lit, ok := e.Value.(ast.LitInt); ok {
			return lit.Value, true
		}
	case ast.ExprApply:
		if v, ok := e.Fn.(ast.ExprVar); ok && v.Name == "negate" && len(e.Args) == 1 {
			if inner, ok := intLiteralValue(e.Args[0]); ok {
				return -inner, true
			}
		}
	case ast.ExprUnary:
		if e.Op == "-" {
			if inner, ok := intLiteralValue(e.Operand); ok {
				return -inner, true
			}
		}
	}
	return 0, false
}

// ── Refinement context helpers ──

type refinementState struct {
	vars  map[string]string
	paths []string
}

func (s *checkerState) saveRefinementState() refinementState {
	vars := make(map[string]string, len(s.varRefinements))
	for k, v := range s.varRefinements {
		vars[k] = v
	}
	paths := make([]string, len(s.pathConditions))
	copy(paths, s.pathConditions)
	return refinementState{vars: vars, paths: paths}
}

func (s *checkerState) restoreRefinementState(st refinementState) {
	s.varRefinements = make(map[string]string, len(st.vars))
	for k, v := range st.vars {
		s.varRefinements[k] = v
	}
	s.pathConditions = make([]string, len(st.paths))
	copy(s.pathConditions, st.paths)
}

// forgetFacts drops what is known about names, which are bound anew from here
// on. A fact that only mentions one of them is about the outer variable too.
func (s *checkerState) forgetFacts(names ...string) {
	for _, name := range names {
		delete(s.varRefinements, name)
		for other, pred := range s.varRefinements {
			if predMentions(pred, name) {
				delete(s.varRefinements, other)
			}
		}
		kept := s.pathConditions[:0:0]
		for _, cond := range s.pathConditions {
			if !predMentions(cond, name) {
				kept = append(kept, cond)
			}
		}
		s.pathConditions = kept
	}
}

func predMentions(pred, name string) bool {
	const probe = "\x00"
	return SubstitutePredVar(pred, name, probe) != SubstitutePredVar(pred, probe, probe)
}

// paramPredicate is the predicate of a parameter's type in terms of v, the
// value refined. The parameter's own name means that value as well.
func paramPredicate(p ast.TypeSigParam) (string, bool) {
	tr, ok := p.Type.(ast.TypeRefined)
	if !ok {
		return "", false
	}
	if p.Name == "v" || !predMentions(tr.Predicate, p.Name) {
		return tr.Predicate, true
	}
	pred := SubstitutePredVar(tr.Predicate, p.Name, "v")
	if strings.Count(pred, "(") == 1 {
		pred = strings.Trim(pred, "()")
	}
	return pred, true
}

func (s *checkerState) collectAssumptions(targetVar string) []string {
	assumptions := make([]string, len(s.pathConditions))
	copy(assumptions, s.pathConditions)
	for name, pred := range s.varRefinements {
		if name == targetVar {
			continue
		}
		assumptions = append(assumptions, SubstitutePredVar(pred, "v", name))
	}
	return assumptions
}

func extractConditionPredicate(expr ast.Expr) (pos, neg string, ok bool) {
	app, isApp := expr.(ast.ExprApply)
	if !isApp {
		return "", "", false
	}
	v, isVar := app.Fn.(ast.ExprVar)
	if !isVar || len(app.Args) != 2 {
		return "", "", false
	}
	type opEntry struct{ sym, negSym string }
	cmpOps := map[string]opEntry{
		"gt": {">", "<="}, "lt": {"<", ">="}, "gte": {">=", "<"},
		"lte": {"<=", ">"}, "eq": {"==", "!="}, "neq": {"!=", "=="},
	}
	entry, found := cmpOps[v.Name]
	if !found {
		return "", "", false
	}
	leftStr, lok := exprToPredString(app.Args[0])
	rightStr, rok := exprToPredString(app.Args[1])
	if !lok || !rok {
		return "", "", false
	}
	return fmt.Sprintf("%s %s %s", leftStr, entry.sym, rightStr),
		fmt.Sprintf("%s %s %s", leftStr, entry.negSym, rightStr), true
}

func exprToPredString(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case ast.ExprVar:
		return e.Name, true
	case ast.ExprLiteral:
		if lit, ok := e.Value.(ast.LitInt); ok {
			return fmt.Sprintf("%d", lit.Value), true
		}
		return "", false
	case ast.ExprApply:
		v, isVar := e.Fn.(ast.ExprVar)
		if !isVar {
			return "", false
		}
		if v.Name == "negate" && len(e.Args) == 1 {
			inner, ok := exprToPredString(e.Args[0])
			if ok {
				return fmt.Sprintf("(-%s)", inner), true
			}
			return "", false
		}
		if len(e.Args) == 2 {
			arithOps := map[string]string{"add": "+", "sub": "-", "mul": "*"}
			sym, found := arithOps[v.Name]
			if !found {
				return "", false
			}
			left, lok := exprToPredString(e.Args[0])
			right, rok := exprToPredString(e.Args[1])
			if lok && rok {
				return fmt.Sprintf("(%s %s %s)", left, sym, right), true
			}
		}
		return "", false
	}
	return "", false
}

func patternToPredicate(pat ast.Pattern, subjectStr string) (string, bool) {
	if pl, ok := pat.(ast.PatLiteral); ok {
		if lit, ok := pl.Value.(ast.LitInt); ok {
			return fmt.Sprintf("%s == %d", subjectStr, lit.Value), true
		}
	}
	return "", false
}

func (s *checkerState) checkRefinementObligation(
	argExpr ast.Expr, reqPred, errorCode, errorPrefix string, errors *[]TypeError,
) bool {
	// Case 1: integer literal
	if litVal, ok := intLiteralValue(argExpr); ok {
		if !CheckLiteral(litVal, reqPred) {
			*errors = append(*errors, TypeError{
				Code:     errorCode,
				Message:  fmt.Sprintf("%s: %d does not satisfy {%s}", errorPrefix, litVal, reqPred),
				Location: exprLoc(argExpr),
			})
		}
		return true
	}
	// Case 2: variable with known refinement
	if v, ok := argExpr.(ast.ExprVar); ok {
		knownPred, has := s.varRefinements[v.Name]
		if has {
			assumptions := s.collectAssumptions("")
			assumptions = append(assumptions, SubstitutePredVar(knownPred, "v", v.Name))
			goal := SubstitutePredVar(reqPred, "v", v.Name)
			result := CheckRefinementWithContext(assumptions, goal)
			if result == "invalid" {
				*errors = append(*errors, TypeError{
					Code:     errorCode,
					Message:  fmt.Sprintf("%s: {%s} does not imply {%s}", errorPrefix, knownPred, reqPred),
					Location: exprLoc(argExpr),
				})
			}
			return true
		}
		// Variable without explicit refinement — check path conditions
		if len(s.pathConditions) > 0 {
			assumptions := s.collectAssumptions("")
			goal := SubstitutePredVar(reqPred, "v", v.Name)
			result := CheckRefinementWithContext(assumptions, goal)
			if result == "invalid" {
				*errors = append(*errors, TypeError{
					Code:     errorCode,
					Message:  fmt.Sprintf("%s: path conditions do not imply {%s}", errorPrefix, reqPred),
					Location: exprLoc(argExpr),
				})
			}
			return result != "unknown"
		}
		// No refinement and no path conditions — unrefined variable cannot satisfy refinement
		*errors = append(*errors, TypeError{
			Code:     errorCode,
			Message:  fmt.Sprintf("%s: variable '%s' has no refinement to satisfy {%s}", errorPrefix, v.Name, reqPred),
			Location: exprLoc(argExpr),
		})
		return true
	}
	// Case 3: arithmetic expression
	if exprStr, ok := exprToPredString(argExpr); ok {
		assumptions := s.collectAssumptions("")
		goal := SubstitutePredVar(reqPred, "v", exprStr)
		result := CheckRefinementWithContext(assumptions, goal)
		if result == "invalid" {
			*errors = append(*errors, TypeError{
				Code:     errorCode,
				Message:  fmt.Sprintf("%s: expression does not satisfy {%s}", errorPrefix, reqPred),
				Location: exprLoc(argExpr),
			})
		}
		return result != "unknown"
	}
	return false
}

func (s *checkerState) checkReturnRefinementPerBranch(
	body ast.Expr, retPred string, errors *[]TypeError, params []ast.TypeSigParam,
) {
	saved := s.saveRefinementState()
	s.varRefinements = make(map[string]string)
	s.pathConditions = nil
	for _, p := range params {
		if pred, ok := paramPredicate(p); ok {
			s.varRefinements[p.Name] = pred
		}
	}
	s.checkReturnBranches(body, retPred, errors)
	s.restoreRefinementState(saved)
}

func (s *checkerState) checkReturnBranches(body ast.Expr, retPred string, errors *[]TypeError) {
	switch b := body.(type) {
	case ast.ExprIf:
		pos, neg, ok := extractConditionPredicate(b.Cond)
		preRef := s.saveRefinementState()
		if ok {
			s.pathConditions = append(s.pathConditions, pos)
		}
		s.checkReturnBranches(b.Then, retPred, errors)
		s.restoreRefinementState(preRef)
		if ok {
			s.pathConditions = append(s.pathConditions, neg)
		}
		if !b.NoElse {
			s.checkReturnBranches(b.Else, retPred, errors)
		}
		s.restoreRefinementState(preRef)
		return
	case ast.ExprMatch:
		subjectStr, sok := exprToPredString(b.Subject)
		preRef := s.saveRefinementState()
		for _, arm := range b.Arms {
			s.restoreRefinementState(preRef)
			bound := ast.PatternVars(arm.Pattern)
			s.forgetFacts(bound...)
			if sok && !slices.ContainsFunc(bound, func(name string) bool { return predMentions(subjectStr, name) }) {
				if patPred, ok := patternToPredicate(arm.Pattern, subjectStr); ok {
					s.pathConditions = append(s.pathConditions, patPred)
				}
			}
			if pos, _, ok := extractConditionPredicate(arm.Guard); ok {
				s.pathConditions = append(s.pathConditions, pos)
			}
			s.checkReturnBranches(arm.Body, retPred, errors)
		}
		s.restoreRefinementState(preRef)
		return
	}
	s.checkRefinementObligation(body, retPred, "E311", "return refinement not satisfied", errors)
}

// ── Type substitution ──

func (s *checkerState) applyTypeSubst(t Type) Type {
	switch t := t.(type) {
	case TVar:
		if sub, ok := s.typeSubst[t.ID]; ok {
			return s.applyTypeSubst(sub)
		}
		return t
	case TFn:
		return TFn{Param: s.applyTypeSubst(t.Param), Result: s.applyTypeSubst(t.Result), Effects: mapRaised(s.settleRaised(t.Effects), s.applyTypeSubst)}
	case TList:
		return TList{Element: s.applyTypeSubst(t.Element)}
	case TTuple:
		elems := make([]Type, len(t.Elements))
		for i, e := range t.Elements {
			elems[i] = s.applyTypeSubst(e)
		}
		return TTuple{Elements: elems}
	case TRecord:
		fields := make([]RecordField, len(t.Fields))
		for i, f := range t.Fields {
			fields[i] = RecordField{Name: f.Name, Tags: f.Tags, Type: s.applyTypeSubst(f.Type)}
		}
		return TRecord{Fields: fields, RowVar: t.RowVar}
	case TGeneric:
		args := make([]Type, len(t.Args))
		for i, a := range t.Args {
			args[i] = s.applyTypeSubst(a)
		}
		return TGeneric{Name: t.Name, Args: args}
	}
	return t
}

func (s *checkerState) typeVarOccursIn(varID int, t Type) bool {
	resolved := s.applyTypeSubst(t)
	switch r := resolved.(type) {
	case TVar:
		return r.ID == varID
	case TFn:
		if raised, _ := exnIn(r.Effects); raised != nil && s.typeVarOccursIn(varID, raised) {
			return true
		}
		return s.typeVarOccursIn(varID, r.Param) || s.typeVarOccursIn(varID, r.Result)
	case TList:
		return s.typeVarOccursIn(varID, r.Element)
	case TTuple:
		for _, e := range r.Elements {
			if s.typeVarOccursIn(varID, e) {
				return true
			}
		}
	case TRecord:
		for _, f := range r.Fields {
			if s.typeVarOccursIn(varID, f.Type) {
				return true
			}
		}
	case TGeneric:
		for _, a := range r.Args {
			if s.typeVarOccursIn(varID, a) {
				return true
			}
		}
	}
	return false
}

func (s *checkerState) unifyTypes(a, b Type) bool {
	ra := s.applyTypeSubst(a)
	rb := s.applyTypeSubst(b)

	if typeSame(ra, rb) {
		return true
	}

	if va, ok := ra.(TVar); ok {
		if vb, ok := rb.(TVar); ok && va.ID == vb.ID {
			return true
		}
		if s.typeVarOccursIn(va.ID, rb) {
			return false
		}
		s.typeSubst[va.ID] = rb
		return true
	}
	if vb, ok := rb.(TVar); ok {
		if s.typeVarOccursIn(vb.ID, ra) {
			return false
		}
		s.typeSubst[vb.ID] = ra
		return true
	}

	// Generic "?" is permissive, and dynamic all the way down: elements of an
	// Any list are Any, not one unknown type they would all have to share.
	if isAnyType(ra) || isAnyType(rb) {
		for id := range s.freeTypeVarsInType(ra) {
			s.typeSubst[id] = TAny
		}
		for id := range s.freeTypeVarsInType(rb) {
			s.typeSubst[id] = TAny
		}
		return true
	}

	if ga, ok := ra.(TGeneric); ok {
		if gb, ok := rb.(TGeneric); ok {
			if monoOption(ga, gb) {
				return true
			}
			if ga.Name != gb.Name || len(ga.Args) != len(gb.Args) {
				return false
			}
			for i := range ga.Args {
				if !s.unifyTypes(ga.Args[i], gb.Args[i]) {
					return false
				}
			}
			return true
		}
	}
	// Borrow coercion: &T unifies with T
	if ba, ok := ra.(TBorrow); ok {
		if _, ok := rb.(TBorrow); !ok {
			return s.unifyTypes(ba.Inner, rb)
		}
	}
	if bb, ok := rb.(TBorrow); ok {
		if _, ok := ra.(TBorrow); !ok {
			return s.unifyTypes(ra, bb.Inner)
		}
	}

	if _, ok := ra.(TGeneric); ok {
		return false
	}
	if _, ok := rb.(TGeneric); ok {
		return false
	}

	// Same tag — structural
	switch ra := ra.(type) {
	case TPrimitive:
		if rb, ok := rb.(TPrimitive); ok {
			return ra.Name == rb.Name || numCompatible(ra, rb)
		}
		return false
	case TFn:
		if rb, ok := rb.(TFn); ok {
			// Parameters run the other way: rb's callers supply them.
			if !s.unifyTypes(rb.Param, ra.Param) || !s.unifyTypes(ra.Result, rb.Result) {
				return false
			}
			// Unify effect rows if either side has effects
			if len(ra.Effects) > 0 || len(rb.Effects) > 0 {
				return s.unifyEffectRows(ra.Effects, rb.Effects)
			}
			return true
		}
		return false
	case TList:
		if rb, ok := rb.(TList); ok {
			return s.unifyTypes(ra.Element, rb.Element)
		}
		return false
	case TTuple:
		if rb, ok := rb.(TTuple); ok {
			if len(ra.Elements) != len(rb.Elements) {
				return false
			}
			for i := range ra.Elements {
				if !s.unifyTypes(ra.Elements[i], rb.Elements[i]) {
					return false
				}
			}
			return true
		}
		return false
	case TRecord:
		if rb, ok := rb.(TRecord); ok {
			aMap := make(map[string]Type, len(ra.Fields))
			for _, f := range ra.Fields {
				aMap[f.Name] = f.Type
			}
			bMap := make(map[string]Type, len(rb.Fields))
			for _, f := range rb.Fields {
				bMap[f.Name] = f.Type
			}
			for name, at := range aMap {
				if bt, ok := bMap[name]; ok {
					if !s.unifyTypes(at, bt) {
						return false
					}
				}
			}
			return true
		}
		return false
	case TBorrow:
		if rb, ok := rb.(TBorrow); ok {
			return s.unifyTypes(ra.Inner, rb.Inner)
		}
		return false
	}
	return false
}

func (s *checkerState) freshTypeVar() Type {
	return TVar{ID: FreshVar()}
}

// ── HM generalization / instantiation ──

func (s *checkerState) freeTypeVarsInType(t Type) map[int]bool {
	result := make(map[int]bool)
	s.walkFreeVars(t, result)
	return result
}

func (s *checkerState) walkFreeVars(t Type, result map[int]bool) {
	resolved := s.applyTypeSubst(t)
	switch r := resolved.(type) {
	case TVar:
		result[r.ID] = true
	case TFn:
		if raised, _ := exnIn(r.Effects); raised != nil {
			s.walkFreeVars(raised, result)
		}
		s.walkFreeVars(r.Param, result)
		s.walkFreeVars(r.Result, result)
	case TList:
		s.walkFreeVars(r.Element, result)
	case TTuple:
		for _, e := range r.Elements {
			s.walkFreeVars(e, result)
		}
	case TRecord:
		for _, f := range r.Fields {
			s.walkFreeVars(f.Type, result)
		}
	case TGeneric:
		for _, a := range r.Args {
			s.walkFreeVars(a, result)
		}
	}
}

func (s *checkerState) generalizeType(envFreeVars map[int]bool, t Type) TypeScheme {
	resolved := s.applyTypeSubst(t)
	varsInType := s.freeTypeVarsInType(resolved)
	var quantified []int
	for v := range varsInType {
		if !envFreeVars[v] {
			quantified = append(quantified, v)
		}
	}
	return TypeScheme{TypeVars: quantified, Body: resolved}
}

func (s *checkerState) instantiateScheme(scheme TypeScheme) Type {
	if len(scheme.TypeVars) == 0 {
		return scheme.Body
	}
	mapping := make(map[int]Type, len(scheme.TypeVars))
	for _, v := range scheme.TypeVars {
		mapping[v] = s.freshTypeVar()
	}
	return s.instantiateBody(scheme.Body, mapping)
}

func (s *checkerState) instantiateBody(t Type, mapping map[int]Type) Type {
	switch t := t.(type) {
	case TVar:
		if m, ok := mapping[t.ID]; ok {
			return m
		}
		return t
	case TFn:
		return TFn{
			Param:   s.instantiateBody(t.Param, mapping),
			Result:  s.instantiateBody(t.Result, mapping),
			Effects: mapRaised(t.Effects, func(t Type) Type { return s.instantiateBody(t, mapping) }),
		}
	case TList:
		return TList{Element: s.instantiateBody(t.Element, mapping)}
	case TTuple:
		elems := make([]Type, len(t.Elements))
		for i, e := range t.Elements {
			elems[i] = s.instantiateBody(e, mapping)
		}
		return TTuple{Elements: elems}
	case TRecord:
		fields := make([]RecordField, len(t.Fields))
		for i, f := range t.Fields {
			fields[i] = RecordField{Name: f.Name, Tags: f.Tags, Type: s.instantiateBody(f.Type, mapping)}
		}
		return TRecord{Fields: fields, RowVar: t.RowVar}
	case TGeneric:
		args := make([]Type, len(t.Args))
		for i, a := range t.Args {
			args[i] = s.instantiateBody(a, mapping)
		}
		return TGeneric{Name: t.Name, Args: args}
	}
	return t
}

// ── Row substitution ──

func (s *checkerState) applyRowSubst(t Type) Type {
	switch t := t.(type) {
	case TRecord:
		resolvedFields := make([]RecordField, len(t.Fields))
		for i, f := range t.Fields {
			resolvedFields[i] = RecordField{Name: f.Name, Tags: f.Tags, Type: s.applyRowSubst(f.Type)}
		}
		if t.RowVar >= 0 {
			allFields := append([]RecordField{}, resolvedFields...)
			tail := t.RowVar
			for tail >= 0 {
				sub, ok := s.rowSubst[tail]
				if !ok {
					break
				}
				for _, f := range sub.fields {
					tags := f.Tags
					if tags == nil {
						tags = []string{}
					}
					allFields = append(allFields, RecordField{Name: f.Name, Tags: tags, Type: s.applyRowSubst(f.Type)})
				}
				tail = sub.tail
			}
			sort.Slice(allFields, func(i, j int) bool {
				return allFields[i].Name < allFields[j].Name
			})
			return TRecord{Fields: allFields, RowVar: tail}
		}
		return TRecord{Fields: resolvedFields, RowVar: -1}
	case TFn:
		return TFn{Param: s.applyRowSubst(t.Param), Result: s.applyRowSubst(t.Result), Effects: s.applyEffectRowSubst(t.Effects)}
	case TList:
		return TList{Element: s.applyRowSubst(t.Element)}
	case TTuple:
		elems := make([]Type, len(t.Elements))
		for i, e := range t.Elements {
			elems[i] = s.applyRowSubst(e)
		}
		return TTuple{Elements: elems}
	case TBorrow:
		return TBorrow{Inner: s.applyRowSubst(t.Inner)}
	}
	return t
}

func rowOccursIn(rowVarID int, t Type) bool {
	switch t := t.(type) {
	case TRecord:
		if t.RowVar == rowVarID {
			return true
		}
		for _, f := range t.Fields {
			if rowOccursIn(rowVarID, f.Type) {
				return true
			}
		}
	case TFn:
		return rowOccursIn(rowVarID, t.Param) || rowOccursIn(rowVarID, t.Result)
	case TList:
		return rowOccursIn(rowVarID, t.Element)
	case TTuple:
		for _, e := range t.Elements {
			if rowOccursIn(rowVarID, e) {
				return true
			}
		}
	case TBorrow:
		return rowOccursIn(rowVarID, t.Inner)
	}
	return false
}

// paramEffect reports whether an effect variable belongs to a parameter of a
// lambda being checked. All uses of the parameter share it, so it can't be
// given a fresh name at each of them.
func (s *checkerState) paramEffect(id int) bool {
	return slices.ContainsFunc(s.lambdaParams, func(t Type) bool {
		return s.effectVarOccursIn(id, s.applyTypeSubst(t))
	})
}

func (s *checkerState) effectVarOccursIn(id int, t Type) bool {
	in := func(t Type) bool { return s.effectVarOccursIn(id, t) }
	switch t := t.(type) {
	case TFn:
		return slices.Contains(s.resolveEffectRow(t.Effects), Effect(EVar{ID: id})) || in(t.Param) || in(t.Result)
	case TList:
		return in(t.Element)
	case TTuple:
		return slices.ContainsFunc(t.Elements, in)
	case TGeneric:
		return slices.ContainsFunc(t.Args, in)
	case TBorrow:
		return in(t.Inner)
	case TRecord:
		return slices.ContainsFunc(t.Fields, func(f RecordField) bool { return in(f.Type) })
	}
	return false
}

func (s *checkerState) freshenRowVars(t Type, mapping map[int]int) Type {
	if mapping == nil {
		mapping = make(map[int]int)
	}
	freshenID := func(id int) int {
		if _, ok := mapping[id]; !ok {
			mapping[id] = FreshVar()
			if s.slackEffects[id] {
				s.slackEffects[mapping[id]] = true
			}
		}
		return mapping[id]
	}
	switch t := t.(type) {
	case TRecord:
		fields := make([]RecordField, len(t.Fields))
		for i, f := range t.Fields {
			fields[i] = RecordField{Name: f.Name, Tags: f.Tags, Type: s.freshenRowVars(f.Type, mapping)}
		}
		rv := t.RowVar
		if rv >= 0 {
			rv = freshenID(rv)
		}
		return TRecord{Fields: fields, RowVar: rv}
	case TFn:
		var freshEffects []Effect
		for _, e := range s.resolveEffectRow(t.Effects) {
			if ev, ok := e.(EVar); ok && s.rigidEffects[ev.ID] == "" && !s.paramEffect(ev.ID) {
				freshEffects = append(freshEffects, EVar{ID: freshenID(ev.ID)})
			} else if exn, ok := e.(EExn); ok && exn.Inferred == libraryExn {
				freshEffects = append(freshEffects, EExn{Raised: exn.Raised, Inferred: FreshVar()})
			} else {
				freshEffects = append(freshEffects, e)
			}
		}
		return TFn{Param: s.freshenRowVars(t.Param, mapping), Result: s.freshenRowVars(t.Result, mapping), Effects: freshEffects}
	case TList:
		return TList{Element: s.freshenRowVars(t.Element, mapping)}
	case TTuple:
		elems := make([]Type, len(t.Elements))
		for i, e := range t.Elements {
			elems[i] = s.freshenRowVars(e, mapping)
		}
		return TTuple{Elements: elems}
	case TBorrow:
		return TBorrow{Inner: s.freshenRowVars(t.Inner, mapping)}
	}
	return t
}

func (s *checkerState) unifyRecords(
	a, b TRecord, errors *[]TypeError, loc token.Loc,
) bool {
	aRes := s.applyRowSubst(a).(TRecord)
	bRes := s.applyRowSubst(b).(TRecord)

	aFields := make(map[string]Type, len(aRes.Fields))
	for _, f := range aRes.Fields {
		aFields[f.Name] = f.Type
	}
	bFields := make(map[string]Type, len(bRes.Fields))
	for _, f := range bRes.Fields {
		bFields[f.Name] = f.Type
	}

	// Shared fields
	for name, at := range aFields {
		if bt, ok := bFields[name]; ok {
			if !typeEqual(at, bt) && !numCompatible(at, bt) {
				names := s.varNames()
				*errors = append(*errors, TypeError{
					Code:     "E302",
					Message:  fmt.Sprintf(`field type mismatch for "%s": expected %s, got %s`, name, showTypeWith(at, names), showTypeWith(bt, names)),
					Location: loc,
				})
				return false
			}
			if !s.admitEffects(bt, at) {
				want, got := s.showT2(at, bt)
				*errors = append(*errors, TypeError{
					Code:     "E302",
					Message:  fmt.Sprintf(`field "%s" performs undeclared effects: expected %s, got %s`, name, want, got),
					Location: loc,
				})
				return false
			}
		}
	}

	// Only in a
	var onlyInA []RecordField
	for _, f := range aRes.Fields {
		if _, ok := bFields[f.Name]; !ok {
			onlyInA = append(onlyInA, f)
		}
	}
	// Only in b
	var onlyInB []RecordField
	for _, f := range bRes.Fields {
		if _, ok := aFields[f.Name]; !ok {
			onlyInB = append(onlyInB, f)
		}
	}

	if len(onlyInB) > 0 {
		if aRes.RowVar >= 0 {
			if rowOccursIn(aRes.RowVar, b) {
				*errors = append(*errors, TypeError{Code: "E301", Message: "infinite record type (occurs check)", Location: loc})
				return false
			}
			newTail := -1
			if bRes.RowVar >= 0 {
				newTail = bRes.RowVar
			}
			s.rowSubst[aRes.RowVar] = &rowSubstEntry{fields: onlyInB, tail: newTail}
		} else {
			names := make([]string, len(onlyInB))
			for i, f := range onlyInB {
				names[i] = f.Name
			}
			*errors = append(*errors, TypeError{
				Code:     "E303",
				Message:  fmt.Sprintf("record has extra fields: %s", strings.Join(names, ", ")),
				Location: loc,
			})
			return false
		}
	}

	if len(onlyInA) > 0 {
		if bRes.RowVar >= 0 {
			if rowOccursIn(bRes.RowVar, a) {
				*errors = append(*errors, TypeError{Code: "E301", Message: "infinite record type (occurs check)", Location: loc})
				return false
			}
			newTail := -1
			if aRes.RowVar >= 0 {
				newTail = aRes.RowVar
			}
			s.rowSubst[bRes.RowVar] = &rowSubstEntry{fields: onlyInA, tail: newTail}
		} else {
			names := make([]string, len(onlyInA))
			for i, f := range onlyInA {
				names[i] = f.Name
			}
			*errors = append(*errors, TypeError{
				Code:     "E301",
				Message:  fmt.Sprintf("record missing required field(s): %s", strings.Join(names, ", ")),
				Location: loc,
			})
			return false
		}
	}

	if len(onlyInA) == 0 && len(onlyInB) == 0 {
		if aRes.RowVar >= 0 && bRes.RowVar >= 0 && aRes.RowVar != bRes.RowVar {
			s.rowSubst[aRes.RowVar] = &rowSubstEntry{tail: bRes.RowVar}
		}
	}

	return true
}

// ── Effect row unification ──

// resolveEffectRow expands substituted row variables. The result holds each
// concrete effect and each unsolved variable once.
func (s *checkerState) resolveEffectRow(effects []Effect) []Effect {
	var out []Effect
	names := make(map[string]bool)
	vars := make(map[int]bool)
	exnAt := -1
	addExn := func(e EExn) {
		if s.isWidened(e.Inferred) {
			e = EExn{}
		}
		if exnAt < 0 {
			exnAt = len(out)
			out = append(out, nil)
		} else if before, ok := out[exnAt].(EExn); ok {
			e.Raised = s.joinRaised(before.Raised, e.Raised)
			if before.Inferred == 0 {
				e.Inferred = 0
			}
		} else {
			return
		}
		out[exnAt] = e
		if e.Raised == nil {
			out[exnAt] = ENamed{Name: "exn"}
		}
	}
	var walk func([]Effect)
	walk = func(row []Effect) {
		for _, e := range row {
			switch e := e.(type) {
			case EExn:
				addExn(e)
			case ENamed:
				if e.Name == "exn" {
					addExn(EExn{})
				} else if !names[e.Name] {
					names[e.Name] = true
					out = append(out, e)
				}
			case EVar:
				if e.ID < 0 || vars[e.ID] {
					continue
				}
				vars[e.ID] = true
				if sub, ok := s.effectRowSubst[e.ID]; ok {
					walk(sub.effects)
				} else {
					out = append(out, e)
				}
			}
		}
	}
	walk(effects)
	return out
}

// applyEffectRowSubst resolves a row for use in a type, leaving out slack.
func (s *checkerState) applyEffectRowSubst(effects []Effect) []Effect {
	var out []Effect
	for _, e := range s.resolveEffectRow(effects) {
		if v, ok := e.(EVar); ok && s.slackEffects[v.ID] {
			continue
		}
		if exn, ok := e.(EExn); ok {
			e = EExn{Raised: s.applyRowSubst(exn.Raised), Inferred: exn.Inferred}
		}
		out = append(out, e)
	}
	return out
}

// effectsMissing returns what row a has and row b lacks. It leaves what exn
// carries to admitRaised.
func effectsMissing(a, b []Effect) (names, vars []Effect) {
	has := make(map[Effect]bool, len(b))
	for _, e := range b {
		if _, ok := e.(EExn); !ok {
			has[e] = true
		}
	}
	_, hasExn := exnIn(b)
	for _, e := range a {
		if _, isExn := exnIn([]Effect{e}); isExn && hasExn {
			continue
		} else if !isExn && has[e] {
			continue
		}
		if _, ok := e.(EVar); ok {
			vars = append(vars, e)
		} else {
			names = append(names, e)
		}
	}
	return names, vars
}

// bindableEffect returns the last variable of row that may be solved, or -1.
func (s *checkerState) bindableEffect(row []Effect) int {
	id := -1
	for _, e := range row {
		if v, ok := e.(EVar); ok && s.rigidEffects[v.ID] == "" {
			id = v.ID
		}
	}
	return id
}

func (s *checkerState) bindEffect(id int, names, vars []Effect) {
	effects := append([]Effect{}, names...)
	for _, v := range vars {
		if v.(EVar).ID != id {
			effects = append(effects, v)
		}
	}
	slack := FreshVar()
	s.slackEffects[slack] = true
	s.effectRowSubst[id] = &effectRowSubstEntry{effects: append(effects, EVar{ID: slack})}
}

// unifyEffectRows makes a function performing row got acceptable where row
// want is allowed: want's variables absorb what got has over it, and got's
// variables learn what want allows. It fails when want is closed and got
// performs something it does not name.
func (s *checkerState) unifyEffectRows(got, want []Effect) bool {
	a, b := s.resolveEffectRow(got), s.resolveEffectRow(want)
	names, vars := effectsMissing(a, b)
	if gotRaised, raises := exnIn(a); raises {
		if wantRaised, allowed := exnIn(b); allowed && !s.admitRaised(gotRaised, wantRaised) {
			// Without a signature that says exn[T], want has it from a function
			// that was used here before; both together may raise anything.
			i := slices.IndexFunc(b, func(e Effect) bool { exn, ok := e.(EExn); return ok && exn.Inferred != 0 })
			if i >= 0 {
				s.widen(b[i].(EExn).Inferred)
			} else if _, written := exnIn(want); written || s.bindableEffect(b) < 0 {
				return false
			} else {
				names = append(names, ENamed{Name: "exn"})
			}
		}
	}
	if id := s.bindableEffect(b); id >= 0 {
		if len(names) > 0 || len(vars) > 0 {
			s.bindEffect(id, names, vars)
		}
	} else if _, open := effectsMissing(b, nil); len(open) == 0 {
		if len(names) > 0 {
			return false
		}
		for _, v := range vars {
			if s.rigidEffects[v.(EVar).ID] != "" {
				return false // a callback whose effects only the caller knows
			}
		}
	}

	// Slack in got is only room to grow: learning want's effects there would
	// charge later callers for effects got never performs.
	a, b = s.applyEffectRowSubst(got), s.applyEffectRowSubst(want)
	names, vars = effectsMissing(b, a)
	if id := s.bindableEffect(a); id >= 0 && len(names) > 0 {
		s.bindEffect(id, names, vars)
	}
	return true
}

// admitEffects checks the effects of every function inside got against want,
// for places that compare types without unifying them. The types themselves
// are assumed to match already.
func (s *checkerState) admitEffects(got, want Type) bool {
	got = s.applyTypeSubst(s.applyRowSubst(got))
	want = s.applyTypeSubst(want)
	switch w := want.(type) {
	case TFn:
		g, ok := got.(TFn)
		if ok {
			// A lambda's parameter may still be open; what it raises depends
			// on it.
			if v, open := g.Param.(TVar); open && !s.isSigParam(v) {
				s.unifyTypes(v, w.Param)
			}
		}
		return !ok || s.admitEffects(w.Param, g.Param) && s.admitEffects(g.Result, w.Result) && s.unifyEffectRows(g.Effects, w.Effects)
	case TList:
		if g, ok := got.(TList); ok {
			return s.admitEffects(g.Element, w.Element)
		}
	case TTuple:
		if g, ok := got.(TTuple); ok && len(g.Elements) == len(w.Elements) {
			for i := range w.Elements {
				if !s.admitEffects(g.Elements[i], w.Elements[i]) {
					return false
				}
			}
		}
	case TRecord:
		if g, ok := got.(TRecord); ok {
			for _, wf := range w.Fields {
				for _, gf := range g.Fields {
					if gf.Name == wf.Name && !s.admitEffects(gf.Type, wf.Type) {
						return false
					}
				}
			}
		}
	case TGeneric:
		if g, ok := got.(TGeneric); ok && g.Name == w.Name && len(g.Args) == len(w.Args) {
			for i := range w.Args {
				if !s.admitEffects(g.Args[i], w.Args[i]) {
					return false
				}
			}
		}
	}
	return true
}

// effectRowIsSubset checks if 'sub' effect row is a subset of 'sup' — i.e.
// every concrete effect in sub appears in sup. Used for subtyping at call sites.
func (s *checkerState) effectRowIsSubset(sub, sup []Effect) bool {
	subRow, supRow := s.resolveEffectRow(sub), s.resolveEffectRow(sup)
	names, _ := effectsMissing(subRow, supRow)
	_, subVars := effectsMissing(subRow, nil)
	_, supVars := effectsMissing(supRow, nil)
	return len(names) == 0 && (len(subVars) == 0 || len(supVars) > 0)
}

// ── Type environment ──

type typeEnv struct {
	bindings    map[string]Type
	schemes     map[string]TypeScheme
	constraints map[string]*fnConstraintInfo
	builtins    map[string]bool // names still bound to their builtin; root only
	parent      *typeEnv
}

// isLocal reports whether name is bound inside a definition.
func (e *typeEnv) isLocal(name string) bool {
	for ; e.parent != nil; e = e.parent {
		if _, ok := e.bindings[name]; ok {
			return true
		}
	}
	return false
}

// isBuiltin reports whether name refers to the builtin of that name here,
// rather than to something the program defined over it.
func (e *typeEnv) isBuiltin(name string) bool {
	if _, ok := e.bindings[name]; ok {
		return e.builtins[name]
	}
	return e.parent != nil && e.parent.isBuiltin(name)
}

// unknownMemberMessage explains a dotted name that resolves to nothing: when
// `module` is a namespace (some bound name starts with "module.") rather than
// a value, the member is what's missing, not the module. Returns "" when the
// expression is an ordinary field access.
func unknownMemberMessage(module, member string, env *typeEnv) string {
	if _, ok := env.get(module); ok {
		return ""
	}
	if hint := RemovedNameHint(module + "." + member); hint != "" {
		return hint
	}
	known := false
	best, bestDist := "", min(3, len(member))
	for e := env; e != nil; e = e.parent {
		for name := range e.bindings {
			rest, ok := strings.CutPrefix(name, module+".")
			if !ok {
				continue
			}
			known = true
			d := editDistance(member, rest)
			if d < bestDist || (d == bestDist && best != "" && name < best) {
				best, bestDist = name, d
			}
		}
	}
	if !known {
		return ""
	}
	msg := fmt.Sprintf("unknown name '%s.%s' — '%s' has no '%s'", module, member, module, member)
	if best != "" {
		msg += fmt.Sprintf(" (did you mean '%s'?)", best)
	}
	return msg
}

// editDistance is the Levenshtein distance between two names.
func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diag := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := diag
			if a[i-1] != b[j-1] {
				cost++
			}
			diag = row[j]
			row[j] = min(cost, row[j]+1, row[j-1]+1)
		}
	}
	return row[len(b)]
}

func newTypeEnv(parent *typeEnv) *typeEnv {
	return &typeEnv{
		bindings:    make(map[string]Type),
		schemes:     make(map[string]TypeScheme),
		constraints: make(map[string]*fnConstraintInfo),
		parent:      parent,
	}
}

func (e *typeEnv) get(name string) (Type, bool) {
	if t, ok := e.bindings[name]; ok {
		return t, true
	}
	if e.parent != nil {
		return e.parent.get(name)
	}
	return nil, false
}

// set binds name to a monotype. A scheme already at this level is dropped:
// a program's own `get` or `Some` must not keep the builtin's scheme.
func (e *typeEnv) set(name string, t Type) {
	e.bindings[name] = t
	delete(e.schemes, name)
	delete(e.builtins, name)
}

func (e *typeEnv) getScheme(name string) (TypeScheme, bool) {
	if s, ok := e.schemes[name]; ok {
		return s, true
	}
	if _, ok := e.bindings[name]; ok {
		// A monotype binding at this level shadows any outer scheme —
		// `let head = "H"` must hide the builtin head : [a] -> a.
		return TypeScheme{}, false
	}
	if e.parent != nil {
		return e.parent.getScheme(name)
	}
	return TypeScheme{}, false
}

func (e *typeEnv) setScheme(name string, s TypeScheme) {
	e.schemes[name] = s
}

func (e *typeEnv) getConstraint(name string) (*fnConstraintInfo, bool) {
	if c, ok := e.constraints[name]; ok {
		return c, true
	}
	if e.parent != nil {
		return e.parent.getConstraint(name)
	}
	return nil, false
}

func (e *typeEnv) setConstraint(name string, c *fnConstraintInfo) {
	e.constraints[name] = c
}

func (e *typeEnv) freeTypeVars(s *checkerState) map[int]bool {
	result := make(map[int]bool)
	for _, t := range e.bindings {
		for v := range s.freeTypeVarsInType(t) {
			result[v] = true
		}
	}
	if e.parent != nil {
		for v := range e.parent.freeTypeVars(s) {
			result[v] = true
		}
	}
	return result
}

func (e *typeEnv) extend() *typeEnv {
	return newTypeEnv(e)
}

// ── Resolve TypeExpr → Type ──

var primitiveTypeNames = map[string]bool{"Int": true, "Rat": true, "Bool": true, "Str": true, "Unit": true, "Any": true}

// BuiltinTypeNames are the types, interfaces and effects of the language and
// its library.
var BuiltinTypeNames = map[string]bool{
	"Int": true, "Rat": true, "Bool": true, "Str": true, "Unit": true, "Any": true, "Self": true,
	"Option": true, "Result": true, "Ordering": true, "Dict": true, "Ref": true,
	"Show": true, "Eq": true, "Ord": true, "Clone": true, "Default": true, "Into": true, "From": true,
	"io": true, "exn": true, "async": true,
}

func (s *checkerState) isTypeParam(name string) bool {
	if primitiveTypeNames[name] {
		return false
	}
	if s.knownTypes[name] {
		return false
	}
	// Linking gives a parameter a prefix when another file has a type of
	// that name.
	name = ast.SourceName(name)
	return len(name) > 0 && name[0] >= 'A' && name[0] <= 'Z'
}

func (s *checkerState) isEffectRowVar(name string) bool {
	if len(name) == 0 {
		return false
	}
	// Effect names are lowercase (io, exn, async). Uppercase names that
	// aren't known types/effects are effect row variables (E, F, ...).
	if written := ast.SourceName(name); written == "" || written[0] < 'A' || written[0] > 'Z' {
		return false
	}
	if s.knownTypes[name] {
		return false
	}
	return true
}

// checkTypeNames reports the lowercase names of a signature that are no type.
// It adds them to params, so that calls and the body give no second error.
func (s *checkerState) checkTypeNames(te ast.TypeExpr, params map[string]bool) {
	s.walkTypeNames(te, s.reportTypeNames(params))
}

// foreignTypeNames are names of basic types in other languages. Taken for
// type parameters, they would turn off the checks they were written for.
var foreignTypeNames = map[string]string{
	"String": "Str", "Integer": "Int", "Boolean": "Bool", "Void": "()",
	"Float": "Rat", "Double": "Rat", "Number": "Int or Rat",
	"List": "[T]", "Array": "[T]", "Map": "Dict", "Maybe": "Option",
}

// isMistakenTypeName reports whether checkTypeNames reported name.
func (s *checkerState) isMistakenTypeName(name string) bool {
	written := ast.SourceName(name)
	_, foreign := foreignTypeNames[written]
	return foreign || written != "" && written[0] >= 'a' && written[0] <= 'z'
}

// reportTypeNames is the visit function of checkTypeNames.
func (s *checkerState) reportTypeNames(params map[string]bool) func(string, int, token.Loc) {
	return func(name string, args int, loc token.Loc) {
		written := ast.SourceName(name)
		if written == "TVar" && args > 0 && !s.knownTypes[name] && !s.importedNames[name] {
			s.lateErrors = append(s.lateErrors, TypeError{Code: "E313", Message: RemovedNameHint(written), Location: loc})
			return
		}
		if ours, foreign := foreignTypeNames[written]; foreign && !s.knownTypes[name] && !s.importedNames[name] {
			s.lateErrors = append(s.lateErrors, TypeError{
				Code:     "E313",
				Message:  fmt.Sprintf("unknown type '%s'; did you mean %s?", written, ours),
				Location: loc,
			})
			params[name] = true
			return
		}
		if written == "" || written[0] < 'a' || written[0] > 'z' || s.knownTypes[name] || s.importedNames[name] {
			return
		}
		upper := strings.ToUpper(written[:1]) + written[1:]
		hint := "type parameters are uppercase: write " + upper
		if BuiltinTypeNames[upper] || s.knownTypes[upper] {
			hint = "did you mean " + upper + "?"
		} else if len(written) > 1 {
			hint = "types and type parameters start with an uppercase letter"
		}
		s.lateErrors = append(s.lateErrors, TypeError{
			Code:     "E313",
			Message:  fmt.Sprintf("unknown type '%s'; %s", written, hint),
			Location: loc,
		})
		params[name] = true
	}
}

func (s *checkerState) collectTypeParams(te ast.TypeExpr) map[string]bool {
	params := make(map[string]bool)
	s.walkTypeNames(te, s.collectInto(params))
	return params
}

func (s *checkerState) collectInto(params map[string]bool) func(string, int, token.Loc) {
	return func(name string, args int, _ token.Loc) {
		if args == 0 && s.isTypeParam(name) {
			params[name] = true
		}
	}
}

// walkTypeNames calls visit for every name in te that stands for a type of its
// own, with how many type arguments it has and the place it is written.
func (s *checkerState) walkTypeNames(te ast.TypeExpr, visit func(name string, args int, loc token.Loc)) {
	switch t := te.(type) {
	case ast.TypeName:
		visit(t.Name, 0, t.Loc)
	case ast.TypeList:
		s.walkTypeNames(t.Element, visit)
	case ast.TypeTuple:
		for _, e := range t.Elements {
			s.walkTypeNames(e, visit)
		}
	case ast.TypeFn:
		s.walkRaisedNames(t.Effects, visit)
		s.walkTypeNames(t.Param, visit)
		s.walkTypeNames(t.Result, visit)
	case ast.TypeGeneric:
		visit(t.Name, len(t.Args), t.Loc)
		for _, a := range t.Args {
			s.walkTypeNames(a, visit)
		}
	case ast.TypeRecord:
		for _, f := range t.Fields {
			s.walkTypeNames(f.Type, visit)
		}
	case ast.TypeRefined:
		s.walkTypeNames(t.Base, visit)
	case ast.TypeBorrow:
		s.walkTypeNames(t.Inner, visit)
	}
}

func resolveType(te ast.TypeExpr, s *checkerState) Type {
	switch t := te.(type) {
	case ast.TypeName:
		switch t.Name {
		case "Int":
			return TInt
		case "Rat":
			return TRat
		case "Bool":
			return TBool
		case "Str":
			return TStr
		case "Unit":
			return TUnit
		case "Any":
			return TAny
		default:
			return TGeneric{Name: t.Name}
		}
	case ast.TypeList:
		return TList{Element: resolveType(t.Element, s)}
	case ast.TypeTuple:
		if len(t.Elements) == 0 {
			return TUnit
		}
		elems := make([]Type, len(t.Elements))
		for i, e := range t.Elements {
			elems[i] = resolveType(e, s)
		}
		return TTuple{Elements: elems}
	case ast.TypeFn:
		return TFn{
			Param:   resolveType(t.Param, s),
			Result:  resolveType(t.Result, s),
			Effects: s.declaredEffectRow(t.Effects, t.Subtracted, s.effectAliases, nil),
		}
	case ast.TypeGeneric:
		args := make([]Type, len(t.Args))
		for i, a := range t.Args {
			args[i] = resolveType(a, s)
		}
		s.noteDict(TGeneric{Name: t.Name, Args: args}, s.sigLoc)
		return TGeneric{Name: t.Name, Args: args}
	case ast.TypeRecord:
		fields := make([]RecordField, len(t.Fields))
		for i, f := range t.Fields {
			fields[i] = RecordField{Name: f.Name, Tags: f.Tags, Type: resolveType(f.Type, s)}
		}
		if t.RowVar != "" {
			rv, ok := s.namedRowVars[t.RowVar]
			if !ok {
				rv = FreshVar()
				s.namedRowVars[t.RowVar] = rv
			}
			return TRecord{Fields: fields, RowVar: rv}
		}
		return TRecord{Fields: fields, RowVar: -1}
	case ast.TypeUnion:
		return TAny
	case ast.TypeRefined:
		return resolveType(t.Base, s)
	case ast.TypeBorrow:
		return TBorrow{Inner: resolveType(t.Inner, s)}
	case ast.TypeTagProject:
		baseType := resolveType(t.Base, s)
		if rec, ok := baseType.(TRecord); ok {
			var filtered []RecordField
			for _, f := range rec.Fields {
				for _, tag := range f.Tags {
					if tag == t.TagName {
						filtered = append(filtered, f)
						break
					}
				}
			}
			return TRecord{Fields: filtered, RowVar: -1}
		}
		return TAny
	case ast.TypeTypeFilter:
		baseType := resolveType(t.Base, s)
		filterType := resolveType(t.FilterType, s)
		if rec, ok := baseType.(TRecord); ok {
			var filtered []RecordField
			for _, f := range rec.Fields {
				if typeEqual(f.Type, filterType) {
					filtered = append(filtered, f)
				}
			}
			return TRecord{Fields: filtered, RowVar: -1}
		}
		return TAny
	case ast.TypePick:
		baseType := resolveType(t.Base, s)
		if rec, ok := baseType.(TRecord); ok {
			nameSet := make(map[string]bool, len(t.FieldNames))
			for _, n := range t.FieldNames {
				nameSet[n] = true
			}
			var filtered []RecordField
			for _, f := range rec.Fields {
				if nameSet[f.Name] {
					filtered = append(filtered, f)
				}
			}
			return TRecord{Fields: filtered, RowVar: -1}
		}
		return TAny
	case ast.TypeOmit:
		baseType := resolveType(t.Base, s)
		if rec, ok := baseType.(TRecord); ok {
			nameSet := make(map[string]bool, len(t.FieldNames))
			for _, n := range t.FieldNames {
				nameSet[n] = true
			}
			var filtered []RecordField
			for _, f := range rec.Fields {
				if !nameSet[f.Name] {
					filtered = append(filtered, f)
				}
			}
			return TRecord{Fields: filtered, RowVar: -1}
		}
		return TAny
	}
	return TAny
}

func resolveTypeWithVars(te ast.TypeExpr, varMapping map[string]Type, s *checkerState) Type {
	switch t := te.(type) {
	case ast.TypeName:
		if mapped, ok := varMapping[t.Name]; ok {
			return mapped
		}
		return resolveType(te, s)
	case ast.TypeList:
		return TList{Element: resolveTypeWithVars(t.Element, varMapping, s)}
	case ast.TypeTuple:
		if len(t.Elements) == 0 {
			return TUnit
		}
		elems := make([]Type, len(t.Elements))
		for i, e := range t.Elements {
			elems[i] = resolveTypeWithVars(e, varMapping, s)
		}
		return TTuple{Elements: elems}
	case ast.TypeFn:
		return TFn{
			Param:   resolveTypeWithVars(t.Param, varMapping, s),
			Result:  resolveTypeWithVars(t.Result, varMapping, s),
			Effects: s.declaredEffectRow(t.Effects, t.Subtracted, s.effectAliases, varMapping),
		}
	case ast.TypeGeneric:
		// With arguments, only an unknown type that was reported is mapped.
		if mapped, ok := varMapping[t.Name]; ok && (len(t.Args) == 0 || !s.isTypeParam(t.Name)) {
			return mapped
		}
		args := make([]Type, len(t.Args))
		for i, a := range t.Args {
			args[i] = resolveTypeWithVars(a, varMapping, s)
		}
		return TGeneric{Name: t.Name, Args: args}
	case ast.TypeRecord:
		fields := make([]RecordField, len(t.Fields))
		for i, f := range t.Fields {
			fields[i] = RecordField{Name: f.Name, Tags: f.Tags, Type: resolveTypeWithVars(f.Type, varMapping, s)}
		}
		if t.RowVar != "" {
			rv, ok := s.namedRowVars[t.RowVar]
			if !ok {
				rv = FreshVar()
				s.namedRowVars[t.RowVar] = rv
			}
			return TRecord{Fields: fields, RowVar: rv}
		}
		return TRecord{Fields: fields, RowVar: -1}
	case ast.TypeRefined:
		return resolveTypeWithVars(t.Base, varMapping, s)
	case ast.TypeBorrow:
		return TBorrow{Inner: resolveTypeWithVars(t.Inner, varMapping, s)}
	}
	return resolveType(te, s)
}

// ── Display types ──

func showType(t Type) string {
	return showTypeWith(t, make(map[int]string))
}

// showTypeWith renders a type the way a signature would write it: variables
// are named A, B, C, ... in order of first appearance, shared across all
// types shown with the same map.
func showTypeWith(t Type, varNames map[int]string) string {
	switch t := t.(type) {
	case TPrimitive:
		if t.Name == "unit" {
			return "()"
		}
		return strings.ToUpper(t.Name[:1]) + t.Name[1:]
	case TFn:
		effs := ""
		if len(t.Effects) > 0 {
			names := make([]string, len(t.Effects))
			for i, e := range t.Effects {
				switch e := e.(type) {
				case ENamed:
					names[i] = e.Name
				case EExn:
					names[i] = "exn[" + showTypeWith(e.Raised, varNames) + "]"
				case EVar:
					names[i] = nameVar(varNames, e.ID, "E", "E2", "E3", "E4", "E5", "E6")
				default:
					names[i] = "?"
				}
			}
			effs = " <" + strings.Join(names, ", ") + ">"
		}
		return fmt.Sprintf("(%s ->%s %s)", showTypeWith(t.Param, varNames), effs, showTypeWith(t.Result, varNames))
	case TList:
		return fmt.Sprintf("[%s]", showTypeWith(t.Element, varNames))
	case TTuple:
		parts := make([]string, len(t.Elements))
		for i, e := range t.Elements {
			parts[i] = showTypeWith(e, varNames)
		}
		return fmt.Sprintf("(%s)", strings.Join(parts, ", "))
	case TRecord:
		parts := make([]string, len(t.Fields))
		for i, f := range t.Fields {
			tagPrefix := ""
			for _, tag := range f.Tags {
				tagPrefix += "@" + tag + " "
			}
			parts[i] = fmt.Sprintf("%s%s: %s", tagPrefix, f.Name, showTypeWith(f.Type, varNames))
		}
		fieldStr := strings.Join(parts, ", ")
		if t.RowVar >= 0 {
			row := nameVar(varNames, t.RowVar, "R", "R2", "R3", "R4", "R5", "R6")
			if fieldStr != "" {
				return fmt.Sprintf("{%s | %s}", fieldStr, row)
			}
			return fmt.Sprintf("{%s}", row)
		}
		return fmt.Sprintf("{%s}", fieldStr)
	case TBorrow:
		return "&" + showTypeWith(t.Inner, varNames)
	case TVariant:
		names := make([]string, len(t.Variants))
		for i, v := range t.Variants {
			names[i] = v.Name
		}
		return strings.Join(names, " | ")
	case TVar:
		return nameVar(varNames, t.ID, typeVarNames...)
	case TGeneric:
		if len(t.Args) > 0 {
			argStrs := make([]string, len(t.Args))
			for i, a := range t.Args {
				argStrs[i] = showTypeWith(a, varNames)
			}
			return fmt.Sprintf("%s<%s>", t.Name, strings.Join(argStrs, ", "))
		}
		if t.Name == "?" {
			return "Any"
		}
		return t.Name
	}
	return "?"
}

// Type variables are shown as single letters; E is kept for effects and R for
// the rest of a record.
var typeVarNames = strings.Split("ABCDFGHIJKLMNOPQSTUVWXYZ", "")

// nameVar returns the name given to a variable, picking the first unused one
// of choices on first sight.
func nameVar(names map[int]string, id int, choices ...string) string {
	if name, ok := names[id]; ok {
		return name
	}
	used := make(map[string]bool, len(names))
	for _, n := range names {
		used[n] = true
	}
	for _, c := range choices {
		if !used[c] {
			names[id] = c
			return c
		}
	}
	names[id] = fmt.Sprintf("%s%d", choices[0], id)
	return names[id]
}

// showType shows one type by itself, see varNames.
func (s *checkerState) showType(t Type) string {
	return showTypeWith(t, s.varNames())
}

// varNames returns the names that showTypeWith starts from: the variables of
// the signature being checked keep the names they have there, and the
// program's own one-letter types are not used for others.
func (s *checkerState) varNames() map[int]string {
	names := map[int]string{}
	for name, t := range s.sigTypeParams {
		if v, ok := s.applyTypeSubst(t).(TVar); ok {
			names[v.ID] = ast.SourceName(name)
		}
	}
	for id, name := range s.rigidEffects {
		names[id] = ast.SourceName(name)
	}
	for name := range s.knownTypes {
		if name = ast.SourceName(name); len(name) == 1 {
			names[-1-len(names)] = name // variables have no negative ids
		}
	}
	return names
}

// showT2 renders a pair of types for a mismatch message: the current
// substitution is applied first (so a var already unified with Int prints
// as Int), and any typevars still unresolved are renamed to A, B, C, ...
// consistently across the pair.
func (s *checkerState) showT2(want, got Type) (string, string) {
	names := s.varNames()
	return showTypeWith(s.applyTypeSubst(want), names), showTypeWith(s.applyTypeSubst(got), names)
}

// ── Type equality / compatibility ──

func typeEqual(a, b Type) bool {
	if isAnyType(a) || isAnyType(b) {
		return true
	}
	// Unresolved type variables are compatible with anything — checked
	// before the generic cases so Option<t1> matches Option<Wrap>.
	if _, ok := a.(TVar); ok {
		return true
	}
	if _, ok := b.(TVar); ok {
		return true
	}
	// Named generics: compare structurally
	if ga, ok := a.(TGeneric); ok {
		if gb, ok := b.(TGeneric); ok {
			if monoOption(ga, gb) {
				return true
			}
			if ga.Name != gb.Name || len(ga.Args) != len(gb.Args) {
				return false
			}
			for i := range ga.Args {
				if !typeEqual(ga.Args[i], gb.Args[i]) {
					return false
				}
			}
			return true
		}
		return false
	}
	if _, ok := b.(TGeneric); ok {
		return false
	}
	if _, ok := a.(TVar); ok {
		return true
	}
	if _, ok := b.(TVar); ok {
		return true
	}
	switch a := a.(type) {
	case TPrimitive:
		if b, ok := b.(TPrimitive); ok {
			return a.Name == b.Name || numCompatible(a, b)
		}
		return false
	case TFn:
		if b, ok := b.(TFn); ok {
			return typeEqual(a.Param, b.Param) && typeEqual(a.Result, b.Result)
		}
		return false
	case TList:
		if b, ok := b.(TList); ok {
			return typeEqual(a.Element, b.Element)
		}
		return false
	case TTuple:
		if b, ok := b.(TTuple); ok {
			if len(a.Elements) != len(b.Elements) {
				return false
			}
			for i := range a.Elements {
				if !typeEqual(a.Elements[i], b.Elements[i]) {
					return false
				}
			}
			return true
		}
		return false
	case TBorrow:
		if b, ok := b.(TBorrow); ok {
			return typeEqual(a.Inner, b.Inner)
		}
		return false
	case TRecord:
		if b, ok := b.(TRecord); ok {
			aMap := make(map[string]Type, len(a.Fields))
			for _, f := range a.Fields {
				aMap[f.Name] = f.Type
			}
			bMap := make(map[string]Type, len(b.Fields))
			for _, f := range b.Fields {
				bMap[f.Name] = f.Type
			}
			for name, at := range aMap {
				if bt, ok := bMap[name]; ok {
					if !typeEqual(at, bt) {
						return false
					}
				}
			}
			if a.RowVar < 0 && b.RowVar < 0 {
				if len(a.Fields) != len(b.Fields) {
					return false
				}
				for name := range bMap {
					if _, ok := aMap[name]; !ok {
						return false
					}
				}
			}
			return true
		}
		return false
	case TVariant:
		if b, ok := b.(TVariant); ok {
			if len(a.Variants) != len(b.Variants) {
				return false
			}
			for i := range a.Variants {
				if a.Variants[i].Name != b.Variants[i].Name {
					return false
				}
				if len(a.Variants[i].Fields) != len(b.Variants[i].Fields) {
					return false
				}
				for j := range a.Variants[i].Fields {
					if !typeEqual(a.Variants[i].Fields[j], b.Variants[i].Fields[j]) {
						return false
					}
				}
			}
			return true
		}
		return false
	}
	return false
}

// monoOption reports whether a and b are both Option and one is a program's
// own unparameterised `type Option = Some(Int) | None`. It shares its
// constructors with the builtin type, so lookups like str.int produce it.
func monoOption(a, b TGeneric) bool {
	return a.Name == "Option" && b.Name == "Option" && len(a.Args) != len(b.Args) && (len(a.Args) == 0 || len(b.Args) == 0)
}

func numCompatible(a, b Type) bool {
	isNum := func(t Type) bool {
		if p, ok := t.(TPrimitive); ok {
			return p.Name == "int" || p.Name == "rat"
		}
		return false
	}
	return isNum(a) && isNum(b)
}

// ── Helpers ──

func isAnyType(t Type) bool {
	if g, ok := t.(TGeneric); ok {
		return g.Name == "?"
	}
	return false
}

// isUnresolvedVar returns true if the type is a TVar that hasn't been bound
// through unification (i.e., no substitution exists for it).
func isUnresolvedVar(s *checkerState, t Type) bool {
	if v, ok := t.(TVar); ok {
		_, bound := s.typeSubst[v.ID]
		return !bound
	}
	return false
}

func typeSame(a, b Type) bool {
	// Quick identity check for common cases
	switch a := a.(type) {
	case TPrimitive:
		if b, ok := b.(TPrimitive); ok {
			return a.Name == b.Name
		}
	}
	return false
}

func exprLoc(e ast.Expr) token.Loc {
	return e.ExprLoc()
}

func containsBorrow(t Type) bool {
	switch t := t.(type) {
	case TBorrow:
		return true
	case TList:
		return containsBorrow(t.Element)
	case TTuple:
		for _, e := range t.Elements {
			if containsBorrow(e) {
				return true
			}
		}
	case TRecord:
		for _, f := range t.Fields {
			if containsBorrow(f.Type) {
				return true
			}
		}
	case TFn:
		return containsBorrow(t.Param) || containsBorrow(t.Result)
	}
	return false
}

func containsBorrowInData(t Type) bool {
	switch t := t.(type) {
	case TList:
		return containsBorrow(t.Element)
	case TTuple:
		for _, e := range t.Elements {
			if containsBorrow(e) {
				return true
			}
		}
	case TRecord:
		for _, f := range t.Fields {
			if containsBorrow(f.Type) {
				return true
			}
		}
	}
	return false
}

func isAffineType(t Type, affineTypes map[string]bool) bool {
	switch t := t.(type) {
	case TGeneric:
		return affineTypes[t.Name] || isDict(t) && isAffineType(t.Args[1], affineTypes)
	case TList:
		return isAffineType(t.Element, affineTypes)
	case TTuple:
		for _, e := range t.Elements {
			if isAffineType(e, affineTypes) {
				return true
			}
		}
	case TRecord:
		for _, f := range t.Fields {
			if isAffineType(f.Type, affineTypes) {
				return true
			}
		}
	case TBorrow:
		return false
	}
	return false
}

// ── Canonical type names ──

var primitiveCanonical = map[string]string{"int": "Int", "rat": "Rat", "bool": "Bool", "str": "Str", "unit": "Unit"}
var canonicalToType = map[string]Type{"Int": TInt, "Rat": TRat, "Bool": TBool, "Str": TStr, "Unit": TUnit}

func typeFromCanonicalName(name string) Type {
	if t, ok := canonicalToType[name]; ok {
		return t
	}
	return TAny
}

func canonicalTypeName(t Type) string {
	switch t := t.(type) {
	case TPrimitive:
		if n, ok := primitiveCanonical[t.Name]; ok {
			return n
		}
	case TGeneric:
		if t.Name == "?" {
			return ""
		}
		return t.Name
	case TList:
		inner := canonicalTypeName(t.Element)
		if inner != "" {
			return "[" + inner + "]"
		}
	case TTuple:
		parts := make([]string, len(t.Elements))
		for i, e := range t.Elements {
			p := canonicalTypeName(e)
			if p == "" {
				return ""
			}
			parts[i] = p
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case TRecord:
		if t.RowVar >= 0 {
			return ""
		}
		parts := make([]string, len(t.Fields))
		for i, f := range t.Fields {
			ft := canonicalTypeName(f.Type)
			if ft == "" {
				return ""
			}
			parts[i] = f.Name + ": " + ft
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case TBorrow:
		inner := canonicalTypeName(t.Inner)
		if inner != "" {
			return "&" + inner
		}
	}
	return ""
}

// ── Affine context ──

type affineCtx struct {
	affineTypes    map[string]bool
	cloneableTypes map[string]bool
	impls          map[string][]implEntry
	bindings       map[string]token.Loc // affine var → def loc
	consumed       map[string]token.Loc // affine var → consumption loc
}

func newAffineCtx(affineTypes, cloneableTypes map[string]bool, impls map[string][]implEntry) *affineCtx {
	return &affineCtx{
		affineTypes:    affineTypes,
		cloneableTypes: cloneableTypes,
		impls:          impls,
		bindings:       make(map[string]token.Loc),
		consumed:       make(map[string]token.Loc),
	}
}

func (a *affineCtx) implementsClone(typeName string) bool {
	if a.cloneableTypes[typeName] {
		return true
	}
	for _, e := range a.impls["Clone"] {
		if e.forType == typeName {
			return true
		}
	}
	return false
}

func (a *affineCtx) isTypeCloneable(t Type) bool {
	// tAny (unknown type) is permissively cloneable — avoids false E602 when
	// some fields/elements are unresolved (e.g. empty list [])
	if g, ok := t.(TGeneric); ok && g.Name == "?" {
		return true
	}
	if isDict(t) {
		return a.isTypeCloneable(t.(TGeneric).Args[1])
	}
	switch t := t.(type) {
	case TList:
		return a.isTypeCloneable(t.Element)
	case TTuple:
		for _, e := range t.Elements {
			if !a.isTypeCloneable(e) {
				return false
			}
		}
		return true
	case TRecord:
		for _, f := range t.Fields {
			if !a.isTypeCloneable(f.Type) {
				return false
			}
		}
		return true
	default:
		name := canonicalTypeName(t)
		return name != "" && a.implementsClone(name)
	}
}

func (a *affineCtx) registerAffine(name string, loc token.Loc) {
	a.bindings[name] = loc
}

func (a *affineCtx) isAffineVar(name string) bool {
	_, ok := a.bindings[name]
	return ok
}

func (a *affineCtx) affineBindingNames() map[string]bool {
	result := make(map[string]bool, len(a.bindings))
	for k := range a.bindings {
		result[k] = true
	}
	return result
}

func (a *affineCtx) consume(name string, loc token.Loc, errors *[]TypeError) {
	if _, ok := a.bindings[name]; !ok {
		return
	}
	if prev, ok := a.consumed[name]; ok {
		*errors = append(*errors, TypeError{
			Code:     "E600",
			Message:  fmt.Sprintf("affine variable '%s' used after move (first consumed at %d:%d)", name, prev.Line, prev.Col),
			Location: loc,
		})
	} else {
		a.consumed[name] = loc
	}
}

func (a *affineCtx) isConsumed(name string) bool {
	_, ok := a.consumed[name]
	return ok
}

func (a *affineCtx) snapshot() map[string]token.Loc {
	snap := make(map[string]token.Loc, len(a.consumed))
	for k, v := range a.consumed {
		snap[k] = v
	}
	return snap
}

func (a *affineCtx) restore(snap map[string]token.Loc) {
	a.consumed = make(map[string]token.Loc, len(snap))
	for k, v := range snap {
		a.consumed[k] = v
	}
}

func (a *affineCtx) snapshotBindings() map[string]token.Loc {
	snap := make(map[string]token.Loc, len(a.bindings))
	for k, v := range a.bindings {
		snap[k] = v
	}
	return snap
}

func (a *affineCtx) restoreBindings(snap map[string]token.Loc) {
	a.bindings = make(map[string]token.Loc, len(snap))
	for k, v := range snap {
		a.bindings[k] = v
	}
}

func (a *affineCtx) consumedSince(snap map[string]token.Loc) map[string]bool {
	result := make(map[string]bool)
	for name := range a.consumed {
		if _, ok := snap[name]; !ok {
			result[name] = true
		}
	}
	return result
}

func (a *affineCtx) checkBranchConsistency(
	preBranch map[string]token.Loc,
	branchConsumed []map[string]bool,
	loc token.Loc,
	errors *[]TypeError,
) {
	if len(branchConsumed) < 2 {
		return
	}
	allConsumed := make(map[string]bool)
	for _, bc := range branchConsumed {
		for n := range bc {
			allConsumed[n] = true
		}
	}
	for name := range allConsumed {
		inSome := false
		notInSome := false
		for _, bc := range branchConsumed {
			if bc[name] {
				inSome = true
			} else {
				notInSome = true
			}
		}
		if inSome && notInSome {
			*errors = append(*errors, TypeError{
				Code:     "E601",
				Message:  fmt.Sprintf("affine variable '%s' consumed in some branches but not others", name),
				Location: loc,
			})
		}
	}
	a.restore(preBranch)
	for name := range allConsumed {
		if _, ok := a.consumed[name]; !ok {
			a.consumed[name] = loc
		}
	}
}

func (a *affineCtx) checkUnconsumed(scopeVars []string, loc token.Loc, errors *[]TypeError) {
	for _, name := range scopeVars {
		if _, ok := a.bindings[name]; ok {
			if _, ok := a.consumed[name]; !ok {
				*errors = append(*errors, TypeError{
					Code:     "W600",
					Message:  fmt.Sprintf("affine variable '%s' is never consumed (potential resource leak)", name),
					Location: loc,
				})
			}
		}
	}
}

// ── Type parameter substitution ──

func substituteTypeParams(t Type, bindings map[string]string) Type {
	switch t := t.(type) {
	case TGeneric:
		if bound, ok := bindings[t.Name]; ok {
			switch bound {
			case "Int":
				return TInt
			case "Rat":
				return TRat
			case "Bool":
				return TBool
			case "Str":
				return TStr
			case "Unit":
				return TUnit
			default:
				args := make([]Type, len(t.Args))
				for i, a := range t.Args {
					args[i] = substituteTypeParams(a, bindings)
				}
				return TGeneric{Name: bound, Args: args}
			}
		}
		args := make([]Type, len(t.Args))
		for i, a := range t.Args {
			args[i] = substituteTypeParams(a, bindings)
		}
		return TGeneric{Name: t.Name, Args: args}
	case TFn:
		return TFn{Param: substituteTypeParams(t.Param, bindings), Result: substituteTypeParams(t.Result, bindings), Effects: t.Effects}
	case TList:
		return TList{Element: substituteTypeParams(t.Element, bindings)}
	case TTuple:
		elems := make([]Type, len(t.Elements))
		for i, e := range t.Elements {
			elems[i] = substituteTypeParams(e, bindings)
		}
		return TTuple{Elements: elems}
	case TRecord:
		fields := make([]RecordField, len(t.Fields))
		for i, f := range t.Fields {
			fields[i] = RecordField{Name: f.Name, Tags: f.Tags, Type: substituteTypeParams(f.Type, bindings)}
		}
		return TRecord{Fields: fields, RowVar: t.RowVar}
	case TBorrow:
		return TBorrow{Inner: substituteTypeParams(t.Inner, bindings)}
	}
	return t
}

func extractTypeBindings(paramExpr ast.TypeExpr, argType Type, bindings map[string]string) {
	if _, ok := paramExpr.(ast.TypeName); ok && containsType(argType, func(t Type) bool { _, open := t.(TVar); return open }) {
		return // not known yet
	}
	switch pe := paramExpr.(type) {
	case ast.TypeName:
		name := pe.Name
		if _, ok := bindings[name]; ok {
			return
		}
		switch at := argType.(type) {
		case TPrimitive:
			bindings[name] = strings.ToUpper(at.Name[:1]) + at.Name[1:]
		case TGeneric:
			if at.Name != "?" {
				bindings[name] = at.Name
			}
		default:
			// Fall back to showType when canonicalTypeName returns empty (e.g. composites containing tAny)
			cn := canonicalTypeName(argType)
			if cn == "" {
				cn = showType(argType)
			}
			bindings[name] = cn
		}
	case ast.TypeList:
		if at, ok := argType.(TList); ok {
			extractTypeBindings(pe.Element, at.Element, bindings)
		}
	case ast.TypeTuple:
		if at, ok := argType.(TTuple); ok {
			for i := 0; i < len(pe.Elements) && i < len(at.Elements); i++ {
				extractTypeBindings(pe.Elements[i], at.Elements[i], bindings)
			}
		}
	case ast.TypeFn:
		if at, ok := argType.(TFn); ok {
			extractTypeBindings(pe.Param, at.Param, bindings)
			extractTypeBindings(pe.Result, at.Result, bindings)
		}
	case ast.TypeGeneric:
		if at, ok := argType.(TGeneric); ok {
			for i := 0; i < len(pe.Args) && i < len(at.Args); i++ {
				extractTypeBindings(pe.Args[i], at.Args[i], bindings)
			}
		}
	case ast.TypeRefined:
		extractTypeBindings(pe.Base, argType, bindings)
	case ast.TypeBorrow:
		extractTypeBindings(pe.Inner, argType, bindings)
	}
}

func refineCompositeReturn(fnName string, argTypes []Type) Type {
	if len(argTypes) == 0 {
		return nil
	}
	arg0 := argTypes[0]
	switch fnName {
	case "head", "get":
		if l, ok := arg0.(TList); ok {
			if !isAnyType(l.Element) {
				return l.Element
			}
		}
	case "tail", "rev", "filter":
		if l, ok := arg0.(TList); ok {
			return TList{Element: l.Element}
		}
	case "cons":
		if len(argTypes) >= 2 {
			if l, ok := argTypes[1].(TList); ok {
				return TList{Element: l.Element}
			}
		}
		if !isAnyType(arg0) {
			return TList{Element: arg0}
		}
	case "cat":
		if l, ok := arg0.(TList); ok {
			return TList{Element: l.Element}
		}
	case "map":
		if len(argTypes) >= 2 {
			if fn, ok := argTypes[1].(TFn); ok {
				return TList{Element: fn.Result}
			}
		}
		if l, ok := arg0.(TList); ok {
			return TList{Element: l.Element}
		}
	case "flat-map":
		if len(argTypes) >= 2 {
			if fn, ok := argTypes[1].(TFn); ok {
				if l, ok := fn.Result.(TList); ok {
					return l
				}
			}
		}
		if _, ok := arg0.(TList); ok {
			return TList{Element: TAny}
		}
	case "fold":
		if len(argTypes) >= 2 {
			return argTypes[1]
		}
	case "zip":
		if len(argTypes) >= 2 {
			if la, ok := arg0.(TList); ok {
				if lb, ok := argTypes[1].(TList); ok {
					return TList{Element: TTuple{Elements: []Type{la.Element, lb.Element}}}
				}
			}
		}
	case "range":
		return TList{Element: TInt}
	case "split":
		return TList{Element: TStr}
	case "fst":
		if t, ok := arg0.(TTuple); ok && len(t.Elements) >= 1 {
			return t.Elements[0]
		}
	case "snd":
		if t, ok := arg0.(TTuple); ok && len(t.Elements) >= 2 {
			return t.Elements[1]
		}
	}
	return nil
}

func typeExprName(te ast.TypeExpr) string {
	switch t := te.(type) {
	case ast.TypeName:
		return t.Name
	case ast.TypeList:
		return "[" + typeExprName(t.Element) + "]"
	case ast.TypeTuple:
		parts := make([]string, len(t.Elements))
		for i, e := range t.Elements {
			parts[i] = typeExprName(e)
		}
		return "(" + strings.Join(parts, ", ") + ")"
	case ast.TypeGeneric:
		if len(t.Args) > 0 {
			argParts := make([]string, len(t.Args))
			for i, a := range t.Args {
				argParts[i] = typeExprName(a)
			}
			return t.Name + "<" + strings.Join(argParts, ", ") + ">"
		}
		return t.Name
	case ast.TypeRecord:
		parts := make([]string, len(t.Fields))
		for i, f := range t.Fields {
			parts[i] = f.Name + ": " + typeExprName(f.Type)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case ast.TypeBorrow:
		return "&" + typeExprName(t.Inner)
	}
	return "?"
}

// ── Impl lookup ──

var derivableInterfaces = map[string]bool{"Clone": true, "Show": true, "Eq": true, "Ord": true, "Default": true}

// libraryImpls lists what the types of the library implement.
var libraryImpls = map[string]map[string]bool{
	"Option":   {"Show": true, "Eq": true, "Ord": true, "Clone": true},
	"Result":   {"Show": true, "Eq": true, "Clone": true},
	"Ordering": {"Show": true, "Eq": true, "Ord": true, "Clone": true},
	"Dict":     {"Show": true, "Eq": true, "Clone": true},
	"Ref":      {"Show": true, "Clone": true},
}

func (s *checkerState) hasImpl(interfaceName, typeName string, constraintTypeArgs []string) bool {
	if libraryImpls[typeName][interfaceName] {
		return true
	}
	entries := s.implRegistry[interfaceName]
	// Direct impl lookup
	for _, e := range entries {
		if e.forType == typeName {
			if len(constraintTypeArgs) == 0 {
				return true
			}
			if len(e.typeArgs) == len(constraintTypeArgs) {
				match := true
				for i := range e.typeArgs {
					if e.typeArgs[i] != constraintTypeArgs[i] {
						match = false
						break
					}
				}
				if match {
					return true
				}
			}
		}
	}
	// Composite type structural check for derivable interfaces
	if derivableInterfaces[interfaceName] {
		if strings.HasPrefix(typeName, "[") && strings.HasSuffix(typeName, "]") {
			elemType := typeName[1 : len(typeName)-1]
			return s.hasImpl(interfaceName, elemType, nil)
		}
		if strings.HasPrefix(typeName, "(") && strings.HasSuffix(typeName, ")") {
			inner := typeName[1 : len(typeName)-1]
			elemTypes := splitTopLevelComma(inner)
			for _, et := range elemTypes {
				if !s.hasImpl(interfaceName, trimSpace(et), nil) {
					return false
				}
			}
			return true
		}
		if strings.HasPrefix(typeName, "{") && strings.HasSuffix(typeName, "}") {
			inner := typeName[1 : len(typeName)-1]
			fieldParts := splitTopLevelComma(inner)
			for _, fp := range fieldParts {
				colonIdx := strings.Index(fp, ":")
				if colonIdx < 0 {
					return false
				}
				if !s.hasImpl(interfaceName, trimSpace(fp[colonIdx+1:]), nil) {
					return false
				}
			}
			return true
		}
	}
	return false
}

func (s *checkerState) resolveConstraintInfo(expr ast.Expr, env *typeEnv) *fnConstraintInfo {
	switch e := expr.(type) {
	case ast.ExprVar:
		if c, ok := s.fnConstraints[e.Name]; ok {
			return c
		}
		if c, ok := env.getConstraint(e.Name); ok {
			return c
		}
	case ast.ExprApply:
		if v, ok := e.Fn.(ast.ExprVar); ok {
			if c, ok := s.fnConstraints[v.Name]; ok {
				return c
			}
			if c, ok := env.getConstraint(v.Name); ok {
				return c
			}
		}
	case ast.ExprPipeline:
		return s.resolveConstraintInfo(e.Right, env)
	case ast.ExprLambda:
		if app, ok := e.Body.(ast.ExprApply); ok {
			return s.resolveConstraintInfo(app.Fn, env)
		}
	}
	return nil
}

// ── Infer expression type ──

// inferList infers a list literal that is not empty. view is applied to the
// type of each element before the types are compared.
func (s *checkerState) inferList(e ast.ExprList, env *typeEnv, errors *[]TypeError,
	registry map[string][]string, aff *affineCtx, view func(Type) Type) Type {
	elemType := view(s.inferExpr(e.Elements[0], env, errors, registry, aff))
	var elemTypes []Type
	for i := 1; i < len(e.Elements); i++ {
		et := view(s.inferExpr(e.Elements[i], env, errors, registry, aff))
		elemTypes = append(elemTypes, et)
		if !s.sameType(elemType, et) && !numCompatible(elemType, et) {
			*errors = append(*errors, TypeError{
				Code: "E306",
				Message: func() string {
					got, want := s.showT2(et, elemType)
					return fmt.Sprintf("list element %d has type %s, expected %s", i+1, got, want)
				}(),
				Location: e.Elements[i].ExprLoc(),
			})
		}
	}
	return TList{Element: s.mergeFnEffects(elemType, elemTypes...)}
}

// hasRefinement reports whether a type has a refinement anywhere in it.
func hasRefinement(te ast.TypeExpr) bool {
	_, found := te.(ast.TypeRefined)
	ast.MapType(te, func(inner ast.TypeExpr) ast.TypeExpr {
		found = found || hasRefinement(inner)
		return inner
	}, func(row []ast.EffectRef) []ast.EffectRef { return row })
	return found
}

// inferLetValue infers the value of a let and checks it against the type
// written there, if any, which is then the type of the variable.
func (s *checkerState) inferLetValue(e ast.ExprLet, env *typeEnv, errors *[]TypeError,
	registry map[string][]string, aff *affineCtx) Type {
	if e.Type == nil {
		return s.inferExpr(e.Value, env, errors, registry, aff)
	}
	if hasRefinement(e.Type) {
		*errors = append(*errors, TypeError{
			Code:     "E318",
			Message:  "a let has no refinement: write only its type; signatures take refinements",
			Location: e.Loc,
		})
	}
	s.checkTypeNames(e.Type, map[string]bool{})
	declared := resolveTypeWithVars(s.records.typ(e.Type, nil), s.sigTypeParams, s)
	if lam, ok := e.Value.(ast.ExprLambda); ok {
		s.lambdaHint = s.lambdaParamHint(lam, declared, "")
	}
	got := s.inferExpr(e.Value, env, errors, registry, aff)
	ra, aRecord := s.applyRowSubst(got).(TRecord)
	rd, dRecord := s.applyRowSubst(declared).(TRecord)
	if aRecord && dRecord && !s.confusesParams(got, declared) {
		s.unifyRecords(rd, ra, errors, e.Value.ExprLoc())
	} else if aRecord && dRecord || !s.unifyTypes(got, declared) {
		want, have := s.showT2(declared, got)
		*errors = append(*errors, TypeError{
			Code:     "E304",
			Message:  fmt.Sprintf("let %s: expected %s, got %s", e.Name, want, have+s.dictHint(declared, got)),
			Location: e.Value.ExprLoc(),
		})
	}
	return declared
}

// waitArm is the type of one arm of select-wait: what it waits for differs
// between arms, and so does the value its function takes.
func waitArm(t Type) Type {
	if arm, ok := t.(TTuple); ok && len(arm.Elements) == 2 {
		if f, ok := arm.Elements[1].(TFn); ok {
			return TTuple{Elements: []Type{TAny, TFn{Param: TAny, Result: f.Result, Effects: f.Effects}}}
		}
	}
	return t
}

func (s *checkerState) inferExpr(
	expr ast.Expr, env *typeEnv, errors *[]TypeError,
	registry map[string][]string, aff *affineCtx,
) Type {
	t := s.inferExprType(expr, env, errors, registry, aff)
	if app, ok := expr.(ast.ExprApply); ok {
		s.noteDict(t, app.Loc)
	}
	return t
}

func (s *checkerState) inferExprType(
	expr ast.Expr, env *typeEnv, errors *[]TypeError,
	registry map[string][]string, aff *affineCtx,
) Type {
	switch e := expr.(type) {
	case ast.ExprLiteral:
		switch e.Value.(type) {
		case ast.LitInt:
			return TInt
		case ast.LitRat:
			return TRat
		case ast.LitBool:
			return TBool
		case ast.LitStr:
			return TStr
		case ast.LitUnit:
			return TUnit
		}

	case ast.ExprVar:
		if e.Builtin {
			env = s.operators
		}
		// HM: instantiate polymorphic schemes
		if scheme, ok := env.getScheme(e.Name); ok && len(scheme.TypeVars) > 0 {
			if aff.isAffineVar(e.Name) {
				aff.consume(e.Name, e.Loc, errors)
			}
			t := s.instantiateScheme(scheme)
			if env.isLocal(e.Name) {
				return s.ownRaises(t)
			}
			return s.freshenRowVars(t, nil)
		}
		t, ok := env.get(e.Name)
		if !ok {
			*errors = append(*errors, TypeError{Code: "E300", Message: unboundMessage(e.Name) + s.records.constructorHint(e.Name), Location: e.Loc})
			return TAny
		}
		if aff.isAffineVar(e.Name) {
			aff.consume(e.Name, e.Loc, errors)
		}
		if env.isLocal(e.Name) {
			return s.ownRaises(t)
		}
		return s.freshenRowVars(t, nil)

	case ast.ExprLet:
		if typeName := s.typeOfConstructor(e.Name); typeName != "" {
			*errors = append(*errors, TypeError{
				Code:     "E317",
				Message:  fmt.Sprintf("'%s' is a constructor of %s, so let cannot use it as a variable name; to test a value for it, use match", e.Name, typeName),
				Location: e.Loc,
			})
		}
		valType := s.inferLetValue(e, env, errors, registry, aff)
		if containsBorrowInData(valType) {
			*errors = append(*errors, TypeError{
				Code:     "E603",
				Message:  fmt.Sprintf("let binding '%s' contains a borrow in a compound type '%s' (borrows cannot be stored in data structures)", e.Name, s.showType(valType)),
				Location: e.Loc,
			})
		}
		if e.Body == nil {
			return valType
		}
		if e.Name == "_" {
			return s.inferExpr(e.Body, env, errors, registry, aff)
		}
		child := env.extend()
		resolvedVal := s.applyTypeSubst(valType)
		child.set(e.Name, resolvedVal)
		_, isLambda := e.Value.(ast.ExprLambda)
		if _, isName := e.Value.(ast.ExprVar); isLambda || isName {
			envFreeVars := env.freeTypeVars(s)
			scheme := s.generalizeType(envFreeVars, resolvedVal)
			if len(scheme.TypeVars) > 0 {
				child.setScheme(e.Name, scheme)
			}
		}
		if cInfo := s.resolveConstraintInfo(e.Value, env); cInfo != nil {
			child.setConstraint(e.Name, cInfo)
		}
		preLetRef := s.saveRefinementState()
		if v, ok := e.Value.(ast.ExprVar); ok {
			ref, has := s.varRefinements[v.Name]
			s.forgetFacts(e.Name)
			if has && !predMentions(ref, e.Name) {
				s.varRefinements[e.Name] = ref
			}
		} else {
			s.forgetFacts(e.Name)
			if valPredStr, ok := exprToPredString(e.Value); ok && !predMentions(valPredStr, e.Name) {
				s.pathConditions = append(s.pathConditions, fmt.Sprintf("%s == %s", e.Name, valPredStr))
			}
		}
		if isAffineType(valType, aff.affineTypes) {
			aff.registerAffine(e.Name, e.Loc)
		}
		bodyType := s.inferExpr(e.Body, child, errors, registry, aff)
		s.restoreRefinementState(preLetRef)
		if isAffineType(valType, aff.affineTypes) && e.Name != "_" {
			aff.checkUnconsumed([]string{e.Name}, e.Loc, errors)
		}
		return bodyType

	case ast.ExprIf:
		condType := s.inferExpr(e.Cond, env, errors, registry, aff)
		if p, ok := condType.(TPrimitive); ok && p.Name != "bool" {
			*errors = append(*errors, TypeError{
				Code:     "E301",
				Message:  fmt.Sprintf("if condition must be Bool, got %s", s.showType(condType)),
				Location: e.Loc,
			})
		}
		pos, neg, condOk := extractConditionPredicate(e.Cond)
		preBranch := aff.snapshot()
		preRef := s.saveRefinementState()

		if condOk {
			s.pathConditions = append(s.pathConditions, pos)
		}
		thenType := s.inferExpr(e.Then, env, errors, registry, aff)
		thenConsumed := aff.consumedSince(preBranch)
		aff.restore(preBranch)
		s.restoreRefinementState(preRef)

		if condOk {
			s.pathConditions = append(s.pathConditions, neg)
		}
		elseType := s.inferExpr(e.Else, env, errors, registry, aff)
		elseConsumed := aff.consumedSince(preBranch)
		s.restoreRefinementState(preRef)

		aff.checkBranchConsistency(preBranch, []map[string]bool{thenConsumed, elseConsumed}, e.Loc, errors)

		if e.NoElse && !typeEqual(thenType, TUnit) && !endsInLoop(e.Then) {
			got := s.showType(thenType)
			*errors = append(*errors, TypeError{
				Code:     "E302",
				Message:  fmt.Sprintf("an if without else gives (), but its 'then' branch gives %s; add an else branch, or put 'discard' in front of the value to ignore it", got),
				Location: e.Loc,
			})
			return thenType
		}
		if s.dynamicBranches[e.Loc] {
			return TAny
		}
		if discardedLoop(e.Then, thenType, e.Else, elseType) {
			return TAny
		}
		if !s.sameType(thenType, elseType) && !numCompatible(thenType, elseType) {
			*errors = append(*errors, TypeError{
				Code: "E302",
				Message: func() string {
					a, b := s.showT2(thenType, elseType)
					return fmt.Sprintf("if branches have different types: %s vs %s", a, b)
				}(),
				Location: e.Loc,
			})
		}
		return s.mergeFnEffects(thenType, elseType)

	case ast.ExprLambda:
		lamEnv := env.extend()
		hint := s.lambdaHint
		s.lambdaHint = nil
		paramTypes := make([]Type, len(e.Params))
		for i, p := range e.Params {
			var pt Type
			if p.Type != nil {
				s.checkTypeNames(p.Type, map[string]bool{})
				pt = resolveTypeWithVars(s.records.typ(p.Type, nil), s.sigTypeParams, s)
			} else if i < len(hint) && hint[i] != nil {
				pt = hint[i]
			} else {
				pt = s.freshTypeVar()
			}
			lamEnv.set(p.Name, pt)
			paramTypes[i] = pt
			if isAffineType(pt, aff.affineTypes) {
				aff.registerAffine(p.Name, e.Loc)
			}
		}
		// A lambda's body effects belong to the lambda's type, not the
		// enclosing body — they fire when the lambda is called. Infer the
		// body in its own scope and attach the accumulated row to the
		// lambda's last (result-producing) arrow so higher-order callers
		// can propagate it via effect-row unification.
		s.pushEffectScope()
		s.lambdaParams = append(s.lambdaParams, paramTypes...)
		outerFacts := s.saveRefinementState()
		for _, p := range e.Params {
			s.forgetFacts(p.Name)
		}
		retType := s.inferExpr(e.Body, lamEnv, errors, registry, aff)
		s.restoreRefinementState(outerFacts)
		s.lambdaParams = s.lambdaParams[:len(s.lambdaParams)-len(paramTypes)]
		lamScope := s.popEffectScope()
		if containsBorrow(retType) {
			*errors = append(*errors, TypeError{
				Code:     "E603",
				Message:  fmt.Sprintf("lambda cannot return a borrow type '%s' (borrows cannot escape their scope)", s.showType(retType)),
				Location: e.Loc,
			})
		}
		for _, pt := range paramTypes {
			if _, ok := pt.(TBorrow); !ok && containsBorrow(pt) {
				*errors = append(*errors, TypeError{
					Code:     "E603",
					Message:  fmt.Sprintf("lambda parameter contains a borrow in a compound type '%s' (borrows cannot be stored in data structures)", s.showType(pt)),
					Location: e.Loc,
				})
			}
		}
		lamEffects := s.effectScopeToRow(lamScope)
		var fnType Type = retType
		if len(paramTypes) == 0 {
			fnType = TFn{Param: TUnit, Result: fnType, Effects: lamEffects}
		} else {
			for i := len(paramTypes) - 1; i >= 0; i-- {
				if i == len(paramTypes)-1 {
					fnType = TFn{Param: paramTypes[i], Result: fnType, Effects: lamEffects}
				} else {
					fnType = NewTFn(paramTypes[i], fnType)
				}
			}
		}
		return fnType

	case ast.ExprApply:
		rawFnType := s.inferExpr(e.Fn, env, errors, registry, aff)
		fnType := s.freshenRowVars(rawFnType, nil)
		switch t := s.applyTypeSubst(fnType).(type) {
		case TPrimitive, TList, TTuple, TRecord:
			for _, arg := range e.Args {
				s.inferExpr(arg, env, errors, registry, aff)
			}
			*errors = append(*errors, TypeError{
				Code:     "E303",
				Message:  fmt.Sprintf("cannot call a value of type %s%s", s.showType(t), sameLineHint(e.Fn)),
				Location: e.Loc,
			})
			return TAny
		}
		if fn, ok := fnType.(TFn); ok {
			// 0-arg call on Unit -> T: the single arrow is consumed, so its
			// effects fire.
			if len(e.Args) == 0 {
				if p, ok := fn.Param.(TPrimitive); ok && p.Name == "unit" {
					s.callLoc = e.Loc
					s.addEffectRow(fn.Effects)
					return fn.Result
				}
			}
			// Uncurry, collecting the effect rows of each arrow actually
			// consumed by this application. By convention effects sit on the
			// last arrow, so a full application incurs them while a partial
			// application (which stops short of that arrow) stays pure.
			var paramTypes []Type
			var consumedRows [][]Effect
			cur := fnType
			for {
				if f, ok := cur.(TFn); ok && len(paramTypes) < len(e.Args) {
					paramTypes = append(paramTypes, f.Param)
					consumedRows = append(consumedRows, f.Effects)
					cur = f.Result
				} else {
					break
				}
			}
			if len(e.Args) > len(paramTypes) {
				*errors = append(*errors, TypeError{
					Code:     "E303",
					Message:  fmt.Sprintf("expected %d arguments, got %d", len(paramTypes), len(e.Args)),
					Location: e.Loc,
				})
			}

			builtin := builtinCallee(e.Fn, env)
			argTypes := make([]Type, 0, len(e.Args))
			n := len(e.Args)
			if len(paramTypes) < n {
				n = len(paramTypes)
			}
			for i := 0; i < n; i++ {
				if lam, ok := e.Args[i].(ast.ExprLambda); ok {
					s.lambdaHint = s.lambdaParamHint(lam, paramTypes[i], builtin)
				}
				var argType Type
				if arms, ok := e.Args[i].(ast.ExprList); ok && builtin == "select-wait" && len(arms.Elements) > 0 {
					argType = s.inferList(arms, env, errors, registry, aff, waitArm)
				} else {
					argType = s.inferExpr(e.Args[i], env, errors, registry, aff)
				}
				if builtin == "ref-new" {
					s.widenAll(argType)
				} else if builtinCallee(e.Args[i], env) == "spawn" {
					argType = s.spawnAsValue()
				}
				if i == 0 && strings.HasPrefix(builtin, "__for_") {
					argType = s.dictAsPairs(argType)
				}
				argTypes = append(argTypes, argType)
				resolvedArg := s.applyRowSubst(argType)
				resolvedParam := s.applyRowSubst(paramTypes[i])
				if ra, ok := resolvedArg.(TRecord); ok {
					if rp, ok := resolvedParam.(TRecord); ok {
						s.unifyRecords(rp, ra, errors, e.Args[i].ExprLoc())
						continue
					}
				}
				if !s.unifyTypes(argType, paramTypes[i]) {
					want, got := s.showT2(paramTypes[i], argType)
					got += s.dictHint(paramTypes[i], argType)
					*errors = append(*errors, TypeError{
						Code:     "E304",
						Message:  fmt.Sprintf("argument %d: expected %s, got %s", i+1, want, got),
						Location: e.Args[i].ExprLoc(),
					})
				}
			}

			// The effects of the consumed arrows fire now that the args (and
			// thus any effect-row variables in the callee's type) are bound.
			s.callLoc = e.Loc
			for _, row := range consumedRows {
				if len(row) > 0 {
					if builtin == "spawn" {
						row = s.failsAsText(row)
					}
					s.addEffectRow(row)
				}
			}

			// Refinement checking at call sites
			if v, ok := e.Fn.(ast.ExprVar); ok {
				if refInfo, ok := s.fnRefInfo[v.Name]; ok {
					for i := 0; i < len(e.Args) && i < len(refInfo.paramPreds); i++ {
						if refInfo.paramPreds[i] == "" {
							continue
						}
						s.checkRefinementObligation(e.Args[i], refInfo.paramPreds[i], "E310", "refinement not satisfied", errors)
					}
				}
			}

			// Type parameter bindings
			typeBindings := make(map[string]string)
			cInfo := s.resolveConstraintInfo(e.Fn, env)
			var paramTEs []ast.TypeExpr
			if cInfo != nil {
				paramTEs = cInfo.paramTypeExps
			}
			if paramTEs == nil {
				if v, ok := e.Fn.(ast.ExprVar); ok {
					paramTEs = s.fnParamTypeExps[v.Name]
				}
			}
			if paramTEs != nil {
				for i := 0; i < len(argTypes) && i < len(paramTEs); i++ {
					extractTypeBindings(paramTEs[i], s.applyTypeSubst(argTypes[i]), typeBindings)
				}
				// Only type parameters are bound: a type stands for itself.
				for name := range typeBindings {
					if s.knownTypes[name] {
						delete(typeBindings, name)
					}
				}
			}
			if cInfo != nil && len(cInfo.constraints) > 0 {
				for _, c := range cInfo.constraints {
					concreteType, ok := typeBindings[c.TypeParam]
					if ok && concreteType != "?" && !s.isTypeParam(concreteType) {
						var resolvedTypeArgs []string
						if len(c.TypeArgs) > 0 {
							resolvedTypeArgs = make([]string, len(c.TypeArgs))
							for i, ta := range c.TypeArgs {
								name := typeExprName(ta)
								if bound, ok := typeBindings[name]; ok {
									resolvedTypeArgs[i] = bound
								} else {
									resolvedTypeArgs[i] = name
								}
							}
						}
						typeArgStr := ""
						if len(resolvedTypeArgs) > 0 {
							typeArgStr = "<" + strings.Join(resolvedTypeArgs, ", ") + ">"
						}
						if !s.hasImpl(c.Interface, concreteType, resolvedTypeArgs) {
							*errors = append(*errors, TypeError{
								Code:     "E205",
								Message:  fmt.Sprintf("where constraint not satisfied: '%s' does not implement '%s%s'", concreteType, c.Interface, typeArgStr),
								Location: e.Loc,
							})
						}
					}
				}
			}

			s.checkBuiltinOperands(builtin, argTypes, e, errors)
			if t := s.numericResult(builtin, argTypes, len(paramTypes)); t != nil {
				return t
			}

			switch builtin {
			case "ref-read", "ref-swap", "ref-cas", "ref-modify":
				s.widenAll(cur)
			}
			if builtin == "__for_each" && s.forResultUnused(cur) {
				return TAny
			}

			// Return type substitution
			returnType := cur
			if len(typeBindings) > 0 {
				returnType = substituteTypeParams(cur, typeBindings)
			}
			resolved := s.applyTypeSubst(returnType)

			// Per-call-site specialization for builtin interface methods
			if v, ok := e.Fn.(ast.ExprVar); ok && len(argTypes) > 0 {
				fnName := v.Name
				needsSpecialization := isAnyType(resolved) || isUnresolvedVar(s, resolved)
				if needsSpecialization {
					if fnName == "clone" && len(argTypes) == 1 {
						return argTypes[0]
					}
					if fnName == "cmp" && len(argTypes) == 2 {
						return TGeneric{Name: "Ordering"}
					}
					if fnName == "from" && len(argTypes) == 1 {
						argName := canonicalTypeName(argTypes[0])
						if argName != "" {
							if fromImpls, ok := s.implRegistry["From"]; ok {
								var matches []implEntry
								for _, ie := range fromImpls {
									if len(ie.typeArgs) > 0 && ie.typeArgs[0] == argName {
										matches = append(matches, ie)
									}
								}
								if len(matches) == 1 {
									return typeFromCanonicalName(matches[0].forType)
								}
							}
						}
					}
					if fnName == "into" && len(argTypes) == 1 {
						argName := canonicalTypeName(argTypes[0])
						if argName != "" {
							if intoImpls, ok := s.implRegistry["Into"]; ok {
								var matches []implEntry
								for _, ie := range intoImpls {
									if ie.forType == argName {
										matches = append(matches, ie)
									}
								}
								if len(matches) == 1 && len(matches[0].typeArgs) > 0 {
									return typeFromCanonicalName(matches[0].typeArgs[0])
								}
							}
						}
					}
				}
				if _, partial := resolved.(TFn); partial {
					return resolved
				}
				if refined := refineCompositeReturn(builtin, argTypes); refined != nil {
					return refined
				}
			}
			return resolved
		}
		// Calling an unannotated lambda parameter: nothing is known about it
		// yet, except that its effects happen here.
		if v, ok := s.applyTypeSubst(fnType).(TVar); ok {
			for _, arg := range e.Args {
				s.inferExpr(arg, env, errors, registry, aff)
			}
			row := []Effect{EVar{ID: FreshVar()}}
			result := s.freshTypeVar()
			var fn Type = TFn{Param: TAny, Result: result, Effects: row}
			for i := 1; i < len(e.Args); i++ {
				fn = NewTFn(TAny, fn)
			}
			s.typeSubst[v.ID] = fn
			s.addEffectRow(row)
			return result
		}
		// Non-function type being called
		for _, arg := range e.Args {
			s.inferExpr(arg, env, errors, registry, aff)
		}
		return TAny

	case ast.ExprMatch:
		subjectType := s.inferExpr(e.Subject, env, errors, registry, aff)
		var resultType Type
		var armTypes []Type
		preBranch := aff.snapshot()
		preMatchBindings := aff.affineBindingNames()
		preRef := s.saveRefinementState()
		var resultArm ast.Expr // the arm resultType came from
		loopDiscarded := false
		var branchConsumed []map[string]bool
		subjectPredStr, _ := exprToPredString(e.Subject)
		preMatchAffineBindings := aff.snapshotBindings()

		for _, arm := range e.Arms {
			aff.restore(preBranch)
			aff.restoreBindings(preMatchAffineBindings)
			s.restoreRefinementState(preRef)
			armEnv := env.extend()
			s.bindPatternVars(arm.Pattern, armEnv, aff, subjectType)
			bound := ast.PatternVars(arm.Pattern)
			s.forgetFacts(bound...)
			if subjectPredStr != "" && !slices.ContainsFunc(bound, func(name string) bool { return predMentions(subjectPredStr, name) }) {
				if patPred, ok := patternToPredicate(arm.Pattern, subjectPredStr); ok {
					s.pathConditions = append(s.pathConditions, patPred)
				}
			}
			if arm.Guard != nil {
				s.checkGuard(arm.Guard, armEnv, errors, registry, aff)
			}
			armType := s.inferExpr(arm.Body, armEnv, errors, registry, aff)
			// Check pattern-bound affine vars consumed
			postArmBindings := aff.affineBindingNames()
			var patternBound []string
			for name := range postArmBindings {
				if !preMatchBindings[name] {
					patternBound = append(patternBound, name)
				}
			}
			if len(patternBound) > 0 {
				aff.checkUnconsumed(patternBound, arm.Pattern.PatLoc(), errors)
			}
			consumed := aff.consumedSince(preBranch)
			scopedConsumed := make(map[string]bool)
			for name := range consumed {
				if preMatchBindings[name] {
					scopedConsumed[name] = true
				}
			}
			branchConsumed = append(branchConsumed, scopedConsumed)
			armTypes = append(armTypes, armType)
			if resultType == nil {
				resultType, resultArm = armType, arm.Body
			} else if discardedLoop(resultArm, resultType, arm.Body, armType) {
				resultType, loopDiscarded = TUnit, true
			} else if s.dynamicBranches[e.Loc] {
				resultType = TAny
			} else if !s.sameType(resultType, armType) && !numCompatible(resultType, armType) {
				*errors = append(*errors, TypeError{
					Code: "E305",
					Message: func() string {
						a, b := s.showT2(resultType, armType)
						return fmt.Sprintf("match arms have inconsistent types: %s vs %s", a, b)
					}(),
					Location: e.Loc,
				})
			}
		}
		s.restoreRefinementState(preRef)
		aff.restoreBindings(preMatchAffineBindings)
		if len(branchConsumed) >= 2 {
			aff.checkBranchConsistency(preBranch, branchConsumed, e.Loc, errors)
		}
		checkMatchExhaustiveness(e, s.applyTypeSubst(subjectType), registry, errors)
		if resultType == nil {
			return TAny
		}
		if loopDiscarded {
			return TAny
		}
		return s.mergeFnEffects(resultType, armTypes...)

	case ast.ExprList:
		if len(e.Elements) == 0 {
			return TList{Element: TAny}
		}
		return s.inferList(e, env, errors, registry, aff, func(t Type) Type { return t })

	case ast.ExprTuple:
		elems := make([]Type, len(e.Elements))
		for i, el := range e.Elements {
			elems[i] = s.inferExpr(el, env, errors, registry, aff)
		}
		return TTuple{Elements: elems}

	case ast.ExprHandle:
		// Infer the handled computation in a child effect scope so the
		// effects it performs can have the handled operations discharged
		// before the remainder flows to the enclosing body. io/async are
		// not user-handleable and so are never in the discharge set.
		s.pushEffectScope()
		exprType := s.inferExpr(e.Expr, env, errors, registry, aff)
		inner := s.popEffectScope()
		covered := make(map[string]bool)
		for _, arm := range e.Arms {
			if arm.Name == "return" {
				continue
			}
			covered[arm.Name] = true
			if _, ok := s.opMap[arm.Name]; !ok && !s.importedNames[arm.Name] {
				*errors = append(*errors, TypeError{
					Code:     "E300",
					Message:  fmt.Sprintf("unknown effect operation '%s' in handler; if another file defines it, import it or its effect", arm.Name),
					Location: e.Loc,
				})
			}
		}
		// What resuming can perform: the effects left over, those of the
		// return arm, and, as the handler stays in force, those of the arms.
		s.pushEffectScope()
		for name := range inner.named {
			missing := s.uncoveredOps(name, covered)
			if len(missing) == 0 {
				continue
			}
			s.addEffectName(name)
			if name == "exn" {
				sc := s.effectScopes[len(s.effectScopes)-1]
				sc.raises = append(sc.raises, inner.raises...)
			}
			if len(missing) < len(s.opsOf(name)) {
				s.partlyHandled[name] = strings.Join(missing, "', '")
			}
		}
		for id := range inner.tails {
			s.addEffectRow([]Effect{EVar{ID: id}})
		}

		// The return arm's type is that of the whole expression, and what
		// resuming evaluates to.
		resultType, resultArm := exprType, e.Expr
		for _, arm := range e.Arms {
			if arm.Name == "return" {
				armEnv := env.extend()
				for _, p := range arm.Params {
					armEnv.set(p.Name, exprType)
				}
				facts := s.saveRefinementState()
				for _, p := range arm.Params {
					s.forgetFacts(p.Name)
				}
				resultType, resultArm = s.inferExpr(arm.Body, armEnv, errors, registry, aff), arm.Body
				s.restoreRefinementState(facts)
			}
		}
		s.lambdaParams = append(s.lambdaParams, resultType)
		armEffects := EVar{ID: FreshVar()}
		resumeRow := append(s.effectScopeToRow(s.effectScopes[len(s.effectScopes)-1]), armEffects)
		discarded := false
		var armTypes []Type
		for _, arm := range e.Arms {
			if arm.Name == "return" {
				continue
			}
			armEnv := env.extend()
			var opType Type = TAny
			if scheme, ok := env.getScheme(arm.Name); ok && len(scheme.TypeVars) > 0 {
				opType = s.instantiateScheme(scheme)
			} else if t, ok := env.get(arm.Name); ok {
				opType = t
			}
			opResult := TAny
			if op, ok := opType.(TFn); ok {
				if raised := s.raisedIn(inner); arm.Name == "raise" && raised != nil {
					op.Param = raised
					opType = op
				}
				opResult = op.Result
			}
			for i, p := range arm.Params {
				op, ok := opType.(TFn)
				if i == 0 && ok {
					armEnv.set(p.Name, op.Param)
				} else {
					armEnv.set(p.Name, TAny)
				}
			}
			if arm.ResumeName != "" {
				armEnv.set(arm.ResumeName, TFn{Param: opResult, Result: resultType, Effects: resumeRow})
			}
			facts := s.saveRefinementState()
			for _, p := range arm.Params {
				s.forgetFacts(p.Name)
			}
			armType := s.inferExpr(arm.Body, armEnv, errors, registry, aff)
			s.restoreRefinementState(facts)
			armTypes = append(armTypes, armType)
			switch {
			case discardedLoop(resultArm, resultType, arm.Body, armType):
				discarded = true
			case !s.unifyTypes(resultType, armType) && !typeEqual(resultType, armType) && !numCompatible(resultType, armType):
				got, want := s.showT2(armType, resultType)
				*errors = append(*errors, TypeError{
					Code:     "E305",
					Message:  fmt.Sprintf("the '%s' arm of the handler has type %s, expected %s", arm.Name, got, want),
					Location: arm.Body.ExprLoc(),
				})
			}
		}
		s.lambdaParams = s.lambdaParams[:len(s.lambdaParams)-1]
		performed := s.popEffectScope()
		delete(performed.tails, armEffects.ID)
		performedRow := s.effectScopeToRow(performed)
		if s.effectRowSubst[armEffects.ID] == nil {
			s.effectRowSubst[armEffects.ID] = &effectRowSubstEntry{effects: performedRow}
		}
		s.addEffectRow(performedRow)
		if discarded {
			return TAny
		}
		return s.mergeFnEffects(resultType, armTypes...)

	case ast.ExprPerform:
		preErr := len(*errors)
		// Record the performed effect in the current body's scope. The
		// operation name is the callee when the perform wraps a call, else
		// the bare identifier (mirrors walkEffects' extraction).
		var opExpr ast.Expr = e.Expr
		if app, ok := e.Expr.(ast.ExprApply); ok {
			opExpr = app.Fn
		}
		if v, ok := opExpr.(ast.ExprVar); ok && s.opMap[v.Name] == "exn" {
			// The call itself records it, with what it raises.
		} else if ok && s.opMap[v.Name] != "" {
			s.addEffectName(s.opMap[v.Name])
		} else if !ok || !s.importedNames[v.Name] {
			what := "this"
			if ok {
				what = "'" + v.Name + "'"
			}
			*errors = append(*errors, TypeError{
				Code:     "E300",
				Message:  what + " is not an effect operation; `perform` takes a call of one, as in `perform op(arg)`",
				Location: e.Loc,
			})
		}
		t := s.inferExpr(e.Expr, env, errors, registry, aff)
		// Effect operations take exactly one parameter; a multi-arg perform
		// surfaces as a bare arity error, so add the tuple hint.
		if app, ok := e.Expr.(ast.ExprApply); ok && len(app.Args) > 1 {
			for i := preErr; i < len(*errors); i++ {
				te := &(*errors)[i]
				if te.Code == "E303" && strings.Contains(te.Message, "expected 1 arguments") {
					te.Message += " — effect operations take exactly one parameter; pass a tuple instead: perform op((a, b))"
				}
			}
		}
		return t

	case ast.ExprBorrow:
		innerType := s.inferExpr(e.Expr, env, errors, registry, aff)
		if v, ok := e.Expr.(ast.ExprVar); ok && aff.isAffineVar(v.Name) {
			if aff.isConsumed(v.Name) {
				snap := aff.snapshot()
				delete(snap, v.Name)
				aff.restore(snap)
			}
		}
		return TBorrow{Inner: innerType}

	case ast.ExprClone:
		innerType := s.inferExpr(e.Expr, env, errors, registry, aff)
		var ownedType Type
		if b, ok := innerType.(TBorrow); ok {
			ownedType = b.Inner
		} else {
			ownedType = innerType
		}
		if !aff.isTypeCloneable(ownedType) {
			typeName := canonicalTypeName(ownedType)
			if typeName == "" {
				typeName = s.showType(ownedType)
			}
			*errors = append(*errors, TypeError{
				Code:     "E602",
				Message:  fmt.Sprintf("type '%s' does not implement Clone", typeName),
				Location: e.Loc,
			})
		}
		return ownedType

	case ast.ExprDiscard:
		s.inferExpr(e.Expr, env, errors, registry, aff)
		return TUnit

	case ast.ExprRecord:
		var fields []RecordField
		seen := make(map[string]bool)
		for _, f := range e.Fields {
			if seen[f.Name] {
				*errors = append(*errors, TypeError{
					Code:     "E304",
					Message:  fmt.Sprintf(`duplicate field "%s" in record literal`, f.Name),
					Location: e.Loc,
				})
			}
			seen[f.Name] = true
			ft := s.inferExpr(f.Value, env, errors, registry, aff)
			tags := f.Tags
			if tags == nil {
				tags = []string{}
			}
			fields = append(fields, RecordField{Name: f.Name, Tags: tags, Type: ft})
		}
		if e.Spread != nil {
			baseType := s.inferExpr(e.Spread, env, errors, registry, aff)
			resolved := s.applyRowSubst(baseType)
			if rec, ok := resolved.(TRecord); ok {
				for _, bf := range rec.Fields {
					if !seen[bf.Name] {
						fields = append(fields, RecordField{Name: bf.Name, Tags: bf.Tags, Type: bf.Type})
					}
				}
				return TRecord{Fields: fields, RowVar: rec.RowVar}
			}
		}
		return TRecord{Fields: fields, RowVar: -1}

	case ast.ExprFieldAccess:
		// A dotted name bound as a whole: a library function or a qualified
		// import.
		if v, ok := e.Object.(ast.ExprVar); ok {
			dottedName := v.Name + "." + e.Field
			// Only a library function outranks a local; the program's own
			// modules do not.
			if bt, ok := env.get(dottedName); ok && (!env.isLocal(v.Name) || env.isBuiltin(dottedName)) {
				s.checkHiddenField(v, e, env, errors)
				if scheme, ok := env.getScheme(dottedName); ok && len(scheme.TypeVars) > 0 {
					bt = s.instantiateScheme(scheme)
				}
				return s.freshenRowVars(bt, nil)
			}
		}
		if v, ok := e.Object.(ast.ExprVar); ok {
			if msg := unknownMemberMessage(v.Name, e.Field, env); msg != "" {
				*errors = append(*errors, TypeError{Code: "E300", Message: msg, Location: e.Loc})
				return TAny
			}
		}
		objType := s.inferExpr(e.Object, env, errors, registry, aff)
		resolved := s.applyRowSubst(objType)
		if rec, ok := resolved.(TRecord); ok {
			for _, f := range rec.Fields {
				if f.Name == e.Field {
					return s.applyRowSubst(f.Type)
				}
			}
			if rec.RowVar >= 0 {
				fieldType := s.freshTypeVar()
				newTail := FreshVar()
				s.rowSubst[rec.RowVar] = &rowSubstEntry{
					fields: []RecordField{{Name: e.Field, Tags: []string{}, Type: fieldType}},
					tail:   newTail,
				}
				return fieldType
			}
			*errors = append(*errors, TypeError{
				Code:     "E301",
				Message:  fmt.Sprintf(`record missing required field "%s" — record type is %s`, e.Field, s.showType(resolved)),
				Location: e.Loc,
			})
			return TAny
		}
		s.checkHasFields(e, s.applyTypeSubst(objType), registry, errors)
		return TAny

	case ast.ExprRecordUpdate:
		baseType := s.inferExpr(e.Base, env, errors, registry, aff)
		resolved := s.applyRowSubst(baseType)
		if rec, ok := resolved.(TRecord); ok {
			baseFields := make(map[string]Type, len(rec.Fields))
			for _, f := range rec.Fields {
				baseFields[f.Name] = f.Type
			}
			for _, f := range e.Fields {
				valType := s.inferExpr(f.Value, env, errors, registry, aff)
				if existing, ok := baseFields[f.Name]; ok {
					if !typeEqual(existing, valType) && !numCompatible(existing, valType) {
						names := s.varNames()
						*errors = append(*errors, TypeError{
							Code:     "E302",
							Message:  fmt.Sprintf(`field "%s" update type mismatch: expected %s, got %s`, f.Name, showTypeWith(existing, names), showTypeWith(valType, names)),
							Location: e.Loc,
						})
					}
				} else if rec.RowVar < 0 {
					*errors = append(*errors, TypeError{
						Code:     "E301",
						Message:  fmt.Sprintf(`cannot update field "%s" — not present in record type %s`, f.Name, s.showType(resolved)),
						Location: e.Loc,
					})
				}
			}
			return resolved
		}
		for _, f := range e.Fields {
			s.inferExpr(f.Value, env, errors, registry, aff)
		}
		return TAny

	case ast.ExprPipeline:
		leftType := s.inferExpr(e.Left, env, errors, registry, aff)
		rawRightType := s.inferExpr(e.Right, env, errors, registry, aff)
		rightType := s.freshenRowVars(rawRightType, nil)
		if fn, ok := rightType.(TFn); ok {
			resolvedArg := s.applyRowSubst(leftType)
			resolvedParam := s.applyRowSubst(fn.Param)
			if ra, ok := resolvedArg.(TRecord); ok {
				if rp, ok := resolvedParam.(TRecord); ok {
					s.unifyRecords(rp, ra, errors, e.Loc)
					goto pipelineConstraints
				}
			}
			if !typeEqual(leftType, fn.Param) && !numCompatible(leftType, fn.Param) {
				want, got := s.showT2(fn.Param, leftType)
				*errors = append(*errors, TypeError{
					Code:     "E304",
					Message:  fmt.Sprintf("pipeline argument: expected %s, got %s", want, got),
					Location: e.Loc,
				})
			} else if !s.admitEffects(leftType, fn.Param) {
				want, got := s.showT2(fn.Param, leftType)
				*errors = append(*errors, TypeError{
					Code:     "E304",
					Message:  fmt.Sprintf("pipeline argument performs undeclared effects: expected %s, got %s", want, got),
					Location: e.Loc,
				})
			}
		pipelineConstraints:
			// Where-constraint checking for pipeline RHS
			if cInfo := s.resolveConstraintInfo(e.Right, env); cInfo != nil && len(cInfo.constraints) > 0 {
				bindings := make(map[string]string)
				if len(cInfo.paramTypeExps) > 0 {
					extractTypeBindings(cInfo.paramTypeExps[0], leftType, bindings)
				}
				for _, c := range cInfo.constraints {
					concreteType, ok := bindings[c.TypeParam]
					if ok && concreteType != "?" && !s.isTypeParam(concreteType) {
						var resolvedTypeArgs []string
						if len(c.TypeArgs) > 0 {
							resolvedTypeArgs = make([]string, len(c.TypeArgs))
							for i, ta := range c.TypeArgs {
								name := typeExprName(ta)
								if bound, ok := bindings[name]; ok {
									resolvedTypeArgs[i] = bound
								} else {
									resolvedTypeArgs[i] = name
								}
							}
						}
						typeArgStr := ""
						if len(resolvedTypeArgs) > 0 {
							typeArgStr = "<" + strings.Join(resolvedTypeArgs, ", ") + ">"
						}
						if !s.hasImpl(c.Interface, concreteType, resolvedTypeArgs) {
							*errors = append(*errors, TypeError{
								Code:     "E205",
								Message:  fmt.Sprintf("where constraint not satisfied: '%s' does not implement '%s%s'", concreteType, c.Interface, typeArgStr),
								Location: e.Loc,
							})
						}
					}
				}
			}
			return fn.Result
		}
		return TAny

	case ast.ExprFor:
		collType := s.inferExpr(e.Collection, env, errors, registry, aff)
		defer s.restoreRefinementState(s.saveRefinementState())
		s.forgetFacts(ast.PatternVars(e.Bind)...)
		if e.Fold != nil {
			s.forgetFacts(e.Fold.Acc)
		}
		forEnv := env.extend()
		var elemType Type = TAny
		if l, ok := collType.(TList); ok {
			elemType = l.Element
		}
		s.bindPatternVars(e.Bind, forEnv, aff, elemType)
		if e.Guard != nil {
			s.inferExpr(e.Guard, forEnv, errors, registry, aff)
		}
		if e.Fold != nil {
			initType := s.inferExpr(e.Fold.Init, env, errors, registry, aff)
			forEnv.set(e.Fold.Acc, initType)
			bodyType := s.inferExpr(e.Body, forEnv, errors, registry, aff)
			if !typeEqual(bodyType, initType) && !numCompatible(bodyType, initType) {
				*errors = append(*errors, TypeError{
					Code: "E302",
					Message: func() string {
						a, b := s.showT2(bodyType, initType)
						return fmt.Sprintf("for-fold body type %s doesn't match accumulator type %s", a, b)
					}(),
					Location: e.Loc,
				})
			}
			return initType
		}
		bodyType := s.inferExpr(e.Body, forEnv, errors, registry, aff)
		return TList{Element: bodyType}

	case ast.ExprRange:
		s.inferExpr(e.Start, env, errors, registry, aff)
		s.inferExpr(e.End, env, errors, registry, aff)
		return TList{Element: TInt}

	case ast.ExprBlock:
		var lastType Type = TUnit
		blockEnv := env.extend()
		defer s.restoreRefinementState(s.saveRefinementState())
		for _, expr := range e.Exprs {
			// Handle let bindings without body — add binding to block scope
			if letExpr, ok := expr.(ast.ExprLet); ok && letExpr.Body == nil {
				valType := s.inferExpr(letExpr.Value, blockEnv, errors, registry, aff)
				if letExpr.Name != "_" {
					blockEnv.set(letExpr.Name, valType)
					s.forgetFacts(letExpr.Name)
				}
				lastType = valType
				continue
			}
			if letPat, ok := expr.(ast.ExprLetPattern); ok && letPat.Body == nil {
				valType := s.inferExpr(letPat.Value, blockEnv, errors, registry, aff)
				s.bindPatternVars(letPat.Pattern, blockEnv, aff, valType)
				s.forgetFacts(ast.PatternVars(letPat.Pattern)...)
				lastType = valType
				continue
			}
			lastType = s.inferExpr(expr, blockEnv, errors, registry, aff)
		}
		return lastType

	case ast.ExprLetPattern:
		valType := s.inferExpr(e.Value, env, errors, registry, aff)
		if e.Body == nil {
			return valType
		}
		child := env.extend()
		s.bindPatternVars(e.Pattern, child, aff, valType)
		defer s.restoreRefinementState(s.saveRefinementState())
		s.forgetFacts(ast.PatternVars(e.Pattern)...)
		return s.inferExpr(e.Body, child, errors, registry, aff)

	case ast.ExprInfix, ast.ExprUnary:
		return TAny
	}
	return TAny
}

func isTypeVar(t Type) bool {
	_, ok := t.(TVar)
	return ok
}

// typeOfConstructor returns the variant type that declares a constructor, or
// "" if the name is none.
func (s *checkerState) typeOfConstructor(name string) string {
	if name == "" || name[0] < 'A' || name[0] > 'Z' {
		return ""
	}
	owner := ""
	for typeName, variants := range s.variants {
		for _, v := range variants {
			if v == name && (owner == "" || typeName < owner) {
				owner = typeName
			}
		}
	}
	return owner
}

// checkGuard checks the condition of a match arm and assumes it for the
// arm's body.
func (s *checkerState) checkGuard(guard ast.Expr, env *typeEnv, errors *[]TypeError, registry map[string][]string, aff *affineCtx) {
	before := aff.snapshot()
	t := s.applyTypeSubst(s.inferExpr(guard, env, errors, registry, aff))
	if !typeEqual(t, TBool) {
		*errors = append(*errors, TypeError{
			Code:     "E301",
			Message:  fmt.Sprintf("the condition of a match arm must be Bool, got %s", s.showType(t)),
			Location: guard.ExprLoc(),
		})
	}
	moved := aff.consumedSince(before)
	names := make([]string, 0, len(moved))
	for name := range moved {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		*errors = append(*errors, TypeError{
			Code:     "E604",
			Message:  fmt.Sprintf("the condition of a match arm cannot use up affine variable '%s', since the other arms run when it is false; borrow it with &%s", name, name),
			Location: aff.consumed[name],
		})
	}
	aff.restore(before)
	if pos, _, ok := extractConditionPredicate(guard); ok {
		s.pathConditions = append(s.pathConditions, pos)
	}
}

// ── Pattern binding ──

// bindAlternatives binds the variables of `p | q`. Every alternative must
// bind the same names at the same types, whichever of them matches.
func (s *checkerState) bindAlternatives(p ast.PatOr, env *typeEnv, aff *affineCtx, subjectType Type) {
	s.bindPatternVars(p.Alts[0], env, aff, subjectType)
	first := make(map[string]bool)
	for _, name := range ast.PatternVars(p.Alts[0]) {
		first[name] = true
	}
	fail := func(alt ast.Pattern, message string) {
		s.lateErrors = append(s.lateErrors, TypeError{Code: "E316", Message: message, Location: alt.PatLoc()})
	}
	for _, alt := range p.Alts[1:] {
		altEnv := env.extend()
		s.bindPatternVars(alt, altEnv, aff, subjectType)
		bound := make(map[string]bool)
		for _, name := range ast.PatternVars(alt) {
			bound[name] = true
			if !first[name] {
				fail(alt, fmt.Sprintf("alternatives must bind the same names, but only some of them bind '%s'", name))
				continue
			}
			want, _ := env.get(name)
			got, _ := altEnv.get(name)
			want, got = s.applyTypeSubst(want), s.applyTypeSubst(got)
			if !typeEqual(want, got) {
				a, b := s.showT2(want, got)
				fail(alt, fmt.Sprintf("alternatives bind '%s' to different types: %s vs %s", name, a, b))
			} else if isAnyType(got) {
				env.set(name, got)
			} else if !isTypeVar(want) && !isTypeVar(got) {
				// Whichever alternative matches, a function in the variable
				// may have the effects of either.
				env.set(name, s.mergeFnEffects(want, got))
			} else {
				s.unifyTypes(want, got)
			}
		}
		for _, name := range ast.PatternVars(p.Alts[0]) {
			if !bound[name] {
				fail(alt, fmt.Sprintf("alternatives must bind the same names, but only some of them bind '%s'", name))
			}
		}
	}
}

// checkConstructor reports a pattern whose constructor belongs to another
// type than the subject. Such an arm could never match.
func (s *checkerState) checkConstructor(p ast.PatVariant, own, subject Type) {
	subject = s.applyTypeSubst(subject)
	if b, ok := subject.(TBorrow); ok {
		subject = b.Inner
	}
	ownType, ok := s.applyTypeSubst(own).(TGeneric)
	if !ok {
		return
	}
	switch t := subject.(type) {
	case TGeneric:
		if t.Name == ownType.Name || len(s.variants[t.Name]) == 0 {
			return
		}
	case TPrimitive, TTuple, TList, TRecord:
	default:
		return
	}
	names := s.varNames()
	s.lateErrors = append(s.lateErrors, TypeError{
		Code:     "E304",
		Message:  fmt.Sprintf("pattern '%s': expected %s, got %s", p.Name, showTypeWith(subject, names), showTypeWith(ownType, names)),
		Location: p.Loc,
	})
}

// checkShape reports a tuple, list, record or literal pattern that no value of
// the subject's type can match.
func (s *checkerState) checkShape(pat ast.Pattern, subject Type) {
	if subject == nil {
		return
	}
	subject = s.applyTypeSubst(s.applyRowSubst(subject))
	if b, ok := subject.(TBorrow); ok {
		subject = b.Inner
	}
	switch t := subject.(type) {
	case TPrimitive, TTuple, TList, TRecord, TFn:
	case TGeneric:
		if len(s.variants[t.Name]) == 0 {
			return
		}
	default:
		return
	}
	what, fits := "", true
	switch p := pat.(type) {
	case ast.PatTuple:
		t, ok := subject.(TTuple)
		what, fits = fmt.Sprintf("a tuple of %d", len(p.Elements)), ok && len(t.Elements) == len(p.Elements)
	case ast.PatList:
		what = "a list"
		_, fits = subject.(TList)
	case ast.PatRecord:
		what = "a record"
		_, fits = subject.(TRecord)
	case ast.PatLiteral:
		var own Type
		switch p.Value.(type) {
		case ast.LitInt:
			own = TInt
		case ast.LitRat:
			own = TRat
		case ast.LitStr:
			own = TStr
		case ast.LitBool:
			own = TBool
		default:
			own = TUnit
		}
		what = s.showType(own)
		fits = typeEqual(own, subject) || numCompatible(own, subject)
	}
	if !fits {
		s.lateErrors = append(s.lateErrors, TypeError{
			Code:     "E304",
			Message:  fmt.Sprintf("pattern: expected %s, got a pattern for %s", s.showType(subject), what),
			Location: pat.PatLoc(),
		})
	}
}

func (s *checkerState) bindPatternVars(pat ast.Pattern, env *typeEnv, aff *affineCtx, subjectType Type) {
	s.checkShape(pat, subjectType)
	switch p := pat.(type) {
	case ast.PatOr:
		s.bindAlternatives(p, env, aff, subjectType)
	case ast.PatVar:
		t := subjectType
		if t == nil {
			t = TAny
		}
		env.set(p.Name, t)
		if aff != nil && isAffineType(t, aff.affineTypes) {
			aff.registerAffine(p.Name, p.Loc)
		}
	case ast.PatTuple:
		for i, elem := range p.Elements {
			var elemType Type
			if tup, ok := subjectType.(TTuple); ok && i < len(tup.Elements) {
				elemType = tup.Elements[i]
			}
			s.bindPatternVars(elem, env, aff, elemType)
		}
	case ast.PatList:
		var elemType Type
		var subj Type
		if subjectType != nil {
			subj = s.applyTypeSubst(subjectType)
		}
		switch st := subj.(type) {
		case TList:
			elemType = st.Element
		case TVar:
			// Constrain an unknown subject to be a list of a fresh element type.
			fresh := TVar{ID: FreshVar()}
			s.unifyTypes(subj, TList{Element: fresh})
			elemType = s.applyTypeSubst(fresh)
		}
		for _, elem := range p.Elements {
			s.bindPatternVars(elem, env, aff, elemType)
		}
		if p.HasRest && p.Rest != "" && p.Rest != "_" {
			var restType Type = TAny
			if elemType != nil {
				restType = TList{Element: elemType}
			}
			env.set(p.Rest, restType)
			if aff != nil && isAffineType(restType, aff.affineTypes) {
				aff.registerAffine(p.Rest, p.Loc)
			}
		}
	case ast.PatVariant:
		// Instantiate generic constructors fresh per pattern — the
		// registered ctor type's variables are shared program-wide, so
		// reusing them directly would leak one match's payload type into
		// every other match on the same constructor.
		ctorType, ok := env.get(p.Name)
		if scheme, sok := env.getScheme(p.Name); sok && len(scheme.TypeVars) > 0 {
			ctorType, ok = s.instantiateScheme(scheme), true
		}
		if ok {
			if fn, ok := ctorType.(TFn); ok {
				var fieldTypes []Type
				cur := Type(fn)
				for {
					if f, ok := cur.(TFn); ok {
						fieldTypes = append(fieldTypes, f.Param)
						cur = f.Result
					} else {
						break
					}
				}
				// Unify the constructor's result with the subject so the
				// payload picks up the subject's type arguments (e.g.
				// matching Option<Entry> binds Some's payload to Entry).
				if subjectType != nil && !s.unifyTypes(cur, subjectType) {
					s.checkConstructor(p, cur, subjectType)
				}
				for i, arg := range p.Args {
					var ft Type
					if i < len(fieldTypes) {
						ft = s.applyTypeSubst(fieldTypes[i])
					}
					s.bindPatternVars(arg, env, aff, ft)
				}
			} else {
				if subjectType != nil && !s.unifyTypes(ctorType, subjectType) {
					s.checkConstructor(p, ctorType, subjectType)
				}
				for _, arg := range p.Args {
					s.bindPatternVars(arg, env, aff, nil)
				}
			}
		} else {
			if !s.importedNames[p.Name] {
				s.lateErrors = append(s.lateErrors, TypeError{
					Code:     "E300",
					Message:  fmt.Sprintf("unknown constructor '%s' in pattern", p.Name),
					Location: p.Loc,
				})
			}
			for _, arg := range p.Args {
				s.bindPatternVars(arg, env, aff, nil)
			}
		}
	case ast.PatRecord:
		if rec, ok := s.applyRowSubst(subjectType).(TRecord); ok {
			fieldMap := make(map[string]Type, len(rec.Fields))
			for _, f := range rec.Fields {
				fieldMap[f.Name] = f.Type
			}
			for _, pf := range p.Fields {
				fieldType := fieldMap[pf.Name]
				if pf.Pattern != nil {
					s.bindPatternVars(pf.Pattern, env, aff, fieldType)
				} else {
					t := fieldType
					if t == nil {
						t = TAny
					}
					env.set(pf.Name, t)
					if aff != nil && isAffineType(t, aff.affineTypes) {
						aff.registerAffine(pf.Name, p.Loc)
					}
				}
			}
			if p.Rest != "" && p.Rest != "_" {
				matchedNames := make(map[string]bool)
				for _, f := range p.Fields {
					matchedNames[f.Name] = true
				}
				var restFields []RecordField
				for _, f := range rec.Fields {
					if !matchedNames[f.Name] {
						restFields = append(restFields, f)
					}
				}
				env.set(p.Rest, TRecord{Fields: restFields, RowVar: rec.RowVar})
			}
		} else {
			for _, pf := range p.Fields {
				if pf.Pattern != nil {
					s.bindPatternVars(pf.Pattern, env, aff, nil)
				} else {
					env.set(pf.Name, TAny)
				}
			}
			if p.Rest != "" && p.Rest != "_" {
				env.set(p.Rest, TAny)
			}
		}
	}
}

// ── Register builtins ──

func registerPolyBuiltin(env *typeEnv, name string, varCount int, buildType func(vars []Type) Type) {
	var ids []int
	var typeVars []Type
	for i := 0; i < varCount; i++ {
		id := FreshVar()
		ids = append(ids, id)
		typeVars = append(typeVars, TVar{ID: id})
	}
	bodyType := buildType(typeVars)
	env.set(name, bodyType)
	if varCount > 0 {
		env.setScheme(name, TypeScheme{TypeVars: ids, Body: bodyType})
	}
}

// optionOf is the type of an Option holding t.
func optionOf(t Type) Type { return TGeneric{Name: "Option", Args: []Type{t}} }

func isDict(t Type) bool {
	d, ok := t.(TGeneric)
	return ok && d.Name == "Dict" && len(d.Args) == 2
}

func dictOf(key, value Type) Type { return TGeneric{Name: "Dict", Args: []Type{key, value}} }

// withLastArrowEffect adds e to the arrow that produces a curried
// function's final result: the one a full application consumes last.
func withLastArrowEffect(t Type, e Effect) Type {
	fn, ok := t.(TFn)
	if !ok {
		return t
	}
	if _, more := fn.Result.(TFn); more {
		fn.Result = withLastArrowEffect(fn.Result, e)
	} else {
		fn.Effects = append(append([]Effect{}, fn.Effects...), e)
	}
	return fn
}

// BuiltinTypes returns the type of every builtin, so documentation shows
// exactly what the checker enforces.
func BuiltinTypes() map[string]Type {
	env := newTypeEnv(nil)
	registerBuiltins(env)
	types := make(map[string]Type, len(env.bindings))
	for name, t := range env.bindings {
		types[name] = t
		if scheme, ok := env.schemes[name]; ok && len(scheme.TypeVars) > 0 {
			types[name] = scheme.Body
		}
	}
	return types
}

func registerBuiltins(env *typeEnv) {
	// Arithmetic
	env.set("add", NewTFn(TInt, NewTFn(TInt, TInt)))
	env.set("sub", NewTFn(TInt, NewTFn(TInt, TInt)))
	env.set("mul", NewTFn(TInt, NewTFn(TInt, TInt)))
	env.set("div", NewTFn(TInt, NewTFn(TInt, TInt)))
	env.set("mod", NewTFn(TInt, NewTFn(TInt, TInt)))
	// Comparison
	// Polymorphic like eq; orderedBuiltins adds the "has an ordering" check.
	for _, name := range []string{"lt", "gt", "lte", "gte"} {
		registerPolyBuiltin(env, name, 1, func(v []Type) Type { return NewTFn(v[0], NewTFn(v[0], TBool)) })
	}
	// Logic
	env.set("not", NewTFn(TBool, TBool))
	env.set("negate", NewTFn(TInt, TInt))
	env.set("and", NewTFn(TBool, NewTFn(TBool, TBool)))
	env.set("or", NewTFn(TBool, NewTFn(TBool, TBool)))
	// Strings
	env.set("str.cat", NewTFn(TStr, NewTFn(TStr, TStr)))
	env.set("print", NewTFn(TStr, TUnit, ENamed{"io"}))
	// concat is polymorphic: Str -> Str -> Str or [a] -> [a] -> [a]

	// More string operations
	env.set("split", NewTFn(TStr, NewTFn(TStr, TList{Element: TStr})))
	env.set("join", NewTFn(TList{Element: TStr}, NewTFn(TStr, TStr)))
	env.set("trim", NewTFn(TStr, TStr))
	env.set("str.split", NewTFn(TStr, NewTFn(TStr, TList{Element: TStr})))
	env.set("str.join", NewTFn(TList{Element: TStr}, NewTFn(TStr, TStr)))
	env.set("str.trim", NewTFn(TStr, TStr))

	// Runtime dispatch helpers (desugared from for-expressions)
	// share the signatures of map/filter/fold; see the loop after flat-map.

	// Range
	env.set("range", NewTFn(TInt, NewTFn(TInt, TList{Element: TInt})))

	// Tuple operations
	env.set("tuple.get", NewTFn(TAny, NewTFn(TInt, TAny)))

	// Polymorphic overrides
	registerPolyBuiltin(env, "concat", 1, func(v []Type) Type { return NewTFn(v[0], NewTFn(v[0], v[0])) })
	registerPolyBuiltin(env, "eq", 1, func(v []Type) Type { return NewTFn(v[0], NewTFn(v[0], TBool)) })
	registerPolyBuiltin(env, "neq", 1, func(v []Type) Type { return NewTFn(v[0], NewTFn(v[0], TBool)) })
	registerPolyBuiltin(env, "show", 1, func(v []Type) Type { return NewTFn(v[0], TStr) })
	registerPolyBuiltin(env, "len", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, TInt) })
	registerPolyBuiltin(env, "head", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, v[0]) })
	registerPolyBuiltin(env, "tail", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, TList{Element: v[0]}) })
	registerPolyBuiltin(env, "cons", 1, func(v []Type) Type { return NewTFn(v[0], NewTFn(TList{Element: v[0]}, TList{Element: v[0]})) })
	registerPolyBuiltin(env, "cat", 1, func(v []Type) Type {
		return NewTFn(TList{Element: v[0]}, NewTFn(TList{Element: v[0]}, TList{Element: v[0]}))
	})
	registerPolyBuiltin(env, "rev", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, TList{Element: v[0]}) })
	registerPolyBuiltin(env, "get", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, NewTFn(TInt, v[0])) })
	// map/filter/fold/flat-map are effect-polymorphic: a shared effect
	// variable links the callback's effect row to the result, so the
	// callback's effect propagates to the caller (and an effectful lambda
	// is accepted where a pure one would be too).
	// Iterators and channel receivers are typed Any, so they are accepted
	// wherever a list is.
	mapType := func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		cb := TFn{Param: v[0], Result: v[1], Effects: []Effect{e}}
		return NewTFn(TList{Element: v[0]}, TFn{Param: cb, Result: TList{Element: v[1]}, Effects: []Effect{e}})
	}
	filterType := func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		cb := TFn{Param: v[0], Result: TBool, Effects: []Effect{e}}
		return NewTFn(TList{Element: v[0]}, TFn{Param: cb, Result: TList{Element: v[0]}, Effects: []Effect{e}})
	}
	foldType := func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		reducer := NewTFn(v[1], TFn{Param: v[0], Result: v[1], Effects: []Effect{e}})
		return NewTFn(TList{Element: v[0]}, NewTFn(v[1], TFn{Param: reducer, Result: v[1], Effects: []Effect{e}}))
	}
	flatMapType := func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		cb := TFn{Param: v[0], Result: TList{Element: v[1]}, Effects: []Effect{e}}
		return NewTFn(TList{Element: v[0]}, TFn{Param: cb, Result: TList{Element: v[1]}, Effects: []Effect{e}})
	}
	registerPolyBuiltin(env, "map", 2, mapType)
	registerPolyBuiltin(env, "filter", 1, filterType)
	registerPolyBuiltin(env, "fold", 2, foldType)
	registerPolyBuiltin(env, "flat-map", 2, flatMapType)
	registerPolyBuiltin(env, "__for_each", 2, mapType)
	registerPolyBuiltin(env, "__for_filter", 1, filterType)
	registerPolyBuiltin(env, "__for_fold", 2, foldType)
	registerPolyBuiltin(env, "zip", 2, func(v []Type) Type {
		return NewTFn(TList{Element: v[0]}, NewTFn(TList{Element: v[1]}, TList{Element: TTuple{Elements: []Type{v[0], v[1]}}}))
	})
	registerPolyBuiltin(env, "fst", 2, func(v []Type) Type { return NewTFn(TTuple{Elements: []Type{v[0], v[1]}}, v[0]) })
	registerPolyBuiltin(env, "snd", 2, func(v []Type) Type { return NewTFn(TTuple{Elements: []Type{v[0], v[1]}}, v[1]) })
	registerPolyBuiltin(env, "raise", 2, func(v []Type) Type { return NewTFn(v[0], v[1], EExn{Raised: v[0]}) })

	// Assertions: a failure stops the program and cannot be handled, so they
	// carry no effect.
	env.set("assert", NewTFn(TBool, TUnit))
	registerPolyBuiltin(env, "assert-eq", 1, func(v []Type) Type { return NewTFn(v[0], NewTFn(v[0], TUnit)) })

	// Async / concurrency
	env.set("async", TAny)
	// spawn/task-group/shield run a thunk, so its effects are theirs too.
	// Futures stay Any: a select-wait arm list mixes futures, receivers and
	// Int timeouts, which one element type cannot describe. A closed channel
	// or failed task raises, but that is part of what <async> means: recv-opt
	// is the variant that cannot fail.
	thunk := func(result Type, e Effect) Type { return TFn{Param: TUnit, Result: result, Effects: []Effect{e}} }
	// Used as a value, spawn is typed by spawnAsValue.
	registerPolyBuiltin(env, "spawn", 1, func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		return NewTFn(thunk(v[0], e), TAny, ENamed{"async"}, e)
	})
	env.set("await", NewTFn(TAny, TAny, ENamed{"async"}))
	for _, name := range []string{"task-group", "shield"} {
		registerPolyBuiltin(env, name, 1, func(v []Type) Type {
			e := EVar{ID: FreshVar()}
			return NewTFn(thunk(v[0], e), v[0], ENamed{"async"}, e)
		})
	}
	env.set("task-yield", NewTFn(TUnit, TUnit, ENamed{"async"}))
	env.set("sleep", NewTFn(TInt, TUnit, ENamed{"async"}))
	env.set("is-cancelled", NewTFn(TUnit, TBool, ENamed{"async"}))
	env.set("check-cancel", NewTFn(TUnit, TUnit, ENamed{"async"}))

	// Channels
	env.set("channel", NewTFn(TInt, TTuple{Elements: []Type{TAny, TAny}}, ENamed{"async"}))
	env.set("send", NewTFn(TAny, NewTFn(TAny, TUnit, ENamed{"async"})))
	env.set("recv", NewTFn(TAny, TAny, ENamed{"async"}))
	env.set("try-recv", NewTFn(TAny, optionOf(TAny), ENamed{"async"}))
	env.set("recv-opt", NewTFn(TAny, optionOf(TAny), ENamed{"async"}))
	env.set("iter-recv", NewTFn(TAny, TAny, ENamed{"async"}))
	registerPolyBuiltin(env, "select-wait", 1, func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		arm := TTuple{Elements: []Type{TAny, TFn{Param: TAny, Result: v[0], Effects: []Effect{e}}}}
		return NewTFn(TList{Element: arm}, v[0], ENamed{"async"}, e)
	})
	env.set("close-sender", NewTFn(TAny, TUnit, ENamed{"async"}))
	env.set("close-receiver", NewTFn(TAny, TUnit, ENamed{"async"}))

	// Shared state: Ref. No effect is recorded for touching a cell;
	// callbacks still contribute theirs.
	refOf := func(t Type) Type { return TGeneric{Name: "Ref", Args: []Type{t}} }
	registerPolyBuiltin(env, "ref-new", 1, func(v []Type) Type { return NewTFn(v[0], refOf(v[0])) })
	registerPolyBuiltin(env, "ref-read", 1, func(v []Type) Type { return NewTFn(refOf(v[0]), v[0]) })
	registerPolyBuiltin(env, "ref-write", 1, func(v []Type) Type { return NewTFn(refOf(v[0]), NewTFn(v[0], TUnit)) })
	registerPolyBuiltin(env, "ref-swap", 1, func(v []Type) Type {
		return NewTFn(refOf(v[0]), NewTFn(v[0], v[0]))
	})
	registerPolyBuiltin(env, "ref-cas", 1, func(v []Type) Type {
		return NewTFn(refOf(v[0]), NewTFn(v[0], NewTFn(v[0], TTuple{Elements: []Type{TBool, v[0]}})))
	})
	registerPolyBuiltin(env, "ref-modify", 1, func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		return NewTFn(refOf(v[0]), NewTFn(TFn{Param: v[0], Result: v[0], Effects: []Effect{e}}, v[0], e))
	})
	registerPolyBuiltin(env, "ref-close", 1, func(v []Type) Type { return NewTFn(refOf(v[0]), TUnit) })

	// Filesystem (std.fs). Anything that raises when the operating system
	// refuses carries <io, exn>; fs.exists only answers, so <io>.
	env.set("fs.read", NewTFn(TStr, TStr, ENamed{"io"}, ENamed{"exn"}))
	env.set("fs.write", NewTFn(TStr, NewTFn(TStr, TUnit, ENamed{"io"}, ENamed{"exn"})))
	env.set("fs.exists", NewTFn(TStr, TBool, ENamed{"io"}))
	env.set("fs.ls", NewTFn(TStr, TList{Element: TStr}, ENamed{"io"}, ENamed{"exn"}))
	env.set("fs.mkdir", NewTFn(TStr, TUnit, ENamed{"io"}, ENamed{"exn"}))
	env.set("fs.append", NewTFn(TStr, NewTFn(TStr, TUnit, ENamed{"io"}, ENamed{"exn"})))
	env.set("fs.mv", NewTFn(TStr, NewTFn(TStr, TUnit, ENamed{"io"}, ENamed{"exn"})))
	env.set("fs.cp", NewTFn(TStr, NewTFn(TStr, TUnit, ENamed{"io"}, ENamed{"exn"})))
	env.set("fs.stat", NewTFn(TStr, NewTRecord([]RecordField{{Name: "dir", Type: TBool}, {Name: "link", Type: TBool}, {Name: "modified", Type: TInt}, {Name: "size", Type: TInt}}), ENamed{"io"}, ENamed{"exn"}))
	env.set("fs.walk", NewTFn(TStr, TList{Element: TStr}, ENamed{"io"}, ENamed{"exn"}))
	env.set("fs.rm", NewTFn(TStr, TUnit, ENamed{"io"}, ENamed{"exn"}))

	// JSON (std.json)
	env.set("json.enc", NewTFn(TAny, TStr))
	// Decoding can fail on malformed input — <exn>, but no I/O.
	env.set("json.dec", NewTFn(TStr, TAny, ENamed{"exn"}))
	env.set("json.get", NewTFn(TAny, NewTFn(TStr, optionOf(TAny))))
	env.set("json.set", NewTFn(TAny, NewTFn(TStr, NewTFn(TAny, TAny))))
	env.set("json.keys", NewTFn(TAny, TList{Element: TStr}))
	env.set("json.del", NewTFn(TAny, NewTFn(TStr, TAny)))
	env.set("json.type", NewTFn(TAny, TStr))
	env.set("json.pretty", NewTFn(TAny, TStr))
	env.set("json.merge", NewTFn(TAny, NewTFn(TAny, TAny)))
	// json.as fails on a shape mismatch (<exn>); json.or falls back to
	// defaults and never fails (pure).
	registerPolyBuiltin(env, "json.as", 1, func(v []Type) Type { return NewTFn(TAny, NewTFn(v[0], v[0], ENamed{"exn"})) })
	registerPolyBuiltin(env, "json.or", 1, func(v []Type) Type { return NewTFn(TAny, NewTFn(v[0], v[0])) })

	// Built-in Option constructors: Some/None are constructible without
	// declaring an Option type (they're what try-recv, str.int, json.get
	// etc. return). A user-declared Option shadows these.
	registerPolyBuiltin(env, "Some", 1, func(v []Type) Type {
		return NewTFn(v[0], TGeneric{Name: "Option", Args: []Type{v[0]}})
	})
	registerPolyBuiltin(env, "None", 1, func(v []Type) Type {
		return TGeneric{Name: "Option", Args: []Type{v[0]}}
	})

	// Result is built in for programs to use; the library reports failure
	// with raise and Option.
	resultOf := func(v []Type) Type { return TGeneric{Name: "Result", Args: v} }
	registerPolyBuiltin(env, "Ok", 2, func(v []Type) Type { return NewTFn(v[0], resultOf(v)) })
	registerPolyBuiltin(env, "Err", 2, func(v []Type) Type { return NewTFn(v[1], resultOf(v)) })

	// Ordering, what cmp returns, is built in the same way.
	for _, name := range []string{"Lt", "Eq_", "Gt"} {
		env.set(name, TGeneric{Name: "Ordering"})
	}

	// Environment (std.env)
	tStrPairs := TList{Element: TTuple{Elements: []Type{TStr, TStr}}}
	env.set("env.get", NewTFn(TStr, optionOf(TStr), ENamed{"io"}))
	env.set("env.set", NewTFn(TStr, NewTFn(TStr, TUnit, ENamed{"io"}, ENamed{"exn"})))
	env.set("env.has", NewTFn(TStr, TBool, ENamed{"io"}))
	env.set("env.all", NewTFn(TUnit, tStrPairs, ENamed{"io"}))

	// Process execution (std.proc) — spawning can fail, so <io, exn>.
	tProcResult := NewTRecord([]RecordField{{Name: "code", Type: TInt}, {Name: "stderr", Type: TStr}, {Name: "stdout", Type: TStr}})
	env.set("proc.run", NewTFn(TStr, NewTFn(TList{Element: TStr}, tProcResult, ENamed{"io"}, ENamed{"exn"})))
	env.set("proc.sh", NewTFn(TStr, TStr, ENamed{"io"}, ENamed{"exn"}))
	// proc.exit never returns, so like raise it fits any expected type.
	registerPolyBuiltin(env, "proc.exit", 1, func(v []Type) Type { return NewTFn(TInt, v[0], ENamed{"io"}) })

	// HTTP (std.http) — network calls can fail, so <io, exn>.
	tHttpResponse := NewTRecord([]RecordField{{Name: "body", Type: TStr}, {Name: "headers", Type: tStrPairs}, {Name: "status", Type: TInt}})
	env.set("http.set-timeout", NewTFn(TInt, TUnit, ENamed{"io"}))
	// The fields of the request are checked by checkBuiltinOperands.
	env.set("http.req", NewTFn(TAny, tHttpResponse, ENamed{"io"}, ENamed{"exn"}))
	env.set("http.get", NewTFn(TStr, tHttpResponse, ENamed{"io"}, ENamed{"exn"}))
	env.set("http.post", NewTFn(TStr, NewTFn(TStr, tHttpResponse, ENamed{"io"}, ENamed{"exn"})))
	env.set("http.put", NewTFn(TStr, NewTFn(TStr, tHttpResponse, ENamed{"io"}, ENamed{"exn"})))
	env.set("http.del", NewTFn(TStr, tHttpResponse, ENamed{"io"}, ENamed{"exn"}))

	// Regex (std.rx)
	env.set("rx.ok", NewTFn(TStr, NewTFn(TStr, TBool)))
	env.set("rx.find", NewTFn(TStr, NewTFn(TStr, TList{Element: TStr})))
	env.set("rx.replace", NewTFn(TStr, NewTFn(TStr, NewTFn(TStr, TStr))))
	env.set("rx.split", NewTFn(TStr, NewTFn(TStr, TList{Element: TStr})))
	env.set("rx.groups", NewTFn(TStr, NewTFn(TStr, TList{Element: TStr})))
	env.set("rx.groups-all", NewTFn(TStr, NewTFn(TStr, TList{Element: TList{Element: TStr}})))

	// Math (std.math). Int stands for "a number": Int and Rat unify, and
	// numericResult gives abs/min/max a Rat result when an argument is Rat.
	env.set("math.abs", NewTFn(TInt, TInt))
	env.set("math.min", NewTFn(TInt, NewTFn(TInt, TInt)))
	env.set("math.max", NewTFn(TInt, NewTFn(TInt, TInt)))
	env.set("math.floor", NewTFn(TRat, TInt))
	env.set("math.ceil", NewTFn(TRat, TInt))
	env.set("math.sqrt", NewTFn(TRat, TRat))
	env.set("math.round", NewTFn(TRat, TInt))
	env.set("math.pow", NewTFn(TInt, NewTFn(TInt, TInt)))
	env.set("str.fixed", NewTFn(TRat, NewTFn(TInt, TStr)))
	env.set("rand.int", NewTFn(TInt, NewTFn(TInt, TInt, ENamed{"io"})))

	// Encodings (std.hash, std.str) and paths (std.path)
	for _, name := range []string{"hash.sha256", "str.b64", "str.url-enc", "path.base", "path.dir", "path.ext"} {
		env.set(name, NewTFn(TStr, TStr))
	}
	env.set("str.unb64", NewTFn(TStr, TStr, ENamed{"exn"}))
	env.set("str.url-dec", NewTFn(TStr, TStr, ENamed{"exn"}))
	env.set("path.join", NewTFn(TStr, NewTFn(TStr, TStr)))
	env.set("eprint", NewTFn(TStr, TUnit, ENamed{"io"}))

	// Streaming I/O — opening the stream can fail, so <io, exn>; stdin is
	// always available so <io>.
	env.set("fs.stream-lines", NewTFn(TStr, TAny, ENamed{"io"}, ENamed{"exn"}))
	env.set("http.stream-lines", NewTFn(TStr, TAny, ENamed{"io"}, ENamed{"exn"}))
	env.set("proc.stream", NewTFn(TStr, TAny, ENamed{"io"}, ENamed{"exn"}))
	env.set("io.stdin-lines", NewTFn(TUnit, TAny, ENamed{"io"}))

	// String operations
	env.set("str.get", NewTFn(TStr, NewTFn(TInt, TStr)))
	env.set("str.slc", NewTFn(TStr, NewTFn(TInt, NewTFn(TInt, TStr))))
	env.set("str.has", NewTFn(TStr, NewTFn(TStr, TBool)))
	env.set("str.idx", NewTFn(TStr, NewTFn(TStr, TInt)))
	env.set("str.ridx", NewTFn(TStr, NewTFn(TStr, TInt)))
	env.set("str.pfx", NewTFn(TStr, NewTFn(TStr, TBool)))
	env.set("str.sfx", NewTFn(TStr, NewTFn(TStr, TBool)))
	env.set("str.up", NewTFn(TStr, TStr))
	env.set("str.lo", NewTFn(TStr, TStr))
	env.set("str.rep", NewTFn(TStr, NewTFn(TStr, NewTFn(TStr, TStr))))
	env.set("str.rep1", NewTFn(TStr, NewTFn(TStr, NewTFn(TStr, TStr))))
	env.set("str.pad", NewTFn(TStr, NewTFn(TInt, NewTFn(TStr, TStr))))
	env.set("str.lpad", NewTFn(TStr, NewTFn(TInt, NewTFn(TStr, TStr))))
	env.set("str.rev", NewTFn(TStr, TStr))
	env.set("str.lines", NewTFn(TStr, TList{Element: TStr}))
	env.set("str.words", NewTFn(TStr, TList{Element: TStr}))
	env.set("str.chars", NewTFn(TStr, TList{Element: TStr}))
	env.set("str.int", NewTFn(TStr, optionOf(TInt)))
	env.set("str.rat", NewTFn(TStr, optionOf(TRat)))
	env.set("str.len", NewTFn(TStr, TInt))
	env.set("str.chr", NewTFn(TInt, TStr))
	env.set("str.ord", NewTFn(TStr, TInt))

	// HTTP Server (std.srv). Registering a handler is pure whatever the
	// handler does: it runs under srv.start, and a raise becomes a 500.
	env.set("srv.new", NewTFn(TUnit, TAny))
	env.set("srv.get", NewTFn(TAny, NewTFn(TStr, NewTFn(TAny, TAny))))
	env.set("srv.post", NewTFn(TAny, NewTFn(TStr, NewTFn(TAny, TAny))))
	env.set("srv.put", NewTFn(TAny, NewTFn(TStr, NewTFn(TAny, TAny))))
	env.set("srv.del", NewTFn(TAny, NewTFn(TStr, NewTFn(TAny, TAny))))
	env.set("srv.start", NewTFn(TAny, NewTFn(TInt, TAny, ENamed{"io"}, ENamed{"exn"})))
	env.set("srv.stop", NewTFn(TAny, TUnit, ENamed{"io"}))
	env.set("srv.res", NewTFn(TInt, NewTFn(TStr, TAny)))
	env.set("srv.json", NewTFn(TInt, NewTFn(TAny, TAny)))
	env.set("srv.hdr", NewTFn(TAny, NewTFn(TStr, NewTFn(TStr, TAny))))
	env.set("srv.mw", NewTFn(TAny, NewTFn(TAny, TAny)))

	// DateTime (std.dt) — reading the clock is I/O; the rest are pure
	// transformations.
	tDateTime := NewTRecord([]RecordField{
		{Name: "day", Type: TInt}, {Name: "hour", Type: TInt}, {Name: "min", Type: TInt}, {Name: "month", Type: TInt},
		{Name: "sec", Type: TInt}, {Name: "tz", Type: TStr}, {Name: "year", Type: TInt},
	})
	env.set("dt.now", NewTFn(TUnit, tDateTime, ENamed{"io"}))
	env.set("dt.unix", NewTFn(TUnit, TInt, ENamed{"io"}))
	env.set("dt.unix-ms", NewTFn(TUnit, TInt, ENamed{"io"}))
	env.set("dt.from", NewTFn(TInt, tDateTime))
	env.set("dt.to", NewTFn(TAny, TInt))
	env.set("dt.parse", NewTFn(TStr, NewTFn(TStr, tDateTime, ENamed{"exn"})))
	env.set("dt.fmt", NewTFn(TAny, NewTFn(TStr, TStr)))
	env.set("dt.add", NewTFn(TAny, NewTFn(TInt, tDateTime)))
	env.set("dt.sub", NewTFn(TAny, NewTFn(TAny, TInt)))
	env.set("dt.tz", NewTFn(TAny, NewTFn(TStr, tDateTime, ENamed{"exn"})))
	env.set("dt.iso", NewTFn(TAny, TStr))
	env.set("dt.ms", NewTFn(TInt, TInt))
	env.set("dt.sec", NewTFn(TInt, TInt))
	env.set("dt.min", NewTFn(TInt, TInt))
	env.set("dt.hr", NewTFn(TInt, TInt))
	env.set("dt.day", NewTFn(TInt, TInt))

	// CSV (std.csv)
	tStrList := TList{Element: TStr}
	tCsvData := TList{Element: tStrList}
	env.set("csv.dec", NewTFn(TStr, tCsvData, ENamed{"exn"}))
	env.set("csv.enc", NewTFn(tCsvData, TStr))
	env.set("csv.decf", NewTFn(TStr, tCsvData, ENamed{"io"}, ENamed{"exn"}))
	env.set("csv.encf", NewTFn(TStr, NewTFn(tCsvData, TUnit, ENamed{"io"}, ENamed{"exn"})))
	env.set("csv.hdr", NewTFn(tCsvData, tStrList))
	env.set("csv.rows", NewTFn(tCsvData, tCsvData))
	env.set("csv.maps", NewTFn(tCsvData, TList{Element: TAny}))
	env.set("csv.opts", NewTFn(TAny, NewTFn(TStr, tCsvData, ENamed{"exn"})))

	// Logging (std.log)
	env.set("log.trace", NewTFn(TStr, TUnit, ENamed{"io"}))
	env.set("log.debug", NewTFn(TStr, TUnit, ENamed{"io"}))
	env.set("log.info", NewTFn(TStr, TUnit, ENamed{"io"}))
	env.set("log.warn", NewTFn(TStr, TUnit, ENamed{"io"}))
	env.set("log.error", NewTFn(TStr, TUnit, ENamed{"io"}))
	env.set("log.level", NewTFn(TStr, TUnit, ENamed{"io"}))
	env.set("log.ctx", NewTFn(TStr, NewTFn(TStr, TUnit, ENamed{"io"})))
	env.set("log.json", NewTFn(TBool, TUnit, ENamed{"io"}))

	// CLI (std.cli)
	env.set("cli.args", NewTFn(TUnit, TList{Element: TStr}, ENamed{"io"}))
	env.set("cli.parse", NewTFn(TAny, TAny, ENamed{"io"}))
	env.set("cli.opt", NewTFn(TStr, NewTFn(TStr, NewTFn(TStr, TAny))))
	env.set("cli.switch", NewTFn(TStr, NewTFn(TStr, NewTFn(TStr, TAny))))
	env.set("cli.req", NewTFn(TAny, TAny))
	env.set("cli.def", NewTFn(TAny, NewTFn(TStr, TAny)))
	env.set("cli.get", NewTFn(TAny, NewTFn(TStr, optionOf(TStr))))
	env.set("cli.flag", NewTFn(TAny, NewTFn(TStr, TBool)))
	env.set("cli.pos", NewTFn(TAny, NewTFn(TInt, optionOf(TStr))))

	// Iterator combinators. An iterator's own type is Any (channel receivers
	// are iterators too), but callbacks are typed so their effects reach the
	// caller. A lazy combinator runs its callback only when the iterator is
	// pulled; its effects are charged to the call that builds the iterator.
	iterCb := func(name string, vars int, build func(v []Type, cb func(result Type, params ...Type) Type) Type) {
		registerPolyBuiltin(env, name, vars, func(v []Type) Type {
			e := EVar{ID: FreshVar()}
			cb := func(result Type, params ...Type) Type {
				t := Type(TFn{Param: params[len(params)-1], Result: result, Effects: []Effect{e}})
				for i := len(params) - 2; i >= 0; i-- {
					t = NewTFn(params[i], t)
				}
				return t
			}
			return withLastArrowEffect(build(v, cb), e)
		})
	}
	type mkCb = func(result Type, params ...Type) Type
	for _, name := range []string{"iter.filter", "iter.take-while", "iter.drop-while"} {
		iterCb(name, 0, func(_ []Type, cb mkCb) Type { return NewTFn(TAny, NewTFn(cb(TBool, TAny), TAny)) })
	}
	for _, name := range []string{"iter.any", "iter.all"} {
		iterCb(name, 0, func(_ []Type, cb mkCb) Type { return NewTFn(TAny, NewTFn(cb(TBool, TAny), TBool)) })
	}
	for _, name := range []string{"iter.map", "iter.flatmap"} {
		iterCb(name, 1, func(v []Type, cb mkCb) Type { return NewTFn(TAny, NewTFn(cb(v[0], TAny), TAny)) })
	}
	iterCb("iter.find", 0, func(_ []Type, cb mkCb) Type { return NewTFn(TAny, NewTFn(cb(TBool, TAny), optionOf(TAny))) })
	iterCb("iter.each", 1, func(v []Type, cb mkCb) Type { return NewTFn(TAny, NewTFn(cb(v[0], TAny), TUnit)) })
	iterCb("iter.fold", 1, func(v []Type, cb mkCb) Type { return NewTFn(TAny, NewTFn(v[0], NewTFn(cb(v[0], v[0], TAny), v[0]))) })
	iterCb("iter.scan", 1, func(v []Type, cb mkCb) Type { return NewTFn(TAny, NewTFn(v[0], NewTFn(cb(v[0], v[0], TAny), TAny))) })
	iterCb("iter.unfold", 2, func(v []Type, cb mkCb) Type {
		return NewTFn(v[0], NewTFn(cb(optionOf(TTuple{Elements: []Type{v[1], v[0]}}), v[0]), TAny))
	})
	iterCb("iter.generate", 1, func(v []Type, cb mkCb) Type { return NewTFn(cb(optionOf(v[0]), TUnit), TAny) })
	registerPolyBuiltin(env, "iter.of", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, TAny) })
	registerPolyBuiltin(env, "iter-of", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, TAny) })
	env.set("iter.range", NewTFn(TInt, NewTFn(TInt, TAny)))
	env.set("iter-range", NewTFn(TInt, NewTFn(TInt, TAny)))
	env.set("iter.collect", NewTFn(TAny, TList{Element: TAny}))
	env.set("collect", NewTFn(TAny, TList{Element: TAny}))
	env.set("iter.take", NewTFn(TAny, NewTFn(TInt, TAny)))
	env.set("iter.drop", NewTFn(TAny, NewTFn(TInt, TAny)))
	env.set("iter.count", NewTFn(TAny, TInt))
	env.set("iter.sum", NewTFn(TAny, TAny)) // Int or Rat, by element
	env.set("iter.drain", NewTFn(TAny, TUnit))
	env.set("drain", NewTFn(TAny, TUnit))
	env.set("iter.enumerate", NewTFn(TAny, TAny))
	env.set("iter.chain", NewTFn(TAny, NewTFn(TAny, TAny)))
	env.set("iter.zip", NewTFn(TAny, NewTFn(TAny, TAny)))
	env.set("iter.first", NewTFn(TAny, optionOf(TAny)))
	env.set("iter.last", NewTFn(TAny, optionOf(TAny)))
	env.set("iter.join", NewTFn(TAny, NewTFn(TStr, TStr)))
	env.set("iter.repeat", NewTFn(TAny, TAny))
	env.set("iter.once", NewTFn(TAny, TAny))
	env.set("iter.empty", NewTFn(TUnit, TAny))
	env.set("iter.dedup", NewTFn(TAny, TAny))
	env.set("iter.chunk", NewTFn(TAny, NewTFn(TInt, TAny)))
	env.set("iter.window", NewTFn(TAny, NewTFn(TInt, TAny)))
	env.set("iter.intersperse", NewTFn(TAny, NewTFn(TAny, TAny)))
	env.set("iter.cycle", NewTFn(TAny, TAny))
	env.set("iter.nth", NewTFn(TAny, NewTFn(TInt, optionOf(TAny))))
	env.set("iter.min", NewTFn(TAny, optionOf(TAny)))
	env.set("iter.max", NewTFn(TAny, optionOf(TAny)))
	// Low-level iterator protocol; pulling past the end raises.
	env.set("iter-new", NewTFn(TAny, NewTFn(TAny, TAny)))
	env.set("iter-next", NewTFn(TAny, TAny, ENamed{"exn"}))
	env.set("next", NewTFn(TAny, TAny, ENamed{"exn"}))
	env.set("iter-close", NewTFn(TAny, TUnit))

	// Collections (std.col)
	registerPolyBuiltin(env, "col.sort", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, TList{Element: v[0]}) })
	// The comparator returns a number or an Ordering: see checkBuiltinOperands.
	registerPolyBuiltin(env, "col.sortby", 2, func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		return NewTFn(TList{Element: v[0]}, NewTFn(NewTFn(v[0], NewTFn(v[0], v[1], e)), TList{Element: v[0]}, e))
	})
	registerPolyBuiltin(env, "col.uniq", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, TList{Element: v[0]}) })
	registerPolyBuiltin(env, "col.unzip", 2, func(v []Type) Type {
		return NewTFn(TList{Element: TTuple{Elements: []Type{v[0], v[1]}}}, TTuple{Elements: []Type{TList{Element: v[0]}, TList{Element: v[1]}}})
	})
	registerPolyBuiltin(env, "col.flat", 1, func(v []Type) Type { return NewTFn(TList{Element: TList{Element: v[0]}}, TList{Element: v[0]}) })
	registerPolyBuiltin(env, "col.take", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, NewTFn(TInt, TList{Element: v[0]})) })
	registerPolyBuiltin(env, "col.drop", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, NewTFn(TInt, TList{Element: v[0]})) })
	registerPolyBuiltin(env, "col.nth", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, NewTFn(TInt, optionOf(v[0]))) })
	for name, result := range map[string]func(elem Type) Type{
		"col.find":  optionOf,
		"col.any":   func(Type) Type { return TBool },
		"col.all":   func(Type) Type { return TBool },
		"col.count": func(Type) Type { return TInt },
	} {
		registerPolyBuiltin(env, name, 1, func(v []Type) Type {
			e := EVar{ID: FreshVar()}
			return NewTFn(TList{Element: v[0]}, NewTFn(NewTFn(v[0], TBool, e), result(v[0]), e))
		})
	}
	registerPolyBuiltin(env, "col.enum", 1, func(v []Type) Type {
		return NewTFn(TList{Element: v[0]}, TList{Element: TTuple{Elements: []Type{TInt, v[0]}}})
	})
	registerPolyBuiltin(env, "col.chunk", 1, func(v []Type) Type {
		return NewTFn(TList{Element: v[0]}, NewTFn(TInt, TList{Element: TList{Element: v[0]}}))
	})
	registerPolyBuiltin(env, "col.win", 1, func(v []Type) Type {
		return NewTFn(TList{Element: v[0]}, NewTFn(TInt, TList{Element: TList{Element: v[0]}}))
	})
	registerPolyBuiltin(env, "col.intersperse", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, NewTFn(v[0], TList{Element: v[0]})) })
	registerPolyBuiltin(env, "col.rep", 1, func(v []Type) Type { return NewTFn(v[0], NewTFn(TInt, TList{Element: v[0]})) })
	// Numeric elements only; see numericListBuiltins.
	registerPolyBuiltin(env, "col.sum", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, v[0]) })
	registerPolyBuiltin(env, "col.prod", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, v[0]) })
	registerPolyBuiltin(env, "col.min", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, v[0]) })
	registerPolyBuiltin(env, "col.max", 1, func(v []Type) Type { return NewTFn(TList{Element: v[0]}, v[0]) })
	registerPolyBuiltin(env, "col.group", 2, func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		return NewTFn(TList{Element: v[0]}, NewTFn(NewTFn(v[0], v[1], e), TList{Element: TTuple{Elements: []Type{v[1], TList{Element: v[0]}}}}, e))
	})
	// The keys must be ordered; see checkBuiltinOperands.
	registerPolyBuiltin(env, "col.sort-by", 2, func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		return NewTFn(TList{Element: v[0]}, NewTFn(NewTFn(v[0], v[1], e), TList{Element: v[0]}, e))
	})
	registerPolyBuiltin(env, "with-timeout", 1, func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		return NewTFn(TInt, NewTFn(thunk(v[0], e), optionOf(v[0]), ENamed{"async"}, e))
	})
	registerPolyBuiltin(env, "par-map", 2, func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		return NewTFn(TList{Element: v[0]}, NewTFn(TInt, NewTFn(NewTFn(v[0], v[1], e), TList{Element: v[1]}, e, ENamed{"async"})))
	})
	registerDictBuiltins(env)
	registerPolyBuiltin(env, "col.scan", 2, func(v []Type) Type {
		e := EVar{ID: FreshVar()}
		return NewTFn(TList{Element: v[0]}, NewTFn(v[1], NewTFn(NewTFn(v[1], NewTFn(v[0], v[1], e)), TList{Element: v[1]}, e)))
	})
}

// registerDictBuiltins declares std.dict. Keys are Str or Int, which
// checkBuiltinOperands sees to.
func registerDictBuiltins(env *typeEnv) {
	reg := func(name string, vars int, build func(dict func(value Type) Type, k, v Type, more []Type, e Effect) Type) {
		registerPolyBuiltin(env, name, 2+vars, func(t []Type) Type {
			dict := func(value Type) Type { return dictOf(t[0], value) }
			return build(dict, t[0], t[1], t[2:], EVar{ID: FreshVar()})
		})
	}
	type dictType = func(value Type) Type
	pairs := func(k, v Type) Type { return TList{Element: TTuple{Elements: []Type{k, v}}} }
	reg("dict.new", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(TUnit, d(v)) })
	reg("dict.of", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(pairs(k, v), d(v)) })
	reg("dict.get", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), NewTFn(k, optionOf(v))) })
	reg("dict.get-or", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), NewTFn(k, NewTFn(v, v))) })
	reg("dict.has", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), NewTFn(k, TBool)) })
	reg("dict.set", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), NewTFn(k, NewTFn(v, d(v)))) })
	reg("dict.del", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), NewTFn(k, d(v))) })
	reg("dict.update", 0, func(d dictType, k, v Type, _ []Type, e Effect) Type {
		return NewTFn(d(v), NewTFn(k, NewTFn(v, NewTFn(NewTFn(v, v, e), d(v), e))))
	})
	reg("dict.len", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), TInt) })
	reg("dict.keys", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), TList{Element: k}) })
	reg("dict.vals", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), TList{Element: v}) })
	reg("dict.pairs", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), pairs(k, v)) })
	reg("dict.merge", 0, func(d dictType, k, v Type, _ []Type, _ Effect) Type { return NewTFn(d(v), NewTFn(d(v), d(v))) })
	reg("dict.map-vals", 1, func(d dictType, k, v Type, more []Type, e Effect) Type {
		return NewTFn(d(v), NewTFn(NewTFn(v, more[0], e), d(more[0]), e))
	})
	reg("dict.filter", 0, func(d dictType, k, v Type, _ []Type, e Effect) Type {
		return NewTFn(d(v), NewTFn(NewTFn(k, NewTFn(v, TBool, e)), d(v), e))
	})
	reg("col.count-by", 0, func(d dictType, k, v Type, _ []Type, e Effect) Type {
		return NewTFn(TList{Element: v}, NewTFn(NewTFn(v, k, e), d(TInt), e))
	})
}

// effectOpMap maps an operation name to the effect it performs — user
// `effect` declaration ops plus the builtin `raise`→`exn`. Consulted by
// inferExpr's perform/handle handling to accumulate and discharge effects.
type effectOpMap = map[string]string

// ── Effect aliases ──

type effectAliasEntry struct {
	params  []string
	effects []ast.EffectRef
}

func effectRefKey(ref ast.EffectRef) string {
	if len(ref.Args) > 0 {
		args := make([]string, len(ref.Args))
		for i, a := range ref.Args {
			args[i] = typeExprName(a)
		}
		return ref.Name + "<" + strings.Join(args, ", ") + ">"
	}
	return ref.Name
}

func substituteEffectRefs(effects []ast.EffectRef, params []string, args []ast.TypeExpr) []ast.EffectRef {
	subst := make(map[string]ast.TypeExpr, len(params))
	for i := 0; i < len(params) && i < len(args); i++ {
		subst[params[i]] = args[i]
	}
	result := make([]ast.EffectRef, len(effects))
	for i, ref := range effects {
		name := ref.Name
		if s, ok := subst[name].(ast.TypeName); ok {
			name = s.Name
		}
		var replace func(ast.TypeExpr) ast.TypeExpr
		replace = func(te ast.TypeExpr) ast.TypeExpr {
			if t, ok := te.(ast.TypeName); ok && subst[t.Name] != nil {
				return subst[t.Name]
			}
			return ast.MapType(te, replace, func(row []ast.EffectRef) []ast.EffectRef {
				return substituteEffectRefs(row, params, args)
			})
		}
		refArgs := make([]ast.TypeExpr, len(ref.Args))
		for j, a := range ref.Args {
			refArgs[j] = replace(a)
		}
		result[i] = ast.EffectRef{Name: name, Args: refArgs}
		if ref.Raises != nil {
			result[i].Raises = replace(ref.Raises)
		}
	}
	return result
}

func expandEffects(effects []ast.EffectRef, aliases map[string]*effectAliasEntry, errors *[]TypeError, loc token.Loc) []ast.EffectRef {
	resultKeys := make(map[string]bool)
	var result []ast.EffectRef
	seen := make(map[string]bool)
	var expand func(ref ast.EffectRef)
	expand = func(ref ast.EffectRef) {
		alias, ok := aliases[ref.Name]
		if ok && !seen[ref.Name] {
			// Arity check: number of args must match number of params
			if len(ref.Args) != len(alias.params) {
				if errors != nil {
					*errors = append(*errors, TypeError{
						Code:     "E502",
						Message:  fmt.Sprintf("effect alias '%s' expects %d type argument(s), got %d", ref.Name, len(alias.params), len(ref.Args)),
						Location: loc,
					})
				}
			}
			seen[ref.Name] = true
			substituted := substituteEffectRefs(alias.effects, alias.params, ref.Args)
			if dropLargeTypes(substituted) && errors != nil {
				*errors = append(*errors, TypeError{
					Code:     "E315",
					Message:  fmt.Sprintf("effect alias '%s' is too large with its type arguments written out", ref.Name),
					Location: loc,
				})
			}
			for _, eff := range substituted {
				expand(eff)
			}
			delete(seen, ref.Name)
		} else {
			key := effectRefKey(ref)
			if !resultKeys[key] {
				resultKeys[key] = true
				result = append(result, ref)
			} else if ref.Name == "exn" {
				// <exn[A], exn[B]> may raise either, which plain exn says.
				i := slices.IndexFunc(result, func(r ast.EffectRef) bool { return r.Name == "exn" })
				if result[i].Raises != nil && (ref.Raises == nil || typeExprName(ref.Raises) != typeExprName(result[i].Raises)) {
					result[i].Raises = nil
				}
			}
		}
	}
	for _, eff := range effects {
		expand(eff)
	}
	return result
}

func resolveEffectSubtraction(effects, subtracted []ast.EffectRef, errors *[]TypeError, loc token.Loc) []ast.EffectRef {
	if len(subtracted) == 0 {
		return effects
	}
	if len(effects) == 0 {
		for _, eff := range subtracted {
			*errors = append(*errors, TypeError{
				Code:     "E500",
				Message:  fmt.Sprintf("cannot subtract effect '%s' from empty row <>", effectRefKey(eff)),
				Location: loc,
			})
		}
		return nil
	}
	effectKeySet := make(map[string]bool)
	for _, eff := range effects {
		effectKeySet[effectRefKey(eff)] = true
	}
	for _, eff := range subtracted {
		if !effectKeySet[effectRefKey(eff)] {
			*errors = append(*errors, TypeError{
				Code:    "E501",
				Message: fmt.Sprintf("cannot subtract effect '%s' from row <%s> ('%s' is not present)", effectRefKey(eff), effectKeysString(effects), effectRefKey(eff)),
			})
		}
	}
	subtractKeySet := make(map[string]bool)
	for _, eff := range subtracted {
		subtractKeySet[effectRefKey(eff)] = true
	}
	var result []ast.EffectRef
	for _, eff := range effects {
		if !subtractKeySet[effectRefKey(eff)] {
			result = append(result, eff)
		}
	}
	return result
}

func effectKeysString(effects []ast.EffectRef) string {
	keys := make([]string, len(effects))
	for i, eff := range effects {
		keys[i] = effectRefKey(eff)
	}
	return strings.Join(keys, ", ")
}

// ── Interface/impl registries ──

type interfaceEntry struct {
	name       string
	typeParams []string
	supers     []string
	methods    []ast.MethodSig
}

// ── Entry point ──

// TypeCheck validates a program and returns any type errors.
func TypeCheck(program *ast.Program) []TypeError {
	return typeCheckImpl(program, nil, nil, nil)
}

// TypeCheckWithModules validates a program with cross-package module resolution.
func TypeCheckWithModules(program *ast.Program, resolver ModuleTypeResolver) []TypeError {
	return typeCheckImpl(program, resolver, nil, nil)
}

// TypeCheckWithResolvers validates a program with cross-package type and effect alias resolution.
func TypeCheckWithResolvers(program *ast.Program, typeResolver ModuleTypeResolver, aliasResolver ModuleEffectAliasResolver) []TypeError {
	return typeCheckImpl(program, typeResolver, aliasResolver, nil)
}

func typeCheckImpl(program *ast.Program, resolver ModuleTypeResolver, aliasResolver ModuleEffectAliasResolver, capture *inferCapture) []TypeError {
	errors := duplicateDefinitions(program)

	s := &checkerState{
		fnRefInfo:                 make(map[string]*fnRefInfo),
		varRefinements:            make(map[string]string),
		fnConstraints:             make(map[string]*fnConstraintInfo),
		fnParamTypeExps:           make(map[string][]ast.TypeExpr),
		rowSubst:                  make(map[int]*rowSubstEntry),
		effectRowSubst:            make(map[int]*effectRowSubstEntry),
		namedRowVars:              make(map[string]int),
		namedEffectVars:           make(map[string]int),
		slackEffects:              make(map[int]bool),
		typeSubst:                 make(map[int]Type),
		knownTypes:                make(map[string]bool),
		fnTypeParamVs:             make(map[string]map[string]Type),
		implRegistry:              make(map[string][]implEntry),
		moduleResolver:            resolver,
		moduleEffectAliasResolver: aliasResolver,
	}
	ResetVarCounter()

	env := newTypeEnv(nil)
	registry := make(map[string][]string) // type name → variant names
	s.variants = registry
	s.importedNames = map[string]bool{}
	s.partlyHandled = map[string]string{}
	opMap := make(effectOpMap) // op name → effect name
	// The builtin `raise` performs `exn`; seeding it here lets `handle`
	// arms named `raise` discharge exn and keeps perform/handle symmetric.
	opMap["raise"] = "exn"
	// Share opMap with the checker state so inferExpr can resolve perform
	// ops and handle discharges. Same map reference: first-pass population
	// of user effect ops below is visible here too.
	s.opMap = opMap
	effectAliases := make(map[string]*effectAliasEntry)
	s.effectAliases = effectAliases
	interfaces := make(map[string]*interfaceEntry)
	affineTypes := make(map[string]bool)
	cloneableTypes := make(map[string]bool)

	registerBuiltins(env)
	env.builtins = make(map[string]bool, len(env.bindings))
	s.operators = newTypeEnv(nil)
	for name, t := range env.bindings {
		env.bindings[name] = libraryRaises(t)
		if scheme, ok := env.schemes[name]; ok {
			scheme.Body = libraryRaises(scheme.Body)
			env.schemes[name] = scheme
		}
	}
	for name, t := range env.bindings {
		env.builtins[name] = true
		s.operators.bindings[name] = t
		if scheme, ok := env.schemes[name]; ok {
			s.operators.schemes[name] = scheme
		}
	}
	registry["Option"] = []string{"Some", "None"}
	registry["Result"] = []string{"Ok", "Err"}
	registry["Ordering"] = []string{"Lt", "Eq_", "Gt"}

	// Built-in interfaces
	// Built-in interface method signatures (used for method checking in impl blocks)
	selfType := ast.TypeName{Name: "Self"}
	tTypeName := ast.TypeName{Name: "T"}
	noEffects := []ast.EffectRef{}
	noLoc := token.Loc{}
	_ = noLoc
	builtinInterfaceDefs := []struct {
		name       string
		typeParams []string
		supers     []string
		methods    []ast.MethodSig
	}{
		{"Clone", nil, nil, []ast.MethodSig{{Name: "clone", Sig: ast.TypeSig{Params: []ast.TypeSigParam{{Name: "self", Type: selfType}}, Effects: noEffects, ReturnType: selfType}}}},
		{"Show", nil, nil, []ast.MethodSig{{Name: "show", Sig: ast.TypeSig{Params: []ast.TypeSigParam{{Name: "self", Type: selfType}}, Effects: noEffects, ReturnType: ast.TypeName{Name: "Str"}}}}},
		{"Eq", nil, nil, []ast.MethodSig{{Name: "eq", Sig: ast.TypeSig{Params: []ast.TypeSigParam{{Name: "a", Type: selfType}, {Name: "b", Type: selfType}}, Effects: noEffects, ReturnType: ast.TypeName{Name: "Bool"}}}}},
		{"Ord", nil, []string{"Eq"}, []ast.MethodSig{{Name: "cmp", Sig: ast.TypeSig{Params: []ast.TypeSigParam{{Name: "a", Type: selfType}, {Name: "b", Type: selfType}}, Effects: noEffects, ReturnType: ast.TypeName{Name: "Ordering"}}}}},
		{"Default", nil, nil, []ast.MethodSig{{Name: "default", Sig: ast.TypeSig{Params: nil, Effects: noEffects, ReturnType: selfType}}}},
		{"Into", []string{"T"}, nil, []ast.MethodSig{{Name: "into", Sig: ast.TypeSig{Params: []ast.TypeSigParam{{Name: "self", Type: selfType}}, Effects: noEffects, ReturnType: tTypeName}}}},
		{"From", []string{"T"}, nil, []ast.MethodSig{{Name: "from", Sig: ast.TypeSig{Params: []ast.TypeSigParam{{Name: "val", Type: tTypeName}}, Effects: noEffects, ReturnType: selfType}}}},
	}
	for _, bi := range builtinInterfaceDefs {
		interfaces[bi.name] = &interfaceEntry{name: bi.name, typeParams: bi.typeParams, supers: bi.supers, methods: bi.methods}
		s.implRegistry[bi.name] = nil
	}
	// Primitive impls
	for _, prim := range []string{"Int", "Rat", "Bool", "Str", "Unit"} {
		for _, iface := range []string{"Clone", "Show", "Eq", "Default"} {
			s.implRegistry[iface] = append(s.implRegistry[iface], implEntry{interface_: iface, forType: prim, loc: token.Loc{}})
		}
	}
	for _, prim := range []string{"Int", "Rat", "Str"} {
		s.implRegistry["Ord"] = append(s.implRegistry["Ord"], implEntry{interface_: "Ord", forType: prim, loc: token.Loc{}})
	}

	// Register interface method builtins
	registerPolyBuiltin(env, "clone", 1, func(v []Type) Type { return NewTFn(v[0], v[0]) })
	registerPolyBuiltin(env, "cmp", 1, func(v []Type) Type { return NewTFn(v[0], NewTFn(v[0], TGeneric{Name: "Ordering"})) })
	registerPolyBuiltin(env, "default", 1, func(v []Type) Type { return NewTFn(v[0], v[0]) })
	registerPolyBuiltin(env, "into", 2, func(v []Type) Type { return NewTFn(v[0], v[1]) })
	registerPolyBuiltin(env, "from", 2, func(v []Type) Type { return NewTFn(v[0], v[1]) })

	// Pre-pass: collect known type names
	for _, tl := range program.TopLevels {
		switch d := tl.(type) {
		case ast.TopTypeDecl:
			if primitiveTypeNames[d.Name] || d.Name == "Self" {
				errors = append(errors, TypeError{
					Code:     "E313",
					Message:  fmt.Sprintf("'%s' is a type of the language itself; choose another name", d.Name),
					Location: d.Loc,
				})
			}
			s.knownTypes[d.Name] = true
			for _, v := range d.Variants {
				s.knownTypes[v.Name] = true
			}
		case ast.TopInterfaceDecl:
			s.knownTypes[d.Name] = true
		case ast.TopEffectDecl:
			s.knownTypes[d.Name] = true
		case ast.TopEffectAlias:
			s.knownTypes[d.Name] = true
		}
	}
	s.knownTypes["Ordering"] = true
	s.knownTypes["Result"] = true
	s.knownTypes["Self"] = true
	s.records = newRecordTypes(s, program, &errors)
	program = s.records.program(program)

	// Resolve effect aliases up front (in source order) so that when
	// function signatures are registered below, an aliased effect row can
	// be expanded and attached to the function's type — enabling accurate
	// cross-call effect propagation. Errors here are reported when each
	// alias is re-validated during the main pass.
	{
		var ignore []TypeError
		for _, tl := range program.TopLevels {
			if d, ok := tl.(ast.TopEffectAlias); ok {
				expandedBase := expandEffects(d.Effects, effectAliases, &ignore, d.Loc)
				expandedSub := expandEffects(d.Subtracted, effectAliases, &ignore, d.Loc)
				resolved := resolveEffectSubtraction(expandedBase, expandedSub, &ignore, d.Loc)
				effectAliases[d.Name] = &effectAliasEntry{params: d.Params, effects: resolved}
			}
		}
	}

	// First pass: register declarations
	for _, tl := range declarationOrder(program.TopLevels) {
		switch d := tl.(type) {
		case ast.TopModDecl:
			continue
		case ast.TopUseDecl:
			for _, imp := range d.Imports {
				s.importedNames[imp.Name], s.importedNames[imp.Alias] = true, true
			}
			// Resolve types and effect aliases from the imported module
			var moduleTypes map[string]Type
			if s.moduleResolver != nil {
				moduleTypes = s.moduleResolver(d.Path)
			}
			var moduleAliases map[string]*EffectAliasInfo
			if s.moduleEffectAliasResolver != nil {
				moduleAliases = s.moduleEffectAliasResolver(d.Path)
			}
			// Determine qualifier for qualified imports (e.g., "summary" from use reports.summary)
			qualifier := ""
			if d.Qualified {
				qualifier = d.Qualifier
				if qualifier == "" {
					qualifier = d.Path[len(d.Path)-1]
				}
			}

			for _, imp := range d.Imports {
				localName := imp.Name
				if imp.Alias != "" {
					localName = imp.Alias
				}
				// Use resolved type from module if available, otherwise fall back to TAny
				resolvedType := TAny
				if moduleTypes != nil {
					if t, ok := moduleTypes[imp.Name]; ok {
						resolvedType = t
					}
				}
				// In a linked program the imported definition is present with
				// its real signature (registered earlier in this pass). Never
				// clobber that with TAny — reuse it for aliases and the
				// qualified name below.
				if existing, ok := env.get(imp.Name); ok && isAnyType(resolvedType) && !isAnyType(existing) {
					resolvedType = existing
					if localName != imp.Name {
						env.set(localName, resolvedType)
					}
				} else {
					env.set(localName, resolvedType)
					if moduleTypes != nil {
						// Clear any builtin scheme that would shadow this import
						env.setScheme(localName, TypeScheme{})
					}
				}

				// For qualified imports, also register as qualifier.name
				if qualifier != "" {
					dottedName := qualifier + "." + imp.Name
					env.set(dottedName, resolvedType)
					if moduleTypes != nil {
						env.setScheme(dottedName, TypeScheme{})
					}
				}

				// Propagate effect alias metadata under the local name
				if ea, ok := effectAliases[imp.Name]; ok {
					effectAliases[localName] = ea
				} else if moduleAliases != nil {
					if info, ok := moduleAliases[imp.Name]; ok {
						effectAliases[localName] = &effectAliasEntry{params: info.Params, effects: info.Effects}
					}
				}
			}
			continue
		case ast.TopTestDecl:
			continue
		case ast.TopTypeDecl:
			variants := make([]string, len(d.Variants))
			for i, v := range d.Variants {
				variants[i] = v.Name
			}
			registry[d.Name] = variants
			if d.Affine {
				affineTypes[d.Name] = true
			}
			if len(d.Deriving) > 0 {
				for _, iface := range d.Deriving {
					if iface == "Clone" {
						cloneableTypes[d.Name] = true
					}
				}
			}
			// Build type var mapping for parameterized types
			var varMapping map[string]Type
			var schemeVarIDs []int
			var typeVarArgs []Type
			if len(d.TypeParams) > 0 {
				varMapping = make(map[string]Type, len(d.TypeParams))
				for _, tp := range d.TypeParams {
					id := FreshVar()
					schemeVarIDs = append(schemeVarIDs, id)
					tv := TVar{ID: id}
					varMapping[tp] = tv
					typeVarArgs = append(typeVarArgs, tv)
				}
			}
			for _, v := range d.Variants {
				retType := TGeneric{Name: d.Name, Args: typeVarArgs}
				if len(v.Fields) == 0 {
					env.set(v.Name, Type(retType))
					if len(schemeVarIDs) > 0 {
						env.setScheme(v.Name, TypeScheme{TypeVars: schemeVarIDs, Body: Type(retType)})
					}
				} else {
					var ct Type = retType
					for i := len(v.Fields) - 1; i >= 0; i-- {
						if varMapping != nil {
							ct = NewTFn(resolveTypeWithVars(v.Fields[i], varMapping, s), ct)
						} else {
							ct = NewTFn(resolveType(v.Fields[i], s), ct)
						}
					}
					env.set(v.Name, ct)
					if len(schemeVarIDs) > 0 {
						env.setScheme(v.Name, TypeScheme{TypeVars: schemeVarIDs, Body: ct})
					}
				}
			}
			if len(d.Deriving) > 0 {
				for _, ifaceName := range d.Deriving {
					if !derivableInterfaces[ifaceName] {
						errors = append(errors, TypeError{Code: "E201", Message: fmt.Sprintf("cannot derive '%s': not a derivable interface", ifaceName), Location: d.Loc})
						continue
					}
					if _, ok := interfaces[ifaceName]; !ok {
						errors = append(errors, TypeError{Code: "E201", Message: fmt.Sprintf("unknown interface '%s'", ifaceName), Location: d.Loc})
						continue
					}
					s.implRegistry[ifaceName] = append(s.implRegistry[ifaceName], implEntry{interface_: ifaceName, forType: d.Name, loc: d.Loc})
				}
			}
		case ast.TopInterfaceDecl:
			if _, ok := interfaces[d.Name]; ok {
				errors = append(errors, TypeError{Code: "E200", Message: fmt.Sprintf("duplicate interface declaration '%s'", d.Name), Location: d.Loc})
			} else {
				for _, sup := range d.Supers {
					if _, ok := interfaces[sup]; !ok {
						errors = append(errors, TypeError{Code: "E200", Message: fmt.Sprintf("unknown superinterface '%s' in interface '%s'", sup, d.Name), Location: d.Loc})
					}
				}
				interfaces[d.Name] = &interfaceEntry{name: d.Name, typeParams: d.TypeParams, supers: d.Supers, methods: d.Methods}
				if s.implRegistry[d.Name] == nil {
					s.implRegistry[d.Name] = nil
				}
				for _, m := range d.Methods {
					// Map Self and interface type params to fresh TVars for polymorphism
					varMapping := make(map[string]Type)
					var schemeVarIDs []int
					selfID := FreshVar()
					varMapping["Self"] = TVar{ID: selfID}
					schemeVarIDs = append(schemeVarIDs, selfID)
					for _, tp := range d.TypeParams {
						tpID := FreshVar()
						varMapping[tp] = TVar{ID: tpID}
						schemeVarIDs = append(schemeVarIDs, tpID)
					}
					retType := resolveTypeWithVars(m.Sig.ReturnType, varMapping, s)
					var fnType Type
					effRow := s.declaredEffectRow(m.Sig.Effects, m.Sig.Subtracted, effectAliases, varMapping)
					if len(m.Sig.Params) == 0 {
						fnType = NewTFn(TUnit, retType, effRow...)
					} else {
						fnType = retType
						for i := len(m.Sig.Params) - 1; i >= 0; i-- {
							param := resolveTypeWithVars(m.Sig.Params[i].Type, varMapping, s)
							if i == len(m.Sig.Params)-1 {
								fnType = NewTFn(param, fnType, effRow...)
							} else {
								fnType = NewTFn(param, fnType)
							}
						}
					}
					env.set(m.Name, fnType)
					env.setScheme(m.Name, TypeScheme{TypeVars: schemeVarIDs, Body: fnType})
				}
			}
		case ast.TopImplBlock:
			ifaceName := d.Interface
			iface, ok := interfaces[ifaceName]
			if !ok {
				errors = append(errors, TypeError{Code: "E200", Message: fmt.Sprintf("unknown interface '%s'", ifaceName), Location: d.Loc})
			} else {
				forTypeName := typeExprName(d.ForType)
				implTypeArgs := make([]string, len(d.TypeArgs))
				for i, ta := range d.TypeArgs {
					implTypeArgs[i] = typeExprName(ta)
				}
				// Coherence check
				isDup := false
				for _, e := range s.implRegistry[ifaceName] {
					if e.forType == forTypeName && len(e.typeArgs) == len(implTypeArgs) {
						match := true
						for i := range e.typeArgs {
							if e.typeArgs[i] != implTypeArgs[i] {
								match = false
								break
							}
						}
						if match {
							isDup = true
							break
						}
					}
				}
				if isDup {
					typeArgStr := ""
					if len(implTypeArgs) > 0 {
						typeArgStr = "<" + strings.Join(implTypeArgs, ", ") + ">"
					}
					errors = append(errors, TypeError{Code: "E202", Message: fmt.Sprintf("duplicate impl of '%s%s' for '%s' (coherence violation)", ifaceName, typeArgStr, forTypeName), Location: d.Loc})
				} else {
					s.implRegistry[ifaceName] = append(s.implRegistry[ifaceName], implEntry{interface_: ifaceName, forType: forTypeName, typeArgs: implTypeArgs, loc: d.Loc})
				}
				// Check methods
				provided := make(map[string]bool, len(d.Methods))
				for _, m := range d.Methods {
					provided[m.Name] = true
				}
				if iface != nil {
					for _, m := range iface.methods {
						if !provided[m.Name] {
							errors = append(errors, TypeError{Code: "E203", Message: fmt.Sprintf("impl of '%s' for '%s' is missing method '%s'", ifaceName, forTypeName, m.Name), Location: d.Loc})
						}
					}
					expected := make(map[string]bool, len(iface.methods))
					for _, m := range iface.methods {
						expected[m.Name] = true
					}
					for _, m := range d.Methods {
						if !expected[m.Name] {
							errors = append(errors, TypeError{Code: "E203", Message: fmt.Sprintf("impl of '%s' for '%s' provides unexpected method '%s'", ifaceName, forTypeName, m.Name), Location: d.Loc})
						}
					}
					for _, sup := range iface.supers {
						hasSup := false
						for _, e := range s.implRegistry[sup] {
							if e.forType == forTypeName {
								hasSup = true
								break
							}
						}
						if !hasSup {
							errors = append(errors, TypeError{Code: "E204", Message: fmt.Sprintf("impl of '%s' for '%s' requires impl of superinterface '%s'", ifaceName, forTypeName, sup), Location: d.Loc})
						}
					}
				}
				// Blanket From → Into
				if ifaceName == "From" && len(d.TypeArgs) > 0 {
					sourceType := typeExprName(d.TypeArgs[0])
					if s.implRegistry["Into"] == nil {
						s.implRegistry["Into"] = nil
					}
					hasInto := false
					for _, e := range s.implRegistry["Into"] {
						if e.forType == sourceType {
							hasInto = true
							break
						}
					}
					if !hasInto {
						s.implRegistry["Into"] = append(s.implRegistry["Into"], implEntry{interface_: "Into", forType: sourceType, typeArgs: []string{forTypeName}, loc: d.Loc})
					}
				}
			}
		case ast.TopEffectAlias:
			expandedBase := expandEffects(d.Effects, effectAliases, &errors, d.Loc)
			expandedSub := expandEffects(d.Subtracted, effectAliases, &errors, d.Loc)
			resolved := resolveEffectSubtraction(expandedBase, expandedSub, &errors, d.Loc)
			effectAliases[d.Name] = &effectAliasEntry{params: d.Params, effects: resolved}
		case ast.TopEffectDecl:
			env.set(d.Name, TGeneric{Name: "effect"})
			for _, op := range d.Ops {
				var paramType Type = TUnit
				if len(op.Sig.Params) > 0 {
					paramType = resolveType(op.Sig.Params[0].Type, s)
				}
				retType := resolveType(op.Sig.ReturnType, s)
				env.set(op.Name, TFn{Param: paramType, Result: retType, Effects: []Effect{ENamed{Name: d.Name}}})
				opMap[op.Name] = d.Name
			}
		case ast.TopDefinition:
			s.sigLoc = d.Loc
			s.namedRowVars = make(map[string]int)
			s.namedEffectVars = make(map[string]int)
			// Collect type params
			sigTypeParams := make(map[string]bool)
			if capture == nil || d.Name != capture.defName {
				for _, p := range d.Sig.Params {
					s.checkTypeNames(p.Type, sigTypeParams)
				}
				s.checkTypeNames(d.Sig.ReturnType, sigTypeParams)
				s.walkRaisedNames(d.Sig.Effects, s.reportTypeNames(sigTypeParams))
				for _, c := range d.Constraints {
					s.checkTypeNames(ast.TypeName{Name: c.TypeParam, Loc: c.Loc}, sigTypeParams)
				}
			}
			for _, p := range d.Sig.Params {
				for tp := range s.collectTypeParams(p.Type) {
					sigTypeParams[tp] = true
				}
			}
			for tp := range s.collectTypeParams(d.Sig.ReturnType) {
				sigTypeParams[tp] = true
			}
			s.walkRaisedNames(d.Sig.Effects, s.collectInto(sigTypeParams))
			for _, c := range d.Constraints {
				if s.isTypeParam(c.TypeParam) {
					sigTypeParams[c.TypeParam] = true
				}
			}

			// The declared effect row attaches to the arrow that produces the
			// return value (the last arrow of the curried chain), so callers
			// propagate this function's effects into their own inferred row.
			varMapping := make(map[string]Type, len(sigTypeParams))
			if len(sigTypeParams) > 0 {
				var varIds []int
				for tp := range sigTypeParams {
					id := FreshVar()
					varIds = append(varIds, id)
					varMapping[tp] = TVar{ID: id}
				}
				s.fnTypeParamVs[d.Name] = varMapping
				effRow := s.declaredEffectRow(d.Sig.Effects, d.Sig.Subtracted, effectAliases, varMapping)
				retType := resolveTypeWithVars(d.Sig.ReturnType, varMapping, s)
				var fnType Type
				if len(d.Sig.Params) == 0 {
					fnType = TFn{Param: TUnit, Result: retType, Effects: effRow}
				} else {
					fnType = retType
					for i := len(d.Sig.Params) - 1; i >= 0; i-- {
						param := resolveTypeWithVars(d.Sig.Params[i].Type, varMapping, s)
						if i == len(d.Sig.Params)-1 {
							fnType = TFn{Param: param, Result: fnType, Effects: effRow}
						} else {
							fnType = NewTFn(param, fnType)
						}
					}
				}
				env.set(d.Name, fnType)
				env.setScheme(d.Name, TypeScheme{TypeVars: varIds, Body: fnType})
			} else {
				effRow := s.declaredEffectRow(d.Sig.Effects, d.Sig.Subtracted, effectAliases, nil)
				retType := resolveType(d.Sig.ReturnType, s)
				var fnType Type
				if len(d.Sig.Params) == 0 {
					fnType = TFn{Param: TUnit, Result: retType, Effects: effRow}
				} else {
					fnType = retType
					for i := len(d.Sig.Params) - 1; i >= 0; i-- {
						param := resolveType(d.Sig.Params[i].Type, s)
						if i == len(d.Sig.Params)-1 {
							fnType = TFn{Param: param, Result: fnType, Effects: effRow}
						} else {
							fnType = NewTFn(param, fnType)
						}
					}
				}
				env.set(d.Name, fnType)
			}
			// Refinement info
			paramPreds := make([]string, len(d.Sig.Params))
			for i, p := range d.Sig.Params {
				paramPreds[i], _ = paramPredicate(p)
			}
			var returnPred string
			if tr, ok := d.Sig.ReturnType.(ast.TypeRefined); ok {
				returnPred = tr.Predicate
			}
			hasPreds := returnPred != ""
			for _, p := range paramPreds {
				if p != "" {
					hasPreds = true
					break
				}
			}
			if hasPreds {
				s.fnRefInfo[d.Name] = &fnRefInfo{paramPreds: paramPreds, returnPred: returnPred}
			}
			// Param type exprs
			paramTEs := make([]ast.TypeExpr, len(d.Sig.Params))
			for i, p := range d.Sig.Params {
				paramTEs[i] = p.Type
			}
			s.fnParamTypeExps[d.Name] = paramTEs
			// Where-constraints
			if len(d.Constraints) > 0 {
				s.fnConstraints[d.Name] = &fnConstraintInfo{
					constraints:   d.Constraints,
					paramTypeExps: paramTEs,
				}
			}
		}
	}

	// Second pass: check function bodies
	for _, tl := range program.TopLevels {
		if impl, ok := tl.(ast.TopImplBlock); ok {
			if iface := interfaces[impl.Interface]; iface != nil {
				s.checkImplBodies(impl, iface, env, effectAliases, registry, newAffineCtx(affineTypes, cloneableTypes, s.implRegistry), &errors)
			}
			continue
		}
		def, ok := tl.(ast.TopDefinition)
		if !ok {
			continue
		}
		bodyEnv := env.extend()
		aff := newAffineCtx(affineTypes, cloneableTypes, s.implRegistry)
		var affineParams []string

		// Propagate where-constraints
		if fnCInfo, ok := s.fnConstraints[def.Name]; ok {
			bodyEnv.setConstraint(def.Name, fnCInfo)
		}

		s.varRefinements = make(map[string]string)
		s.pathConditions = nil
		s.namedEffectVars = make(map[string]int)
		s.sigLoc = def.Loc

		bodyVarMapping := s.fnTypeParamVs[def.Name]
		s.sigTypeParams = make(map[string]Type, len(bodyVarMapping))
		for name, t := range bodyVarMapping {
			if !s.isMistakenTypeName(name) {
				s.sigTypeParams[name] = t
			}
		}
		bodyResolve := func(te ast.TypeExpr) Type {
			if bodyVarMapping != nil {
				return resolveTypeWithVars(te, bodyVarMapping, s)
			}
			return resolveType(te, s)
		}

		for _, p := range def.Sig.Params {
			pt := bodyResolve(p.Type)
			bodyEnv.set(p.Name, pt)
			if isAffineType(pt, affineTypes) {
				aff.registerAffine(p.Name, def.Loc)
				affineParams = append(affineParams, p.Name)
			}
			if pred, ok := paramPredicate(p); ok {
				s.varRefinements[p.Name] = pred
			}
		}

		s.rigidEffects = make(map[int]string, len(s.namedEffectVars))
		for name, id := range s.namedEffectVars {
			s.rigidEffects[id] = name
		}

		s.dynamicBranches = nil
		if isAnyType(bodyResolve(def.Sig.ReturnType)) {
			s.dynamicBranches = make(map[token.Loc]bool)
			markTailBranches(def.Body, s.dynamicBranches)
		}

		s.pushEffectScope()
		bodyType := s.inferExpr(def.Body, bodyEnv, &errors, registry, aff)
		bodyScope := s.popEffectScope()
		aff.checkUnconsumed(affineParams, def.Loc, &errors)

		captureThisDef := capture != nil && def.Name == capture.defName
		if captureThisDef {
			capture.found = true
			capture.bodyType = bodyType
			capture.effects = make(map[string]bool, len(bodyScope.named))
			for name := range bodyScope.named {
				capture.effects[ast.SourceName(name)] = true
			}
		}

		expectedRet := bodyResolve(def.Sig.ReturnType)

		if containsBorrow(expectedRet) {
			errors = append(errors, TypeError{
				Code:     "E603",
				Message:  fmt.Sprintf("function '%s' cannot return a borrow type '%s' (borrows cannot escape their scope)", def.Name, s.showType(expectedRet)),
				Location: def.Loc,
			})
		}
		for _, p := range def.Sig.Params {
			pt := bodyResolve(p.Type)
			if _, ok := pt.(TBorrow); !ok && containsBorrow(pt) {
				errors = append(errors, TypeError{
					Code:     "E603",
					Message:  fmt.Sprintf("parameter '%s' contains a borrow in a compound type '%s' (borrows cannot be stored in data structures)", p.Name, s.showType(pt)),
					Location: def.Loc,
				})
			}
		}

		unitReturn := false
		if p, ok := expectedRet.(TPrimitive); ok && p.Name == "unit" {
			unitReturn = true
		}
		// The captured definition skips the declared-return check: eval's
		// wrapper declares the placeholder return `auto`, which no real
		// body type unifies with.
		if !unitReturn && !captureThisDef {
			resolvedBody := s.applyTypeSubst(s.applyRowSubst(bodyType))
			resolvedExpected := s.applyTypeSubst(s.applyRowSubst(expectedRet))
			if rb, ok := resolvedBody.(TRecord); ok {
				if re, ok := resolvedExpected.(TRecord); ok && !s.confusesParams(rb, re) {
					s.unifyRecords(re, rb, &errors, def.Loc)
					goto afterReturnCheck
				}
			}
			if !s.sameType(bodyType, expectedRet) && !numCompatible(bodyType, expectedRet) {
				errors = append(errors, TypeError{
					Code: "E307",
					Message: func() string {
						got, want := s.showT2(bodyType, expectedRet)
						return fmt.Sprintf("function '%s' returns %s, expected %s", def.Name, got, want)
					}(),
					Location: def.Loc,
				})
			} else if !s.admitEffects(bodyType, expectedRet) {
				got, want := s.showT2(bodyType, expectedRet)
				errors = append(errors, TypeError{
					Code:     "E307",
					Message:  fmt.Sprintf("function '%s' returns a function with undeclared effects: got %s, expected %s", def.Name, got, want),
					Location: def.Loc,
				})
			}
		}
	afterReturnCheck:
		s.checkParamsStayOpen(def.Name, def.Loc, &errors)

		// Return refinement checking
		if tr, ok := def.Sig.ReturnType.(ast.TypeRefined); ok {
			s.checkReturnRefinementPerBranch(def.Body, tr.Predicate, &errors, def.Sig.Params)
		}

		// Effect checking
		expandedEffects := expandEffects(def.Sig.Effects, effectAliases, &errors, def.Loc)
		expandedSubtracted := expandEffects(def.Sig.Subtracted, effectAliases, &errors, def.Loc)
		resolvedEffects := resolveEffectSubtraction(expandedEffects, expandedSubtracted, &errors, def.Loc)

		// A declared row variable stands for the effects of the parameters
		// that name it. One no parameter names says nothing about where the
		// effects come from, so it leaves the body unrestricted.
		openRow := false
		for _, r := range resolvedEffects {
			if s.isEffectRowVar(r.Name) && s.rigidEffects[s.namedEffectVars[r.Name]] != r.Name {
				openRow = true
				break
			}
		}

		// The captured definition skips the effect check — its declared row
		// is eval's `<>` wrapper, not something the user wrote. The performed
		// effects are reported through the capture instead.
		//
		// Subsumption: declaring more effects than the body performs is fine
		// (`<> ⊆ <io>`); only performing an effect the signature omits is an
		// error.
		if def.Name == "main" {
			for _, r := range resolvedEffects {
				if len(s.opsOf(r.Name)) > 0 && r.Name != "exn" {
					errors = append(errors, TypeError{
						Code:     "E403",
						Message:  fmt.Sprintf("main declares effect '%s', but nothing runs main that could handle it — handle it inside main", r.Name),
						Location: def.Loc,
					})
				}
			}
		}
		if !openRow && !captureThisDef {
			declaredEffects := make(map[string]bool, len(resolvedEffects))
			for _, r := range resolvedEffects {
				declaredEffects[r.Name] = true
				if r.Raises != nil {
					s.checkRaised("function '"+def.Name+"'", bodyScope, bodyResolve(r.Raises), &errors)
				}
			}
			undeclared := make([]string, 0)
			for eff := range bodyScope.named {
				if !declaredEffects[eff] {
					undeclared = append(undeclared, eff)
				}
			}
			var fromCallbacks []string
			for id := range bodyScope.tails {
				if name := s.rigidEffects[id]; name != "" && !declaredEffects[name] {
					fromCallbacks = append(fromCallbacks, name)
				}
			}
			sort.Strings(fromCallbacks)
			for _, name := range fromCallbacks {
				errors = append(errors, TypeError{
					Code:     "E401",
					Message:  fmt.Sprintf("function '%s' runs a callback with effects '%s' not declared in its signature — add <%s> to its effect row", def.Name, name, name),
					Location: def.Loc,
				})
			}
			sort.Strings(undeclared)
			for _, eff := range undeclared {
				advice := fmt.Sprintf("add <%s> to its effect row", eff)
				if def.Name == "main" && len(s.opsOf(eff)) > 0 && eff != "exn" {
					advice = "handle it, since nothing runs main that could"
				}
				if missing := s.partlyHandled[eff]; missing != "" {
					advice += fmt.Sprintf(", or complete the handler, which has no arm for '%s'", missing)
				}
				errors = append(errors, TypeError{
					Code:     "E401",
					Message:  fmt.Sprintf("function '%s' performs effect '%s' not declared in its signature — %s", def.Name, eff, advice),
					Location: def.Loc,
				})
			}
		}
	}

	// Render the captured type only after every body has been checked so
	// all substitutions are final.
	if capture != nil && capture.found {
		resolved := s.applyTypeSubst(s.applyRowSubst(capture.bodyType))
		capture.typeStr = linkedPrefix.ReplaceAllString(showTypeWith(resolved, s.varNames()), "")
	}

	own := map[string]bool{}
	for _, tl := range program.TopLevels {
		if d, ok := tl.(ast.TopTypeDecl); ok {
			own[d.Name] = true
		}
	}
	s.checkDictKeys()
	reported := map[string]bool{}
	for _, e := range s.lateErrors {
		if key := fmt.Sprint(e.Location, e.Message); !reported[key] {
			reported[key] = true
			errors = append(errors, e)
		}
	}
	for i := range errors {
		errors[i].Message = tellApart(errors[i].Message, own)
		errors[i].Message = linkedPrefix.ReplaceAllString(errors[i].Message, "")
	}
	return errors
}

// linkedPrefix matches the origin that linking gave a name (see
// ast.SourceName); messages show the name as written.
var linkedPrefix = regexp.MustCompile("[^\\s'\"`<>()\\[\\]{},|&]*::")

// mismatches are the ways messages set two types against each other.
var mismatches = []*regexp.Regexp{
	regexp.MustCompile(`expected (.+), got (.+)$`),
	regexp.MustCompile(`(?:returns|has type|got) (.+), expected (.+)$`),
	regexp.MustCompile(`declares exn\[(.+)\], but this raises (.+?) — `),
	regexp.MustCompile(`types: (.+) vs (.+)$`),
	regexp.MustCompile(`type (.+) doesn't match accumulator type (.+)$`),
}

var linkedName = regexp.MustCompile("([^\\s'\"`<>()\\[\\]{},|&]*)::([A-Za-z0-9_-]+)")

// tellApart adds where types come from to a message about two that have the
// same name. own holds the type names of the entry file.
func tellApart(message string, own map[string]bool) string {
	for _, form := range mismatches {
		m := form.FindStringSubmatch(message)
		if m == nil {
			continue
		}
		// Two types of one name may take different parameters: a program's
		// own Result<T> and the built-in Result<T, E>.
		if m[1] == m[2] || outline(m[1]) != outline(m[2]) {
			return message
		}
		origins := func(shown string) map[string]string {
			out := map[string]string{}
			for _, n := range linkedName.FindAllStringSubmatch(shown, -1) {
				out[n[2]] = n[2] + " of " + n[1]
				if n[1] == "~" {
					out[n[2]] = "a type parameter"
				}
			}
			return out
		}
		first, second := origins(m[1]), origins(m[2])
		describe := func(name string, known map[string]string) string {
			switch {
			case known[name] != "":
				return known[name]
			case own[name]:
				return name + " of your program"
			}
			return "the built-in " + name
		}
		for _, name := range append(sortedKeys(first), sortedKeys(second)...) {
			a, b := describe(name, first), describe(name, second)
			if a != b && hasName(m[1], name) && hasName(m[2], name) {
				return fmt.Sprintf("%s\nhint: these are different types: the first is %s, the second is %s", message, a, b)
			}
		}
		return message
	}
	return message
}

var typeArgs = regexp.MustCompile(`<[^<>]*>`)

// outline is a type as shown, without where its names come from and without
// their type parameters.
func outline(shown string) string {
	shown = linkedPrefix.ReplaceAllString(shown, "")
	for typeArgs.MatchString(shown) {
		shown = typeArgs.ReplaceAllString(shown, "")
	}
	return shown
}

func hasName(shown, name string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(name) + `($|[^A-Za-z0-9_-])`).MatchString(shown)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// declarationOrder puts interfaces before what uses them, and impls last,
// those of an interface after those of its superinterfaces. Files can
// declare them in any order.
func declarationOrder(tops []ast.TopLevel) []ast.TopLevel {
	supers := map[string][]string{"Ord": {"Eq"}}
	for _, tl := range tops {
		if d, ok := tl.(ast.TopInterfaceDecl); ok {
			supers[d.Name] = d.Supers
		}
	}
	var depth func(name string, seen int) int
	depth = func(name string, seen int) int {
		deepest := 0
		if seen <= len(supers) { // stop at a cycle
			for _, sup := range supers[name] {
				deepest = max(deepest, 1+depth(sup, seen+1))
			}
		}
		return deepest
	}
	rank := func(tl ast.TopLevel) int {
		switch d := tl.(type) {
		case ast.TopInterfaceDecl:
			return depth(d.Name, 0)
		case ast.TopImplBlock:
			return len(supers) + 2 + depth(d.Interface, 0)
		}
		return len(supers) + 1
	}
	out := slices.Clone(tops)
	slices.SortStableFunc(out, func(a, b ast.TopLevel) int { return rank(a) - rank(b) })
	return out
}

// duplicateDefinitions reports names a file defines more than once. The
// later definition would silently replace the earlier one. Identical types
// from different files are fine; the linker has compared them.
func duplicateDefinitions(program *ast.Program) []TypeError {
	type key struct{ kind, name, file string }
	first := map[key]token.Loc{}
	var errors []TypeError
	define := func(kind, name string, loc token.Loc) {
		k := key{kind, name, loc.File}
		prev, exists := first[k]
		if !exists {
			first[k] = loc
			return
		}
		errors = append(errors, TypeError{
			Code:     "E309",
			Message:  fmt.Sprintf("%s '%s' is already defined at line %d", kind, name, prev.Line),
			Location: loc,
		})
	}
	for _, tl := range program.TopLevels {
		switch d := tl.(type) {
		case ast.TopDefinition:
			define("function", d.Name, d.Loc)
		case ast.TopTypeDecl:
			define("type", d.Name, d.Loc)
			for _, v := range d.Variants {
				define("constructor", v.Name, d.Loc)
			}
		case ast.TopEffectDecl:
			define("effect", d.Name, d.Loc)
			for _, op := range d.Ops {
				define("effect operation", op.Name, d.Loc)
			}
		}
	}
	return errors
}
