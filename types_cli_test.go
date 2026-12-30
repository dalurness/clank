package clank_test

import (
	"fmt"
	"strings"
	"testing"
)

const ledgerModule = `
pub type Account = {name: Str, cents: Int}
pub type Page<T> = {items: [T], next: Option<Int>}
pub type Kind = Cash | Card(Str)
pub effect audit { note : Str -> () }
pub interface Label { label : (Self) -> Str }
type Hidden = {x: Int}
pub open-acct : (n: Str) -> <> Account = {name: n, cents: 0}
pub parse : (s: Str) -> <> Result<Int, Str> =
  match str.int(s) { Some(n) => Ok(n)  None => Err("bad " ++ s) }
`

// `type Name = {...}` and `module.Type` together, through the binary.
func TestRecordTypesAndModuleTypes(t *testing.T) {
	runOK(t, map[string]string{
		"ledger.clk": ledgerModule,
		"main.clk": `
use ledger
use ledger as l
type User = {name: Str, tags: [Str]}
type Team = {lead: User, members: [User]}
type Pair<A, B> = {fst: A, snd: B}
type Handler<E> = {run: (Str) -> <E> ()}
type Box = Box(ledger.Account)
type Slot<User> = Slot(User) | Free
impl ledger.Label for Box { label = fn(b) => match b { Box(a) => a.name } }
older : (u: User) -> <> User = {name: u.name ++ "!", ..u}
swap : (p: Pair<A, B>) -> <> Pair<B, A> = {fst: p.snd, snd: p.fst}
total : (xs: [ledger.Account]) -> <> Int = fold(xs, 0, fn(acc, a: l.Account) => acc + a.cents)
size : (p: ledger.Page<User>) -> <> Int = len(p.items)
log : (s: Str) -> <ledger.audit> () = perform ledger.note(s)
each : (h: Handler<E>) -> <E> () = { let r = h.run  r("ran") }
kind : (k: ledger.Kind) -> <> Str = match k { Cash => "cash"  Card(n) => n }
slot : (s: Slot<Int>) -> <> Int = match s { Slot(n) => n  Free => 0 }
main : () -> <io, exn> () = {
  let u = json.as(json.dec("{\"name\":\"ada\",\"tags\":[\"x\"]}"), {name: "", tags: [""]})
  print(older(u).name)
  print(show(swap({fst: 1, snd: "s"}).snd))
  print(show(total([{name: "a", cents: 4}, ledger.open-acct("z")])))
  print(show(size({items: [u], next: None})))
  print(show(slot(Slot(5))))
  each({run: fn(s) => print(s)})
  print(kind(ledger.Card("visa")))
  handle log("noted") { return _ -> (), note s resume k -> { print(s)  k(()) } }
  print(ledger.label(Box(ledger.open-acct("boxed"))))
  for t in [{lead: u, members: [u, u]}] do print(show(len(t.members)))
}
`,
	}, "ada!\n1\n4\n1\n5\nran\nvisa\nnoted\nboxed\n2")

	// Two modules may use one name; the module tells them apart.
	runOK(t, map[string]string{
		"a.clk": "pub type User = {id: Int}\npub mk : () -> <> User = {id: 7}",
		"b.clk": "pub type User = {name: Str}",
		"main.clk": `
use a
use b
use a (User as U)
f : (x: a.User, y: b.User, z: U) -> <> Str = y.name ++ show(x.id + z.id)
main : () -> <io> () = print(f(a.mk(), {name: "n"}, {id: 1}))
`,
	}, "n8")

	// A record as the source of a conversion.
	runOK(t, map[string]string{"main.clk": `
type Raw = {name: Str}
type Wrapped = Wrapped(Str)
impl From<Raw> for Wrapped { from = fn(r) => Wrapped(r.name) }
main : () -> <io> () = match from({name: "q"}) { Wrapped(s) => print(s) }
`}, "q")
}

