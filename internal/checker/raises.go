package checker

import (
	"fmt"
	"slices"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/token"
)

// What a raise carries. A row holds `exn[T]` as EExn and a plain `exn`,
// which may carry anything, as ENamed.

// EExn is the exn effect of code that raises only values of one type.
type EExn struct {
	Raised Type
	// Inferred is not 0 when no signature wrote this type down. It then gives
	// way to plain exn where a function raising something else is used in the
	// same place, see widen. The library's own types hold libraryExn, and each
	// use of them gets a number of its own.
	Inferred int
}

const libraryExn = -1

func (EExn) effectNode() {}

// raise is one source of the exn effect in a body.
type raise struct {
	of       Type // nil when unknown
	inferred int  // EExn.Inferred of the row it came from
	loc      token.Loc
}

// widen makes an inferred exn[T] a plain exn everywhere.
func (s *checkerState) widen(inferred int) {
	if s.widened == nil {
		s.widened = map[int]bool{}
	}
	s.widened[inferred] = true
	s.notWidened = nil
}

// isWidened also looks at the exn effects that an inferred one was made from.
func (s *checkerState) isWidened(inferred int) bool {
	if inferred <= 0 {
		return false
	}
	if s.notWidened[inferred] {
		return false
	}
	if s.widened[inferred] || slices.ContainsFunc(s.exnSources[inferred], s.isWidened) {
		return true
	}
	if s.notWidened == nil {
		s.notWidened = map[int]bool{}
	}
	s.notWidened[inferred] = true
	return false
}

// settleRaised writes the widened exn effects of a row as plain ones.
func (s *checkerState) settleRaised(row []Effect) []Effect {
	for i, e := range row {
		if exn, ok := e.(EExn); ok && s.isWidened(exn.Inferred) {
			row = slices.Clone(row)
			row[i] = ENamed{Name: "exn"}
		}
	}
	return row
}

// ownRaises gives one use of a function its own inferred exn effects, so that
// widening them there leaves other uses alone.
func (s *checkerState) ownRaises(t Type) Type {
	fn, ok := s.applyTypeSubst(t).(TFn)
	if !ok {
		return t
	}
	for i, e := range fn.Effects {
		if exn, ok := e.(EExn); ok && exn.Inferred > 0 {
			fn.Effects = slices.Clone(fn.Effects)
			fn.Effects[i] = s.inferExn(exn.Raised, []raise{{inferred: exn.Inferred}})
		}
	}
	fn.Result = s.ownRaises(fn.Result)
	return fn
}

// widenAll widens every inferred exn effect in the type of a value put in a
// mutable cell: what is written there later may raise something else.
func (s *checkerState) widenAll(t Type) {
	switch t := s.applyTypeSubst(t).(type) {
	case TFn:
		for _, e := range s.resolveEffectRow(t.Effects) {
			if exn, ok := e.(EExn); ok && exn.Inferred > 0 {
				s.widen(exn.Inferred)
			}
		}
		s.widenAll(t.Result)
	case TList:
		s.widenAll(t.Element)
	case TTuple:
		for _, e := range t.Elements {
			s.widenAll(e)
		}
	case TRecord:
		for _, f := range t.Fields {
			s.widenAll(f.Type)
		}
	case TGeneric:
		for _, a := range t.Args {
			s.widenAll(a)
		}
	}
}

// inferExn makes the exn effect of code that has the given raises.
func (s *checkerState) inferExn(raised Type, from []raise) Effect {
	if raised == nil {
		return ENamed{Name: "exn"}
	}
	id := FreshVar()
	if s.exnSources == nil {
		s.exnSources = map[int][]int{}
	}
	for _, r := range from {
		if r.inferred > 0 {
			s.exnSources[id] = append(s.exnSources[id], r.inferred)
		}
	}
	return EExn{Raised: raised, Inferred: id}
}

// isSigParam reports whether t is a type parameter of the signature being
// checked: only the caller knows which type it is.
func (s *checkerState) isSigParam(t Type) bool {
	v, ok := t.(TVar)
	if !ok {
		return false
	}
	for _, p := range s.sigTypeParams {
		if s.applyTypeSubst(p) == Type(v) {
			return true
		}
	}
	return false
}

// onlyCallerKnows reports whether two types can differ because one of them is
// a type parameter of the signature being checked.
func (s *checkerState) onlyCallerKnows(a, b Type) bool {
	other := func(param, t Type) bool {
		v, open := t.(TVar)
		return s.isSigParam(param) && !isAnyType(t) && (!open || s.isSigParam(v) && Type(v) != param)
	}
	return other(a, b) || other(b, a)
}

// joinRaised is the type that covers what two sources raise, nil if there is
// none or one of them is unknown.
func (s *checkerState) joinRaised(a, b Type) Type {
	if a == nil || b == nil {
		return nil
	}
	a, b = s.applyTypeSubst(a), s.applyTypeSubst(b)
	if s.onlyCallerKnows(a, b) {
		return nil
	}
	if _, open := a.(TVar); open {
		return b
	}
	if _, open := b.(TVar); open || isAnyType(a) {
		return a
	}
	if isAnyType(b) {
		return b
	}
	if !typeEqual(a, b) {
		return nil
	}
	return a
}

