package clank_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDict(t *testing.T) {
	expectOutput(t, `
count : (ws: [Str]) -> <> Dict<Str, Int> =
  for w in ws fold m = dict.new() do dict.update(m, w, 0, fn(n) => n + 1)
main : () -> <io> () = {
  let m = dict.of([("b", 1), ("a", 2)])
  let n = dict.set(dict.set(m, "c", 3), "b", 9)
  print("${m} ${n}")
  print("${dict.get(n, "c")} ${dict.get(n, "x")} ${dict.get-or(n, "x", 0) + 1} ${dict.has(n, "a")} ${dict.len(n)}")
  for (k, v) in n if v > 2 do print("${k}: ${v}")
  print(show(for (_, v) in n fold s = 0 do s + v))
  print("${dict.keys(n)} ${dict.vals(n)} ${dict.pairs(dict.del(n, "b"))}")
  print(show(dict.merge(m, dict.of([("a", 7), ("z", 8)]))))
  print(show(n |> dict.filter(fn(k, v) => k != "a" && v < 9) |> dict.map-vals(show)))
  print(show(count(["x", "y", "x"])))
  print(show(col.count-by(1..=5, fn(x) => x % 2)))
  print(show(dict.of([(1, "a"), (2, "b")]) == dict.of([(2, "b"), (1, "a")])))
  print(json.enc({counts: count(["x"]), ids: dict.of([(7, None), (3, Some(1))])}))
}
`, `dict.of([(b, 1), (a, 2)]) dict.of([(b, 9), (a, 2), (c, 3)])
Some(3) None 1 true 3
b: 9
c: 3
14
[b, a, c] [9, 2, 3] [(a, 2), (c, 3)]
dict.of([(b, 1), (a, 7), (z, 8)])
dict.of([(c, 3)])
dict.of([(x, 2), (y, 1)])
dict.of([(1, 3), (0, 2)])
true
{"counts":{"x":1},"ids":{"7":null,"3":1}}`)
}

func TestDecodingJSONIntoDicts(t *testing.T) {
	expectOutput(t, `
main : () -> <io, exn> () = {
  let r = json.as(json.dec("{\"env\": {\"X\": \"1\"}, \"ids\": {\"5\": [1]}}"), {env: dict.of([("", "")]), ids: dict.of([(0, [0])])})
  print("${dict.get(r.env, "X")} ${dict.get-or(r.ids, 5, [])}")
  print(handle show(json.as(json.dec("{\"b\": \"x\"}"), dict.of([("", 0)]))) { return x -> x, raise e resume _ -> e })
}
`, "Some(1) [1]\njson.as: b: expected Int, got Str")
}

func TestLibraryCallsRejectedByTheChecker(t *testing.T) {
	for _, c := range []struct{ expr, want string }{
		{`dict.set(dict.new(), true, 1)`, "dict keys are Str or Int, got Bool"},
		{`dict.of([(1.5, 1)])`, "dict keys are Str or Int, got Rat"},
		{`col.count-by([1], fn(x) => [x])`, "dict keys are Str or Int, got [Int]"},
		{`dict.set(dict.of([("a", 1)]), "b", "x")`, "expected Int, got Str"},
		{`len(dict.of([("a", 1)]))`, "dict.len"},
		{`let f = fn(k) => dict.set(dict.new(), k, 1) in show(f(true))`, "dict keys are Str or Int, got Bool"},
		{`let f = fn(d: Dict<Rat, Int>) => 1 in f(dict.new())`, "dict keys are Str or Int, got Rat"},
		{`dict.of([("a", 1)]).a`, "dict.get(d, \"a\")"},
		{`dict.new() < dict.of([("a", 1)])`, "dicts have no ordering"},
		{`http.req({url: "x", header: []})`, "unknown field 'header'"},
		{`http.req({method: "GET"})`, "'url' is missing"},
		{`http.req({url: "x", timeout: "5"})`, "field 'timeout' has type Str, expected Int"},
		{`col.sort-by([1, 2], fn(a, b) => a - b)`, "col.sortby"},
	} {
		out, errOut, code := runClank(t, "eval", c.expr)
		if code == 0 || !strings.Contains(out+errOut, c.want) {
			t.Errorf("%s: exit %d, want %q in:\n%s%s", c.expr, code, c.want, out, errOut)
		}
	}
}