func TestRecordTypesFromPackages(t *testing.T) {
	runOK(t, map[string]string{
		"clank.pkg":           "name = \"app\"\nversion = \"0.1.0\"\n\n[deps]\nbank = { path = \"lib\" }\n",
		"lib/clank.pkg":       "name = \"bank\"\nversion = \"0.1.0\"\n",
		"lib/src/ledger.clk":  "pub type Account = {name: Str}\npub type Kind = Cash | Card(Str)",
		"lib/src/bank.clk":    "use ledger\npub owner : (a: ledger.Account, k: ledger.Kind) -> <> Str = a.name",
		"lib/src/private.clk": "type Account = {other: Int}\nsecret : (a: Account) -> <> Int = a.other",
		"main.clk": `
use &bank
use &bank as b
f : (a: bank.Account, k: b.Kind) -> <> Str = bank.owner(a, k)
main : () -> <io> () = print(f({name: "ann"}, bank.Cash))
`,
	}, "ann")
}

func TestRecordTypeErrors(t *testing.T) {
	const main = "\nmain : () -> <io> () = print(\"x\")\n"
	doubling := "type A0 = {x: Int}\n"
	for i := 1; i < 40; i++ {
		doubling += fmt.Sprintf("type A%d = {a: A%d, b: A%d}\n", i, i-1, i-1)
	}
	for name, c := range map[string]struct {
		src  string
		want []string
	}{
		"contains itself":     {`type T = {kids: [T]}`, []string{"E315", "`type T = T({...})`"}},
		"contain each other":  {"type A = {b: Option<B>}\ntype B = {a: [A]}\nf : (a: A, b: B) -> <> Int = 1", []string{"E315"}},
		"too few parameters":  {"type P<T> = {x: T}\nf : (a: P) -> <> Int = 1", []string{"E314", "takes 1 type parameter(s), got 0"}},
		"too many parameters": {"type P = {x: Int}\nf : (a: P<Int>) -> <> Int = 1", []string{"E314", "takes 0 type parameter(s), got 1"}},
		"undeclared":          {`type P = {x: T}`, []string{"E300", "`type P<T> = ...`"}},
		"undeclared effect":   {`type P = {x: () -> <E> ()}`, []string{"E300", "unknown effect 'E'"}},
		"impl":                {"type U = {n: Str}\nimpl Show for U { show = fn(u) => u.n }", []string{"E206"}},
		"twice":               {"type U = {n: Str}\ntype U = {n: Str}", []string{"E309"}},
		"wrong field":         {"type U = {n: Str}\nu : () -> <> U = {n: 1}", []string{"E302", "expected Str, got Int"}},
		"extra field":         {"type U = {n: Str}\nu : () -> <> U = {n: \"\", m: 1}", []string{"E303", "extra fields: m"}},
		"deriving":            {`type U = {n: Str} deriving (Show)`, []string{"E100", "takes no 'deriving'"}},
		"open":                {`type U = {n: Str | r}`, []string{"E100", "lists all its fields"}},
		"affine":              {`affine type U = {n: Str}`, []string{"E100", "`affine type U = U({...})`"}},
		"alternatives":        {`type U = {n: Str} | V`, []string{"E100", "give each a constructor"}},
		"another type":        {`type U = [Int]`, []string{"E100", "it can't name another type"}},
		"no such module":      {`f : (x: ledgr.Account) -> <> Int = 1`, []string{"E300", "add `use ledgr`"}},
		"in a lambda":         {`f : () -> <> [Int] = map([1], fn(x: ledgr.A) => 1)`, []string{"E300", "ledgr.A"}},
		"Result with one":     {`f : () -> <> Result<Int> = Ok(1)`, []string{"E314", "Result<value, error>"}},
		"doubling":            {doubling, []string{"E315", "too large"}},
		"doubling arguments":  {"type P<T> = {a: T, b: T}\nf : (x: " + strings.Repeat("P<", 40) + "Int" + strings.Repeat(">", 40) + ") -> <> Int = 1", []string{"E315", "too large"}},
		"field twice":         {`type U = {n: Int, n: Str}`, []string{"E309", "two fields named 'n'"}},
		"as a constructor":    {"type U = {n: Int}\nu : () -> <> U = U({n: 1})", []string{"E300", "'U' names a record type"}},
		"alias in itself":     {"effect alias A = <exn[() -> <B> Int]>\neffect alias B = <io, A>\nf : () -> <A> Int = 1", []string{"E315", "effect alias 'A'"}},
		"whole path":          {`f : (x: util.shapes.S) -> <> Int = 1`, []string{"E300", "`use util.shapes` and write 'shapes.S'"}},
		"brackets":            {`f : () -> <state[Int]> Int = 1`, []string{"E100", "only exn takes a type"}},
	} {
		t.Run(name, func(t *testing.T) {
			checkFails(t, map[string]string{"main.clk": c.src + main}, c.want...)
		})
	}
	for name, c := range map[string]struct{ src, want string }{
		"not exported":  {`f : (x: ledger.Hidden) -> <> Int = x.x`, "has no export 'Hidden'"},
		"misspelt":      {`f : (x: [ledger.Acount]) -> <> Int = 1`, "line 2: module 'ledger' has no export 'Acount'"},
		"no type":       {`f : (x: ledger.parse) -> <> Int = 1`, "'ledger.parse' is not a type"},
		"under a param": {`type B<Account> = B(Account, ledger.Nope)`, "has no export 'Nope'"},
	} {
		t.Run(name, func(t *testing.T) {
			checkFails(t, map[string]string{"ledger.clk": ledgerModule, "main.clk": "use ledger\n" + c.src + main}, c.want)
		})
	}
}

