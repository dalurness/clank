package clank_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dalurness/clank/internal/pkg/fakegithub"
)

// pkgProject drives the built binary in a project directory, with its own
// home directory (and so its own package cache) and a fake GitHub.
type pkgProject struct {
	t    *testing.T
	dir  string
	home string
	hub  *fakegithub.Server
	bin  string // empty for the usual development build
}

func newPkgProject(t *testing.T) *pkgProject {
	t.Helper()
	p := &pkgProject{t: t, dir: t.TempDir(), home: t.TempDir(), hub: fakegithub.New(t)}
	p.write("clank.pkg", "# my project\nname = \"app\"\nversion = \"1.0.0\"\n")
	return p
}

func (p *pkgProject) write(path, content string) {
	p.t.Helper()
	full := filepath.Join(p.dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pkgProject) clank(args ...string) (stdout, stderr string, exit int) {
	p.t.Helper()
	bin := p.bin
	if bin == "" {
		bin = buildClank(p.t)
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = p.dir
	cmd.Env = append(os.Environ(), "HOME="+p.home, "USERPROFILE="+p.home)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			p.t.Fatal(err)
		}
	}
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

// ok runs a command that must succeed and returns its stdout.
func (p *pkgProject) ok(args ...string) string {
	p.t.Helper()
	stdout, stderr, exit := p.clank(args...)
	if exit != 0 {
		p.t.Fatalf("clank %s: exit %d\n%s%s", strings.Join(args, " "), exit, stdout, stderr)
	}
	return stdout
}

// fails runs a command that must fail with every one of parts in its output.
func (p *pkgProject) fails(args []string, parts ...string) {
	p.t.Helper()
	stdout, stderr, exit := p.clank(args...)
	if exit == 0 {
		p.t.Errorf("clank %s: expected a failure, got\n%s", strings.Join(args, " "), stdout)
	}
	for _, part := range parts {
		if !strings.Contains(stdout+stderr, part) {
			p.t.Errorf("clank %s: output should mention %q:\n%s%s", strings.Join(args, " "), part, stdout, stderr)
		}
	}
}

func manifestOf(name, version, rest string) string {
	return "name = \"" + name + "\"\nversion = \"" + version + "\"\n" + rest
}

func TestPkgAddRunRemove(t *testing.T) {
	p := newPkgProject(t)
	p.hub.Commit("o/strx", fakegithub.Files{
		"clank.pkg":    manifestOf("strx", "0.1.0", ""),
		"src/strx.clk": "helper : (s: Str) -> <> Str = s ++ \"-\"\npub pad : (s: Str) -> <> Str = helper(s)\n",
	}, "v0.1.0")
	p.hub.Commit("o/table", fakegithub.Files{
		"clank.pkg":     manifestOf("table", "0.2.0", "[deps]\nstrx = { github = \"o/strx\", version = \"0.1.0\" }\n"),
		"src/table.clk": "use &strx\nhelper : (s: Str) -> <> Str = \"|\" ++ s\npub type Align = Left | Right\npub row : (s: Str) -> <> Str = helper(strx.pad(s))\n",
	}, "v0.2.0")

	out := p.ok("pkg", "add", "o/table")
	for _, want := range []string{"Added table 0.2.0", "locked   strx 0.1.0", "use &table", "table.row : ", "type Align = Left | Right"} {
		if !strings.Contains(out, want) {
			t.Errorf("add output should mention %q:\n%s", want, out)
		}
	}

	// All three files define `helper`; each must keep calling its own.
	p.write("main.clk", "use &table\nhelper : (s: Str) -> <> Str = \"mine \" ++ s\nmain : () -> <io> () = print(helper(table.row(\"x\")))\n")
	lock, _ := os.ReadFile(filepath.Join(p.dir, "clank.lock"))
	p.ok("check", "main.clk")
	if out := p.ok("run", "main.clk"); out != "mine |x-\n" {
		t.Errorf("run printed %q", out)
	}
	p.ok("pkg", "list")
	if after, _ := os.ReadFile(filepath.Join(p.dir, "clank.lock")); string(after) != string(lock) {
		t.Error("run, check or list changed clank.lock")
	}

	// strx is present, but only because table needs it.
	p.write("sneaky.clk", "use &strx\nmain : () -> <io> () = print(strx.pad(\"x\"))\n")
	p.fails([]string{"run", "sneaky.clk"}, "not declared in clank.pkg", "clank pkg add o/strx")

	p.fails([]string{"pkg", "remove", "nope", "--json"}, `"ok": false`, `"code": "E508"`)
	p.ok("pkg", "remove", "table")
	if lock, _ := os.ReadFile(filepath.Join(p.dir, "clank.lock")); strings.Contains(string(lock), "github.com") {
		t.Errorf("lock not cleaned: %s", lock)
	}
	if m, _ := os.ReadFile(filepath.Join(p.dir, "clank.pkg")); !strings.HasPrefix(string(m), "# my project\n") {
		t.Errorf("comment lost: %s", m)
	}
}

func TestPkgSameNameFromTwoOwners(t *testing.T) {
	p := newPkgProject(t)
	for _, owner := range []string{"al", "bob"} {
		p.hub.Commit(owner+"/util", fakegithub.Files{
			"clank.pkg": manifestOf("util", "1.0.0", ""),
			"src/a.clk": "pub who : () -> <> Str = name()\nname : () -> <> Str = \"" + owner + "\"\n",
			"src/b.clk": "name : () -> <> Str = \"other file\"\npub other : () -> <> Str = name()\n",
		})
	}
	p.ok("pkg", "add", "al/util")
	p.fails([]string{"pkg", "add", "bob/util"}, "--as <name>")
	p.ok("pkg", "add", "bob/util", "--as", "bobs")
	p.write("main.clk", `use &util
use &bobs (who as bob-who, other)
main : () -> <io> () = {
  print(util.who())
  print(bob-who())
  print(other())
  let util = {who: "local"}
  print(util.who)
}
`)
	if out := p.ok("run", "main.clk"); out != "al\nbob\nother file\nlocal\n" {
		t.Errorf("printed %q", out)
	}
	p.write("typo.clk", "use &util\nmain : () -> <io> () = print(util.whoo())\n")
	p.fails([]string{"check", "typo.clk"}, "has no export 'whoo'", "available: other, who")
}

// Packages and the program may each have their own type of one name; two
// files of one package too.
func TestPkgTypesOfOneName(t *testing.T) {
	p := newPkgProject(t)
	p.write("lib/clank.pkg", manifestOf("lib", "0.1.0", ""))
	p.write("lib/src/lib.clk", "type Shape = Dot(Int) deriving (Show)\npub dot : () -> <> Str = show(Dot(1)) ++ box()\n")
	p.write("lib/src/more.clk", "type Shape = Dot | Box deriving (Show)\npub box : () -> <> Str = \"${[Dot, Box]}\"\npub type Kind = K1 | K2\npub kind : () -> <> Kind = K2\n")
	p.ok("pkg", "add", "./lib")
	p.write("main.clk", `use &lib (dot, kind, Kind as LibKind, K1 as First, K2 as Second)
type Shape = Box deriving (Show)
type Kind = K2(Int)
main : () -> <io> () = print(dot() ++ show(Box) ++ match kind() { First => "1", Second => "2" })
`)
	p.ok("check", "main.clk")
	if out := p.ok("run", "main.clk"); out != "Dot(1)[Dot, Box]Box2\n" {
		t.Errorf("printed %q", out)
	}
}

// Packages that each declare their own Option, as many do, work together.
func TestPkgIdenticalTypesAreShared(t *testing.T) {
	p := newPkgProject(t)
	p.write("lib/clank.pkg", manifestOf("lib", "0.1.0", ""))
	p.write("lib/src/lib.clk", "pub type Option<A> = None | Some(A)\npub half : (x: Int) -> <> Option<Int> = if x % 2 == 0 then Some(x / 2) else None\n")
	p.ok("pkg", "add", "./lib")
	p.write("main.clk", `use &lib (half)
type Option<t> = None | Some(t)
main : () -> <io> () = {
  match half(8) {
    Some(n) => print(show(n))
    None => print("odd")
  }
}
`)
	if out := p.ok("run", "main.clk"); out != "4\n" {
		t.Errorf("printed %q", out)
	}
	p.write("main.clk", "use &lib (half)\ntype Option<t> = Some(t) | None\nmain : () -> <io> () = print(\"x\")\n")
	p.fails([]string{"run", "main.clk"}, "'Option' is defined by both") // different order, different type
}

func TestPkgDevDepsOnlyInTests(t *testing.T) {
	p := newPkgProject(t)
	p.hub.Commit("o/check", fakegithub.Files{
		"clank.pkg":     manifestOf("check", "0.1.0", ""),
		"src/check.clk": "pub yes : () -> <> Bool = true\n",
	})
	p.ok("pkg", "add", "o/check", "--dev")
	p.write("test/a_test.clk", "use &check\ntest \"dev dep\" = check.yes()\n")
	if out := p.ok("test"); !strings.Contains(out, "1") {
		t.Errorf("test output: %s", out)
	}
	p.write("main.clk", "use &check\nmain : () -> <io> () = print(show(check.yes()))\n")
	p.fails([]string{"run", "main.clk"}, "[dev-deps]")
}

func TestPkgFailuresAreLoudOnlyWhenRelevant(t *testing.T) {
	p := newPkgProject(t)
	p.write("clank.pkg", manifestOf("app", "1.0.0", "[deps]\na = { github = \"o/a\", version = \"1.0.0\" }\n"))
	p.write("plain.clk", "main : () -> <io> () = print(\"fine\")\n")
	p.ok("run", "plain.clk") // doesn't import a package, so needs no lock
	if _, err := os.Stat(filepath.Join(p.dir, "clank.lock")); !os.IsNotExist(err) {
		t.Error("run created clank.lock")
	}
	p.write("main.clk", "use &a\nmain : () -> <io> () = print(\"x\")\n")
	p.fails([]string{"--json", "run", "main.clk"}, "no clank.lock", `"code": "E507"`)
	p.fails([]string{"pkg", "install", "--locked"}, "E507")
	p.fails([]string{"pkg", "list"}, "E507")
}

func TestPkgJSON(t *testing.T) {
	p := newPkgProject(t)
	commit := p.hub.Commit("o/a", fakegithub.Files{
		"clank.pkg": manifestOf("a", "1.0.0", ""), "src/a.clk": "pub f : (x: Int) -> <> Int = x\n",
	}, "v1.0.0")
	var add struct {
		OK      bool
		Import  string
		Version string
		Commit  string
		Exports []struct{ Name, Signature string }
	}
	if err := json.Unmarshal([]byte(p.ok("pkg", "add", "o/a", "--json")), &add); err != nil {
		t.Fatal(err)
	}
	if !add.OK || add.Import != "use &a" || add.Version != "1.0.0" || add.Commit != commit || len(add.Exports) != 1 {
		t.Errorf("add: %+v", add)
	}
	p.hub.Commit("o/a", fakegithub.Files{"clank.pkg": manifestOf("a", "1.1.0", "")}, "v1.1.0")
	var versions struct {
		Releases []string
		InUse    string `json:"in_use"`
	}
	if err := json.Unmarshal([]byte(p.ok("pkg", "versions", "a", "--json")), &versions); err != nil {
		t.Fatal(err)
	}
	if strings.Join(versions.Releases, " ") != "1.1.0 1.0.0" || versions.InUse != "1.0.0" {
		t.Errorf("versions: %+v", versions)
	}
	if out := p.ok("pkg", "update"); !strings.Contains(out, "moved    a 1.0.0 -> 1.1.0") {
		t.Errorf("update: %s", out)
	}
	// Documentation comes from the locked copy, without a download prompt.
	p.ok("doc", "a")
}

func TestPkgSameNameSameType(t *testing.T) {
	p := newPkgProject(t)
	for i, dir := range []string{"one dir", "two"} {
		p.write(dir+"/clank.pkg", manifestOf("util", "0.1.0", ""))
		p.write(dir+"/src/util.clk", fmt.Sprintf("pub type Level = Low | High\nhelper : () -> <> Int = %d\npub level : () -> <> Int = helper()\npub bad : (l: Level) -> <> Level = l\n", i+1))
	}
	p.ok("pkg", "add", "./one dir", "--as", "first")
	p.ok("pkg", "add", "./two", "--as", "second")
	p.write("main.clk", "use &first (level)\nuse &second (level as other, bad)\nmain : () -> <io> () = print(show(level()) ++ show(other()))\n")
	p.ok("check", "main.clk")
	if out := p.ok("run", "main.clk"); out != "12\n" {
		t.Errorf("printed %q", out)
	}
	p.write("main.clk", "use &first (level)\nuse &second (bad)\nmain : () -> <io> () = print(show(level) ++ show(bad(1)))\n")
	_, errOut, _ := p.clank("check", "main.clk")
	if strings.Contains(errOut, "::") || strings.Contains(errOut, "%20") {
		t.Errorf("internal names in %s", errOut)
	}
}

func TestPkgNamedMain(t *testing.T) {
	p := newPkgProject(t)
	p.write("lib/clank.pkg", manifestOf("main", "0.1.0", ""))
	p.write("lib/src/lib.clk", "pub len : (x: Int) -> <> Int = x * 100\npub go : () -> <> Int = len(2)\n")
	p.ok("pkg", "add", "./lib")
	p.write("app.clk", "use &main (go)\nlen : (x: Int) -> <> Int = x + 1\nmain : () -> <io> () = print(show(len(1)) ++ \" \" ++ show(go()))\n")
	if out := p.ok("run", "app.clk"); out != "2 200\n" {
		t.Errorf("printed %q", out)
	}
}

// Packages may import each other, also when their private types have the
// same name.
func TestPkgImportEachOther(t *testing.T) {
	p := newPkgProject(t)
	p.hub.Commit("o/a", fakegithub.Files{
		"clank.pkg": manifestOf("a", "1.0.0", "[deps]\nb = { github = \"o/b\", version = \"1.0.0\" }\n"),
		"src/a.clk": "use &b (two)\ntype Kind = A1 | A2(Int)\npub type Out = Out(Int)\npub one : () -> <> Int = match A2(1) { A2(n) => n, A1 => 0 }\npub sum : () -> <> Int = one() + two(Out(4))\n",
	}, "v1.0.0")
	p.hub.Commit("o/b", fakegithub.Files{
		"clank.pkg": manifestOf("b", "1.0.0", "[deps]\na = { github = \"o/a\", version = \"1.0.0\" }\n"),
		"src/b.clk": "use &a (one, Out)\ntype Kind = B1(Int) | B2\npub two : (o: Out) -> <> Int = match (B1(one()), o) { (B1(n), Out(m)) => n + m, (B2, _) => 0 }\n",
	}, "v1.0.0")
	p.ok("pkg", "add", "o/a")
	p.write("main.clk", "use &a (sum)\ntype Kind = K\nmain : () -> <io> () = print(show(sum()))\n")
	p.ok("check", "main.clk")
	if out := p.ok("run", "main.clk"); out != "6\n" {
		t.Errorf("printed %q", out)
	}
}

func TestPkgFlags(t *testing.T) {
	p := newPkgProject(t)
	p.hub.Commit("o/a", fakegithub.Files{"clank.pkg": manifestOf("a", "1.0.0", ""), "src/a.clk": "pub f : () -> <> Int = 1\n"}, "v1.0.0")
	p.fails([]string{"pkg", "add", "o/a", "--offline"}, "E502")
	p.fails([]string{"pkg", "add", "o/a", "--as"}, "--as needs the import name")
	p.ok("pkg", "add", "o/a")
	p.fails([]string{"pkg", "update", "--offline"}, "E502")

	// ok in the JSON output and the exit code say the same.
	p.write("dup/clank.pkg", manifestOf("dup", "0.1.0", ""))
	p.write("dup/src/x.clk", "pub f : () -> <> Int = 1\n")
	p.write("dup/src/y.clk", "pub f : () -> <> Int = 2\n")
	p.clank("pkg", "add", "./dup")
	out, _, exit := p.clank("pkg", "install", "--json")
	if exit != 1 || !strings.Contains(out, `"ok": false`) {
		t.Errorf("exit %d: %s", exit, out)
	}
}
