package clank_test

import (
	"strings"
	"testing"
)

const stateEffect = `
effect st { get : () -> Int, put : Int -> () }
run : (s: Int, f: () -> <st, E> A) -> <E> A = {
  let g = handle f() {
    return x -> fn(_) => x,
    get _ resume k -> fn(s) => k(s)(s),
    put v resume k -> fn(_) => k(())(v)
  }
  g(s)
}
`

const ambEffect = "effect amb { flip : () -> Bool }\n"

func TestResumeReturnsTheHandlersResult(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"work after resuming", `
effect gen { yield : Int -> () }
main : () -> <io> () = handle { perform yield(1)  perform yield(2) } {
  return _ -> print("done"),
  yield v resume k -> { print("got ${v}")  k(())  print("after ${v}") }
}`, "got 1\ngot 2\ndone\nafter 2\nafter 1"},
		{"state", stateEffect + `
count : (n: Int) -> <st> Int = if n == 0 then perform get(()) else {
  perform put(perform get(()) + 1)
  count(n - 1)
}
main : () -> <io> () = print(show(run(5, fn() => count(5000))))`, "5005"},
		{"more than once", ambEffect + `
main : () -> <io> () = print(show(handle {
  let xs = for i in [1, 2] do if perform flip(()) then i else 0
  xs
} { return x -> [x], flip _ resume k -> k(true) ++ k(false) }))`, "[[1, 2], [1, 0], [0, 2], [0, 0]]"},
		{"kept for later", `
effect ask { q : () -> Int }
main : () -> <io> () = {
  let k = handle { let a = perform q(())  fn(b: Int) => a * b } {
    return f -> f,
    q _ resume k -> fn(n: Int) => k(n)(10)
  }
  print("${k(2)} ${k(3)}")
}`, "20 30"},
		{"inside library loops", `
effect ask { q : Int -> Int }
with10 : (f: () -> <ask, E> A) -> <E> A = handle f() { return x -> x, q n resume k -> k(n * 10) }
main : () -> <io> () = {
  print(show(with10(fn() => map([1, 2], fn(x) => perform q(x)))))
  print(show(with10(fn() => filter([1, 2, 3], fn(x) => perform q(x) > 10))))
  print(show(with10(fn() => fold([1, 2], 1, fn(a, x) => a + perform q(x)))))
  print(show(with10(fn() => flat-map([1, 2], fn(x) => [x, perform q(x)]))))
  print(show(with10(fn() => for x in [1, 2] fold acc = 0 do acc + perform q(x))))
  print(show(with10(fn() => map([1, 2], fn(x) => len(map([1, 2], fn(y) => perform q(y)))))))
}`, "[10, 20]\n[2, 3]\n31\n[1, 10, 2, 20]\n30\n[2, 2]"},
		{"nested handlers", ambEffect + `
effect ask { q : () -> Int }
main : () -> <io> () = print(show(
  handle (handle { if perform flip(()) then perform q(()) else perform q(()) + 1 } {
    return x -> [x], flip _ resume k -> k(true) ++ k(false)
  }) { return x -> x, q _ resume k -> k(7) }))`, "[7, 8]"},
		{"a raise after resuming", `
effect ask { q : () -> Int }
main : () -> <io> () = print(handle {
  handle { if perform q(()) == 1 then raise("late") else "no" } { return x -> x, q _ resume k -> k(1) ++ "!" }
} { return x -> x, raise e resume _ -> "caught " ++ e })`, "caught late"},
	} {
		t.Run(c.name, func(t *testing.T) { expectOutput(t, c.src, c.want) })
	}
}

func TestCheckerCatchesHandlerMistakes(t *testing.T) {
	st := "effect st { get : () -> Int, put : Int -> () }\n"
	for _, c := range []struct{ name, src, want string }{
		{"missing arm", st + `main : () -> <io> () = print(show(handle { perform put(1)  perform get(()) } { return x -> x, get _ resume k -> k(1) }))`, "no arm for 'put'"},
		{"effect in main", st + `main : () -> <st> Int = perform get(())`, "E403"},
		{"arm result", st + `f : () -> <st> Int = handle perform get(()) { return x -> x, get _ resume _ -> "no", put _ resume _ -> 1 }`, "the 'get' arm of the handler has type Str, expected Int"},
		{"no return arm", st + `f : () -> <> Str = handle perform get(()) { get _ resume k -> k(1), put _ resume k -> k(()) }`, "returns Int, expected Str"},
		{"resumed with the wrong type", st + `f : () -> <> Int = handle perform get(()) { return x -> x, get _ resume k -> k("s"), put _ resume k -> k(()) }`, "expected Int, got Str"},
		{"unknown operation", st + `f : () -> <> Int = handle 1 { return x -> x, gett _ resume _ -> 2 }`, "unknown effect operation 'gett'"},
		{"unknown effect", `main : () -> <oi> () = ()`, "E402"},
		{"lowercase effect variable", `ap : (f: (Int) -> <e> Int) -> <e> Int = f(1)
main : () -> <io> () = print(show(ap(fn(x) => x)))`, "write <E>"},
		{"perform of a function", `main : () -> <io> () = perform print("x")`, "not an effect operation"},
		{"callback of an unannotated lambda", "main : () -> <> () = {\n  let ap = fn(f, x) => f(x)\n  ap(print, \"x\")\n}", "E401"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, errOut, code := runClank(t, "check", writeTmpFile(t, "prog.clk", c.src))
			if code == 0 || !strings.Contains(out+errOut, c.want) {
				t.Fatalf("exit %d, want %q in:\n%s%s", code, c.want, out, errOut)
			}
		})
	}
}

