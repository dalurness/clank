package clank_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeProject writes files into a new directory and returns it.
func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Every file keeps its own functions, whatever other files call theirs.
func TestModulesKeepTheirOwnFunctions(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"utils.clk": `
helper : () -> <> Str = "utils"
get : (n: Int) -> <> Int = n + 1000
pub f : () -> <> Str = helper() ++ show(get(1))
pub add : (a: Int, b: Int) -> <> Int = a + b + 100
main : () -> <io> () = print("never the entry point")
`,
		"sub/deep.clk": `
use utils (f as below)
helper : () -> <> Str = "deep"
pub type Color = Red | Blue(Int)
pub f : () -> <> Str = helper() ++ "/" ++ below()
pub shade : (c: Color) -> <> Int = match c { Red => 0, Blue(n) => n }
`,
		"main.clk": `
use utils (add)
use utils as u
use sub.deep (f, Color, shade)
helper : () -> <> Str = "main"
main : () -> <io> () = {
  print(helper())
  print(u.f())
  print(f())
  print(show(add(1, 2)) ++ " " ++ show(1 + 2))
  print(show(map([1, 2], fn(x) => u.add(x, 0))))
  print(show(shade(Blue(3))))
  let f = fn(x) => x * 2
  print(show(f(4)))
}
`,
	})
	entry := filepath.Join(dir, "main.clk")
	if out, errOut, code := runClank(t, "check", entry); code != 0 {
		t.Fatalf("check: %s%s", out, errOut)
	}
	out, errOut, _ := runClank(t, "run", entry)
	want := "main\nutils1001\ndeep/utils1001\n103 3\n[101, 102]\n3\n8\n"
	if out != want {
		t.Errorf("got:\n%s%s\nwant:\n%s", out, errOut, want)
	}

	out, errOut, _ = runClank(t, "eval", "--file", entry, "helper() ++ f()")
	if strings.TrimSpace(out) != "maindeep/utils1001" {
		t.Errorf("eval --file: %s%s", out, errOut)
	}
}

func TestModuleFunctionsNeedAnImport(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"utils.clk": "secret : () -> <> Int = 1\npub f : () -> <> Int = secret()\n",
		"main.clk":  "use utils (f)\nmain : () -> <io> () = print(show(f() + secret()))\n",
	})
	_, errOut, code := runClank(t, "check", filepath.Join(dir, "main.clk"))
	if code == 0 || !strings.Contains(errOut, "unbound variable 'secret'") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

// Linked names never reach the user.
func TestModuleErrorsShowSourceNames(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"bad.clk":   "pub f : () -> <> Int = \"x\"\n",
		"main.clk":  "use bad (f)\nmain : () -> <io> () = print(show(f()))\n",
		"boom.clk":  "pub f : (n: Int) -> <> Int = 1 / n + 1\n",
		"main2.clk": "use boom (f)\nmain : () -> <io> () = print(show(f(0) + 1))\n",
	})
	_, errOut, _ := runClank(t, "check", filepath.Join(dir, "main.clk"))
	if !strings.Contains(errOut, "function 'f' returns Str") || !strings.Contains(errOut, "bad.clk:1") {
		t.Errorf("type error: %s", errOut)
	}
	_, errOut, _ = runClank(t, "run", filepath.Join(dir, "main2.clk"))
	if !strings.Contains(errOut, "(in f)") || strings.Contains(errOut, "::") {
		t.Errorf("trap: %s", errOut)
	}
}

// runOK checks and runs a project's main.clk.
func runOK(t *testing.T, files map[string]string, want string) {
	t.Helper()
	entry := filepath.Join(writeProject(t, files), "main.clk")
	if out, errOut, code := runClank(t, "check", entry); code != 0 {
		t.Fatalf("check: %s%s", out, errOut)
	}
	if out, errOut, _ := runClank(t, "run", entry); strings.TrimSpace(out) != want {
		t.Errorf("got:\n%s%s\nwant:\n%s", out, errOut, want)
	}
}

// checkFails expects check to refuse main.clk with every part, and never to
// mention a linked name.
func checkFails(t *testing.T, files map[string]string, parts ...string) {
	t.Helper()
	_, errOut, code := runClank(t, "check", filepath.Join(writeProject(t, files), "main.clk"))
	if code == 0 || strings.Contains(errOut, "::") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	for _, part := range parts {
		if !strings.Contains(errOut, part) {
			t.Errorf("should mention %q: %s", part, errOut)
		}
	}
}