func TestBuiltinResult(t *testing.T) {
	runOK(t, map[string]string{"ledger.clk": ledgerModule, "main.clk": `
use ledger
half : (n: Int) -> <> Result<Int, Str> = if n % 2 == 0 then Ok(n / 2) else Err("odd")
main : () -> <io> () = {
  print(show(half(4)) ++ " " ++ show(half(3)) ++ " " ++ show(ledger.parse("z")))
  match ledger.parse("7") { Ok(n) => print(show(n + 1))  Err(e) => print(e) }
  print(show(map([1, 2], Ok)))
  print(show(Ok(1) == Ok(1)))
}
`}, "Ok(2) Err(odd) Err(bad z)\n8\n[Ok(1), Ok(2)]\ntrue")
	checkFails(t, map[string]string{"main.clk": `
f : (r: Result<Int, Str>) -> <> Int = match r { Ok(n) => n }
main : () -> <io> () = print("x")
`}, "E308", "missing Err")
}

// Programs written before Result was built in declare their own.
func TestOwnResultKeepsWorking(t *testing.T) {
	own := "pub type Result = Ok(Int) | Err(Str)\npub pos : (n: Int) -> <> Result = if n > 0 then Ok(n) else Err(\"neg\")\n"
	runOK(t, map[string]string{"main.clk": own + `
main : () -> <io> () = match pos(3) { Ok(n) => print(show(n))  Err(e) => print(e) }
`}, "3")
	// The same declaration as the built-in one is the built-in one.
	runOK(t, map[string]string{"ledger.clk": ledgerModule, "main.clk": `
use ledger
type Result<A, B> = Ok(A) | Err(B) deriving (Show)
f : (s: Str) -> <> Result<Int, Str> = ledger.parse(s)
main : () -> <io> () = match f("5") { Ok(n) => print(show(n))  Err(e) => print(e) }
`}, "5")
	// A different one in the program leaves other files alone.
	runOK(t, map[string]string{"ledger.clk": ledgerModule, "main.clk": `
use ledger
type Status = Ok | Broken
f : (s: Status) -> <> Str = match s { Ok => "fine"  Broken => "broken" }
main : () -> <io> () = print(f(Ok) ++ " " ++ show(ledger.parse("5")) ++ " " ++ show([Ok, Broken]))
`}, "fine Ok(5) [Ok, Broken]")
	// One in a module goes with that module, with or without its name.
	runOK(t, map[string]string{"own.clk": own, "main.clk": `
use own
f : (r: Result) -> <> Int = match r { Ok(n) => n  Err(_) => 0 }
g : (r: own.Result) -> <> Int = f(r)
main : () -> <io> () = print(show(f(own.pos(4)) + g(Ok(3))))
`}, "7")
	checkFails(t, map[string]string{"ledger.clk": ledgerModule, "main.clk": `
use ledger
type Result<T> = Ok(T) | Err(Str)
f : (s: Str) -> <> Result<Int> = ledger.parse(s)
main : () -> <io> () = print("x")
`}, "E307", "the built-in Result")
}

