package clank_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A partial or over-application is an ordinary call: an effect performed in
// it can be resumed.
func TestResumeThroughCurriedCalls(t *testing.T) {
	expectOutput(t, `
effect Ask { ask : Int -> Int }
f : (a: Int, b: Int) -> <Ask> Int = { let r = perform ask(a) r + b }
mk : (a: Int) -> <> (Int -> <Ask> Int) = fn(b) => { let r = perform ask(a) r + b }
tail : (g: Int -> <Ask> Int) -> <Ask> Int = g(2)
main : () -> <io> () = {
  let g = f(1)
  print(show(handle g(2) { return v -> v, ask n resume k -> k(n * 10) }))
  print(show(handle tail(g) { return v -> v, ask n resume k -> k(n * 10) }))
  print(show(handle mk(1, 2) { return v -> v, ask n resume k -> k(n * 10) }))
}
`, "12\n12\n12")
}

func TestOverApplication(t *testing.T) {
	expectOutput(t, `
add3 : (a: Int) -> <> (Int -> <> (Int -> <> Int)) = fn(b) => fn(c) => a * 100 + b * 10 + c
g : (x: Int) -> <> (Int -> Int) = {
  let y = handle raise("a") { return v -> v, raise _ resume _ -> x }
  fn(z) => y + z
}
t : (f: Int -> Int -> Int) -> <> Int = f(3, 4)
u : (f: Int -> Int -> Int -> Int) -> <> Int = f(1, 2, 3)
main : () -> <io> () = {
  print(show(t(g)))
  print(show(add3(1, 2, 3)))
  print(show(u(add3)))
  print(show(map([1, 2], add3(1, 2))))
}
`, "7\n123\n123\n[121, 122]")
}

func TestPartialBuiltins(t *testing.T) {
	expectOutput(t, `
type P = P(Int, Int)
main : () -> <io> () = {
  print(show(map([1, 2], add(1))))
  let f = split("a,b")
  print(show(f(",")))
  let col = [3, 4]
  print(show(map(col, math.max(4))))
  print(show(map([1, 2], Some)))
  print(show(map([1, 2], P(3))))
  print(show(map([1, 3], cmp(2))))
  let m = map([1, 2])
  print(show(m(fn(x) => x * 2)))
}
`, "[2, 3]\n[a, b]\n[4, 4]\n[Some(1), Some(2)]\n[P(3, 1), P(3, 2)]\n[Gt, Lt]\n[2, 4]")
}

// Locals named after a module do not hide the module's functions.
func TestLocalsNamedLikeModules(t *testing.T) {
	expectOutput(t, `
up : (str: Str) -> <> Str = str.up(str)
main : () -> <io, exn> () = {
  let json = json.dec("{\"a\":1}")
  match json.get(json, "a") { Some(x) => print(show(x)), None => () }
  print(up("x"))
}
`, "1\nX")
}

// A source that raises stops everything reading from it: no callback runs on
// a partial chunk, and later code sees a clean machine.
func TestRaiseBehindBufferingIterators(t *testing.T) {
	const prelude = `
src : () -> <> Any = iter.map(iter.of([1, 2, 3]), fn(x) => if x == 3 then raise("boom") else x)
`
	program := func(body string) string {
		return strings.Replace(prelude, "src : () -> <>", "src : () -> <exn>", 1) + "main : () -> <io, exn> () = {\n" + body + "\n}\n"
	}
	expectOutput(t, program(`
  let r = handle {
    handle iter.each(iter.chunk(src(), 5), fn(c) => raise("second")) { return _ -> 1, raise m resume _ -> 2 }
  } { return v -> v, raise m resume _ -> 3 }
  print(show([10, 20, r, len(col.rev([1, 2]))]))`), "[10, 20, 2, 2]")
	expectOutput(t, program(`
  print(handle {
    iter.each(iter.chunk(src(), 5), fn(c) => handle raise("in") { return _ -> print("a"), raise m resume _ -> print("b") })
    "done"
  } { return v -> v, raise m resume _ -> "caught ${m}" })`), "caught boom")
	expectOutput(t, program(`
  print(handle {
    let _ = for c in iter.chunk(src(), 5) do { print("body") c }
    "done"
  } { return v -> v, raise m resume _ -> "caught ${m}" })`), "caught boom")
	expectOutput(t, program(`
  print(handle {
    iter.each(iter.cycle(src()), fn(x) => print(show(x)))
    "done"
  } { return v -> v, raise m resume _ -> "caught ${m}" })`), "1\n2\ncaught boom")
}