// A name means the builtin wherever the file itself doesn't say otherwise.
func TestBuiltinsMeanTheSameInEveryFile(t *testing.T) {
	runOK(t, map[string]string{
		"lib.clk": `
effect store { head : Int -> Int }
trim : (s: Str) -> <> Str = "LIB:" ++ s
pub get : (x: Int) -> <> Int = x
pub len : (xs: [Int]) -> <> Int = 999
pub clean : (s: Str) -> <> Str = trim(s)
`,
		"other.clk": `
pub neat : (s: Str) -> <> Str = trim(s)
pub size : (xs: [Int]) -> <> Int = len(xs)
pub first : (xs: [[Int]]) -> <> [Int] = map(xs, head)
pub add-all : (xs: [Int]) -> <> Int = fold(xs, 0, fn(a, x) => a + x)
`,
		"main.clk": `
use lib
use other (neat, size, first, add-all)
rev : (xs: [Int]) -> <> [Int] = xs
fold : (a: Int) -> <> Int = a
len : (xs: [Int]) -> <> Int = 500
main : () -> <io> () = {
  print(trim("  x ") ++ "|" ++ neat(" y ") ++ "|" ++ lib.clean("z"))
  print(show([get([7], 0), lib.get(8), lib.len([1]), len([1]), size([1, 2]), fold(3), add-all([1, 2])]))
  print(show(first([[1], [2]])) ++ show(rev([1, 2])) ++ show(map([[1, 2]], len)))
}
`,
	}, "x|y|LIB:z\n[7, 8, 999, 500, 2, 3, 3]\n[1, 2][1, 2][500]")
}

// Files may each have their own type, effect or interface of one name.
func TestModulesKeepTheirOwnTypes(t *testing.T) {
	files := map[string]string{
		"a.clk": `
pub type State = On | Off deriving (Show, Eq, Ord)
type Card = Card(Int) deriving (Show)
type A = Aa deriving (Show)
interface Area { area : (Self) -> <> Int }
impl Area for Card { area = fn(p) => match p { Card(n) => n } }
pub effect store { get : Int -> Int }
pub flip : (s: State) -> <> State = match s { On => Off, Off => On }
pub priv : () -> <> Str = "${Card(3)} ${area(Card(4))} ${Aa}"
pub fetch : (n: Int) -> <store> Int = {
  let r = perform get(n)
  r + len([1, 2])
}
`,
		"b.clk": `
type State = On | Off | Unk deriving (Show)
type Card = Card(Str)
interface Area { area : (Self) -> <> Str }
impl Area for Card { area = fn(p) => match p { Card(n) => n } }
pub bee : () -> <> Str = "${[On, Unk]} ${area(Card("q"))}"
pub idlist : (xs: [A]) -> <> [A] = xs
`,
		"main.clk": `
use a (State, flip, priv, fetch, get as grab)
use b (bee, idlist)
type Card = Card(Bool)
interface Area { area : (Self) -> <> Bool }
impl Area for Card { area = fn(p) => match p { Card(x) => !x } }
main : () -> <io> () = {
  print(match flip(On) { On => "on", Off => "off" })
  print("${flip(On)} ${flip(Off) == On} ${On < Off}")
  print(priv())
  print(bee())
  print(show(area(Card(false))) ++ show(idlist([1, 2])))
  print(show(handle fetch(1) { return v -> v, grab n resume k -> k(n + 40) }))
}
`,
	}
	runOK(t, files, "off\nOff true true\nCard(3) 4 Aa\n[On, Unk] q\ntrue[1, 2]\n43")

	// Imported whole, bare constructors still work in patterns.
	files["main.clk"] = `
use a
use b
main : () -> <io> () = {
  print((match a.flip(On) { On => "on", Off => "off" }) ++ show(a.On) ++ show(get([7], 0)))
  print(show(handle a.fetch(1) { return v -> v, get n resume k -> k(n + 40) }))
}
`
	runOK(t, files, "offOn7\n43")

	// Messages and eval use the written names, whichever file they are from.
	files["main.clk"] = "use a (flip)\nuse b (bee)\ntype State = Mine\nmain : () -> <io> () = print(flip(Mine))\n"
	checkFails(t, files, "State")
	out, errOut, _ := runClank(t, "eval", "--json", "--file", filepath.Join(writeProject(t, map[string]string{
		"a.clk": files["a.clk"], "s.clk": "use a (State, flip)\ntype Card = Red\n",
	}), "s.clk"), "flip(On)")
	if !strings.Contains(out, `"type": "State"`) || !strings.Contains(out, `"value": "Off"`) {
		t.Errorf("eval: %s%s", out, errOut)
	}
}

