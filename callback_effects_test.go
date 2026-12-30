package clank_test

import (
	"strings"
	"testing"
)

// checkAndRun requires a program to pass the checker, then runs it.
func checkAndRun(t *testing.T, src string) (stdout, stderr string, code int) {
	t.Helper()
	path := writeTmpFile(t, "prog.clk", src)
	if out, errOut, rc := runClank(t, "check", path); rc != 0 {
		t.Fatalf("check failed: %s%s", out, errOut)
	}
	return runClank(t, "run", path)
}

func expectOutput(t *testing.T, src, want string) {
	t.Helper()
	stdout, stderr, code := checkAndRun(t, src)
	if code != 0 || strings.TrimSpace(stdout) != strings.TrimSpace(want) {
		t.Fatalf("exit %d\ngot:\n%s%s\nwant:\n%s", code, stdout, stderr, want)
	}
}

// A raise inside a library callback stops the library function: the handler's
// value is the result, and the callback is not run on the remaining items.
func TestRaiseInsideCallbacks(t *testing.T) {
	expectOutput(t, `
bad : (x: Int) -> <io, exn> Int = {
  print("visit " ++ show(x))
  if x == 2 then raise("boom") else x
}
try : (f: () -> <io, exn> [Int]) -> <io> () =
  print(handle show(f()) { return v -> v, raise e resume _ -> "caught " ++ e })
main : () -> <io> () = {
  try(fn() => map([1, 2, 3], bad))
  try(fn() => col.scan([1, 2, 3], 0, fn(a, x) => a + bad(x)))
  try(fn() => [iter.fold(iter.of([1, 2, 3]), 0, fn(a, x) => a + bad(x))])
  try(fn() => iter.collect(iter.map(iter.of([1, 2, 3]), bad)))
  try(fn() => for x in [1, 2, 3] do bad(x))
  try(fn() => for x in iter.map(iter.of([1, 2, 3]), bad) do x)
  try(fn() => [1] ++ map([5, 6], fn(x) => len(map([1, 2, 3], bad))))
}
`, strings.Repeat("visit 1\nvisit 2\ncaught boom\n", 7))
}

// A handler inside the callback leaves the library function running.
func TestHandlerInsideCallback(t *testing.T) {
	expectOutput(t, `
main : () -> <io> () =
  print(show(map([1, 2, 3], fn(x) =>
    handle map([x], fn(y) => if y == 2 then raise("boom") else y) {
      return v -> v,
      raise _ resume _ -> [0]
    })))
`, "[[1], [0], [3]]")
}

func TestUncaughtRaiseInLazyIterator(t *testing.T) {
	stdout, stderr, code := checkAndRun(t, `
main : () -> <io, exn> () =
  print(show(iter.collect(iter.map(iter.of([1, 2]), fn(x) => if x == 2 then raise("boom") else x))))
`)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "uncaught raise: boom") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestResumeIntoCallbackIsRefused(t *testing.T) {
	_, stderr, code := checkAndRun(t, `
effect ask { ask : Int -> Int }
main : () -> <io> () =
  print(show(handle col.sortby([2, 1], fn(a, b) => ask(a - b)) { return v -> v, ask x resume k -> k(x) }))
`)
	if code != 1 || !strings.Contains(stderr, "E026") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

// A program's own names win over builtins, but never change what an
// operator means.
func TestNamesThatHideBuiltins(t *testing.T) {
	expectOutput(t, `
add : (a: Int, b: Int) -> <> Int = a + b + 100
get : (a: Int) -> <> Int = a * 2
lt : (a: Int, b: Int) -> <> Str = "mine"
range : (a: Int, b: Int) -> <> [Int] = [a - b]
size : (str: Str, xs: [Int]) -> <> Int = str.len(str) + len(xs)
main : () -> <io> () = {
  print(show(add(1, 2)))
  print(show(get(4)))
  print(lt(1, 2))
  print(show(3 < 4))
  print(show(map([1, 2], fn(x) => add(x, 1))))
  print(show(range(5, 3)))
  print(show(for i in 1..=3 do i))
  print(show(size("four", [1, 2])))
  let sub = 3
  print(show(sub - 1))
}
`, "103\n8\nmine\ntrue\n[102, 103]\n[2]\n[1, 2, 3]\n6\n2")
}

func TestDottedBuiltinsAsValues(t *testing.T) {
	expectOutput(t, `
main : () -> <io> () = {
  print(show(map([" a ", "b "], str.trim)))
  let up = str.up
  print(up("x"))
}
`, "[a, b]\nX")
}

func TestRefSwapAndMixedEquality(t *testing.T) {
	expectOutput(t, `
main : () -> <io> () = {
  let r = ref-new(1)
  print(show(ref-swap(r, 2)))
  print(show(ref-read(r)))
  print(show(1 == 1.0))
  print(handle show(dt.parse("nope", "2006-01-02")) { return v -> v, raise _ resume _ -> "bad date" })
}
`, "1\n2\ntrue\nbad date")
}

// A written impl is what show, == and != use, wherever the value sits.
func TestWrittenImplsAreUsed(t *testing.T) {
	expectOutput(t, `
type Shape = Circle(Int) | Sq(Int)
interface Area { area : (Self) -> <> Int }
impl Area for Shape { area = fn(s) => match s { Circle(r) => r * 3, Sq(x) => x * x } }
impl Show for Shape { show = fn(s) => "a shape" }
impl Eq for Shape { eq = fn(a, b) => true }
main : () -> <io> () = {
  print(show(Circle(2)))
  print("${Circle(2)}")
  print(show([Circle(2)]))
  print(show(Circle(1) == Sq(2)))
  print(show(Circle(1) != Sq(2)))
  print(show([Circle(1)] == [Sq(2)]))
  print(show(area(Sq(4))))
  g()
}
type T = Shape(Int) | Other
type W = W(Shape)
g : () -> <io> () = {
  print(show(Shape(3)))
  print(show(W(Circle(1))))
  print(show(Some(Circle(1)) == Some(Sq(1))))
  print(show({a: Circle(1)}))
  print(show(map([1.0], show)))
}
`, "a shape\na shape\n[a shape]\ntrue\nfalse\ntrue\n16\nShape(3)\nW(a shape)\ntrue\n{a: a shape}\n[1.0]")
}

// Deriving on one type leaves values of other types printable.
func TestDerivingLeavesOtherTypesAlone(t *testing.T) {
	expectOutput(t, `
type Color = Red | Green deriving (Show, Eq, Ord)
main : () -> <io> () = {
  print(show(Some(1)))
  print(show(cmp(1, 2)))
  print(show(Red))
  print(show(Some(Red)))
  print(show(Red < Green))
  print(show(Some(1) == Some(1)))
}
`, "Some(1)\nLt\nRed\nSome(Red)\ntrue\ntrue")
}

func TestCallingANonFunctionIsRejected(t *testing.T) {
	path := writeTmpFile(t, "prog.clk", "f : (a: Int) -> <> Int = a\nmain : () -> <io> () = print(show(f(1)(0)))\n")
	_, stderr, code := runClank(t, "check", path)
	if code == 0 || !strings.Contains(stderr, "cannot call a value of type Int") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}
