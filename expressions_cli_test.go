package clank_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMatchGuardsAndAlternatives(t *testing.T) {
	runOK(t, map[string]string{
		"shapes.clk": `
pub type Shape = Circle(Rat) | Square(Rat) | Rect(Rat, Rat) | Dot
pub type Entry = Entry(Int, Str)
limit : () -> <> Rat = 2.0
pub side : (s: Shape) -> <> Rat = match s {
  Circle(r) | Square(r) if r > limit() => limit()
  Circle(r) | Square(r) | Rect(r, _) => r
  Dot => 0.0
}
`,
		"main.clk": `
use shapes (Shape, Circle, Square, Rect, Dot, Entry, side)
size : (n: Int) -> <> Str = match n {
  0 | 1 => "tiny"
  x if x < 0 => "negative"
  x if x > 100 && x % 2 == 0 => "big and even"
  _ => "other"
}
nested : (o: Option<Result<Int, Int>>) -> <> Int = match o {
  Some(Ok(n) | Err(n)) if n > 10 => n * 2
  Some(Ok(n) | Err(n)) => n
  None => 0
}
pair : (p: (Int, Int)) -> <> Str = match p {
  (1 | 2, x) | (x, 1 | 2) => "near ${x}"
  (a, b) if a == b => "same"
  _ => "far"
}
lists : (xs: [Int]) -> <> Str = match xs {
  [] | [_] => "short"
  [1 | 2, ..rest] if len(rest) > 1 => "rest ${rest}"
  [.., 8 | 9] => "ends"
  _ => "long"
}
record : (r: {kind: Str, n: Int}) -> <> Str = match r {
  {kind: ("a" | "b"), n} if n > 1 => "ab"
  {kind: k | rest} => k ++ show(rest)
}
captured : (n: Int, ys: [Int]) -> <> [Int] = match n {
  x if len(filter(ys, fn(y) => y == x)) > 0 => map(ys, fn(y) => y + x)
  x => [x]
}
named : (e: Entry) -> <> Str = match e {
  Entry(1 | 2, name) => name
  Entry(id, _) if id > 9 => "high"
  Entry(_, _) => "?"
}
countdown : (n: Int) -> <> Int = match n { 0 => 0  x if x > 0 => countdown(x - 1)  x => x }
main : () -> <io> () = {
  print(join(map([0, 0 - 5, 102, 101], size), ","))
  print(show(map([Circle(1.5), Square(9.5), Rect(9.5, 1.0), Dot], side)))
  print(show(map([Some(Ok(11)), Some(Err(3)), Some(Err(30)), None], nested)))
  print(join(map([(1, 7), (7, 2), (5, 5), (5, 6)], pair), ","))
  print(join(map([[], [1], [2, 3, 4], [5, 9], [3, 3]], lists), ","))
  print(record({kind: "a", n: 2}) ++ "," ++ record({kind: "a", n: 1}))
  print(show(captured(3, [1, 3]) ++ captured(8, [])))
  print(join(map([Entry(2, "two"), Entry(10, ""), Entry(5, "")], named), ","))
  print(show(countdown(200000)))
}
`,
	}, `tiny,negative,big and even,other
[1.5, 2.0, 9.5, 0.0]
[22, 3, 60, 0]
near 7,near 7,same,far
short,short,rest [3, 4],ends,long
ab,a{n: 1}
[4, 6, 8]
two,high,?
0`)
}

func TestIfWithoutElse(t *testing.T) {
	runOK(t, map[string]string{"main.clk": `
check : (n: Int) -> <io, exn> () = {
  if n > 3 then raise("too big")
  print("ok ${n}")
}
loop : (n: Int) -> <io> () = if n > 0 then { if n == 5 then print("five")  loop(n - 1) }
main : () -> <io, exn> () = {
  check(1)
  print(handle { check(5)  "" } { return s -> s, raise e resume _ -> e })
  loop(100000)
  if true then
    if false then print("a") else print("inner else")
  if false then print("a")
  else if true then print("b")
  if true then for x in [1, 2] do print(show(x))
  if true then discard str.up("x")
  match 1 {
    1 => if true then print("arm")
    _ => ()
  }
  for x in [1, 2, 3] do if x > 2 then print("x${x}")
}
`}, "ok 1\ntoo big\nfive\ninner else\nb\n1\n2\narm\nx3")
}

func TestConstructorPatternsInLet(t *testing.T) {
	runOK(t, map[string]string{
		"book.clk": `
pub type Entry = Entry(Int, Str)
pub first : () -> <> Entry = Entry(4, "four")
`,
		"main.clk": `
use book (Entry, first)
type Switch = On | Off
sum : (e: Entry) -> <> Int = let Entry(n, _) = e in n + 1
main : () -> <io> () = {
  let Entry(id, name) = first()
  let (Entry(a, _), {e: Entry(b, _)}) = (Entry(1, ""), {e: Entry(2, "")})
  let [..all] = [a, b]
  let Ok(v) | Err(v) = if id > 9 then Ok(1) else Err(2)
  let On | Off = if id > 9 then On else Off
  let g = fn(p: Result<(Int) -> <> Int, (Int) -> <io> Int>) => match p { Err(h) | Ok(h) => h(1) }
  g(Err(fn(x) => { print("effect ${x}")  x }))
  let f = fn(e) => { let Entry(n, _) = e  n + id }
  for Entry(n, _) in [Entry(7, "")] do print(show(n))
  print("${id} ${name} ${all} ${v} ${f(first())} ${sum(first())}")
}
`}, "effect 1\n7\n4 four [1, 2] 2 8 5")
}