// Effect operations and interface methods named like an operator's builtin
// do not capture the operator.
func TestOperatorsAreNotCaptured(t *testing.T) {
	expectOutput(t, `
effect Cnt { sub : Int -> Int }
interface Num { add : (Self, Self) -> <> Self }
show : (x: Int) -> <> Str = "mine"
main : () -> <io> () = {
  let r = handle { let s = 10 - 3 s } { return v -> v, sub n resume k -> k(0) }
  print("${r}")
  print("${1 + 2} ${[1]}")
  print("${for i in 0..3 do i}")
  print(show(1))
}
`, "7\n3 [1]\n[0, 1, 2]\nmine")
}

func TestOperatorsUseDerivedInterfaces(t *testing.T) {
	expectOutput(t, `
type P = P(Int) deriving (Show, Eq)
type Q = Q(Int)
impl Show for Q { show = fn(q) => "a Q" }
impl Eq for Q { eq = fn(a, b) => true }
main : () -> <io> () = {
  print("${Q(1)} ${P(2)}")
  print(show(Q(1) == Q(2)))
  print(show(P(1) == P(2)))
}
`, "a Q P(2)\ntrue\nfalse")
}

// Whoever pulls from an iterator runs its callbacks, so a raise reaches that
// task's handlers.
func TestIteratorsAcrossTasks(t *testing.T) {
	expectOutput(t, `
main : () -> <io, exn, async> () = {
  let ten = fn() => iter.map(iter.of([1, 2, 3]), fn(x) => x * 10)
  print(show(iter.collect(await(spawn(ten)))))
  let bad = fn() => iter.map(iter.of([1, 2, 3]), fn(x) => if x == 2 then raise("boom") else x)
  print(show(handle {
    let it = bad()
    await(spawn(fn() => iter.sum(it) + 0))
  } { return x -> x, raise m resume _ -> 0 - 1 }))
  let it = bad()
  print(show(await(spawn(fn() => handle iter.sum(it) { return x -> x, raise m resume _ -> 0 - 5 }))))
}
`, "[10, 20, 30]\n-1\n-5")
}

func TestIteratorUsedWhileCreatorRuns(t *testing.T) {
	expectOutput(t, `
main : () -> <io, exn, async> () = {
  let it = iter.map(iter.range(1, 3000), fn(x) => x + 1)
  let f = spawn(fn() => iter.sum(it))
  let mine = fold(map(range(1, 3000), fn(x) => x * 2), 0, fn(a, x) => a + x)
  print(show(await(f)))
  print(show(mine))
}
`, "4504500\n9003000")
}

func TestOrElseAbandonsItsFirstBranch(t *testing.T) {
	expectOutput(t, `
main : () -> <io, async, exn> () = {
  let v = handle or-else(fn() => { let a = retry() print("ran past retry") 1 }, fn() => 2) { return x -> x }
  print(show(v))
  let w = handle or-else(
    fn() => handle retry() { return _ -> 0, raise _ resume _ -> 1 },
    fn() => raise("alt")
  ) { return x -> x, raise _ resume _ -> 77 }
  print(show(w))
}
`, "2\n77")
}

