package clank_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dalurness/clank/internal/pkg/fakegithub"
)

func TestProjectNeedsNewerClank(t *testing.T) {
	p := newPkgProject(t)
	p.bin = buildClankVersioned(t, "v0.5.0")
	p.write("clank.pkg", manifestOf("app", "1.0.0", "clank = \"0.6.0\"\n"))
	// The syntax error stands for syntax that this version doesn't know.
	p.write("src/main.clk", "main :::= new\n")
	for _, args := range [][]string{
		{"run", "src/main.clk"}, {"check", "src/main.clk"}, {"eval", "1 + 1"}, {"test", "src"},
		{"run", "src/main.clk", "--json"}, {"pkg", "install"}, {"pkg", "list"},
	} {
		p.fails(args, "E509", "app needs Clank 0.6.0 or later, and this is Clank 0.5.0", "clank update")
	}
	// Another project's tests still run, whatever the order.
	p.write("other/clank.pkg", manifestOf("other", "1.0.0", ""))
	p.write("other/t.clk", "test \"t\" = true\n")
	for _, args := range [][]string{{"test", "src", "other"}, {"test", "other", "src"}} {
		p.fails(args, "E509", "1 tests: 1 passed")
	}
	p.bin = buildClankVersioned(t, "dev")
	p.fails([]string{"run", "src/main.clk"}, "[E100]")
}

func TestPackageWrittenForOlderClank(t *testing.T) {
	p := newPkgProject(t)
	p.bin = buildClankVersioned(t, "v0.5.0")
	p.hub.Commit("o/good", fakegithub.Files{
		"clank.pkg":    manifestOf("good", "1.0.0", "clank = \"0.2.0\"\n"),
		"src/good.clk": "pub f : () -> <> Str = \"fine\"\n",
	}, "v1.0.0")
	p.hub.Commit("o/typed", fakegithub.Files{
		"clank.pkg":     manifestOf("typed", "1.0.0", "clank = \"0.2.0\"\n"),
		"src/typed.clk": "pub f : () -> <> Str = col.zip([1], [2])\n",
	}, "v1.0.0")
	p.hub.Commit("o/syntax", fakegithub.Files{
		"clank.pkg":      manifestOf("syntax", "1.0.0", ""),
		"src/syntax.clk": "pub f :::= 1\n",
	}, "v1.0.0")

	// An old package that still works is not worth a word.
	p.ok("pkg", "add", "o/good")
	p.write("main.clk", "use &good\nmain : () -> <io> () = print(good.f())\n")
	stdout, stderr, exit := p.clank("run", "main.clk")
	if exit != 0 || stdout != "fine\n" || stderr != "" {
		t.Errorf("exit %d, stdout %q, stderr %q", exit, stdout, stderr)
	}
	if out := p.ok("pkg", "list"); !strings.Contains(out, "for Clank 0.2.0") {
		t.Errorf("list: %s", out)
	}

	// The project's own errors are not blamed on a package.
	p.write("mine.clk", "use &good\nmain : () -> <io> () = print(good.f() + 1)\n")
	if _, stderr, _ := p.clank("check", "mine.clk"); strings.Contains(stderr, "note") {
		t.Errorf("stderr: %s", stderr)
	}

	p.ok("pkg", "add", "o/typed")
	p.write("typed.clk", "use &typed\nmain : () -> <io> () = print(typed.f())\ntest \"t\" = true\n")
	for _, args := range [][]string{
		{"run", "typed.clk"}, {"check", "typed.clk"}, {"check", "typed.clk", "--json"},
		{"test", "typed.clk"}, {"eval", "--file", "typed.clk"},
	} {
		p.fails(args, "typed 1.0.0 was written for Clank 0.2.0, and this is Clank 0.5.0", "clank pkg versions o/typed")
	}

	p.clank("pkg", "add", "o/syntax")
	p.write("syntax.clk", "use &syntax\nmain : () -> <io> () = print(syntax.f())\n")
	p.fails([]string{"run", "syntax.clk"}, "syntax 1.0.0 doesn't say which Clank version it was written for")
}

func TestPkgAddReportsClankVersions(t *testing.T) {
	p := newPkgProject(t)
	p.bin = buildClankVersioned(t, "v0.5.0")
	for _, v := range [][2]string{{"1.0.0", "0.4.0"}, {"1.1.0", "0.6.0"}} {
		p.hub.Commit("o/a", fakegithub.Files{
			"clank.pkg": manifestOf("a", v[0], "clank = \""+v[1]+"\"\n"),
			"src/a.clk": "pub f : () -> <> Int = 1\n",
		}, "v"+v[0])
	}
	if out := p.ok("pkg", "install"); !strings.Contains(out, `clank.pkg should say clank = "0.5.0"`) {
		t.Errorf("install: %s", out)
	}
	out := p.ok("pkg", "add", "o/a")
	for _, want := range []string{"Added a 1.0.0", `set clank = "0.5.0" in clank.pkg`, "newer release, 1.1.0, but it needs Clank 0.6.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("add should mention %q:\n%s", want, out)
		}
	}
	if m, _ := os.ReadFile(filepath.Join(p.dir, "clank.pkg")); !strings.Contains(string(m), "version = \"1.0.0\"\nclank = \"0.5.0\"\n") {
		t.Errorf("manifest: %s", m)
	}
	if out := p.ok("pkg", "update", "--json"); !strings.Contains(out, `"needs_clank": "0.6.0"`) {
		t.Errorf("update: %s", out)
	}
}