const parseErr = `
type ParseErr = Empty | Bad(Str)
parse : (s: Str) -> <exn[ParseErr]> Int =
  if s == "" then raise(Empty) else match str.int(s) { Some(n) => n  None => raise(Bad(s)) }
attempt : (f: () -> <exn[E], F> T) -> <F> Result<T, E> =
  handle f() { return x -> Ok(x), raise e resume _ -> Err(e) }
`

func TestTypedRaise(t *testing.T) {
	runOK(t, map[string]string{"main.clk": parseErr + `
effect alias Fails<E> = <io, exn[E]>
load : (p: Str) -> <Fails<Str>> Str = fs.read(p)
rename : (s: Str) -> <exn[Str]> Int = handle parse(s) { raise e resume _ -> raise(show(e)) }
again : (s: Str) -> <exn[ParseErr]> Int = handle parse(s) { raise e resume _ -> raise(e) }
either : (b: Bool) -> <exn> Int = if b then parse("") else raise("text")
both : (f: () -> <E> Int, g: () -> <E> Int) -> <E> Int = f() + g()
mixed : () -> <exn> Int = both(fn() => raise("x"), fn() => raise(3))
main : () -> <io> () = {
  match attempt(fn() => parse("q")) { Ok(n) => print(show(n))  Err(Bad(s)) => print("bad " ++ s)  Err(Empty) => print("empty") }
  match attempt(fn() => load("/no/such/file")) { Ok(s) => print(s)  Err(m) => print(str.slc(m, 0, 7)) }
  print(show(attempt(fn() => 3)))
  print(show(attempt(fn() => rename("z"))))
  print(show(attempt(fn() => again(""))))
  print(show(attempt(fn() => either(false))))
  print(show(attempt(mixed)))
}
`}, "bad q\nfs.read\nOk(3)\nErr(Bad(z))\nErr(Empty)\nErr(text)\nErr(x)")

	const main = "\nmain : () -> <io> () = print(\"x\")\n"
	for name, c := range map[string]struct {
		src  string
		want []string
	}{
		"raise":          {`f : () -> <exn[ParseErr]> Int = raise("x")`, []string{"E401", "declares exn[ParseErr], but this raises Str"}},
		"call":           {`f : () -> <exn[Str]> Int = parse("1")`, []string{"E401", "raises ParseErr"}},
		"library":        {`f : () -> <io, exn[ParseErr]> Str = fs.read("x")`, []string{"E401", "raises Str"}},
		"plain exn":      {"g : () -> <exn> Int = 1\nf : () -> <exn[Str]> Int = g()", []string{"E401", "can be anything"}},
		"perform":        {`f : () -> <exn[Str]> Int = perform raise(1)`, []string{"E401", "raises Int"}},
		"alias":          {"effect alias F<E> = <exn[E]>\nf : () -> <F<Str>> Int = raise(1)", []string{"E401", "raises Int"}},
		"handler":        {`f : () -> <> Str = handle show(parse("x")) { raise e resume _ -> "e " ++ e }`, []string{"E304", "ParseErr"}},
		"handler match":  {`f : () -> <> Int = handle parse("x") { raise e resume _ -> match e { Empty => 0 } }`, []string{"E308", "Bad"}},
		"callback":       {"r : (f: () -> <exn[ParseErr]> Int) -> <exn> Int = f()\ng : () -> <exn> Int = r(fn() => raise(\"x\"))", []string{"E304", "exn[Str]"}},
		"plain callback": {"r : (f: () -> <exn[ParseErr]> Int) -> <exn> Int = f()\nh : () -> <exn> Int = 1\ng : () -> <exn> Int = r(h)", []string{"E304"}},
		"interface": {"interface Go { go : (Self) -> <exn[Str]> Int }\nimpl Go for ParseErr { go = fn(e) => raise(e) }",
			[]string{"E401", "method 'go' of interface Go declares exn[Str]"}},
		"task":                    {`f : () -> <async, exn[ParseErr]> Int = await(spawn(fn() => parse("x")))`, []string{"E401", "raises Str"}},
		"type parameter":          {`f : (x: A) -> <exn[Str]> Int = raise(x)`, []string{"E401", "raises A"}},
		"callback's parameter":    {`f : (g: () -> <exn[E]> Int) -> <exn[Str]> Int = { let a = g()  raise("s") }`, []string{"E401", "raises E"}},
		"returned lambda":         {`f : (s: Str) -> <> (Int -> <exn[Str]> Int) = fn(n) => raise(n)`, []string{"E307", "exn[Int]"}},
		"lambda in a record":      {`f : (s: Str) -> <> {run: Int -> <exn[Str]> Int} = {run: fn(n) => raise(n)}`, []string{"E302", "exn[Int]"}},
		"record through an alias": {"type U = {n: Str}\neffect alias F<E> = <io, exn[E]>\ng : (u: U) -> <F<U>> Int = raise(u)\nh : (u: U) -> <F<[Str]>> Int = raise(u)", []string{"E401", "function 'h' declares exn[[Str]]"}},
		"lowercase":               {`f : () -> <exn[t]> Int = raise(1)`, []string{"E313", "write T"}},
		"undeclared":              {`f : () -> <> Int = raise("x")`, []string{"E401", "'exn' not declared"}},
	} {
		t.Run(name, func(t *testing.T) {
			checkFails(t, map[string]string{"main.clk": parseErr + c.src + main}, c.want...)
		})
	}
}