func TestNumbersEncodingsAndSorting(t *testing.T) {
	for _, c := range []struct{ expr, want string }{
		{`[math.round(2.5), math.round(0.0 - 2.5), math.round(7), math.pow(2, 62)]`, "[3, -3, 7, 4611686018427387904]"},
		{`math.pow(2.0, 0 - 1)`, "0.5"},
		{`[str.fixed(2.5, 2), str.fixed(9007199254740993, 1), str.fixed(0.0 - 0.001, 1)]`, "[2.50, 9007199254740993.0, 0.0]"},
		{`hash.sha256("abc")`, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{`str.b64("hé?>")`, "aMOpPz4="},
		{`str.unb64("aMOpPz4")`, "hé?>"},
		{`str.url-enc("a b&c/é~")`, "a%20b%26c%2F%C3%A9~"},
		{`str.url-dec("a%20b+c")`, "a b c"},
		{`col.sort-by([("b", 1), ("a", 2), ("a", 1)], fst)`, "[(a, 2), (a, 1), (b, 1)]"},
		{`json.enc(json.del({a: 1, b: 2}, "a"))`, `{"b":2}`},
		{`json.pretty({a: [1]})`, "{\n  \"a\": [\n    1\n  ]\n}"},
		{`map(json.dec("[{}, [], \"\", 1.5, true, null]"), json.type)`, "[object, array, string, number, bool, null]"},
		{`let r = rand.int(3, 4) in r == 3 || r == 4`, "true"},
	} {
		out, errOut, code := runClank(t, "eval", c.expr)
		if code != 0 || strings.TrimSpace(out) != c.want {
			t.Errorf("%s: exit %d, got %s%s, want %s", c.expr, code, out, errOut, c.want)
		}
	}
}

func TestFileFunctions(t *testing.T) {
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	expectOutput(t, `
main : () -> <io, exn> () = {
  fs.mkdir("a/b")
  fs.append("a/log", "one,")
  fs.append("a/log", "two")
  fs.write("a/b/x.txt", "x")
  fs.cp("a", "c")
  fs.mv("c/log", "c/old")
  print(show(fs.walk("c")))
  print(fs.read("c/old"))
  let st = fs.stat("c/old")
  print("${st.size} ${st.dir} ${fs.stat("c").dir} ${st.modified > 1000000000}")
  print("${path.base("a/b/x.txt")} ${path.dir("a/b/x.txt")} ${path.ext("x.txt")} ${path.join("a", "../z")}")
  print(handle { fs.cp("a", "a/inside")  "copied" } { return x -> x, raise e resume _ -> e })
  print(handle { fs.cp("a/log", "a/log")  "copied" } { return x -> x, raise e resume _ -> e })
}
`, fmt.Sprintf(`[%s, %s]
one,two
7 false true true
x.txt %s .txt z
fs.cp: cannot copy a into itself
fs.cp: a/log and a/log are the same file`, filepath.Join("c", "b", "x.txt"), filepath.Join("c", "old"), filepath.Join("a", "b")))
	if _, err := os.Stat(filepath.Join(dir, "a", "log")); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPRequestWithHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s %s %s", r.Method, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), body)
	}))
	defer srv.Close()
	expectOutput(t, fmt.Sprintf(`
main : () -> <io, exn> () = {
  let r = http.req({url: "%[1]s", method: "patch", headers: [("Authorization", "Bearer t"), ("Content-Type", "text/plain")], body: "hi", timeout: 5000})
  print("${r.status} ${r.body}")
  print(http.req({url: "%[1]s", headers: dict.of([("Authorization", "x")])}).body)
}
`, srv.URL), "200 PATCH Bearer t text/plain hi\nGET x")
}

