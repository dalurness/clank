package clank_test

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDecimalsStayDecimals(t *testing.T) {
	expectOutput(t, `
main : () -> <io, exn> () = {
  print(show([1.0, 0.0, 2.5, 1000000.0, 1234567.5, 100000000000000000000.0, 0.00001]))
  print("${4.0 / 2.0} ${1}")
  print(show(1000000000000.0 * 1000000000000.0))
  print(show(1.0 / 100000000.0))
  print(json.enc({a: 1.0, b: [2.5, 100000000.0], c: 3, d: Some(4.0)}))
  print(json.enc(1000000000000.0 * 1000000000000.0))
  print(json.pretty([1.0]))
  print(trim(csv.enc([["x"], [show(2.0)]])))
  print(show(json.dec("[1.0, 1, 1e3, 1e30, 2.5]")))
  print(show(json.dec(json.enc(7.0))))
  let n = json.as(json.dec("{\"n\": 5.0, \"r\": 5}"), {n: 0, r: 0.0})
  print("${n.n} ${n.r}")
  print(show(json.or(json.dec("5.5"), 0)))
  print(str.fixed(1.0, 0) ++ " " ++ str.fixed(2.0, 2))
}
`, `[1.0, 0.0, 2.5, 1000000.0, 1234567.5, 100000000000000000000.0, 0.00001]
2.0 1
1e+24
1e-08
{"a":1.0,"b":[2.5,100000000.0],"c":3,"d":4.0}
1e+24
[
  1.0
]
x
2.0
[1.0, 1, 1000.0, 1e+30, 2.5]
7.0
5 5.0
0
1 2.00`)
}

func TestLinesOfText(t *testing.T) {
	expectOutput(t, `
main : () -> <io> () =
  for s in ["a\nb\n", "a\nb", "a\n\n", "\n", "", "\na"] do print(json.enc(str.lines(s)))
`, `["a","b"]
["a","b"]
["a",""]
[""]
[]
["","a"]`)
}

func TestStatReportsLinks(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "file"), []byte("abc"), 0o644)
	for link, target := range map[string]string{"link": "file", "dirlink": ".", "dangling": "nothing"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Skip("no symbolic links here:", err)
		}
	}
	path := writeTmpFile(t, "stat.clk", `
stat : (p: Str) -> <io, exn> Str = {
  let s = fs.stat(p)
  "${s.size} ${s.dir} ${s.link}"
}
main : () -> <io, exn> () = {
  let dir = head(cli.args())
  print(stat(path.join(dir, "file")))
  print(stat(path.join(dir, "link")))
  print(show(fs.stat(path.join(dir, "dirlink")).link))
  print(handle stat(path.join(dir, "dangling")) { return x -> x, raise _ resume _ -> "raised" })
}
`)
	out, errOut, _ := runClank(t, "run", path, dir)
	if want := "3 false false\n3 false true\ntrue\nraised"; strings.TrimSpace(out) != want {
		t.Fatalf("got %s%s\nwant %s", out, errOut, want)
	}
}

func TestCliParseChecksArguments(t *testing.T) {
	path := writeTmpFile(t, "cli.clk", `
main : () -> <io> () = {
  let p = cli.parse([
    cli.opt("top", "t", "How many") |> cli.def("10"),
    cli.opt("out", "", "Where to"),
    cli.switch("delete", "d", "Delete them")
  ])
  print(show((cli.get(p, "top"), cli.get(p, "out"), cli.flag(p, "delete"), p.args)))
}
`)
	for _, c := range []struct{ args, want string }{
		{"", "(Some(10), None, false, [])"},
		{"--top 3 f --delete g", "(Some(3), None, true, [f, g])"},
		{"-t 3 -d f", "(Some(3), None, true, [f])"},
		{"--top=3 -t=4 --out=a=b", "(Some(4), Some(a=b), false, [])"},
		{"--top -5 -7 - k=v --out -", "(Some(-5), Some(-), false, [-7, -, k=v])"},
		{"--out=--x -- --top -d --", "(Some(10), Some(--x), false, [--top, -d, --])"},
		{"--tpo 3", "unknown option --tpo; known: --top (-t), --out, --delete (-d)"},
		{"--tpo=3", "unknown option --tpo;"},
		{"-x", "unknown option -x;"},
		{"-delete", "unknown option -delete;"},
		{"f --top", "--top needs a value"},
		{"-t --delete", "-t needs a value; for one that starts with a dash, write -t=--delete"},
		{"--delete=yes", "--delete takes no value"},
	} {
		out, errOut, code := runClank(t, append([]string{"run", path}, strings.Fields(c.args)...)...)
		if ok := strings.HasPrefix(c.want, "("); ok != (code == 0) || !strings.Contains(out+errOut, c.want) {
			t.Errorf("%q: got %d %s%s\nwant %s", c.args, code, out, errOut, c.want)
		}
	}

	expectOutput(t, `
main : () -> <io> () =
  print(handle show(cli.parse([cli.opt("in", "i", "") |> cli.req])) {
    return s -> s
    raise why resume _ -> "usage: x --in FILE (${why})"
  })
`, "usage: x --in FILE (cli.parse: required option --in missing)")
}

