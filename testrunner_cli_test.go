package clank_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ════════════════════════════════════════════════════════════════════════════
// CLI tests for `clank test`, assertions, proc.exit and uncaught raises.
// ════════════════════════════════════════════════════════════════════════════

type testEnvelopeT struct {
	OK      bool `json:"ok"`
	Summary struct {
		Total, Passed, Failed int
	} `json:"summary"`
	Tests []struct {
		Name    string `json:"name"`
		Status  string `json:"status"`
		Failure *struct {
			Message  string `json:"message"`
			Expected string `json:"expected"`
			Actual   string `json:"actual"`
			Location *struct {
				Line int `json:"line"`
			} `json:"location"`
		} `json:"failure"`
	} `json:"tests"`
	Diagnostics []struct {
		Stage   string `json:"stage"`
		Code    string `json:"code"`
		Message string `json:"message"`
		File    string `json:"file"`
	} `json:"diagnostics"`
}

func runTestJSON(t *testing.T, args ...string) (testEnvelopeT, int) {
	t.Helper()
	stdout, stderr, code := runClank(t, append([]string{"test", "--json"}, args...)...)
	var env testEnvelopeT
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("invalid JSON: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	return env, code
}

func TestTestCmd_BodiesThatFail(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"false", `1 == 2`, "test body is false"},
		{"assert", `assert(1 > 2)`, "assert failed"},
		{"assert-eq", `assert-eq(1 + 1, 3)`, "assert-eq failed: expected 3, got 2"},
		{"type error", `1 + "x"`, "E304"},
		{"unknown name", `str.nope("x")`, "unknown name 'str.nope'"},
		{"raise", `raise("boom")`, "uncaught raise: boom"},
		{"exit", `proc.exit(0)`, "proc.exit(0)"},
		{"assert in handler", `handle assert(false) { return _ -> true, raise e resume _ -> true }`, "assert failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			file := writeTmpFile(t, "t.clk", "test \"t\" = "+c.body+"\ntest \"good\" = true\n")
			env, code := runTestJSON(t, file)
			if code != 1 || env.OK {
				t.Fatalf("expected a failing run, got exit %d ok %v", code, env.OK)
			}
			if env.Summary.Passed != 1 || env.Summary.Failed != 1 {
				t.Fatalf("expected 1 pass and 1 fail, got %+v", env.Summary)
			}
			if got := env.Tests[0].Failure.Message; !strings.Contains(got, c.want) {
				t.Errorf("message %q does not contain %q", got, c.want)
			}
			stdout, _, code := runClank(t, "test", file)
			if code != 1 || !strings.Contains(stdout, c.want) {
				t.Errorf("text mode: exit %d, output %q", code, stdout)
			}
		})
	}
}

func TestTestCmd_BodiesThatPass(t *testing.T) {
	file := writeTmpFile(t, "t.clk", `test "bool" = 1 == 1
test "unit" = assert(true)
test "eq" = assert-eq([1, 2], [1, 2])
test "effects need no signature" = print("x")
test_fn : () -> <> Bool = true
`)
	env, code := runTestJSON(t, file)
	if code != 0 || !env.OK || env.Summary.Passed != 5 {
		t.Fatalf("expected 5 passes, got exit %d %+v", code, env)
	}
}

func TestTestCmd_AssertEqReportsBothSides(t *testing.T) {
	file := writeTmpFile(t, "t.clk", "test \"t\" =\n  assert-eq(\"1 \", \"1\")\n")
	env, _ := runTestJSON(t, file)
	f := env.Tests[0].Failure
	if f.Expected != `"1"` || f.Actual != `"1 "` {
		t.Errorf("expected/actual: %+v", f)
	}
	if f.Location == nil || f.Location.Line != 2 {
		t.Errorf("location: %+v", f.Location)
	}
}

func TestTestCmd_BrokenFilesFailTheRun(t *testing.T) {
	cases := []struct{ name, src, stage string }{
		{"lex", "test \"t\" = `\n", "lex"},
		{"parse", "test \"t\" = = 1\n", "parse"},
		{"link", "use missing (x)\ntest \"t\" = true\n", "link"},
		{"type", "f : () -> <> Int = \"s\"\ntest \"t\" = true\n", "type"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			good := writeTmpFile(t, "good.clk", "test \"good\" = true\n")
			bad := writeTmpFile(t, "bad.clk", c.src)
			env, code := runTestJSON(t, good, bad)
			if code != 1 || env.OK {
				t.Fatalf("expected a failing run, got exit %d ok %v", code, env.OK)
			}
			if env.Summary.Passed != 1 {
				t.Errorf("the good file should still run: %+v", env.Summary)
			}
			if len(env.Diagnostics) == 0 || env.Diagnostics[0].Stage != c.stage || !strings.HasSuffix(env.Diagnostics[0].File, "bad.clk") {
				t.Errorf("diagnostics: %+v", env.Diagnostics)
			}
			_, stderr, code := runClank(t, "test", good, bad)
			if code != 1 || !strings.Contains(stderr, c.stage) {
				t.Errorf("text mode: exit %d, stderr %q", code, stderr)
			}
		})
	}
}