func TestTwoPublicTypesOfOneName(t *testing.T) {
	files := map[string]string{
		"a.clk":    "pub type State = On | Off\npub flip : (s: State) -> <> State = match s { On => Off, Off => On }\n",
		"b.clk":    "pub type State = On(Int) | Broken\npub bee : () -> <> State = On(3)\n",
		"main.clk": "use a (State)\nuse b (State)\nmain : () -> <io> () = print(\"x\")\n",
	}
	checkFails(t, files, "'State' is imported from both module 'a' and module 'b'", "`State as Other`")

	files["main.clk"] = "use a\nuse b\nmain : () -> <io> () = print(match a.flip(a.On) { On => \"on\", _ => \"no\" })\n"
	checkFails(t, files, "'On' could come from", "module 'a'", "module 'b'")

	files["main.clk"] = `
use a (On, Off, flip)
use b (bee, State as Bee, On as BOn, Broken)
name : (s: Bee) -> <> Str = match s { BOn(n) => show(n), Broken => "broken" }
main : () -> <io> () = print(name(bee()) ++ (match flip(On) { On => "on", Off => "off" }))
`
	runOK(t, files, "3off")
}

// The same text can mean different types in two files.
func TestSharedTypesMustMeanTheSame(t *testing.T) {
	runOK(t, map[string]string{
		"a.clk":    "type Color = Red | Blue\ntype Box = Box(Color)\npub f : () -> <> Str = match Box(Blue) { Box(Red) => \"r\", Box(Blue) => \"b\" }\n",
		"b.clk":    "type Color = Red(Int)\ntype Box = Box(Color)\npub g : () -> <> Int = match Box(Red(5)) { Box(Red(n)) => n }\n",
		"main.clk": "use a (f)\nuse b (g)\nmain : () -> <io> () = print(f() ++ show(g()))\n",
	}, "b5")
	// Identical declarations are one type.
	runOK(t, map[string]string{
		"a.clk":    "pub type Shape = Dot | Line(Int)\npub f : () -> <> Shape = Line(1)\n",
		"b.clk":    "pub type Shape = Dot | Line(Int)\npub g : (s: Shape) -> <> Int = match s { Dot => 0, Line(n) => n }\n",
		"main.clk": "use a (f)\nuse b (g)\nmain : () -> <io> () = print(show(g(f())))\n",
	}, "1")
	// Option belongs to the language, so there is only one.
	checkFails(t, map[string]string{
		"a.clk":    "type Option<t> = Nothing | Some(t)\npub f : () -> <> Int = 1\n",
		"main.clk": "use a (f)\ntype Option<t> = None | Some(t)\nmain : () -> <io> () = print(show(f()))\n",
	}, "'Option' is defined by both module 'a.clk' and your program")
}

func TestDuplicateDefinitions(t *testing.T) {
	for name, src := range map[string]string{
		"function 'f'":         "f : () -> <> Int = 1\nf : () -> <> Int = 2\n",
		"constructor 'A'":      "type T = A | B\ntype U = A | C\n",
		"type 'T'":             "type T = A\ntype T = B\n",
		"effect operation 'x'": "effect p { x : Int -> Int }\neffect q { x : Int -> Int }\n",
	} {
		path := writeTmpFile(t, "dup.clk", src+"main : () -> <io> () = print(\"hi\")\n")
		_, errOut, code := runClank(t, "check", path)
		if code == 0 || !strings.Contains(errOut, "E309") || !strings.Contains(errOut, name+" is already defined at line 1") {
			t.Errorf("%s: exit %d: %s", name, code, errOut)
		}
	}
}