// Clank's own flags are not arguments of the program under test.
func TestCliParseInTests(t *testing.T) {
	path := writeTmpFile(t, "args.clk", `
test "none" = assert-eq(cli.parse([cli.opt("top", "t", "")]).args ++ cli.args(), [])
`)
	if out, errOut, code := runClank(t, "test", "--json", path, "--filter", "none"); code != 0 {
		t.Errorf("got %s%s", out, errOut)
	}
}

// startServer runs a program that serves on 127.0.0.1:port and returns once
// it answers.
func startServer(t *testing.T, port, source string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	path := writeTmpFile(t, "server.clk", source)
	cmd := exec.Command(buildClank(t), "run", path)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if body, err := get(port, "/ping"); err == nil && body == "pong" {
			return cmd, &out
		}
		if time.Now().After(deadline) {
			cmd.Process.Kill()
			cmd.Wait()
			t.Fatalf("the server does not answer: %s", out.String())
		}
	}
}

func get(port, path string) (string, error) {
	resp, err := http.Get("http://127.0.0.1:" + port + path)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return string(body), err
}

// waitExit returns the exit code of a program that should end by itself.
func waitExit(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()
	timer := time.AfterFunc(10*time.Second, func() {
		t.Error("the program did not end")
		cmd.Process.Kill()
	})
	defer timer.Stop()
	cmd.Wait()
	return cmd.ProcessState.ExitCode()
}

func TestServerOutlivesMain(t *testing.T) {
	t.Run("until a handler stops it", func(t *testing.T) {
		cmd, out := startServer(t, "18931", `
main : () -> <io, exn, async> () = {
  let (tx, rx) = channel(1)
  let s = srv.new()
    |> srv.get("/ping", fn(_) => srv.res(200, "pong"))
    |> srv.get("/stop", fn(_) => {
      let s = recv(rx)
      let _ = await(spawn(fn() => srv.stop(s)))
      let again = srv.new() |> srv.start(18931)
      let _ = srv.stop(again)
      srv.res(200, "bye")
    })
    |> srv.start(18931)
  send(tx, s)
  print("main ends")
}
`)
		start := time.Now()
		if body, err := get("18931", "/stop"); body != "bye" {
			t.Errorf("got %q, %v", body, err)
		}
		if code := waitExit(t, cmd); code != 0 || strings.TrimSpace(out.String()) != "main ends" {
			t.Errorf("exit code %d, output %s", code, out)
		}
		if took := time.Since(start); took > 1900*time.Millisecond {
			t.Errorf("stopping took %v", took)
		}
	})
	t.Run("until proc.exit", func(t *testing.T) {
		cmd, _ := startServer(t, "18932", `
main : () -> <io, exn, async> () = {
  let _ = srv.new()
    |> srv.get("/ping", fn(_) => srv.res(200, "pong"))
    |> srv.get("/quit", fn(_) => {
      let _ = proc.exit(3)
      srv.res(200, "")
    })
    |> srv.start(18932)
  ()
}
`)
		get("18932", "/quit")
		if code := waitExit(t, cmd); code != 3 {
			t.Errorf("exit code %d, want 3", code)
		}
	})
}

// A failing main ends its servers, and tests and eval never wait for one. The
// tests share a port, so each must also free it.
func TestServersLeftRunningDoNotHang(t *testing.T) {
	path := writeTmpFile(t, "left.clk", `
serve : () -> <io, exn> Any = srv.new() |> srv.start(18933)
main : () -> <io, exn> () = {
  let _ = serve()
  raise("stopped early")
}
test "one" = {
  let _ = serve()
  true
}
test "two" = {
  let _ = serve()
  true
}
`)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, errOut, code := runClank(t, "run", path); code != 1 || !strings.Contains(errOut, "stopped early") {
			t.Errorf("run: %d %s", code, errOut)
		}
		if out, errOut, code := runClank(t, "test", path); code != 0 {
			t.Errorf("test: %s%s", out, errOut)
		}
		if out, errOut, code := runClank(t, "eval", "--file", path, "{\n  let _ = serve()\n  1\n}"); code != 0 || strings.TrimSpace(out) != "1" {
			t.Errorf("eval: %s%s", out, errOut)
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("a server left running keeps clank from ending")
	}
}