func TestTestCmd_DefaultDiscovery(t *testing.T) {
	dir := t.TempDir()
	write := func(path, src string) {
		full := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("test/deep/a.clk", "test \"in test dir\" = true\n")
	write("src/b.clk", "f : () -> <> Int = 1\ntest \"inline\" = f() == 1\n")
	write("src/plain.clk", "this file has no tests and does not parse\n")
	write(".hidden/c.clk", "test \"hidden\" = false\n")
	write("vendor/lib/clank.pkg", "name = \"lib\"\n")
	write("vendor/lib/src/d.clk", "test \"nested package\" = false\n")

	cmd := exec.Command(buildClank(t), "test", "--json")
	cmd.Dir = dir
	out, err := cmd.Output()
	var env testEnvelopeT
	if jsonErr := json.Unmarshal(out, &env); jsonErr != nil {
		t.Fatalf("invalid JSON: %v\n%s", jsonErr, out)
	}
	if err != nil || env.Summary.Total != 2 {
		t.Fatalf("expected the 2 project tests to pass, got %v %s", err, out)
	}
}

func TestProcExit(t *testing.T) {
	cases := []struct{ name, body string }{
		{"direct", `proc.exit(3)`},
		{"inside a handler", `handle proc.exit(3) { return _ -> (), raise e resume _ -> print("caught") }`},
		{"inside an iterator callback", `{
  let xs = iter.collect(iter.map(iter.of([1]), fn(x) => proc.exit(3)))
  print("after")
}`},
		{"awaited task", `{
  let f = spawn(fn() => proc.exit(3))
  let _ = await(f)
  print("after")
}`},
		{"task while main is blocked", `{
  let f = spawn(fn() => proc.exit(3))
  let _ = sleep(60000)
  print("after")
}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := "main : () -> <io, exn, async> () = {\n  let _ = print(\"before\")\n  " + c.body + "\n}\n"
			file := writeTmpFile(t, "exit.clk", src)

			stdout, stderr, code := runClank(t, "run", file)
			if code != 3 || strings.TrimSpace(stdout) != "before" || stderr != "" {
				t.Errorf("text: exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}

			for _, args := range [][]string{{"run", "--json", file}, {"eval", "--json", "--file", file}} {
				stdout, _, code := runClank(t, args...)
				var env struct {
					OK       bool     `json:"ok"`
					ExitCode *int     `json:"exit_code"`
					Stdout   []string `json:"stdout"`
				}
				if err := json.Unmarshal([]byte(stdout), &env); err != nil {
					t.Fatalf("%v: invalid JSON: %v\n%s", args, err, stdout)
				}
				if code != 3 || env.OK || env.ExitCode == nil || *env.ExitCode != 3 || len(env.Stdout) != 1 {
					t.Errorf("%v: exit %d, envelope %s", args, code, stdout)
				}
			}
		})
	}
}

func TestProcExit_ZeroIsOK(t *testing.T) {
	stdout, _, code := runClank(t, "eval", "--json", "proc.exit(0)")
	if code != 0 || !strings.Contains(stdout, `"ok": true`) || !strings.Contains(stdout, `"exit_code": 0`) {
		t.Errorf("exit %d, %s", code, stdout)
	}
}

func TestUncaughtRaiseShowsMessage(t *testing.T) {
	file := writeTmpFile(t, "r.clk", "main : () -> <io, exn> () = raise(\"config missing\")\n")
	_, stderr, code := runClank(t, "run", file)
	if code != 1 || !strings.Contains(stderr, "uncaught raise: config missing") {
		t.Errorf("text: exit %d, stderr %q", code, stderr)
	}
	stdout, _, code := runClank(t, "run", "--json", file)
	if code != 1 || !strings.Contains(stdout, "uncaught raise: config missing") {
		t.Errorf("json: exit %d, stdout %q", code, stdout)
	}
}

func TestEval_TypeErrorsStopExecution(t *testing.T) {
	src := `{
  let _ = print("ran")
  1 + true
}`
	stdout, stderr, code := runClank(t, "eval", src)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "E304") {
		t.Errorf("text: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	stdout, _, code = runClank(t, "eval", "--json", src)
	var env evalEnvelopeT
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatal(err)
	}
	if code != 1 || env.OK || env.Data != nil || len(env.Stdout) != 0 || len(env.Diagnostics) == 0 {
		t.Errorf("json: exit %d, %s", code, stdout)
	}
}

func TestEval_ErrorColumnsPointIntoTheExpression(t *testing.T) {
	_, stderr, _ := runClank(t, "eval", "1 + true")
	if !strings.HasPrefix(stderr, "1:5 ") {
		t.Errorf("expected column 5, got %q", stderr)
	}
}

func TestEval_UnknownModuleFunction(t *testing.T) {
	_, stderr, code := runClank(t, "eval", `str.lenn("a")`)
	if code != 1 || !strings.Contains(stderr, "unknown name 'str.lenn'") || !strings.Contains(stderr, "did you mean 'str.len'?") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

func TestEval_FileDefinitionsHeldToSignatures(t *testing.T) {
	file := writeTmpFile(t, "defs.clk", "hello : () -> <> () = print(\"hi\")\n")
	_, stderr, code := runClank(t, "eval", "--file", file, "hello()")
	if code != 1 || !strings.Contains(stderr, "E401") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

func TestFmt_LeavesUnparsableFileAlone(t *testing.T) {
	src := "f = =   1 # keep\n"
	file := writeTmpFile(t, "bad.clk", src)
	_, stderr, code := runClank(t, "fmt", file)
	got, _ := os.ReadFile(file)
	if code != 1 || stderr == "" || string(got) != src {
		t.Errorf("exit %d, stderr %q, file %q", code, stderr, got)
	}
}

func TestFmt_KeepsCommentsInsideFunctions(t *testing.T) {
	file := writeTmpFile(t, "c.clk", "main : () -> <io> () = {\n    # why\n    print(\"a ${show(1)}\")   # trailing\n}\n")
	if _, stderr, code := runClank(t, "fmt", file); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	got, _ := os.ReadFile(file)
	want := "main : () -> <io> () = {\n  # why\n  print(\"a ${show(1)}\")   # trailing\n}\n"
	if string(got) != want {
		t.Errorf("got:\n%s", got)
	}
}
