package clank_test

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Problems that agents writing their first Clank scripts ran into.

func TestFailedTaskStopsTheGroup(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"body waiting on a channel", `
  let (tx, rx) = channel(0)
  task-group(fn() => { spawn(fn() => { sleep(20) raise("boom") }) recv(rx) })`, "boom"},
		{"body asleep", `task-group(fn() => { spawn(fn() => raise("boom")) sleep(20000) })`, "boom"},
		{"body in an inner group", `task-group(fn() => { spawn(fn() => { sleep(20) raise("boom") }) task-group(fn() => sleep(20000)) })`, "boom"},
		{"other tasks", `task-group(fn() => { spawn(fn() => sleep(20000)) let t = spawn(fn() => sleep(20000)) spawn(fn() => raise("boom")) await(t) })`, "boom"},
		{"a body that failed first", `task-group(fn() => { spawn(fn() => sleep(20000)) raise("body") })`, "body"},
		{"a limit around it", `print(show(with-timeout(50, fn() => task-group(fn() => { spawn(fn() => sleep(20000)) sleep(20000) }))))`, "None\nfine"},
		{"a stream that outlives the group", `
  let it = task-group(fn() => iter.map(iter.range(1, 3), fn(n) => n * 2))
  print(show(collect(it)))`, "[2, 4, 6]\nfine"},
		{"a busy body that checks", `task-group(fn() => { spawn(fn() => { sleep(50) raise("boom") }) count-up(0) })`, "boom"},
		{"groups in a row", `for n in 1..=3 do print(handle { task-group(fn() => { spawn(fn() => raise("no " ++ show(n))) sleep(20000) }) "?" } { return x -> x, raise e resume _ -> e })`, "no 1\nno 2\nno 3\nfine"},
	} {
		t.Run(c.name, func(t *testing.T) {
			start := time.Now()
			expectOutput(t, `
count-up : (n: Int) -> <async> () = { check-cancel() count-up(n + 1) }
go : () -> <io, async, exn> () = {
`+c.body+`
  ()
}
main : () -> <io, async, exn> () = print(handle { go() "fine" } { return x -> x, raise e resume _ -> show(e) })
`, c.want)
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("took %v", d)
			}
		})
	}
}

func TestSelectWaitOnDifferentThings(t *testing.T) {
	expectOutput(t, `
wait : (nums: Receiver<Int>, word: Future<Str>, ms: Int) -> <async, exn> Str =
  select-wait([(nums, fn(n: Int) => show(n)), (word, fn(s) => s), (ms, fn(_) => "late")])
main : () -> <io, async, exn> () = {
  let (tx, rx) = channel(1)
  let slow = spawn(fn() => { sleep(20000) "slow" })
  print(wait(rx, slow, 20))
  print(wait(rx, spawn(fn() => "word"), 20000))
  send(tx, 7)
  print(wait(rx, slow, 20000))
}
`, "late\nword\n7")
	if stderr, code := checkOnly(t, `
main : () -> <io, async> () = print(select-wait([(5, fn(_) => "a"), (6, fn(_) => 1)]))
`); code == 0 || !strings.Contains(stderr, "E306") {
		t.Errorf("arms with different results: exit %d, %s", code, stderr)
	}
}

