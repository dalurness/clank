package checker

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestEveryVMBuiltinIsRegistered compares the builtins the compiler and VM
// implement with the ones the checker knows. A builtin missing here runs in
// Go tests that skip the checker but is E300 "unbound variable" for users.
//
// The tables are unexported, so they are read from source: names from the
// compiler's builtinOps and vmBuiltins, and for the latter only word IDs the
// VM has a case for.
func TestEveryVMBuiltinIsRegistered(t *testing.T) {
	compilerSrc := readSource(t, "../compiler/compiler.go")
	vmSrc := readSource(t, "../vm/vm.go")

	implemented := make(map[string]bool)
	for _, m := range regexp.MustCompile(`(?m)^\s*case ([\d, ]+):`).FindAllStringSubmatch(vmSrc, -1) {
		for _, id := range strings.Split(m[1], ",") {
			implemented[strings.TrimSpace(id)] = true
		}
	}

	env := newTypeEnv(nil)
	registerBuiltins(env)
	seen := 0
	check := func(name string) {
		seen++
		if strings.Contains(name, "$") {
			return // compiler-internal impl words such as show$List
		}
		if _, ok := env.get(name); !ok {
			t.Errorf("builtin %q is implemented by the VM but not registered in registerBuiltins", name)
		}
	}
	for _, m := range regexp.MustCompile(`"([^"\s]+)":\s*\{Op`).FindAllStringSubmatch(tableBody(t, compilerSrc, "builtinOps"), -1) {
		check(m[1])
	}
	for _, m := range regexp.MustCompile(`"([^"\s]+)":\s*(\d+)`).FindAllStringSubmatch(tableBody(t, compilerSrc, "vmBuiltins"), -1) {
		if implemented[m[2]] {
			check(m[1])
		}
	}
	if seen < 200 {
		t.Fatalf("found only %d builtins; the source layout this test reads has changed", seen)
	}
}

func readSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func tableBody(t *testing.T, src, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(src, "var "+name+" = ")
	body, _, closed := strings.Cut(rest, "\n}")
	if !ok || !closed {
		t.Fatalf("table %s not found in compiler.go", name)
	}
	return body
}