// raisedIn is the type of everything a body raises, nil if there is no one
// type.
func (s *checkerState) raisedIn(sc *effectScope) Type {
	if len(sc.raises) == 0 || sc.unknownRaise {
		return nil
	}
	t := sc.raises[0].of
	for i, r := range sc.raises {
		if s.isWidened(r.inferred) {
			return nil
		}
		if i > 0 {
			t = s.joinRaised(t, r.of)
		}
	}
	return t
}

// exnIn finds the exn effect of a row; its type is nil for a plain one.
func exnIn(row []Effect) (raised Type, found bool) {
	for _, e := range row {
		switch e := e.(type) {
		case ENamed:
			if e.Name == "exn" {
				return nil, true
			}
		case EExn:
			return e.Raised, true
		}
	}
	return nil, false
}

// admitRaised reports whether code raising got may stand where want is
// allowed, solving type variables on the way.
func (s *checkerState) admitRaised(got, want Type) bool {
	if want == nil {
		return true
	}
	if got == nil {
		if _, open := s.applyTypeSubst(want).(TVar); !open && !isAnyType(want) {
			return false
		}
		got = TAny
	}
	if s.onlyCallerKnows(s.applyTypeSubst(got), s.applyTypeSubst(want)) {
		return false
	}
	return s.unifyTypes(got, want)
}

// mapRaised applies f to the type in a row's `exn[T]`.
func mapRaised(row []Effect, f func(Type) Type) []Effect {
	for i, e := range row {
		if exn, ok := e.(EExn); ok {
			out := append([]Effect{}, row...)
			out[i] = EExn{Raised: f(exn.Raised), Inferred: exn.Inferred}
			return out
		}
	}
	return row
}

// libraryRaises gives a library function's type the type of its errors:
// what the library raises is a message.
func libraryRaises(t Type) Type {
	fn, ok := t.(TFn)
	if !ok {
		return t
	}
	row := append([]Effect{}, fn.Effects...)
	for i, e := range row {
		switch e := e.(type) {
		case ENamed:
			if e.Name == "exn" {
				row[i] = EExn{Raised: TStr, Inferred: libraryExn}
			}
		case EExn:
			row[i] = EExn{Raised: e.Raised, Inferred: libraryExn}
		}
	}
	return TFn{Param: fn.Param, Effects: row, Result: libraryRaises(fn.Result)}
}

// failsAsText is the row of a call to spawn: whatever the task raises, await
// raises its text.
func (s *checkerState) failsAsText(row []Effect) []Effect {
	row = s.resolveEffectRow(row)
	for i := range row {
		if _, raises := exnIn(row[i : i+1]); raises {
			row[i] = s.inferExn(TStr, nil)
		}
	}
	return row
}

// spawnAsValue is the type of spawn where it is passed to a function. What
// its tasks raise is then not in any row, as for await.
func (s *checkerState) spawnAsValue() Type {
	e := EVar{ID: FreshVar()}
	return NewTFn(TFn{Param: TUnit, Result: s.freshTypeVar(), Effects: []Effect{ENamed{Name: "exn"}, e}}, TAny, ENamed{Name: "async"}, e)
}

// checkRaised compares what a body raises with the T of a declared exn[T].
func (s *checkerState) checkRaised(who string, sc *effectScope, declared Type, errors *[]TypeError) {
	want := s.applyTypeSubst(declared)
	seen := map[string]bool{}
	for _, r := range sc.raises {
		var message string
		if r.of == nil || s.isWidened(r.inferred) {
			if isAnyType(want) {
				continue
			}
			if _, open := want.(TVar); open {
				continue
			}
			message = fmt.Sprintf("%s declares exn[%s], but what this call raises can be anything: its row has a plain exn, or several types — give it an exn[...] of one type, handle it, or declare plain exn", who, s.showType(want))
		} else {
			got := s.applyTypeSubst(r.of)
			if typeEqual(got, want) && !s.onlyCallerKnows(got, want) {
				continue
			}
			g, w := s.showT2(got, want)
			message = fmt.Sprintf("%s declares exn[%s], but this raises %s — handle it, or declare plain exn, which allows any type", who, w, g)
			if s.isSigParam(want) {
				message += fmt.Sprintf(" (%s is a type parameter here, so the caller decides what it is)", w)
			}
		}
		if !seen[message] {
			seen[message] = true
			*errors = append(*errors, TypeError{Code: "E401", Message: message, Location: r.loc})
		}
	}
}

// walkRaisedNames is walkTypeNames for the `exn[T]` of a row as written.
func (s *checkerState) walkRaisedNames(effects []ast.EffectRef, visit func(name string, args int, loc token.Loc)) {
	var ignore []TypeError
	for _, r := range expandEffects(effects, s.effectAliases, &ignore, token.Loc{}) {
		if r.Raises != nil {
			s.walkTypeNames(r.Raises, visit)
		}
	}
}