// waitGone fails when a process that wrote its id to file still runs.
func waitGone(t *testing.T, file string) {
	t.Helper()
	var pid string
	for i := 0; i < 100; i++ {
		data, _ := os.ReadFile(file)
		if pid = strings.TrimSpace(string(data)); pid != "" && exec.Command("kill", "-0", pid).Run() != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	exec.Command("kill", "-9", pid).Run()
	t.Errorf("the program %q was left running", pid)
}

func TestStoppingKillsTheWholeProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix shell")
	}
	for name, body := range map[string]string{
		"sh timeout":         `with-timeout(500, fn() => proc.sh("CMD"))`,
		"run timeout":        `with-timeout(500, fn() => proc.run("sh", ["-c", "CMD"]))`,
		"stream timeout":     `with-timeout(500, fn() => iter.count(proc.stream("CMD")))`,
		"stream given up":    `iter.first(proc.stream("echo a; CMD"))`,
		"exit":               `{ spawn(fn() => proc.sh("CMD")) spawn(fn() => iter.count(proc.stream("sleep 0.4"))) sleep(500) proc.exit(0) }`,
		"exit past a shield": `{ spawn(fn() => shield(fn() => proc.sh("CMD"))) sleep(500) proc.exit(0) }`,
		"iter-close":         `{ let it = proc.stream("echo a; CMD") next(it) sleep(300) iter-close(it) }`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pid := filepath.Join(t.TempDir(), "pid")
			// The shell waits for a shell, which waits for the sleep.
			body = strings.ReplaceAll(body, "CMD", "sh -c 'sleep 60 & echo $! > "+pid+"; wait; true'; true")
			_, stderr, code := checkAndRun(t, "main : () -> <io, async, exn> () = {\n  let _ = "+body+"\n  ()\n}\n")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			if name == "stream given up" {
				return // killed as soon as it was given up, maybe before it wrote its id
			}
			waitGone(t, pid)
		})
	}
}

func TestSignalStopsTheProgramsItRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses signals")
	}
	if signal.Ignored(syscall.SIGINT) {
		t.Skip("SIGINT is ignored here, as for a job in the background, and clank keeps it so")
	}
	for sig, want := range map[syscall.Signal]int{syscall.SIGTERM: 143, syscall.SIGINT: 130} {
		dir := writeProject(t, map[string]string{"main.clk": `
main : () -> <io, async, exn> () = {
  print("ready")
  proc.sh("sh -c 'sleep 60 & echo $! > pid; echo started >&2; wait; true'; true")
  ()
}
`})
		cmd := exec.Command(buildClank(t), "run", "main.clk")
		cmd.Dir = dir
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		bufio.NewReader(out).ReadString('\n')
		pid := filepath.Join(dir, "pid")
		for i := 0; i < 500; i++ {
			if data, _ := os.ReadFile(pid); len(data) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cmd.Process.Signal(sig)
		cmd.Wait()
		if code := cmd.ProcessState.ExitCode(); code != want {
			t.Errorf("%v: exit %d, want %d", sig, code, want)
		}
		waitGone(t, pid)
	}
}

// Ctrl-C in a terminal reaches clank and the program it runs at the same
// moment. The script must not take the program's death for a result.
func TestCtrlCDoesNotLetTheScriptGoOn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses signals")
	}
	if signal.Ignored(syscall.SIGINT) {
		t.Skip("SIGINT is ignored here, as for a job in the background, and clank keeps it so")
	}
	clank := buildClank(t)
	for _, call := range []string{`proc.sh("trap 'echo saved; exit 0' INT; sleep 5")`, `proc.sh("trap 'exit 1' INT; sleep 5")`, `proc.run("sleep", ["5"])`, `iter.count(proc.stream("exec sleep 5"))`, `handle proc.sh("sleep 5") { return x -> x, raise e resume _ -> e }`} {
		dir := writeProject(t, map[string]string{"main.clk": "main : () -> <io, async, exn> () = {\n  print(\"ready\")\n  " + call + "\n  print(\"went on\")\n}\n"})
		var wg sync.WaitGroup
		for i := 0; i < 15; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cmd := exec.Command(clank, "run", "main.clk")
				cmd.Dir = dir
				ownGroup(cmd)
				pipe, _ := cmd.StdoutPipe()
				out := bufio.NewReader(pipe)
				if err := cmd.Start(); err != nil {
					t.Error(err)
					return
				}
				out.ReadString('\n')
				time.Sleep(500 * time.Millisecond) // for the program to start
				interruptGroup(cmd)
				rest, _ := io.ReadAll(out)
				cmd.Wait()
				if code := cmd.ProcessState.ExitCode(); code != 130 || len(rest) > 0 {
					t.Errorf("%s: exit %d, output %q", call, code, rest)
				}
			}()
		}
		wg.Wait()
	}
}

