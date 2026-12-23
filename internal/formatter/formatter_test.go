package formatter

import (
	"errors"
	"strings"
	"testing"
)

// check formats src, compares, and confirms a second pass changes nothing.
func check(t *testing.T, src, want string) {
	t.Helper()
	got, err := Format(src)
	if err != nil {
		t.Fatalf("Format: %v\nsource:\n%s", err, src)
	}
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	again, err := Format(got)
	if err != nil || again != got {
		t.Errorf("not idempotent (%v):\n%s", err, again)
	}
}

// expr checks the layout of a one-line expression.
func expr(t *testing.T, src, want string) {
	t.Helper()
	check(t, "x : () -> <> Int = "+src+"\n", "x : () -> <> Int = "+want+"\n")
}

func TestFormat_KeepsCommentsInPlace(t *testing.T) {
	check(t, `# header

# about main
main : () -> <io> () = {
      # first step
      let x = 1   # trailing, with a "quote"
      match x {
         # zero
         0 => print("zero") # z

         # the rest
         _ => {
            print("a")
            # end of block
         }
         # end of match
      }
      # end of body
}
# about xs
xs : () -> <> [Int] =
  [
    1, # one
    # two is missing
    3
  ]
  # still about xs
# the end
`, `# header

# about main
main : () -> <io> () = {
  # first step
  let x = 1   # trailing, with a "quote"
  match x {
    # zero
    0 => print("zero") # z

    # the rest
    _ => {
      print("a")
      # end of block
    }
    # end of match
  }
  # end of body
}

# about xs
xs : () -> <> [Int] =
  [
    1, # one
    # two is missing
    3
  ]
  # still about xs

# the end
`)
}

func TestFormat_KeepsTrailingCommentsAligned(t *testing.T) {
	check(t, `f : (n: Int) -> <> Int =
  match n {
    0 => 1           # none
    1000 => 2        # many
    _ => 3           # some
  }
`, `f : (n: Int) -> <> Int =
  match n {
    0    => 1        # none
    1000 => 2        # many
    _    => 3        # some
  }
`)
}

func TestFormat_KeepsStringsAsWritten(t *testing.T) {
	check(t, `f : (n: Int) -> <> Str = "a  ${show( n+1 )} \"b\" \u{41} # no" ++ "${"in ${show(n)}"}"
`, `f : (n: Int) -> <> Str = "a  ${show( n+1 )} \"b\" \u{41} # no" ++ "${"in ${show(n)}"}"
`)
}

func TestFormat_KeepsMultilineStringContents(t *testing.T) {
	src := "f : () -> <> Str = \"one\n      two  \n\n\n  three\"\n"
	check(t, src, src)
}

func TestFormat_NestedIndentation(t *testing.T) {
	check(t, `f : (n: Int) -> <> [Int] =
      if n < 0 then
          []
      else
          range(0, n)
              |> map(fn(x) => {
                  let y = x * 2
                  y + 1
              })
              |> filter(fn(x) => x > 3)
`, `f : (n: Int) -> <> [Int] =
  if n < 0 then
    []
  else
    range(0, n)
      |> map(fn(x) => {
        let y = x * 2
        y + 1
      })
      |> filter(fn(x) => x > 3)
`)
}

func TestFormat_BracketsIndentEvenWhenFlat(t *testing.T) {
	check(t, `f : () -> <> Int = {
let x = foo(
1,
{
a: 2
})
x
}
`, `f : () -> <> Int = {
  let x = foo(
    1,
    {
      a: 2
    })
  x
}
`)
}

func TestFormat_BlankLines(t *testing.T) {
	check(t, `use a (x)
use b (y)
f : () -> <> Int = {

  let a = 1



  a

}
g : () -> <> Int = 1


h : () -> <> Int = 2`, `use a (x)
use b (y)

f : () -> <> Int = {
  let a = 1

  a
}

g : () -> <> Int = 1

h : () -> <> Int = 2
`)
}

func TestFormat_LongSignature(t *testing.T) {
	check(t, `long-function-name : (first-parameter: Str, second: (Int, Int), third: (Int -> Bool)) -> <> Str =
  "x"
`, `long-function-name : (
  first-parameter: Str,
  second: (Int, Int),
  third: (Int -> Bool)
) -> <> Str =
  "x"
`)
}