func TestTypeSyntaxSurvivesTools(t *testing.T) {
	dir := writeProject(t, map[string]string{"m.clk": `pub type   User={
  name:Str,
  age :Int }
pub f : (u:ledger.Account)-><io,exn[User]> Int = 1
`})
	if _, stderr, code := runClank(t, "fmt", dir+"/m.clk"); code != 0 {
		t.Fatalf("fmt: %s", stderr)
	}
	for _, cmd := range [][]string{{"doc", "search", "f", dir + "/m.clk"}, {"doc", "show", "User", dir + "/m.clk"}} {
		out, stderr, code := runClank(t, cmd...)
		if code != 0 || !(strings.Contains(out, "exn[User]") || strings.Contains(out, "type User = {name: Str, age: Int}")) {
			t.Errorf("%v: %s%s", cmd, out, stderr)
		}
	}
}

// These ran before exn[T] and Result came in.
func TestOlderProgramsKeepTheirMeaning(t *testing.T) {
	// Checking this must not take twice as long with every function.
	deep := "main : () -> <io, exn> () = {\n  let f0 = fn(s: Str) => fs.read(s)\n  let f1 = f0\n"
	for i := 2; i < 60; i++ {
		deep += fmt.Sprintf("  let f%d = fn(s: Str) => { let a = f%d(s)  f%d(a) }\n", i, i-1, i-2)
	}
	deep += "  print(\"x\")\n}\n"
	for name, c := range map[string]struct{ src, want string }{
		"own order of Ok and Err": {`
type Status = Err | Warn | Ok deriving (Show, Eq, Ord)
main : () -> <io> () = print(show(Ok < Err) ++ show(col.sort([Ok, Warn, Err])))
`, "false[Err, Warn, Ok]"},
		"own order in a Result": {`
type Result = Err(Str) | Ok(Int) deriving (Show, Eq, Ord)
main : () -> <io> () = print(show(cmp(Ok(1), Err("a"))))
`, "Gt"},
		"a failed task": {`
type MyErr = Bad(Int) | Worse
main : () -> <io, async> () = handle { await(spawn(fn() => raise(Bad(3)))) } {
  return _ -> (), raise e resume _ -> print("failed: " ++ e) }
`, "failed: Bad(3)"},
		"functions that raise different things": {`
mine : (p: Str) -> <io, exn> Str = "mine"
pick : (b: Bool, x: A, y: A) -> <> A = if b then x else y
main : () -> <io, exn> () = {
  print(dict.get-or(dict.of([("a", fs.read)]), "zz", mine)("n"))
  let list = [fs.read] ++ cons(mine, [fs.read])
  let r = ref-new(fs.read)
  ref-write(r, fn(s) => raise(3))
  print(handle ref-read(r)("a") { raise e resume _ -> show(e) })
  print(pick(false, fs.read, mine)("a"))
  let d = dict.set(dict.of([("a", fn(s: Str) => raise("bad"))]), "b", fn(s: Str) => raise(404))
  let w = fold([3], fs.read, fn(acc, n) => fn(p) => if n == 3 then raise(4) else acc(p))
  print(handle w("/nope") { raise e resume _ -> show(e) })
}
`, "mine\n3\nmine\n4"},
		"tasks started through map": {`
main : () -> <io, async> () = handle { let ts = map([fn() => raise(3)], spawn) for t in ts do await(t) () } { return _ -> (), raise e resume _ -> print("e" ++ e) }
`, "e3"},
		"a function put in a ref later": {`
type E = E(Int)
main : () -> <io> () = {
  let r = ref-new(fn(s: Str) => raise("unset"))
  let go = fn(s: Str) => handle { let f = ref-read(r)  f(s) } { raise e resume _ -> match e { E(n) => show(n)  o => "other" } }
  ref-write(r, fn(s) => raise(E(3)))
  print(go("x"))
}
`, "3"},
		"a table of functions in a ref": {`
type E = E(Int)
main : () -> <io> () = {
  let r = ref-new(dict.new())
  let on = fn(k: Str, f) => ref-modify(r, fn(d) => dict.set(d, k, f))
  on("a", fn(s: Str) => raise("unset"))
  let go = fn(k: Str) => match dict.get(ref-read(r), k) {
    Some(f) => handle f(k) { raise e resume _ -> match e { E(n) => show(n)  o => "other" } }
    None => "none"
  }
  on("b", fn(s: Str) => raise(E(3)))
  print(go("a") ++ go("b"))
}
`, "other3"},
		"one use of a function among others": {`
use-it : (f: (Str) -> <io, exn[Str]> Str) -> <io> Str = handle f("/q") { raise e resume _ -> e }
main : () -> <io> () = {
  let f = fn(s: Str) => raise("no " ++ s)
  let d = dict.set(dict.of([("a", f)]), "b", fn(s: Str) => raise(3))
  print(use-it(f))
}
`, "no /q"},
		"functions built on each other": {deep, "x"},
		"an error only the caller knows": {`
type E1 = E1(Int)
f : (h: () -> <E> Int) -> <E> Str = handle { if h() > 100 then raise("too big") else "fine" } {
  raise e resume _ -> match e { E1(n) => "E1 " ++ show(n)  other => show(other) } }
g : (x: A) -> <> Str = handle { if false then raise("s") else raise(x) } {
  raise e resume _ -> match e { E1(n) => "E1 " ++ show(n)  other => show(other) } }
main : () -> <io, exn> () = print(f(fn() => raise(E1(7))) ++ g(E1(3)))
`, "E1 7E1 3"},
	} {
		t.Run(name, func(t *testing.T) { runOK(t, map[string]string{"main.clk": c.src}, c.want) })
	}
}

func TestLintCountsNamesInTypes(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"lib.clk": "pub type E1 = E1\npub type E2 = E2\npub type E3 = E3\npub type E4 = E4\n",
		"main.clk": `use lib (E1, E2, E3, E4)
effect alias Fails = <io, exn[E1]>
effect ask { q : E2 -> Int }
interface Go { go : (Self, E3) -> Str }
main : () -> <Fails> () = print(show(len(map([], fn(x: E4) => x))))
`})
	if out, stderr, _ := runClank(t, "lint", dir+"/main.clk"); strings.Contains(out+stderr, "unused import") {
		t.Errorf("%s%s", out, stderr)
	}
}