func TestNextLeavesOnlyTheValue(t *testing.T) {
	expectOutput(t, `
main : () -> <io, exn> () = {
  let it = iter-of([1, 2, 3])
  let f = fn(x) => x + next(it)
  print(show([f(10), 5, iter-next(it), f(20)]))
  let n = ref-new(0)
  let mk = fn() => iter-new(fn(_) => if ref-modify(n, fn(k) => k + 1) > 2 then None else Some(ref-read(n)), fn() => print("closed"))
  print(show(collect(mk())))
  iter-close(mk())
}
`, "[11, 5, 2, 23]\nclosed\n[1, 2]\nclosed")
}

func TestNumbersAsWritten(t *testing.T) {
	expectOutput(t, `
main : () -> <io> () = {
  print(show([6.02e3, 25e-1, 1.5E+2, 2e0]))
  print(show(map([0.5, 1.5, 2.5, -2.5, 0.125, 1.005, 1e21], fn(x) => str.fixed(x, 0))))
  print(str.fixed(0.125, 2) ++ " " ++ str.fixed(2.0, 2))
  print(show((math.ceil(2.1), math.floor(-2.1), math.floor(3))))
  print(show(map(["1_0", "nan", "inf", "-Inf", "0x1p4", "", "1e3", "-2.5"], fn(s) => str.rat(s))))
}
`, `[6020.0, 2.5, 150.0, 2.0]
[1, 2, 3, -3, 0, 1, 1000000000000000000000]
0.13 2.00
(3, -3, 3)
[None, None, None, None, None, None, Some(1000.0), Some(-2.5)]`)
}

func TestMistakesAreExplained(t *testing.T) {
	const main = "\nmain : () -> <io> () = print(\"x\")\n"
	for src, want := range map[string]string{
		"f : () -> <> Rat = 1e999" + main:         "number too large",
		"f : (a: A) -> <> {v: A} = {v: 1}" + main: "E307",
		"type Unit = A" + main:                    "'Unit' is a type of the language itself",
		"type Str = S(Int)" + main:                "'Str' is a type of the language itself",
	} {
		if stderr, code := checkOnly(t, src); code == 0 || !strings.Contains(stderr, want) {
			t.Errorf("%s: exit %d, %s", src, code, stderr)
		}
	}
}

func TestSameNamedModuleUnderTest(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"clank.pkg":      "name = \"demo\"\nversion = \"0.1.0\"\n",
		"src/dates.clk":  "pub two : () -> <> Int = 2\n",
		"test/dates.clk": "use dates (two)\ntest \"two\" = assert-eq(two(), 2)\n",
		"src/self.clk":   "use self (a)\nmain : () -> <> () = ()\n",
		"src/broken.clk": "pub a : () -> <> Int =\n  (1 +\n",
		"src/uses.clk":   "use broken (a)\nmain : () -> <> () = ()\n",
	})
	for _, args := range [][]string{{"test", filepath.Join(dir, "test", "dates.clk")}, {"check", filepath.Join(dir, "test", "dates.clk")}} {
		if out, stderr, code := runClank(t, args...); code != 0 {
			t.Errorf("%v: %s%s", args, out, stderr)
		}
	}
	if _, stderr, _ := runClank(t, "check", filepath.Join(dir, "src", "self.clk")); !strings.Contains(stderr, "self.clk imports itself") {
		t.Errorf("self import: %s", stderr)
	}
	if _, stderr, _ := runClank(t, "check", filepath.Join(dir, "src", "uses.clk")); !strings.Contains(stderr, "broken.clk': 3:") {
		t.Errorf("no position in %s", stderr)
	}
}

