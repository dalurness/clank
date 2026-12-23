package checker

import (
	"strings"
	"testing"
)

// Programs the checker must accept: each uses builtins the way the VM
// supports them.
func TestBuiltinTypesAccept(t *testing.T) {
	for name, src := range map[string]string{
		"loop-in-branch": "main : () -> <io> () =\n  if true then for x in [1] do for y in [2] do print(show(x)) else ()\n",
		"any-return":     "parse : (s: Str) -> <> Any =\n  if s == \"true\" then true\n  else match str.int(s) { Some(n) => n\n None => s }\nmain : () -> <> Any = parse(\"1\")\n",
		"any-params":     "same : (a: Any, b: Any) -> <> Bool = json.enc(a) == json.enc(b)\nmain : () -> <> Bool = same(1, \"x\")\n",
		"cmp": `main : () -> <io> () =
  let _ = print(show("a" < "b"))
  let _ = print(show(1 < 2.5))
  let _ = print(show((1,"a") < (1,"b")))
  print(show([1,2] >= [1]))
`,
		"cmpcb": `main : () -> <io> () =
  let xs = col.sortby(["b","a"], fn(a, b) => if a < b then -1 else 1)
  print(show(xs))
`,
		"rats": `main : () -> <io> () =
  let s = fold([1.5, 2.5], 0.0, fn(acc, x) => acc + x)
  let d = map([1.5], fn(x) => x * 2)
  let _ = print(show(head(d) == 3.0))
  let _ = print(show(col.sum([1.5, 2.0])))
  print(show(s == 4.0))
`,
		"for": `main : () -> <io, exn> () =
  let rows = json.dec("[{\"n\":1},{\"n\":2}]")
  let t = for r in rows fold acc = 0 do acc + r.n
  let _ = for (a, b) in [(1, "x")] do print("${a}${b}")
  let _ = for x in [1,2,3] if x > 1 do print(show(x))
  let _ = for x in iter.range(1, 3) do print(show(x))
  let het = map(rows, fn(r) => r.n)
  print(show(t))
`,
		"refs": `main : () -> <io> () =
  let r = ref-new(1)
  let _ = ref-write(r, 2)
  let v = ref-modify(r, fn(x) => x + 1)
  let (ok, old) = ref-cas(r, 3, 9)
  let t = tvar-new(0)
  let _ = atomically(fn() => { tvar-write(t, tvar-read(t) + 1) })
  let w = or-else(fn() => 1, fn() => 2)
  let _ = http.set-timeout(5000)
  print("${v} ${ok} ${ref-read(r)} ${tvar-read(t)} ${w}")
`,
		"opts": `unwrap : (o: Option<Int>) -> <> Int = match o { Some(x) => x
 None => 0 }
main : () -> <io> () =
  let a = unwrap(str.int("4"))
  let b = unwrap(col.nth([1,2], 1)) + unwrap(col.find([1,2], fn(x) => x > 1))
  let c = match env.get("NOPE_X") { Some(s) => s
 None => "none" }
  let r = match iter.first(iter.of([7])) { Some(x) => x
 None => 0 }
  print("${a} ${b} ${c} ${r}")
`,
		"exit": `f : (b: Bool) -> <io> Int = if b then 3 else proc.exit(2)
main : () -> <io> () = print(show(f(true)))
`,
		"rec": `main : () -> <io, exn> () =
  let r = proc.run("echo", ["hi"])
  let _ = print("${r.code} ${trim(r.stdout)}")
  let d = dt.from(0)
  print(show(d.year))
`,
		"async": `main : () -> <io, async> () =
  let (tx, rx) = channel(1)
  let _ = send(tx, 5)
  let f = spawn(fn() => 3)
  let r = select-wait([(rx, fn(v) => v + 1), (f, fn(v) => v), (100, fn(_) => 0)])
  let g = task-group(fn() => { let a = spawn(fn() => 1)  let b = spawn(fn() => 2)  await(a) + await(b) })
  print("${r} ${g}")
`,
		"exh": `type T = A(Bool) | B(Int, Int) | C
f : (t: T) -> <> Int = match t { A(true) => 1
 A(false) => 2
 B(0, _) => 3
 B(_, y) => y
 C => 0 }
g : (p: (Bool, Option<Int>)) -> <> Int = match p { (true, Some(x)) => x
 (false, _) => 0
 (_, None) => 1 }
h : (r: {a: Bool, b: Int}) -> <> Int = match r { {a: true} => 1
 {a: false, b} => b }
main : () -> <io> () = print("${f(A(false))} ${g((true, None))} ")
`,
		"anyshape": `main : () -> <io, exn> () =
  let v = json.dec("[1]")
  print(match v { [x, .._] => "list ${x}"
 {a} => "rec"
 _ => "other" })
`,
		"emptyfold": `main : () -> <io> () =
  let m = fold([("a",1),("b",2)], {}, fn(acc, p) => json.set(acc, fst(p), snd(p)))
  let l = fold([1,2], [], fn(acc, x) => cons(x, acc))
  let b = fold([3,1], None, fn(acc, x) => match acc { None => Some(x)
 Some(y) => if x < y then Some(x) else acc })
  print("${m} ${l} ${b}")
`,
		"shadow": `get : (x: Int) -> <> Int = x + 1
lt : (a: Str) -> <> Str = a
main : () -> <io> () = print("${get(1)} ${lt("q")}")
`,
		"cbio": `main : () -> <io> () =
  let _ = col.flatmap([1], fn(x) => { print("f")  [x] })
  let _ = col.any([1], fn(x) => { print("a")  true })
  let _ = col.group([1], fn(x) => { print("g")  x })
  let _ = col.scan([1], 0, fn(a, x) => { print("s")  a + x })
  let _ = iter.of([1]) |> iter.map(fn(x) => { print("m")  x }) |> iter.collect
  iter.each(iter.of([1,2]), fn(x) => print(show(x)))
`,
		"hof": `twice : (f: () -> <E> Int) -> <E> Int = f() + f()
main : () -> <io> () = print(show(twice(fn() => { print("x")  1 })))
`,
		"sum": `main : () -> <io> () = print(show(iter.sum(iter.of([1,2])) + 1))
`,
		"item": `main : () -> <io> () =
  let xs = [{name: "a", n: 1}, {name: "b", n: 2}]
  let _ = for x in xs do print(x.name)
  print(show(map(xs, fn(x) => x.n * 2)))
`,
		"ordering": `main : () -> <> Int = match cmp(1, 2) { Lt => 1
 Eq_ => 2
 Gt => 3 }
`,
		"ownoption": `type Option = Some(Int) | None
or0 : (o: Option) -> <> Int = match o { Some(x) => x
 None => 0 }
main : () -> <> Int = or0(str.int("1"))
`,
	} {
		t.Run(name, func(t *testing.T) { assertNoHardErrors(t, checkSource(t, src)) })
	}
}

