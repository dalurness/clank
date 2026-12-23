package checker

import (
	"strings"
	"testing"
)

func TestEffectEscapesRejected(t *testing.T) {
	for name, tc := range map[string]struct{ src, code string }{
		"returned function": {`mk : () -> <> ((Str) -> <> ()) = print
main : () -> <> () = mk()("a")
`, "E307"},
		"record argument": {`ap : (r: {f: (Str) -> <> ()}) -> <> () = r.f("a")
main : () -> <> () = ap({f: print})
`, "E302"},
		"record argument, open row": {`ap : (r: {f: (Str) -> <E> ()}) -> <E> () = { let g = r.f  g("a") }
main : () -> <> () = ap({f: print})
`, "E401"},
		"callback stored as pure": {`store : (f: () -> <E> Int) -> <> [() -> <> Int] = [f]
main : () -> <> () = ()
`, "E307"},
		"undeclared E in a loop": {`each : (xs: [A], f: (A) -> <E> ()) -> <> () = {
  for x in xs do f(x)
  ()
}
main : () -> <> () = each(["a"], print)
`, "E401"},
		"undeclared F": {`both : (f: () -> <E> (), g: () -> <F> ()) -> <E> () = { f()  g() }
main : () -> <> () = both(fn() => (), fn() => print("x"))
`, "E401"},
		"both E and F reach the caller": {`both : (f: () -> <E> (), g: () -> <F> ()) -> <E, F> () = { f()  g() }
main : () -> <io> () = both(fn() => raise("x"), fn() => print("x"))
`, "E401"},
		"print beside E": {`loud : (f: () -> <E> Int) -> <E> Int = { print("x")  f() }
main : () -> <> Int = loud(fn() => 1)
`, "E401"},
		"partial builtin": {`main : () -> <> () = { let m = map(["a"])  m(print)  () }
`, "E401"},
		"record from branches": {`pick : (c: Bool) -> <> () = { let r = if c then {g: fn(s) => ()} else {g: fn(s) => print(s)}  r.g("a") }
main : () -> <io> () = pick(true)
`, "E401"},
		"pipeline": {`ap : (f: (Str) -> <> ()) -> <> () = f("a")
main : () -> <> () = print |> ap
`, "E304"},
		"sortby comparator": {`main : () -> <> [Int] = col.sortby([2, 1], fn(a, b) => a < b)
`, "E304"},
		"field of a string": {`main : () -> <> Any = { let s = "abc"  s.len }
`, "E301"},
		"field of an option": {`main : () -> <> Any = { let xs = [{a: 1}]  col.nth(xs, 0).a }
`, "E301"},
		"field hidden by a module": {`size : (str: {len: Int}) -> <> Int = str.len
main : () -> <> Int = 0
`, "E312"},
	} {
		t.Run(name, func(t *testing.T) {
			errs := checkSource(t, tc.src)
			for _, e := range errs {
				if e.Code == tc.code {
					return
				}
			}
			t.Errorf("expected %s, got %v", tc.code, errs)
		})
	}
}