func TestDocFindsBuiltinsAndModules(t *testing.T) {
	for _, c := range [][2]string{{"sleep", "Signature: Int"}, {"dt", "dt.unix-ms"}} {
		if out, stderr, code := runClank(t, "doc", c[0]); code != 0 || !strings.Contains(out, c[1]) {
			t.Errorf("doc %s: exit %d, %s%s", c[0], code, out, stderr)
		}
	}
	if _, _, code := runClank(t, "doc", "no-such-library"); code == 0 {
		t.Error("doc of an unknown library succeeded")
	}
}

func TestSpreadIsAUse(t *testing.T) {
	file := filepath.Join(writeProject(t, map[string]string{"a.clk": `
main : () -> <io> () = {
  let base = {a: 1}
  print(show({b: 2, ..base}))
}
`}), "a.clk")
	if out, stderr, _ := runClank(t, "lint", file); strings.Contains(out+stderr, "W100") {
		t.Errorf("lint: %s%s", out, stderr)
	}
}

func checkOnly(t *testing.T, src string) (stderr string, code int) {
	t.Helper()
	_, stderr, code = runClank(t, "check", filepath.Join(writeProject(t, map[string]string{"a.clk": src}), "a.clk"))
	return stderr, code
}

func TestLetKeepsAFunctionGeneral(t *testing.T) {
	expectOutput(t, `
twice : (x: A) -> <> (A, A) = (x, x)
f : (x: A, y: B) -> <> Str = { let s = show let t = twice s(x) ++ s(y) ++ s((t(x), t(y))) }
main : () -> <io> () = {
  print(f(1, "a"))
  let n = len
  print(show(n([1]) + n(["a", "b"])))
  let r = ref-new([])
  let q = r
  ref-write(q, [1])
  print(show(ref-read(r)))
}
`, "1a((1, 1), (a, a))\n3\n[1]")
	if stderr, code := checkOnly(t, `
main : () -> <io> () = {
  let r = ref-new(1)
  let q = r
  ref-write(q, "a")
}
`); code == 0 {
		t.Errorf("a Ref took two types: %s", stderr)
	}
	if stderr, _ := checkOnly(t, `
f : (xs: [A]) -> <> [A] = map(xs, fn(x: String) => x)
main : () -> <> () = ()
`); !strings.Contains(stderr, "did you mean Str") {
		t.Errorf("fn(x: String): %s", stderr)
	}
}

func TestLambdaTypesCanUseTheSignaturesParameters(t *testing.T) {
	expectOutput(t, `
type Box<A> = Box(A)
pair : (xs: [A], z: B) -> <> [(A, B)] = map(xs, fn(x: A) => (x, z))
unbox : (bs: [Box<A>]) -> <> [A] = map(bs, fn(b: Box<A>) => match b { Box(x) => x })
pick : (f: (A) -> Bool, xs: [A]) -> <> [A] = fold(xs, [], fn(acc: [A], x: A) => if f(x) then acc ++ [x] else acc)
impl Show for Box<A> { show = fn(b) => { let f = fn(x: A) => "box" match b { Box(x) => f(x) } } }
main : () -> <io> () = {
  print(show(pair([1], "a")))
  print(show(unbox([Box(1), Box(2)])))
  print(show(pick(fn(n) => n > 1, [1, 2])))
  print(show(Box(1)))
}
`, "[(1, a)]\n[1, 2]\n[2]\nbox")
	if stderr, code := checkOnly(t, `
swap : (x: A, y: B) -> <> [A] = map([y], fn(v: A) => v)
main : () -> <> () = ()
`); code == 0 {
		t.Errorf("a B was accepted as an A: %s", stderr)
	}
}

