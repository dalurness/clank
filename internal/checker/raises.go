package checker

import (
	"fmt"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/token"
)

// What a raise carries. A row holds `exn[T]` as EExn and a plain `exn`,
// which may carry anything, as ENamed.

// EExn is the exn effect of code that raises only values of one type.
type EExn struct{ Raised Type }

func (EExn) effectNode() {}

// raise is one source of the exn effect in a body.
type raise struct {
	of  Type // nil when unknown
	loc token.Loc
}

// joinRaised is the type that covers what two sources raise, nil if there is
// none or one of them is unknown.
func (s *checkerState) joinRaised(a, b Type) Type {
	if a == nil || b == nil {
		return nil
	}
	a, b = s.applyTypeSubst(a), s.applyTypeSubst(b)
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
	if len(sc.raises) == 0 {
		return nil
	}
	t := sc.raises[0].of
	for _, r := range sc.raises[1:] {
		t = s.joinRaised(t, r.of)
	}
	return t
}

func exnEffect(raised Type) Effect {
	if raised == nil {
		return ENamed{Name: "exn"}
	}
	return EExn{Raised: raised}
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
	return s.unifyTypes(got, want)
}

// mapRaised applies f to the type in a row's `exn[T]`.
func mapRaised(row []Effect, f func(Type) Type) []Effect {
	for i, e := range row {
		if exn, ok := e.(EExn); ok {
			out := append([]Effect{}, row...)
			out[i] = EExn{Raised: f(exn.Raised)}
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
		if e == (Effect(ENamed{Name: "exn"})) {
			row[i] = EExn{Raised: TStr}
		}
	}
	return TFn{Param: fn.Param, Effects: row, Result: libraryRaises(fn.Result)}
}

// checkRaised compares what a body raises with the T of a declared exn[T].
func (s *checkerState) checkRaised(who string, sc *effectScope, declared Type, errors *[]TypeError) {
	want := s.applyTypeSubst(declared)
	seen := map[string]bool{}
	for _, r := range sc.raises {
		var message string
		if r.of == nil {
			if isAnyType(want) {
				continue
			}
			if _, open := want.(TVar); open {
				continue
			}
			message = fmt.Sprintf("%s declares exn[%s], but what this call raises can be anything: its row has a plain exn, or several types — give it an exn[...] of one type, handle it, or declare plain exn", who, showTypeWith(want, map[int]string{}))
		} else {
			got := s.applyTypeSubst(r.of)
			if typeEqual(got, want) {
				continue
			}
			g, w := s.showT2(got, want)
			message = fmt.Sprintf("%s declares exn[%s], but this raises %s — handle it, or declare plain exn, which allows any type", who, w, g)
		}
		if !seen[message] {
			seen[message] = true
			*errors = append(*errors, TypeError{Code: "E401", Message: message, Location: r.loc})
		}
	}
}

// walkRaisedParams collects the type parameters in the `exn[T]` of a row as
// written.
func (s *checkerState) walkRaisedParams(effects []ast.EffectRef, params map[string]bool) {
	var ignore []TypeError
	for _, r := range expandEffects(effects, s.effectAliases, &ignore, token.Loc{}) {
		if r.Raises != nil {
			s.walkTypeParams(r.Raises, params)
		}
	}
}
