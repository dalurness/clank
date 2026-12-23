package compiler

import (
	"testing"

	"github.com/dalurness/clank/internal/checker"
)

func TestBuiltinArityMatchesChecker(t *testing.T) {
	for name, typ := range checker.BuiltinTypes() {
		if !isBuiltinName(name) || name[0] == '_' {
			continue
		}
		want := 0
		for {
			fn, ok := typ.(checker.TFn)
			if !ok || fn.Param == checker.TUnit {
				break
			}
			want++
			typ = fn.Result
		}
		if got, ok := builtinArity[name]; !ok || got != want {
			t.Errorf("%s: arity %d (known %v), checker says %d", name, got, ok, want)
		}
	}
}