func TestParMap(t *testing.T) {
	expectOutput(t, `
main : () -> <io, async> () = {
  print(show(par-map([30, 1, 10], 2, fn(ms) => { sleep(ms)  ms * 2 })))
  let failed = fn() => par-map(1..=50, 4, fn(x) => if x == 7 then raise("seven") else { sleep(1)  x })
  print(handle show(failed()) { return x -> x, raise e resume _ -> e })
  print(handle show(await(spawn(fn() => if true then raise("eight") else 1))) { return x -> x, raise e resume _ -> e })
}
`, "[60, 2, 20]\nseven\neight")
}

func TestParMapCancellation(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"a shielded call finishes", `print(handle show(par-map([1, 2], 2, fn(x) => if x == 1 then { sleep(50) raise("bad") }
    else shield(fn() => { sleep(200) print("committed") x }))) { return x -> x, raise e resume _ -> e })`, "committed\nbad"},
		{"a computing call sees the cancellation", `print(handle show(par-map([1, 2], 2, fn(x) => if x == 1 then { sleep(50) raise("bad") }
    else wait-cancelled())) { return x -> x, raise e resume _ -> e })`, "bad"},
		{"spawned tasks outlive it", `print(show(map(par-map([10, 20], 2, fn(x) => spawn(fn() => { sleep(30) x })), fn(t) => await(t))))`, "[10, 20]"},
		{"a handler cannot catch its own cancellation", `print(handle show(task-group(fn() => {
    let a = spawn(fn() => handle { par-map([1], 1, fn(x) => sleep(5000)) print("not cancelled") } { return x -> x, raise e resume _ -> print("caught ${e}") })
    let b = spawn(fn() => { sleep(30) raise("sibling") })
    await(b)
    1
  })) { return x -> x, raise e resume _ -> e })`, "sibling"},
	} {
		t.Run(c.name, func(t *testing.T) {
			expectOutput(t, `
wait-cancelled : () -> <async> Int = if is-cancelled() then 0 else wait-cancelled()
main : () -> <io, async> () = {
  `+c.body+`
}
`, c.want)
		})
	}
}

func TestDictUsesItsValuesImpls(t *testing.T) {
	expectOutput(t, `
type P = P(Int, Int) deriving (Clone)
impl Show for P { show = fn(p) => "PP" }
impl Eq for P { eq = fn(a, b) => match (a, b) { (P(x, _), P(y, _)) => x == y } }
main : () -> <io> () = {
  let d = dict.of([("a", P(1, 2))])
  print(show(d))
  print("${d == dict.of([("a", P(1, 3))])} ${d == dict.of([("a", P(2, 2))])} ${clone &d == d}")
}
`, "dict.of([(a, PP)])\ntrue false true")
}