func TestExitInsideOrElse(t *testing.T) {
	stdout, _, code := checkAndRun(t, `
main : () -> <io, async, exn> () = {
  let v = or-else(fn() => { proc.exit(3) 1 }, fn() => { print("alternative") 2 })
  print(show(v))
}
`)
	if code != 3 || stdout != "" {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
}

// Locals bound before an effect in a called function survive the resume.
func TestLocalsSurviveResume(t *testing.T) {
	expectOutput(t, `
effect Ask { ask : Int -> Int }
f : (n: Int) -> <Ask> Int = perform ask(n)
main : () -> <io> () = {
  let r = handle { let a = 5 let b = f(1) let c = f(a) a + b + c } { return v -> v, ask n resume k -> { let a = 100 k(n * 2) } }
  print(show(r))
}
`, "17")
}

// A tail call to a builtin whose callback handled a raise still returns.
func TestTailCallAfterHandledRaise(t *testing.T) {
	expectOutput(t, `
safe : (xs: [Int]) -> <> [Int] =
  map(xs, fn(x) => handle (if x == 2 then raise("two") else x) { return v -> v, raise _ resume _ -> 0 })
main : () -> <io> () = {
  let ys = safe([1, 2])
  print(show(len(ys)))
  print(show(safe([2, 2, 3])))
}
`, "2\n[0, 0, 3]")
}

const implProgram = `type P = P(Int)
impl Eq for P { eq = fn(a, b) => true }
impl Show for P { show = fn(p) => "impl" }
`

// Methods behave the same called, passed around, or partly applied.
func TestImplMethodsAsValues(t *testing.T) {
	expectOutput(t, implProgram+`main : () -> <io> () = {
  print(show(filter([1, 2, 3], eq(2))))
  print(show(map([P(1)], show)))
  let same = eq
  print(show(same(P(1), P(2))))
  let ne = neq
  print(show(ne(P(1), P(2))))
  print(show(filter([P(1)], neq(P(2)))))
}
`, "[2]\n[impl]\ntrue\nfalse\n[]")
}

func TestLocalNamedLikeOwnModule(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"util.clk": "mod util\npub name : () -> <> Str = \"module\"\n",
		"main.clk": "use util as u\ntell : (u: {name: Str, id: Int}) -> <> Str = u.name ++ show(u.id)\nmain : () -> <io> () = print(tell({name: \"bob\", id: 1}) ++ u.name())\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, code := runClank(t, "run", filepath.Join(dir, "main.clk"))
	if code != 0 || strings.TrimSpace(stdout) != "bob1module" {
		t.Fatalf("exit %d: %s%s", code, stdout, stderr)
	}
}

func TestTasksShareAnIterator(t *testing.T) {
	expectOutput(t, `main : () -> <io, async> () = {
  let it = iter.range(1, 1000) |> iter.map(fn(x) => x + 1) |> iter.filter(fn(x) => x % 2 == 0)
  let ts = map([1, 2, 3, 4], fn(_) => spawn(fn() => iter.count(it)))
  print(show(col.sum(map(ts, await))))
}
`, "500")
}

func TestTailOverApplicationKeepsTheStackFlat(t *testing.T) {
	expectOutput(t, `f : (n: Int) -> <> (Int -> Int) = g(n)
g : (n: Int) -> <> (Int -> Int) = fn(acc) => if n == 0 then acc else f(n - 1, acc + 1)
main : () -> <io> () = print(show(g(100000)(0)))
`, "100000")
}

func TestImplBodiesAreChecked(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"effect": {`type T = T(Int)
impl Eq for T { eq = fn(a, b) => raise("cmp") }
main : () -> <io> () = print(show(T(1) == T(1)))
`, "E401"},
		"result": {`type T = T(Int)
impl Show for T { show = fn(t) => 1 }
main : () -> <io> () = print(show(T(1)))
`, "E307"},
		"declared effect reaches the caller": {`interface Load { load : (Self) -> <exn> Int }
impl Load for Int { load = fn(n) => raise("no") }
f : (n: Int) -> <> Int = load(n)
main : () -> <io> () = print(show(f(1)))
`, "E401"},
	} {
		t.Run(name, func(t *testing.T) {
			_, stderr, code := runClank(t, "check", writeTmpFile(t, "prog.clk", tc.src))
			if code == 0 || !strings.Contains(stderr, tc.want) {
				t.Fatalf("exit %d, stderr %q", code, stderr)
			}
		})
	}
}