func TestFormat_SortsImports(t *testing.T) {
	check(t, "use std (Zebra, Mid as A, Alpha)\n", "use std (Alpha, Mid as A, Zebra)\n")
	check(t, "use std (\n  b, # why\n  a\n)\n", "use std (\n  b, # why\n  a\n)\n")
}

func TestFormat_MatchAlignment(t *testing.T) {
	check(t, `f : (s: Shape) -> <> Int =
  match s {
    Circle(r) => r
    Rect(w, h) =>
      match w { 0 => h _ => w }
    Named({name: n}) => list-len(map(fn(x) => x))
    _ => 0
  }
`, `f : (s: Shape) -> <> Int =
  match s {
    Circle(r)        => r
    Rect(w, h)       =>
      match w { 0 => h _ => w }
    Named({name: n}) => list-len(map(fn(x) => x))
    _                => 0
  }
`)
}

func TestFormat_Spacing(t *testing.T) {
	expr(t, `1+2 *3`, `1 + 2 * 3`)
	expr(t, `( 1  + 2 )*3`, `(1 + 2) * 3`)
	expr(t, `f( 1,2 ,-3 )`, `f(1, 2, -3)`)
	expr(t, `a - -b`, `a - -b`)
	expr(t, `if !a&&b then -1 else 2`, `if !a && b then -1 else 2`)
	expr(t, `xs|>map(fn (x)=>x%2==0)`, `xs |> map(fn(x) => x % 2 == 0)`)
	expr(t, `{a:1, b: "s"++t}.a`, `{a: 1, b: "s" ++ t}.a`)
	expr(t, `{r|a: 1}`, `{r | a: 1}`)
	expr(t, `match n{ [] => 1 [x, ..rest] => 2 }`, `match n { [] => 1 [x, ..rest] => 2 }`)
	expr(t, `[ ]`, `[]`)
	expr(t, `1..10`, `1..10`)
	expr(t, `1.50`, `1.50`)
}

func TestFormat_Types(t *testing.T) {
	for _, src := range []string{
		"type Color = Red | Green | Blue\n",
		"pub type Tree<a> = Leaf | Node(Tree<a>, a, Tree<a>)\n  deriving (Show, Eq)\n",
		"f : (x: Int{v > 0}, r: {name: Str | r}, b: &Int) -> <io> Option<Int> = g\n",
		"f : (g: (Int -> <io> Str)) -> <io, exn> Str = g(1)\n",
		"effect log {\n  info : Str -> (),\n  warn : Str -> ()\n}\n",
		"effect alias net = <io, exn>\n",
	} {
		check(t, src, src)
	}
}

func TestFormat_EdgeInputs(t *testing.T) {
	check(t, "", "")
	check(t, "\n\n", "")
	check(t, "# only a comment", "# only a comment\n")
	check(t, "\xef\xbb\xbff : () -> <> Int = 1\r\n# c\r\n", "f : () -> <> Int = 1\r\n\r\n# c\r\n")
}

func TestFormat_ReportsSyntaxErrors(t *testing.T) {
	_, err := Format("f = = 1\n")
	if err == nil || errors.Is(err, ErrUnsafe) {
		t.Errorf("expected a parse error, got %v", err)
	}
}

func TestSameProgram_CatchesDamage(t *testing.T) {
	base := "use a (x, y)\n# note\nf : () -> <> Int = 1 + 2\n"
	load := func(src string) *file {
		f, err := read(src)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	same := "use a (y, x)\n\n\n# note\nf : () -> <> Int =\n  1 + 2\n"
	if !sameProgram(load(base), load(same)) {
		t.Error("layout and import order should not matter")
	}
	for _, damaged := range []string{
		strings.Replace(base, "# note\n", "", 1),
		strings.Replace(base, "note", "nota", 1),
		strings.Replace(base, "1 + 2", "1 + 3", 1),
		strings.Replace(base, "1 + 2", "2 + 1", 1),
		strings.Replace(base, "x, y", "x", 1),
	} {
		if sameProgram(load(base), load(damaged)) {
			t.Errorf("damage not noticed:\n%s", damaged)
		}
	}
}
