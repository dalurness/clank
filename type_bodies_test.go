package clank_test

import (
	"fmt"
	"strings"
	"testing"
)

// checkCode returns the codes `clank check` reports for a program.
func checkCode(t *testing.T, src string) string {
	t.Helper()
	stdout, stderr, _ := runClank(t, "check", writeTmpFile(t, "prog.clk", src+"\nmain : () -> <io> () = print(\"ran\")\n"))
	var codes []string
	for _, line := range strings.Split(stdout+stderr, "\n") {
		if strings.HasPrefix(line, "[E") {
			codes = append(codes, line[1:5])
		}
	}
	return strings.Join(codes, " ")
}

func TestTypeParametersStayApart(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{`f : (r: Result<A, B>) -> <> A = match r { Ok(a) => a, Err(b) => b }`, "E305"},
		{`f : (r: Result<A, B>) -> <> A = match r { Ok(a) => a, Err(_) => 0 }`, "E305"},
		{`f : (a: A, b: B) -> <> A = b`, "E307"},
		{`f : (a: A) -> <> A = 5`, "E307"},
		{`f : (c: Bool, a: A, b: B) -> <> A = if c then a else b`, "E302"},
		{`f : (a: A, b: B) -> <> [A] = [a, b]`, "E306"},
		{`f : (a: A, b: B) -> <> [A] = [a] ++ [b]`, "E307"},
		{`f : (a: A) -> <> Str = str.up(a)`, "E307"},
		{`f : (a: A, b: B) -> <> Option<A> = Some(b)`, "E307"},
		{`f : (p: (A, B)) -> <> (B, A) = match p { (a, b) => (b, a) }`, ""},
		{`f : (r: Result<A, E2>, g: A -> <E> B) -> <E> Result<B, E2> = match r { Ok(a) => Ok(g(a)), Err(e) => Err(e) }`, ""},
		{`f : (xs: [A], d: A) -> <> A = match xs { [x, .._] => x, [] => d }`, ""},
		{`f : (a: A, b: A) -> <> Bool = a == b`, ""},
		{`f : (xs: [A], g: A -> <E> K) -> <E> [(K, A)] = map(xs, fn(x) => (g(x), x))`, ""},
		{`f : (xs: [A]) -> <> Dict<A, Int> = fold(xs, dict.new(), fn(d, x) => dict.set(d, x, 1))`, ""},
		{`f : (a: A, n: Int) -> <> A = if n == 0 then a else f(a, n - 1)`, ""},
		{`f : (s: String) -> <> Int = 1`, "E313"},
		{`f : (s: Integer) -> <> Boolean = s > 1`, "E313 E313"},
	} {
		if got := checkCode(t, c.src); got != c.want {
			t.Errorf("%s\n got %q, want %q", c.src, got, c.want)
		}
	}
}

func TestRefinementsFollowBindings(t *testing.T) {
	const pos = "pos : (n: Int{v > 0}) -> <> Int = n\n"
	for _, c := range []struct{ src, want string }{
		{"f : (n: Int{v > 0}) -> <> Int = pos(n)", ""},
		{"f : (n: Int{n > 0}) -> <> Int = pos(n)", ""}, // its own name means the value too
		{"f : (x: Int) -> <> Int = if x > 0 then pos(x) else 1", ""},
		{"f : (x: Int) -> <> Int = if x > 0 then { let y = x + 1\n pos(y) } else 1", ""},
		{"f : (x: Int, y: Int{v > 0}) -> <> Int = { let x = y\n pos(x) }", ""},
		{"f : (x: Int) -> <> Int = if x > 0 then match Some(1) { Some(y) => pos(x), None => 0 } else 1", ""},
		{"f : (n: Int{v > 0}) -> <> Int = { let n = 0 - 5\n pos(n) }", "E310"},
		{"f : (x: Int, y: Int) -> <> Int = if x > 0 then { let x = y\n pos(x) } else 0", "E310"},
		{"f : (x: Int) -> <> Int = if x > 0 then { let x = x - 9\n pos(x) } else 0", "E310"},
		{"f : (x: Int, o: Option<Int>) -> <> Int = if x > 0 then match o { Some(x) => pos(x), None => 0 } else 0", "E310"},
		{"f : (n: Int{v > 0}) -> <> [Int] = map([-1], fn(n) => pos(n))", "E310"},
		{"f : (n: Int{v > 0}) -> <> [Int] = for n in [-1] do pos(n)", "E310"},
		{"f : (n: Int{v > 0}) -> <> Int = { let (n, m) = (-1, 2)\n pos(n) }", "E310"},
		{"f : (n: Int, o: Option<Int>) -> <> Int{v > 0} = if n > 0 then match o { Some(n) => n, None => 1 } else 1", "E311"},
		{"f : (n: Int{v > 0}) -> <io, exn> Int = handle raise(-1) { return x -> 1, raise n resume _ -> pos(n) }", "E310"},
	} {
		if got := checkCode(t, pos+c.src); got != c.want {
			t.Errorf("%s\n got %q, want %q", c.src, got, c.want)
		}
	}
}

func TestManyConstructors(t *testing.T) {
	const n = 700
	names, arms := make([]string, n), make([]string, n)
	for i := range names {
		names[i], arms[i] = fmt.Sprintf("C%d", i), fmt.Sprintf("C%d => %d", i, i)
	}
	expectOutput(t, "type T = "+strings.Join(names, " | ")+`
f : (t: T) -> <> Int = match t { `+strings.Join(arms, ", ")+` }
main : () -> <io> () = print(show((f(C0), f(C255), f(C699), C300, Some(1))))
`, "(0, 255, 699, C300, Some(1))")
}

// A program too large for the bytecode must not run as if it were empty.
func TestTooLargeProgramIsReported(t *testing.T) {
	tuple := "(" + strings.Repeat("1, ", 299) + "1)"
	for _, args := range [][]string{
		{"run", writeTmpFile(t, "prog.clk", "main : () -> <io> () = print(show("+tuple+"))")},
		{"eval", tuple},
	} {
		stdout, stderr, code := runClank(t, args...)
		if code == 0 || !strings.Contains(stdout+stderr, "E024") {
			t.Errorf("%s: exit code %d, output %s%s", args[0], code, stdout, stderr)
		}
	}
}

func TestForeignCommentsAreExplained(t *testing.T) {
	for _, src := range []string{"-- top\nmain : () -> <io> () = ()", "main : () -> <io> () = {\n  // note\n  ()\n}", "main : () -> <io> () = () -- done"} {
		out, errOut, code := runClank(t, "check", writeTmpFile(t, "prog.clk", src))
		if code == 0 || !strings.Contains(out+errOut, "a comment starts with #") {
			t.Errorf("%s: exit code %d, output %s%s", src, code, out, errOut)
		}
	}
	expectOutput(t, `main : () -> <io> () = print(show(5 --3))`, "8")
}