func TestModuleTestsUseTheirOwnFunctions(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"test/utils.clk": "helper : () -> <> Int = 1\npub f : () -> <> Int = helper()\n",
		"test/t.clk": `
use utils (f)
helper : () -> <> Int = 2
test "own names" = assert-eq((helper(), f()), (2, 1))
`,
	})
	env, code := runTestJSON(t, filepath.Join(dir, "test", "t.clk"))
	if code != 0 || len(env.Tests) != 1 || env.Tests[0].Name != "own names" {
		t.Errorf("exit %d: %+v", code, env)
	}
}

func TestEvalLinkErrorCarriesCode(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"clank.pkg": "name = \"demo\"\nversion = \"0.1.0\"\n\n[deps]\nx = { github = \"user/x\", version = \"1.0.0\" }\n",
		"main.clk":  "use &x\nmain : () -> <> () = ()\n",
	})
	out, _, code := runClank(t, "eval", "--json", "--file", filepath.Join(dir, "main.clk"))
	var env struct {
		Diagnostics []struct{ Code, Stage string } `json:"diagnostics"`
		Error       *struct{ Code, Stage string }  `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatal(err)
	}
	if code == 0 || !strings.Contains(out, "E507") {
		t.Errorf("exit %d: %s", code, out)
	}
}

// A module's type parameter stays one when another file has such a type.
func TestTypeParametersAreNotCaptured(t *testing.T) {
	runOK(t, map[string]string{
		"a.clk":    "pub same : (x: Elem, y: [T]) -> <> Elem = x\npub twice : (f: (T) -> <> T, x: T) -> <> T = f(f(x))\n",
		"b.clk":    "pub type Elem = Fire | Water\npub type T = T1 | T2\npub elem : () -> <> Str = match Fire { Fire => \"fire\", Water => \"water\" }\n",
		"main.clk": "use a (same, twice)\nuse b (elem)\ntype Elem = Hot\ntype T = Cold\nmain : () -> <io> () = print(same(\"x\", [1]) ++ show(twice(fn(n) => n + 1, 1)) ++ elem())\n",
	}, "x3fire")
}

func TestOneLetterTypesAreShared(t *testing.T) {
	runOK(t, map[string]string{
		"a.clk":    "pub type P = P(Int, Int)\npub mk : () -> <> P = P(1, 2)\n",
		"b.clk":    "pub type P = P(Int, Int)\npub sum : (p: P) -> <> Int = match p { P(a, b) => a + b }\n",
		"main.clk": "use a (mk)\nuse b (sum)\ntype P = P(Int, Int)\nmain : () -> <io> () = {\n  print(show(sum(mk())))\n  print(match mk() { P(a, b) => show(a) })\n}\n",
	}, "3\n1")
}

func TestMismatchSaysWhichType(t *testing.T) {
	files := map[string]string{
		"a.clk":    "pub type State = On | Off\npub flip : (s: State) -> <> State = match s { On => Off, Off => On }\n",
		"b.clk":    "pub type State = Up | Down\npub up : () -> <> State = Up\n",
		"main.clk": "use a (flip)\nuse b (up)\nmain : () -> <io> () = {\n  flip(up())\n  print(\"x\")\n}\n",
	}
	checkFails(t, files, "expected State, got State", "the first is State of a.clk, the second is State of b.clk")
	files["main.clk"] = "use a (flip)\ntype State = Mine\nmain : () -> <io> () = {\n  flip(Mine)\n  print(\"x\")\n}\n"
	checkFails(t, files, "the first is State of a.clk, the second is State of your program")
}

func TestPatternConstructorsMustFit(t *testing.T) {
	checkFails(t, map[string]string{
		"main.clk": "type State = On | Off\ntype Card = Red | Blue(Int)\nf : (s: State) -> <> Int = match s { Red => 1, _ => 2 }\ng : (s: State) -> <> Int = match s { Blue(n) => n, _ => 2 }\nh : (s: State) -> <> Int = match s { Onn => 1, _ => 2 }\nmain : () -> <io> () = print(show(f(On) + g(On) + h(On)))\n",
	}, "pattern 'Red': expected State, got Card", "pattern 'Blue': expected State, got Card", "unknown constructor 'Onn' in pattern")
}

func TestTwoImportedFunctionsOfOneName(t *testing.T) {
	files := map[string]string{
		"a.clk":    "pub f : () -> <> Int = 1\n",
		"b.clk":    "pub f : () -> <> Int = 2\n",
		"main.clk": "use a (f)\nuse b (f)\nmain : () -> <io> () = print(show(f()))\n",
	}
	checkFails(t, files, "'f' is imported from both module 'a' and module 'b'", "`f as other`")
	files["main.clk"] = "use a (f)\nuse b (f as g)\nmain : () -> <io> () = print(show(f() + g()))\n"
	runOK(t, files, "3")
}

// Constructors and types are separate names, and builtin types stay what
// they are unless a file defines or imports another one by name.
func TestTypesNamedLikeBuiltins(t *testing.T) {
	runOK(t, map[string]string{
		"a.clk":    "pub type Tok = Str(Str) | Int(Int) | Num\npub f : (t: Tok) -> <> Str = match t { Str(s) => s ++ \"!\", Int(n) => show(n + 1), Num => \"n\" }\n",
		"main.clk": "use a (f, Tok)\ng : (x: Str, n: Int) -> <> Str = x ++ show(n)\nmain : () -> <io> () = print(f(Str(\"s\")) ++ f(Int(1)) ++ f(Num) ++ g(\"g\", 5))\n",
	}, "s!2ng5")
	runOK(t, map[string]string{
		"a.clk":    "rd : (r: Ref<Int>) -> <io> Int = ref-read(r)\npub mk : () -> <io> Int = rd(ref-new(3))\n",
		"main.clk": "use a (mk)\ntype Ref = Link(Int)\nmain : () -> <io> () = print(show(mk()))\n",
	}, "3")
	files := map[string]string{
		"a.clk":    "pub type Ref = Rr(Int)\npub f : () -> <> Int = 1\n",
		"main.clk": "use a (f)\nmk : () -> <io> Ref<Int> = ref-new(1)\nmain : () -> <io> () = print(show(f() + ref-read(mk())))\n",
	}
	runOK(t, files, "2")
	files["main.clk"] = "use a\nmk : () -> <io> Ref<Int> = ref-new(1)\nmain : () -> <io> () = print(show(a.f() + ref-read(mk())))\n"
	runOK(t, files, "2")
	// A constructor may be named like a type from elsewhere.
	runOK(t, map[string]string{
		"a.clk":    "pub type Config = Cfg(Int)\npub load : () -> <> Config = Cfg(80)\n",
		"b.clk":    "use a (Config, load)\ntype Value = Config(Config) | Nothing\npub port : () -> <> Int = match Config(load()) { Config(Cfg(n)) => n, Nothing => 0 }\n",
		"main.clk": "use b (port)\nmain : () -> <io> () = print(show(port()))\n",
	}, "80")
}

func TestImportedEffects(t *testing.T) {
	files := map[string]string{
		"a.clk":    "pub effect lg { emit : Str -> Int }\npub go : () -> <lg> Int = perform emit(\"x\")\n",
		"main.clk": "use a (go, lg)\nwrap : () -> <lg> Int = go()\nmain : () -> <io> () = print(show(handle wrap() { return x -> x, emit s resume k -> k(2) }))\n",
	}
	runOK(t, files, "2")
	files["main.clk"] = "use a (go)\nmain : () -> <io> () = print(show(handle go() { return x -> x, emit s resume k -> k(2) }))\n"
	checkFails(t, files, "unknown effect operation 'emit' in handler", "import it or its effect")
}

func TestReturnMismatchSaysWhichType(t *testing.T) {
	checkFails(t, map[string]string{
		"a.clk":    "pub type P = P1\npub mk : () -> <> P = P1\n",
		"main.clk": "use a (mk)\ntype P = Q\nf : () -> <> P = mk()\nmain : () -> <io> () = print(\"x\")\n",
	}, "returns P, expected P", "the first is P of a.clk, the second is P of your program")
}

// Interfaces, types and impls can come in any order.
func TestImplBeforeInterface(t *testing.T) {
	runOK(t, map[string]string{
		"main.clk": "impl Ord for Size { cmp = fn(a, b) => Lt }\nimpl Eq for Size { eq = fn(a, b) => true }\nimpl Sz for Size { sz = fn(s) => 7 }\ntype Size = S | L\ninterface Sz { sz : (Self) -> <> Int }\nmain : () -> <io> () = print(\"${sz(S)} ${S == L} ${L < S}\")\n",
	}, "7 true true")
}
