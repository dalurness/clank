package checker

import (
	"fmt"
	"sort"

	"github.com/dalurness/clank/internal/ast"
)

// checkImplBodies checks each method of an impl against the signature the
// interface declares for it, with Self and the interface's type parameters
// replaced by the impl's types. Effects matter most: ==, show and
// interpolation reach these bodies without naming them.
func (s *checkerState) checkImplBodies(
	impl ast.TopImplBlock, iface *interfaceEntry, env *typeEnv,
	aliases map[string]*effectAliasEntry, registry map[string][]string,
	aff *affineCtx, errors *[]TypeError,
) {
	sigs := make(map[string]ast.TypeSig, len(iface.methods))
	for _, m := range iface.methods {
		sigs[m.Name] = m.Sig
	}
	for _, m := range impl.Methods {
		sig, ok := sigs[m.Name]
		if !ok {
			continue // reported when the impl was registered
		}
		// The impl's own type parameters (impl Show for Box<A>) stay open.
		vars := make(map[string]Type)
		for _, te := range append([]ast.TypeExpr{impl.ForType}, impl.TypeArgs...) {
			for name := range s.collectTypeParams(te) {
				if vars[name] == nil {
					vars[name] = s.freshTypeVar()
				}
			}
		}
		types := map[string]Type{"Self": resolveTypeWithVars(impl.ForType, vars, s)}
		for i, name := range iface.typeParams {
			if i < len(impl.TypeArgs) {
				types[name] = resolveTypeWithVars(impl.TypeArgs[i], vars, s)
			} else {
				types[name] = s.freshTypeVar()
			}
		}
		result := resolveTypeWithVars(sig.ReturnType, types, s)
		declared := s.declaredEffectRow(sig.Effects, sig.Subtracted, aliases, types)

		s.sigTypeParams = nil // those of another definition
		var got Type
		var scope *effectScope
		lam, isLambda := m.Body.(ast.ExprLambda)
		if isLambda && len(lam.Params) == len(sig.Params) {
			body := env.extend()
			for i, p := range lam.Params {
				body.set(p.Name, resolveTypeWithVars(sig.Params[i].Type, types, s))
			}
			s.pushEffectScope()
			got = s.inferExpr(lam.Body, body, errors, registry, aff)
			scope = s.popEffectScope()
		} else {
			// A function used as the method, or a lambda returning one.
			s.pushEffectScope()
			got = s.inferExpr(m.Body, env.extend(), errors, registry, aff)
			scope = s.popEffectScope()
			for range sig.Params {
				fn, ok := s.applyTypeSubst(got).(TFn)
				if !ok {
					break
				}
				got = fn.Result
				for _, e := range fn.Effects {
					if named, ok := e.(ENamed); ok {
						scope.named[named.Name] = true
					}
				}
				if raised, ok := exnIn(fn.Effects); ok {
					scope.named["exn"] = true
					scope.raises = append(scope.raises, raise{of: raised, loc: m.Body.ExprLoc()})
				}
			}
		}

		if !s.unifyTypes(got, result) && !numCompatible(got, result) {
			have, want := s.showT2(got, result)
			*errors = append(*errors, TypeError{
				Code:     "E307",
				Message:  fmt.Sprintf("method '%s' of impl %s for %s returns %s, expected %s", m.Name, impl.Interface, typeExprName(impl.ForType), have, want),
				Location: m.Body.ExprLoc(),
			})
		}

		allowed := make(map[string]bool, len(declared))
		open := false
		for _, e := range declared {
			switch e := e.(type) {
			case ENamed:
				allowed[e.Name] = true
			case EExn:
				allowed["exn"] = true
				s.checkRaised(fmt.Sprintf("method '%s' of interface %s", m.Name, impl.Interface), scope, e.Raised, errors)
			case EVar:
				open = true
			}
		}
		if open {
			continue
		}
		var extra []string
		for name := range scope.named {
			if !allowed[name] {
				extra = append(extra, name)
			}
		}
		sort.Strings(extra)
		for _, name := range extra {
			*errors = append(*errors, TypeError{
				Code:     "E401",
				Message:  fmt.Sprintf("method '%s' of impl %s for %s performs effect '%s', which the interface does not declare", m.Name, impl.Interface, typeExprName(impl.ForType), name),
				Location: m.Body.ExprLoc(),
			})
		}
	}
}

// sameLineHint explains the usual way to call a non-function by accident:
// f(x) () on one line is a call of f(x)'s result.
func sameLineHint(fn ast.Expr) string {
	if _, isName := fn.(ast.ExprVar); isName {
		return ""
	}
	return " (if this is a separate expression, put it on its own line)"
}
