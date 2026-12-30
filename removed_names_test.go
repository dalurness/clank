package clank_test

import (
	"strings"
	"testing"
)

// A name the library no longer has is an error that says what to use instead.
func TestRemovedNames(t *testing.T) {
	const ref = "one ref and change them with 'ref-modify'"
	for _, c := range []struct{ name, src, code, want string }{
		{"col.rev", `main : () -> <io> () = print(show(col.rev([1])))`, "E300", "use 'rev'"},
		{"col.zip", `main : () -> <io> () = print(show(col.zip([1], [2])))`, "E300", "use 'zip'"},
		{"col.zip", `main : () -> <io> () = print(show([1] |> col.zip([2])))`, "E300", "use 'zip'"},
		{"col.flatmap", `main : () -> <io> () = print(show(col.flatmap([1], fn(x) => [x])))`, "E300", "use 'flat-map'"},
		{"col.flat-map", `main : () -> <io> () = print(show(col.flat-map([1], fn(x) => [x])))`, "E300", "use 'flat-map'"},
		{"tvar-new", `main : () -> <io> () = print(show(tvar-new(1)))`, "E300", ref},
		{"tvar-read", `f : (x: Int) -> <> Int = tvar-read(x)
main : () -> <io> () = print(show(f(1)))`, "E300", ref},
		{"atomically", `main : () -> <io> () = print(show(atomically(fn() => 1)))`, "E300", ref},
		{"or-else", `main : () -> <io> () = print(show(or-else(fn() => 1, fn() => 2)))`, "E300", "use 'handle'"},
		{"retry", `main : () -> <io> () = retry()`, "E300", "use 'handle'"},
		{"TVar", `f : (x: TVar<Int>) -> <> Int = 1
main : () -> <io> () = print("a")`, "E313", ref},
	} {
		path := writeTmpFile(t, "prog.clk", c.src)
		for _, cmd := range []string{"check", "run"} {
			out, errOut, code := runClank(t, cmd, path)
			got := out + errOut
			if code == 0 || !strings.Contains(got, c.code) || !strings.Contains(got, "'"+c.name+"' does not exist") || !strings.Contains(got, c.want) {
				t.Errorf("%s %s: exit %d, %s", cmd, c.name, code, got)
			}
			if n := strings.Count(got, "does not exist"); n != 1 {
				t.Errorf("%s %s: %d messages: %s", cmd, c.name, n, got)
			}
		}
	}
	if out, errOut, code := runClank(t, "doc", "show", "col.zip"); code == 0 || !strings.Contains(out+errOut, "use 'zip'") {
		t.Errorf("doc show: exit %d, %s%s", code, out, errOut)
	}
}

// Programs can use the removed names for their own things.
func TestRemovedNamesAreFree(t *testing.T) {
	expectOutput(t, `
type TVar<A> = TVar(A)
retry : (n: Int, f: () -> <E, exn> A) -> <E, exn> A =
  handle f() { return x -> x, raise e resume _ -> if n > 1 then retry(n - 1, f) else raise(e) }
or-else : (a: Int, b: Int) -> <> Int = if a > 0 then a else b
unwrap : (v: TVar<Int>) -> <> Int = match v { TVar(n) => n }
main : () -> <io, exn> () = {
  let tries = ref-new(0)
  let col = {zip: "84101", rev: 3}
  let n = retry(3, fn() => { let n = ref-modify(tries, fn(k) => k + 1) if n < 3 then raise("again") else n })
  print("${n} ${or-else(0, 2)} ${unwrap(TVar(5))} ${col.zip} ${col.rev}")
}
`, "3 2 5 84101 3")
}

func TestListFunctionsKept(t *testing.T) {
	expectOutput(t, `
main : () -> <io> () = {
  print(show(rev([1, 2, 3])))
  print(show(zip([1, 2, 3], ["a", "b"])))
  print(show(flat-map([1, 2], fn(x) => [x, x * 10])))
  print(show([1, 2] |> rev |> zip(["a", "b"])))
}
`, "[3, 2, 1]\n[(1, a), (2, b)]\n[1, 10, 2, 20]\n[(2, a), (1, b)]")
}
