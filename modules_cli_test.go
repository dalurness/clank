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

func TestModulesCannotDefineTheSameTypeDifferently(t *testing.T) {
	files := map[string]string{
		"a.clk":    "type Shape = Dot | Line(Int)\npub f : () -> <> Str = show(Line(1))\n",
		"b.clk":    "type Shape = Line(Int) | Dot | Box\npub g : () -> <> Str = show(Dot)\n",
		"main.clk": "use a (f)\nuse b (g)\nmain : () -> <io> () = print(f() ++ g())\n",
	}
	dir := writeProject(t, files)
	_, errOut, code := runClank(t, "run", filepath.Join(dir, "main.clk"))
	if code == 0 || !strings.Contains(errOut, "'Shape' is defined by both module 'a.clk' and module 'b.clk'") {
		t.Errorf("exit %d: %s", code, errOut)
	}

	files["b.clk"] = strings.Replace(files["b.clk"], "Line(Int) | Dot | Box", "Dot | Line(Int)", 1)
	dir = writeProject(t, files)
	if out, errOut, _ := runClank(t, "run", filepath.Join(dir, "main.clk")); out != "Line(1)Dot\n" {
		t.Errorf("identical types: %s%s", out, errOut)
	}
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