func TestEffectPolymorphismAccepted(t *testing.T) {
	for name, src := range map[string]string{
		"two callbacks sharing E": `tw : (f: () -> <E> Int, g: () -> <E> Int) -> <E> Int = f() + g()
main : () -> <io, exn> Int = tw(fn() => raise("x"), fn() => { print("x")  1 })
`,
		"E and F": `both : (f: () -> <E> (), g: () -> <F> ()) -> <E, F> () = { f()  g() }
main : () -> <io, exn> () = both(fn() => raise("x"), fn() => print("x"))
`,
		"E through a loop and a helper": `each : (xs: [A], f: (A) -> <E> ()) -> <E> () = {
  for x in xs do f(x)
  ()
}
twice : (xs: [A], f: (A) -> <E> ()) -> <E> () = { each(xs, f)  each(xs, fn(x) => f(x)) }
pure : (xs: [Int]) -> <> () = twice(xs, fn(x) => ())
main : () -> <io> () = twice(["a"], print)
`,
		"handler around E": `safe : (f: () -> <E> Int) -> <E> Int = handle f() { return v -> v, raise _ resume _ -> 0 }
main : () -> <io> Int = safe(fn() => { print("x")  1 })
`,
		"alias in a callback": `effect alias Full = <io, exn>
run : (f: () -> <Full> ()) -> <Full> () = f()
main : () -> <io, exn> () = run(fn() => print("x"))
`,
		"higher order parameter": `withLog : (body: ((Str) -> <io> ()) -> <io> ()) -> <io> () = body(print)
main : () -> <io> () = withLog(fn(log) => log("x"))
`,
		"record of functions": `run : (r: {f: (Str) -> <E> ()}) -> <E> () = { let g = r.f  g("a") }
main : () -> <io> () = { run({f: print})  run({f: fn(s) => ()}) }
`,
		"polymorphic function as a value": `twice : (f: () -> <E> Int) -> <E> Int = f() + f()
main : () -> <io> () = {
  let r = map([fn() => 1], twice)
  let p = map([fn() => { print("x")  1 }], twice)
  print(show(col.sum(r) + col.sum(p)))
}
quiet : () -> <> [Int] = map([fn() => 1], twice)
`,
	} {
		t.Run(name, func(t *testing.T) {
			if errs := checkSource(t, src); len(errs) > 0 {
				t.Errorf("unexpected: %v", errs)
			}
		})
	}
}

func TestAcceptedAfterReview(t *testing.T) {
	for name, src := range map[string]string{
		"locals named like modules": `up : (str: Str) -> <> Str = str.up(str)
main : () -> <io, exn> () = {
  let json = json.dec("{\"a\":1}")
  match json.get(json, "a") { Some(x) => print(show(x)), None => () }
  let csv = "a,b"
  let rows = csv.dec(csv)
  for env in ["HOME"] do print(show(env.has(env)))
  let col = [3, 1]
  print(show(col.sort(col)))
  let http = {code: 200}
  print(show(http.code))
}
`,
		"sortby": `byAge : (a: {age: Int}, b: {age: Int}) -> <> Ordering = cmp(a.age, b.age)
main : () -> <io, exn> () = {
  print(show(col.sortby([3, 1], fn(a, b) => cmp(b, a))))
  print(show(col.sortby([3, 1], fn(a, b) => a - b)))
  print(show(col.sortby(["b", "a"], cmp)))
  print(show(col.sortby([{age: 3}, {age: 1}], byAge)))
  print(show(col.sortby(json.dec("[{\"n\":1}]"), fn(a, b) => cmp(a.n, b.n))))
  print(show([2, 1] |> fn(xs) => col.sortby(xs, cmp)))
}
`,
		"loop beside unit": `main : () -> <io, exn> () = {
  if false then print("dry") else for f in ["a"] do proc.sh("echo ${f}")
  match [1] { [] => print("none"), xs => for x in xs do fs.exists("a") }
  match [1] { xs => { let y = 1  for x in xs do x + y }, }
  if true then for x in [1] do x else ()
}
`,
		"list pattern in for": `main : () -> <io, exn> () = {
  for [name, age] in csv.dec("a,1\nb,2") do print("${name} ${age}")
  for (i, [a, b]) in [(1, ["x", "y"])] do print("${i}${a}${b}")
}
`,
	} {
		t.Run(name, func(t *testing.T) {
			if errs := checkSource(t, src); len(errs) > 0 {
				t.Errorf("unexpected: %v", errs)
			}
		})
	}
}

func TestVariableNamesInMessages(t *testing.T) {
	errs := checkSource(t, `main : () -> <> [Int] = map(3, fn(x) => x)
f : (g: (Int) -> <> Int) -> <> Int = g(1)
h : () -> <> Int = f(map)
`)
	var all []string
	for _, e := range errs {
		all = append(all, e.Message)
	}
	msg := strings.Join(all, "\n")
	if !strings.Contains(msg, "<e>") || strings.Contains(msg, "?") {
		t.Errorf("effect variables should show as e and unknown types as Any:\n%s", msg)
	}
}
