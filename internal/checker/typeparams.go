package checker

import (
	"fmt"
	"sort"

	"github.com/dalurness/clank/internal/token"
)

// ── Type parameters inside the function that declares them ──
//
// Only the caller knows what a type parameter stands for, so the body may
// assume nothing about it: not that it is Int, nor that A and B are the same.

// sameType is typeEqual for two types that must agree in the body being
// checked: it also keeps the type parameters of the signature apart.
func (s *checkerState) sameType(a, b Type) bool {
	return typeEqual(a, b) && !s.confusesParams(a, b)
}

// confusesParams reports whether two otherwise compatible types have a type
// parameter of the signature where the other has something else.
func (s *checkerState) confusesParams(a, b Type) bool {
	if len(s.sigTypeParams) == 0 {
		return false
	}
	a, b = s.applyTypeSubst(a), s.applyTypeSubst(b)
	if s.onlyCallerKnows(a, b) {
		return true
	}
	switch a := a.(type) {
	case TList:
		if b, ok := b.(TList); ok {
			return s.confusesParams(a.Element, b.Element)
		}
	case TTuple:
		if b, ok := b.(TTuple); ok && len(a.Elements) == len(b.Elements) {
			for i := range a.Elements {
				if s.confusesParams(a.Elements[i], b.Elements[i]) {
					return true
				}
			}
		}
	case TGeneric:
		if b, ok := b.(TGeneric); ok && a.Name == b.Name && len(a.Args) == len(b.Args) {
			for i := range a.Args {
				if s.confusesParams(a.Args[i], b.Args[i]) {
					return true
				}
			}
		}
	case TRecord:
		if b, ok := b.(TRecord); ok {
			for _, f := range a.Fields {
				for _, g := range b.Fields {
					if f.Name == g.Name && s.confusesParams(f.Type, g.Type) {
						return true
					}
				}
			}
		}
	case TFn:
		if b, ok := b.(TFn); ok {
			return s.confusesParams(a.Param, b.Param) || s.confusesParams(a.Result, b.Result)
		}
	}
	return false
}

// checkParamsStayOpen reports the type parameters that a body fixed to a
// type, or to another parameter, by how it uses their values.
func (s *checkerState) checkParamsStayOpen(def string, loc token.Loc, errors *[]TypeError) {
	names := make([]string, 0, len(s.sigTypeParams))
	for name := range s.sigTypeParams {
		names = append(names, name)
	}
	sort.Strings(names)
	owner := map[int]string{}
	for _, name := range names {
		var problem string
		switch t := s.applyTypeSubst(s.sigTypeParams[name]).(type) {
		case TVar:
			if other, taken := owner[t.ID]; taken {
				problem = fmt.Sprintf("uses %s and %s as the same type", other, name)
			}
			owner[t.ID] = name
		default:
			if !isAnyType(t) {
				problem = fmt.Sprintf("uses %s as %s", name, s.showType(t))
			}
		}
		if problem != "" {
			*errors = append(*errors, TypeError{
				Code:     "E307",
				Message:  fmt.Sprintf("function '%s' %s, but only its caller decides what a type parameter is; write the type it needs in the signature", def, problem),
				Location: loc,
			})
		}
	}
}