func TestDictOfAffineValuesIsAffine(t *testing.T) {
	path := writeTmpFile(t, "prog.clk", `
affine type File = File(Int)
main : () -> <io> () = {
  let d = dict.of([("a", File(1))])
  let a = dict.get(d, "a")
  let b = dict.get(d, "a")
  print("twice")
}
`)
	out, errOut, code := runClank(t, "check", path)
	if code == 0 || !strings.Contains(out+errOut, "E600") {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
}

func TestCopyingAcrossLinks(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.ToSlash(filepath.Join(dir, name)) }
	if err := os.MkdirAll(at("d/sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(at("d/sub"), at("link")); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	if err := os.Symlink(at("d"), at("d/sub/loop")); err != nil {
		t.Fatal(err)
	}
	expectOutput(t, fmt.Sprintf(`
main : () -> <io, exn> () = {
  print(handle { fs.cp("%[1]s/d", "%[1]s/link") "copied" } { return x -> x, raise e resume _ -> "refused" })
  fs.cp("%[1]s/d", "%[1]s/e")
}
`, filepath.ToSlash(dir)), "refused")
	if info, err := os.Lstat(at("e/sub/loop")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link inside was not copied as a link: %v %v", info, err)
	}
	if want, _ := os.Stat(at("d/sub")); want != nil {
		if got, err := os.Stat(at("e/sub")); err != nil || got.Mode() != want.Mode() {
			t.Fatalf("mode of the copied directory: %v %v, want %v", got, err, want.Mode())
		}
	}
}

// Printed lines come out as they are printed, in step with stderr.
func TestEprintGoesToStderr(t *testing.T) {
	stdout, stderr, code := checkAndRun(t, `main : () -> <io> () = { print("out")  eprint("err") }`)
	if code != 0 || strings.TrimSpace(stdout) != "out" || strings.TrimSpace(stderr) != "err" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestLibraryAnswersFoundByTheFullCheck(t *testing.T) {
	expectOutput(t, `
main : () -> <io, exn> () = {
  print(srv.json(200, {m: "a\"b", n: [1, 2]}).body)
  let d = dt.from(1700000000)
  print("${dt.fmt(d, "%Y-%m-%dT%H:%M:%S")} ${dt.fmt(d, "DD/MM/YY HH:mm:ss")} ${dt.fmt(d, "%a %d %b")}")
  print(dt.iso(dt.parse("2024-02-29", "%Y-%m-%d")))
  print(show(csv.opts({delim: ";"}, "a;b")))
  print(handle show(csv.opts({sep: ";"}, "a;b")) { return x -> x, raise e resume _ -> e })
}
`, `{"m":"a\"b","n":[1,2]}
2023-11-14T22:13:20 14/11/23 22:13:20 Tue 14 Nov
2024-02-29T00:00:00Z
[[a, b]]
csv.opts: unknown option 'sep'; the only one is delim`)
	out, errOut, code := runClank(t, "eval", `"${str.pad("ab", 5)}"`)
	if code == 0 || !strings.Contains(out+errOut, "'str.pad' still needs an argument of type Str") {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
}

// Flags after the file are the program's, also those that clank has too.
func TestFlagsReachTheProgram(t *testing.T) {
	path := writeTmpFile(t, "args.clk", `main : () -> <io> () = print(show(cli.args()))`)
	want := "[--name, bob, -x, --json, --, --help]"
	for _, args := range [][]string{
		{"run", path, "--name", "bob", "-x", "--json", "--", "--help"},
		{path, "--name", "bob", "-x", "--json", "--", "--help"},
		{"run", path, "--", "--name", "bob", "-x", "--json", "--", "--help"},
	} {
		if out, errOut, code := runClank(t, args...); code != 0 || strings.TrimSpace(out) != want {
			t.Errorf("clank %v: exit %d, got %s%s", args, code, out, errOut)
		}
	}
}

// A key that isn't there but shares a place with one that is has no count.
func TestCountByWithManyKeys(t *testing.T) {
	expectOutput(t, `
main : () -> <io> () = {
  let once = col.count-by(1..=2000, fn(x) => "k${x}")
  print(show(col.all(dict.vals(once), fn(n) => n == 1)))
}
`, "true")
}

// The accumulator's type becomes known inside the loop, also when it holds a
// type of the program.
func TestFoldAccumulatorOfOwnType(t *testing.T) {
	expectOutput(t, `
type Stat = Stat(Int)
add-one : (m: Dict<Str, Stat>, k: Str) -> <> Dict<Str, Stat> = dict.set(m, k, Stat(1))
keep : (m: Option<Stat>) -> <> Option<Stat> = Some(Stat(2))
main : () -> <io> () = {
  let m = for k in ["a", "b"] fold m = dict.new() do add-one(m, k)
  let o = for _ in [1] fold o = None do keep(o)
  print("${dict.len(m)} ${match o { Some(Stat(n)) => n, None => 0 }}")
}
`, "2 2")
}

func TestJSONKeepsMarkupAndOptionsTakeNegativeNumbers(t *testing.T) {
	path := writeTmpFile(t, "x.clk", `
main : () -> <io, exn> () = {
  let p = cli.parse([cli.opt("top", "t", "")])
  print(json.enc({a: "<b> & c", d: dict.of([("<k>", 1)])}))
  print(json.pretty({a: "<b>"}))
  print(show((cli.get(p, "top"), cli.pos(p, 0))))
}
`)
	out, errOut, _ := runClank(t, "run", path, "--top", "-5", "f")
	if want := "{\"a\":\"<b> & c\",\"d\":{\"<k>\":1}}\n{\n  \"a\": \"<b>\"\n}\n(Some(-5), Some(f))"; strings.TrimSpace(out) != want {
		t.Fatalf("got %s%s\nwant %s", out, errOut, want)
	}
}

func TestTestsImportFromSrc(t *testing.T) {
	p := newPkgProject(t)
	p.write("clank.pkg", manifestOf("app", "1.0.0", ""))
	p.write("src/a.clk", "mod a\nuse b (four)\npub f : () -> <> Int = four()\n")
	p.write("src/b.clk", "mod b\npub four : () -> <> Int = 4\n")
	p.write("test/a_test.clk", "use a (f)\ntest \"x\" = assert-eq(f(), 4)\n")
	p.write("test/b_test.clk", "use src.a (f)\ntest \"y\" = assert-eq(f(), 4)\n")
	if out := p.ok("test"); !strings.Contains(out, "2 passed") {
		t.Fatal(out)
	}
}

func TestLintKnowsEffectAndTestUsesOfImports(t *testing.T) {
	path := writeTmpFile(t, "x.clk", `use store (store, only-tested, unused)
f : () -> <store> Str = perform load(())
test "x" = assert-eq(only-tested(), 1)
`)
	out, errOut, _ := runClank(t, "lint", path)
	if got := out + errOut; strings.Contains(got, "'store'") || strings.Contains(got, "'only-tested'") {
		t.Fatal(got)
	}
}

func TestBracesInsideInterpolation(t *testing.T) {
	out, errOut, _ := runClank(t, "eval", `"${match Some(1) { Some(n) => n, None => 0 }} ${{a: "${{b: 2}.b}"}.a} {x}"`)
	if strings.TrimSpace(out) != "1 2 {x}" {
		t.Fatal(out, errOut)
	}
	path := writeTmpFile(t, "x.clk", "main : () -> <io> () = print(\"${match Some(1) { Some(n) => n, None => 0 }}\")\n")
	if out, errOut, code := runClank(t, "fmt", path); code != 0 {
		t.Fatal(out, errOut)
	}
	if out, errOut, _ := runClank(t, "run", path); strings.TrimSpace(out) != "1" {
		t.Fatal(out, errOut)
	}
}

func TestConstrainedGenericCalls(t *testing.T) {
	expectOutput(t, `
total : (xs: [A]) -> <> [A] where Ord A = col.sort(xs)
text : (x: A) -> <> Str where Show A = show(x)
twice : (x: B) -> <> Str where Show B = text(x) ++ text(x)
main : () -> <io> () = {
  let top = fn(xs) => head(total(xs))
  let inner = fn(x) => text(x)
  print("${top([3, 1])} ${inner(4)} ${twice(5)} ${text(Some(1))} ${text(dict.of([("a", 1)]))}")
}
`, "1 4 55 Some(1) dict.of([(a, 1)])")
	path := writeTmpFile(t, "x.clk", `
type P = P(Int)
text : (x: A) -> <> Str where Ord A = show(x)
main : () -> <io> () = print(text(P(1)))
`)
	if out, errOut, code := runClank(t, "check", path); code == 0 || !strings.Contains(out+errOut, "E205") {
		t.Fatal(out, errOut)
	}
}

func TestDateFormatText(t *testing.T) {
	expectOutput(t, `
main : () -> <io, exn> () = {
  let d = dt.from(0)
  print("${dt.fmt(d, "%%Y 100%% Mon 1 %Y")}|${dt.fmt(d, "Week 1 YYYY")}|${dt.fmt(d, "summer %y")}|${dt.fmt(d, "2006/01")}")
  print(dt.iso(dt.parse("2024-02-29T12:00:00+02:00", "ISO")))
  print(dt.iso(dt.parse("29 Feb 2024 23:00 -0100", "%d %b %Y %H:%M %z")))
}
`, "%Y 100% Mon 1 1970|Week 1 1970|summer 70|1970/01\n2024-02-29T10:00:00Z\n2024-03-01T00:00:00Z")
}