func TestPatternsAndTypesWhereValuesGetNames(t *testing.T) {
	expectOutput(t, `
type Entry = Entry(Int, Str)
swap-all : (xs: [(A, B)]) -> <> [(B, A)] = map(xs, fn((a, b)) => (b, a))
first : (x: A, y: B) -> <> A = { let kept: A = x kept }
main : () -> <io> () = {
  print(show(swap-all([(1, "a"), (2, "b")])))
  print(show(map([{name: "x", age: 3}], fn({name, age}) => name ++ show(age))))
  print(show(map([Entry(1, "one")], fn(Entry(n, s)) => s ++ show(n))))
  print(show(fold([(1, 2), (3, 4)], 0, fn(acc, (a, b)) => acc + a * b)))
  print(show(filter([(1, 2), (4, 3)], fn((a, b): (Int, Int)) => a > b)))
  let f = fn((a, _), (_, d)) => fn((x, y)) => a + d + x + y
  print(show(f((1, 0), (0, 2))((3, 4))))
  let (lo, hi) = for x in [3, 1, 2] fold (lo, hi) = (9, 0) do (math.min(lo, x), math.max(hi, x))
  print(show((lo, hi)))
  print(show(for (i, x) in [(1, 10), (2, 20)] if i > 1 fold (n, sum) = (0, 0) do (n + 1, sum + x)))
  print(show(for x in [1, 2] fold (n, inner) = (0, 0) do (n + x, for y in [x, x] fold k = inner do k + y)))
  let none: Option<Int> = None
  let xs: [Str] = []
  let g: (Int) -> Int = fn(n) => n + 1
  let r: {a: Int} = {a: g(1)}
  let half: Rat = 0.5 in print(show((none, xs, r, half)))
  print(show(first(1, "b")))
}
`, `[(a, 1), (b, 2)]
[x3]
[one1]
14
[(4, 3)]
10
(1, 3)
(1, 20)
(3, 6)
(None, [], {a: 2}, 0.5)
1`)
	const main = "\nmain : () -> <io> () = "
	for src, want := range map[string]string{
		main + `{ let n: Int = "a" print(show(n)) }`:                                   "let n: expected Int, got Str",
		main + `{ let n: Integer = 1 print(show(n)) }`:                                 "did you mean Int",
		main + `{ let n: Int{n > 0} = 1 print(show(n)) }`:                              "E318",
		main + `{ let ns: [Int{n > 0}] = [1] print(show(ns)) }`:                        "E318",
		"f : (x: A) -> <> A = { let z: {v: A} = {v: 1} z.v }" + main + `()`:            "let z: expected {v: A}",
		main + `{ let f: (Int) -> Int = fn(n) => { print("x") n } print(show(f(1))) }`: "let f:",
		main + `{ let r: {a: Str} = {a: 1} print(show(r)) }`:                           "E302",
		main + `{ let xs: [Str] = [] print(show(xs ++ [1])) }`:                         "Str",
		main + `print(show(map([Some(1)], fn(Some(x)) => x)))`:                         "E308",
		main + `print(show(map([(1, 2)], fn((a, b, c)) => a)))`:                        "expected (Int, Int), got a pattern for a tuple of 3",
		main + `print(show(map([(1, 2)], fn((a, b)) => a ++ "x")))`:                    "Str",
		"f : (x: A, y: B) -> <> A = { let z: A = y z }" + main + `()`:                  "E307",
	} {
		if stderr, code := checkOnly(t, src); code == 0 || !strings.Contains(stderr, want) {
			t.Errorf("%s: exit %d, %s", src, code, stderr)
		}
	}
	runOK(t, map[string]string{
		"shapes.clk": "pub type Shape = Dot | Line(Int)\n",
		"main.clk":   "use shapes as s\ntype Shape = Mine\nmain : () -> <io> () = { let a: s.Shape = s.Line(2) let b: Shape = Mine print(show((a, b))) }\n",
	}, "(Line(2), Mine)")
	file := filepath.Join(writeProject(t, map[string]string{"a.clk": `main : () -> <io> () = {
  let xs: [Int] = [1]
  print(show(map([(1, 2)], fn((a, b)) => map([(a, b)], fn((c, d)) => a + b + c + d))))
  print(show(for x in xs fold (a, b) = (0, 0) do (a + x, b)))
}
`}), "a.clk")
	if out, stderr, code := runClank(t, "lint", file); code != 0 || strings.Contains(out+stderr, "$") || strings.Contains(out+stderr, "W") {
		t.Errorf("lint: %s%s", out, stderr)
	}
	if out, stderr, code := runClank(t, "fmt", "--check", file); code != 0 {
		t.Errorf("fmt: %s%s", out, stderr)
	}
}