// Programs the checker must reject, with the code it must report.
func TestBuiltinTypesReject(t *testing.T) {
	for name, tc := range map[string]struct{ src, code string }{
		"fn-lt": {`main : () -> <> () =
  let _ = fst < snd
  ()
`, "E205"},
		"fn-sort": {`main : () -> <> () =
  let _ = col.sort([fst])
  ()
`, "E205"},
		"lt-mix": {`main : () -> <> () =
  let _ = "a" < 1
  ()
`, "E304"},
		"for-io": {`main : () -> <> () =
  let _ = for i in [1] do print(show(i))
  ()
`, "E401"},
		"for-guard": {`main : () -> <> () =
  let _ = for i in [1] if {print("x")  true} do i
  ()
`, "E401"},
		"for-fold": {`main : () -> <> () =
  let _ = for i in [1] fold a = 0 do {print("x")  a}
  ()
`, "E401"},
		"pipe": {`main : () -> <> () =
  let _ = [1] |> map(fn(x) => print(show(x)))
  ()
`, "E401"},
		"pipe2": {`main : () -> <> () =
  "x" |> print
`, "E401"},
		"iter-each": {`main : () -> <> () =
  iter.each(iter.of([1]), fn(x) => print(show(x)))
`, "E401"},
		"iter-map": {`main : () -> <> () =
  let _ = iter.map(iter.of([1]), fn(x) => print(show(x)))
  ()
`, "E401"},
		"spawn": {`main : () -> <async> () =
  let _ = spawn(fn() => print("x"))
  ()
`, "E401"},
		"select": {`main : () -> <async> () =
  let _ = select-wait([(1, fn(_) => ()), (2, fn(_) => print("x"))])
  ()
`, "E401"},
		"orelse": {`main : () -> <> () =
  let _ = or-else(fn() => (), fn() => print("x"))
  ()
`, "E401"},
		"atom": {`main : () -> <> () =
  atomically(fn() => print("x"))
`, "E401"},
		"csv": {`main : () -> <> () =
  let _ = csv.dec("a")
  ()
`, "E401"},
		"fsw": {`main : () -> <io> () = fs.write("a","b")
`, "E401"},
		"group": {`main : () -> <> () =
  let _ = col.group([1], fn(x) => {print("a")  x})
  ()
`, "E401"},
		"nth": {`main : () -> <> () =
  let _ = col.nth([1],0) + 1
  ()
`, "E304"},
		"strint": {`main : () -> <> () =
  let _ = str.int("1") + 1
  ()
`, "E304"},
		"colsum": {`main : () -> <> () =
  let _ = col.sum(["a"])
  ()
`, "E304"},
		"field": {`main : () -> <> () =
  let _ = for x in [{a: 1}] do x.b
  ()
`, "E301"},
		"procf": {`main : () -> <io,exn> () = print(show(proc.run("a",[]).exit))
`, "E301"},
		"m-int": {`main : () -> <> () =
  let _ = match 1 { 1 => "a"
 2 => "b" }
  ()
`, "E308"},
		"m-bool": {`main : () -> <> () =
  let _ = match true { true => 1 }
  ()
`, "E308"},
		"m-opt": {`main : () -> <> () =
  let _ = match str.int("1") { Some(x) => x }
  ()
`, "E308"},
		"m-nest": {`main : () -> <> () =
  let _ = match Some(true) { Some(true) => 1
 None => 0 }
  ()
`, "E308"},
		"m-list": {`main : () -> <> () =
  let _ = match [1] { [] => 1
 [a, b, ..r] => 3 }
  ()
`, "E308"},
		"m-str": {`main : () -> <> () =
  let _ = match "a" { "a" => 1 }
  ()
`, "E308"},
		"m-let": {`main : () -> <> () =
  let (a, 1) = (1, 2)
  ()
`, "E308"},
		"m-tup": {`main : () -> <> () =
  let _ = match (1, true) { (1, _) => 1
 (_, true) => 2 }
  ()
`, "E308"},
		"arr": {`ap : (f: () -> <> Int) -> <> Int = f()
main : () -> <> () =
  let _ = ap(fn() => { let _ = map([1], fn(x) => x)  print("x")  1 })
  ()
`, "E304"},
		"brfn": {`main : () -> <> () =
  let f = if true then fn() => () else fn() => print("x")
  f()
`, "E401"},
		"eqnum": {`main : () -> <> () =
  let _ = 1 == 1.0
  ()
`, "E304"},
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

func TestNonExhaustiveMatchNamesExample(t *testing.T) {
	const prelude = "type T = A(Bool) | B(Int) | C\n"
	for match, want := range map[string]string{
		"match C { A(_) => 1 \n B(_) => 2 }":                        "missing C",
		"match C { A(true) => 1 \n B(_) => 2 }":                     "missing A(false), C",
		"match (true, C) { (true, _) => 1 \n (_, C) => 2 }":         "missing (false, A)",
		"match {a: true} { {a: true} => 1 }":                        "missing {a: false}",
		"match [1] { [x] => 1 \n [a, b, ..r] => 2 }":                "missing []",
		"match [1] { [] => 1 \n [x] => 2 }":                         "missing [_, _, .._]",
		"match [C] { [] => 1 \n [C, ..r] => 2 \n [.., B(_)] => 3 }": "missing [A], [A, .._, A]",
		"match \"a\" { \"a\" => 1 \n \"b\" => 2 }":                  "wildcard '_'",
	} {
		errs := checkSource(t, prelude+"main : () -> <> Int = "+match+"\n")
		found := false
		for _, e := range errs {
			found = found || (e.Code == codeNonExhaustive && strings.Contains(e.Message, want))
		}
		if !found {
			t.Errorf("%s\n  want %s containing %q, got %v", match, codeNonExhaustive, want, errs)
		}
	}
}