func TestUnannotatedLambdaParameterTakesAnyCallback(t *testing.T) {
	expectOutput(t, `
main : () -> <io> () = {
  let ap = fn(f, x) => f(x)
  ap(print, "a")
  let twice = fn(f) => fn(x) => f(f(x))
  print("${ap(fn(n) => n + 1, 1)} ${twice(fn(n) => n * 2)(5)}")
}`, "a\n2 20")
}

func TestHandlersInUnusualPlaces(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"resumed without an argument", `
effect q { ask : () -> () }
main : () -> <io> () = handle { perform ask(())  print("after") } { return x -> x, ask _ resume k -> k() }`, "after"},
		{"recursion through the return arm", `
loop : (n: Int) -> <exn> Int = if n == 0 then 0 else handle n - 1 { return m -> loop(m), raise _ resume _ -> 0 }
main : () -> <io, exn> () = print(show(loop(50000)))`, "0"},
		{"last in a library callback", `
effect ask { q : () -> Int }
main : () -> <io> () = print(show(iter.collect(iter.map(iter.of([1, 2]), fn(x) =>
  handle x + perform q(()) { return v -> v, q _ resume k -> k(10) }))))`, "[11, 12]"},
		{"raise last in a library callback", `
main : () -> <io> () = print(show(iter.collect(iter.map(iter.of([1, 2]), fn(x) =>
  handle (if x == 1 then raise("no") else x) { return v -> v, raise _ resume _ -> 0 }))))`, "[0, 2]"},
		{"resumed from several tasks", `
effect amb { pick : () -> Int }
main : () -> <io, async> () = print(show(handle map([1, 2, 3], fn(x) => if x == 2 then perform pick(()) else x) {
  return x -> [x],
  pick _ resume k -> flat-map(for j in [7, 8, 9] do spawn(fn() => k(j)), fn(t) => await(t))
}))`, "[[1, 7, 3], [1, 8, 3], [1, 9, 3]]"},
	} {
		t.Run(c.name, func(t *testing.T) { expectOutput(t, c.src, c.want) })
	}
}

func TestEffectsOfReturnedFunctions(t *testing.T) {
	ask := "effect ask { q : () -> Int }\n"
	for _, c := range []struct{ name, src string }{
		{"a lambda around a callback", `main : () -> <> () = { let ap = fn(f) => fn(x) => f(x)  ap(print)("leak") }`},
		{"kept in a let", `main : () -> <> () = { let ap = fn(f) => { let r = fn(x) => f(x)  r }  ap(print)("leak") }`},
		{"partial application", ask + `main : () -> <io> () = { let ap = fn(f, x) => f(x)  print(show(ap(fn(x, y) => x + y + perform q(()), 1)(2))) }`},
		{"annotated", ask + `ap : (f: (Int) -> <E> Int) -> <> ((Int) -> <E> Int) = fn(x) => f(x)
main : () -> <io> () = print(show(ap(fn(x) => perform q(()))(1)))`},
		{"the continuation", ask + `effect log { say : Str -> () }
main : () -> <io> () = {
  let g = handle (handle { let a = perform q(())  perform say("x")  a } {
    return x -> fn(s: Int) => x, q _ resume k -> fn(s: Int) => k(s)(s)
  }) { return f -> f, say s resume k -> k(()) }
  print(show(g(3)))
}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, errOut, code := runClank(t, "check", writeTmpFile(t, "prog.clk", c.src))
			if code == 0 || !strings.Contains(out+errOut, "E401") {
				t.Fatalf("exit %d, want E401 in:\n%s%s", code, out, errOut)
			}
		})
	}
}