func TestPatternsMustFitTheType(t *testing.T) {
	const main = "\nmain : () -> <io, exn> () = "
	for src, ok := range map[string]bool{
		`print(match (1, 2, 3) { (a, b) => "x", _ => "o" })`:                          false,
		`print(match (1, 2) { [a] => "x", _ => "o" })`:                                false,
		`print(match "s" { 1 => "x", _ => "o" })`:                                     false,
		`print(match [1] { Some(a) => "x", _ => "o" })`:                               false,
		`print(match Some(1) { {a} => "x", _ => "o" })`:                               false,
		`{ let (a, b, c) = (1, 2) print(show(a)) }`:                                   false,
		`for (a, b) in [1, 2] do print(show(a))`:                                      false,
		`print(match Some((1, 2)) { Some((a, b, c)) => "x", _ => "o" })`:              false,
		`print(match json.dec("[1]") { [a] => "x", {b} => "y", 1 => "z", _ => "o" })`: true,
		`print(match 1.5 { 1 => "x", _ => "o" })`:                                     true,
		`print(match () { () => "x" })`:                                               true,
		`print(show(for (k, v) in dict.of([("a", 1)]) do (v, k)))`:                    true,
		`print(show(for (k, v) in iter.enumerate(iter-of(["a"])) do (v, k)))`:         true,
		`print(match {a: 1, b: 2} { {a, ..} => "x" })`:                                false, // not the syntax
		`print(match {a: 1, b: 2} { {a} => "x" })`:                                    true,
		`print(match ("a", [1]) { ("a", [n]) => show(n), _ => "o" })`:                 true,
	} {
		if stderr, code := checkOnly(t, main+src+"\n"); (code == 0) != ok {
			t.Errorf("%s: exit %d, %s", src, code, stderr)
		}
	}
}

// Like TestStoppingKillsTheWholeProgram, but it also runs on Windows: the
// program started by the shell shows that it lives by appending to a file.
func TestTimeoutKillsProgramsOnEverySystem(t *testing.T) {
	bin := buildClank(t)
	name := filepath.Base(bin)
	for i, call := range []string{
		`proc.sh("` + name + ` run beat.clk && echo done")`,
		`iter.count(proc.stream("` + name + ` run beat.clk && echo done"))`,
	} {
		dir := writeProject(t, map[string]string{
			"beat.clk": `main : () -> <io, async, exn> () = for _ in 1..=600 do { fs.append("beats", "x") sleep(50) }`,
			"main.clk": `
wait-for-beats : () -> <io, async, exn> () = if fs.exists("beats") then () else { sleep(20) wait-for-beats() }
main : () -> <io, async, exn> () = {
  let r = handle {
    task-group(fn() => { spawn(fn() => { ` + call + `
    () }) wait-for-beats() sleep(300) "stopped" })
  } { return x -> x, raise e resume _ -> "failed: " ++ e }
  let limited = with-timeout(2500, fn() => { ` + call + `
    () })
  print(r ++ show(limited))
}`,
		})
		cmd := exec.Command(bin, "run", "main.clk")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if strings.TrimSpace(string(out)) != "stoppedNone" {
			t.Fatalf("%d: %v, %s", i, err, out)
		}
		size := func() int64 {
			info, err := os.Stat(filepath.Join(dir, "beats"))
			if err != nil {
				t.Fatal(err)
			}
			return info.Size()
		}
		before := size()
		time.Sleep(600 * time.Millisecond)
		if after := size(); after != before {
			t.Errorf("%s: the program still runs", call)
		}
	}
}