func TestExpressionAndPatternErrors(t *testing.T) {
	const c = "type Color = Red | Blue | Mix(Int)\ntype User = {n: Int}\n"
	body := func(s string) string { return c + "main : () -> <io, exn> () = {\n" + s + "\n}\n" }
	for name, tc := range map[string]struct {
		src   string
		parts []string
	}{
		"let that can fail":             {body("let Some(x) = Some(1)\nprint(show(x))"), []string{"E308", "missing None"}},
		"let list that can fail":        {body("let [a] = [1]\nprint(show(a))"), []string{"E308"}},
		"let constructor name":          {body("let Red = Blue\n()"), []string{"E317", "constructor of Color"}},
		"value without else":            {body("if true then 5"), []string{"E302", "without else", "Int"}},
		"value into Any":                {c + "f : (b: Bool) -> <> Any = if b then 5\nmain : () -> <> () = ()", []string{"E302"}},
		"indented statements":           {body("  if true then\n    print(\"a\")\n    print(\"b\")"), []string{"E100", "braces"}},
		"indented under if":             {body("  if true then print(\"a\")\n    print(\"b\")"), []string{"E100", "braces"}},
		"indented under else if":        {body("  if true then print(\"a\")\n  else if true then print(\"a\")\n    print(\"b\")"), []string{"E100", "braces"}},
		"indented under one-line chain": {body("  if false then print(\"a\") else if false then print(\"b\")\n    print(\"c\")"), []string{"E100", "braces"}},
		"indented under for":            {body("  for i in [1] do if i > 1 then print(\"b\")\n    print(\"c\")"), []string{"E100", "braces"}},
		"effect of one alternative": {c + `f : (p: Result<(Int) -> <> Int, (Int) -> <io> Int>) -> <> Int = match p { Ok(g) | Err(g) => g(1) }
main : () -> <> () = ()`, []string{"E401", "io"}},
		"effect of the other alternative": {c + `f : (p: Result<(Int) -> <> Int, (Int) -> <io> Int>) -> <> Int = match p { Err(g) | Ok(g) => g(1) }
main : () -> <> () = ()`, []string{"E401", "io"}},
		"effect variable of one alternative": {c + `f : (p: Result<(Int) -> <E> Int, (Int) -> <F> Int>) -> <E> Int = match p { Ok(g) | Err(g) => g(1) }
main : () -> <> () = ()`, []string{"E401", "F"}},
		"effect in condition and let": {c + `f : (p: Result<(Int) -> <> Int, (Int) -> <io> Int>) -> <> Int = { let Ok(g) | Err(g) = p  match 1 { n if g(n) > 0 => 1  _ => 2 } }
main : () -> <> () = ()`, []string{"E401", "io"}},
		"let as then":          {body("  if true then\n    let x = 1\n    print(show(x))"), []string{"E100", "braces"}},
		"only guarded arms":    {body("match 3 { x if x > 1 => () }"), []string{"E308", "arm with 'if' covers nothing"}},
		"guarded constructor":  {body("match Red { Red if true => ()  Red => ()  Blue => ()  Mix(n) if n > 1 => () }"), []string{"E308", "missing Mix"}},
		"alternatives missing": {body("match Red { Red | Mix(1 | 2) => () }"), []string{"E308", "missing Blue, Mix(_)"}},
		"guard type":           {body("match 3 { x if x => ()  _ => () }"), []string{"E301", "must be Bool, got Int"}},
		"guard effect":         {c + "f : (n: Int) -> <> Int = match n { x if raise(\"x\") => 1  _ => 2 }\nmain : () -> <> () = ()", []string{"E401", "exn"}},
		"names differ":         {body("match Red { Mix(x) | Red => ()  Blue => () }"), []string{"E316", "'x'"}},
		"later name differs":   {body("match Red { Red | Mix(x) => ()  Blue => () }"), []string{"E316", "'x'"}},
		"types differ":         {body("match (1, \"a\") { (x, _) | (_, x) => () }"), []string{"E316", "Int vs Str"}},
		"field alternatives":   {body("match {k: Red} { {k: Red | Blue} => ()  _ => () }"), []string{"E100", "parentheses"}},
		"guard uses up affine": {c + `affine type H = H(Int)
used : (h: H) -> <> Bool = match h { H(_) => true }
f : (h: H) -> <> Int = match 1 { n if used(h) => { discard h  1 }  _ => { discard h  2 } }
main : () -> <> () = ()`, []string{"E604", "&h"}},
	} {
		t.Run(name, func(t *testing.T) { checkFails(t, map[string]string{"main.clk": tc.src}, tc.parts...) })
	}
}

func TestLintAndFormatNewPatterns(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"book.clk": "pub type Entry = Entry(Int)\npub type Tag = Tag(Int)\n",
		"main.clk": `use book (Entry, Tag)

main : () -> <io> () = {
  let Entry(n) = Entry(3)
  match (n, 1) {
    (a, b) if a > b => print("guard use")
    (1, c) | (c, 1) => print(show(c))
    (unused, 1) | (1, unused) => ()
    x if false => ()
    _ => ()
  }
  for Tag(k) in [] do print(show(k))
}
`})
	entry := filepath.Join(dir, "main.clk")
	out, errOut, _ := runClank(t, "lint", entry)
	all := out + errOut
	if strings.Contains(all, "W104") || strings.Contains(all, "W101") || strings.Count(all, "'unused'") != 1 || strings.Count(all, "W100") != 2 {
		t.Errorf("lint: %s", all)
	}
	if _, errOut, code := runClank(t, "fmt", entry); code != 0 {
		t.Fatalf("fmt: %s", errOut)
	}
	got, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	if want := "    (1, c) | (c, 1)           => print(show(c))\n"; !strings.Contains(string(got), want) {
		t.Errorf("arms not aligned:\n%s", got)
	}
}
