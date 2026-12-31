# Clank Language Specification

Clank is a strongly-typed, applicative-primary language designed for AI agent authorship. Pipeline syntax (`|>`) provides left-to-right composition sugar. All tokens are ASCII. Algebraic effects provide extensible control flow. Execution is via bytecode compiler + stack VM.

## 1. Lexical Structure

```
ident       = alpha { alpha | digit | '_' | '-' }
keywords    = let in fn if then else match do type effect affine
              handle resume perform mod use pub clone true false
              interface impl Self deriving where opaque return test
              alias discard
comment     = '#' ... newline
```

Primitives: `Int` (64-bit signed, overflow traps), `Rat` (IEEE 754 double, overflow traps), `Bool`, `Str` (UTF-8), `Byte`, `()` (unit).

`Int` arithmetic is exact over the full 64-bit range; `/` truncates toward zero and `%` takes the sign of the dividend. If either operand is a `Rat`, so is the result. A literal outside the `Int` range is a parse error.

Ordering: `<`, `>`, `<=`, `>=`, `cmp`, `col.sort`, `col.min`/`col.max` and `iter.min`/`iter.max` share one order. Numbers compare by exact value, also between `Int` and `Rat` (`1 == 1.0` is `true`); strings compare by bytes; `false < true`; tuples and lists compare element by element, and a list that is a prefix of another comes first; records compare field by field in name order; variants use their `Ord` impl. Comparing values that have no order, such as a `Str` with an `Int`, traps.

Compounds: `[T]` (list), `(T, U)` (tuple), `{k: T}` (record), `T | U` (tagged union), `T -> <E> U` (function with effects E).

Functions are curried: `(A, B) -> C` in type position means `A -> (B -> C)`, matching `fn(a, b)` lambdas and `f(x, y)` calls. Partial application (`f(x)`) and over-application of a curried chain (`g(x, y)` where `g : A -> (B -> C)`) both work. A function taking an actual tuple is written `((A, B)) -> C` and called `f((x, y))`. In multi-arg annotations, effects attach to the last arrow: `(A, B) -> <io> C` is `A -> (B -> <io> C)`.

String interpolation: `"hello ${expr}"` desugars to `"hello " ++ show(expr)`. Escape with `\$`.

String escapes: `\n` `\t` `\r` `\\` `\"` `\$` `\e` (ESC, 0x1B), `\xNN` (byte, two hex digits), `\u{N...}` (Unicode code point, 1-6 hex digits, e.g. `"\u{1F600}"`).

## 2. Grammar (Core)

```ebnf
program     = { top-level } ;
top-level   = definition | type-decl | effect-decl | effect-alias
            | mod-decl | use-decl | test-decl
            | interface-decl | impl-block ;

definition  = ['pub'] ident ':' type-sig '=' expr ;
type-sig    = '(' params ')' '->' effect-ann type-expr ;

type-decl   = ['pub'] ['affine'] 'type' ident [type-params] '=' variant { '|' variant }
              ['deriving' '(' ident { ',' ident } ')']
            | ['pub'] 'type' ident [type-params] '=' '{' ident ':' type-expr { ',' ident ':' type-expr } '}' ;
variant     = ident ['(' type-expr { ',' type-expr } ')'] ;

effect-decl = ['pub'] 'effect' ident '{' { op-sig } '}' ;
effect-alias = ['pub'] 'effect' 'alias' ident '=' '<' effects '>' ;

interface-decl = ['pub'] 'interface' ident [type-params] '{' { method-sig } '}' ;
impl-block  = ['pub'] 'impl' ident [type-args] 'for' type-expr '{' { method } '}' ;

test-decl   = 'test' string '=' expr ;
```

### Expressions (precedence low→high)

```ebnf
expr        = let-expr | if-expr | match-expr | block
            | handle-expr | for-expr | pipe-expr ;

pipe-expr   = or-expr { '|>' or-expr } ;
or-expr     = and-expr { '||' and-expr } ;
and-expr    = cmp-expr { '&&' cmp-expr } ;
cmp-expr    = concat-expr [ cmp-op concat-expr ] ;
concat-expr = add-expr { '++' add-expr } ;
add-expr    = mul-expr { ('+' | '-') mul-expr } ;
mul-expr    = unary-expr { ('*' | '/' | '%') unary-expr } ;
unary-expr  = ['-' | '!'] postfix-expr ;
postfix-expr = atom { '(' args ')' | '.' ident } ;

atom        = literal | ident | lambda | '(' expr ')' | tuple | list | record
            | block | match-expr | if-expr ;
lambda      = 'fn' '(' [ lam-param { ',' lam-param } ] ')' '=>' expr ;
lam-param   = pattern [':' type] ;
let-expr    = 'let' (pattern | ident ':' type) '=' expr ['in' expr] ;  (* 'in' is optional in match arms and lambdas — the next expression becomes the body *)
if-expr     = 'if' expr 'then' expr ['else' expr] ;
match-expr  = 'match' expr '{' { pattern ['if' expr] '=>' expr [','] } '}' ;  (* comma between arms optional, like handle arms *)
block       = '{' expr { expr } '}' ;
handle-expr = 'handle' expr '{' handler-arms '}' ;
handler-arms = handler-arm { ',' handler-arm } ;
handler-arm  = 'return' ident '->' expr
             | op-name ident* 'resume' ident '->' expr ;
for-expr    = 'for' pattern 'in' expr ['if' expr] ['fold' pattern '=' expr] 'do' expr ;

pattern     = single-pat { '|' single-pat } ;
single-pat  = '_' | ident | literal | ident '(' patterns ')' | '(' patterns ')'
            | '[' patterns ']' | '{' field-pat { ',' field-pat } ['|' ident] '}' ;
field-pat   = ident [':' single-pat] ;  (* here '|' names the remaining fields; write alternatives as {kind: (A | B)} *)
```

All operators desugar to function calls: `a + b` → `add(a, b)`, `a |> f(b)` → `f(a, b)`, `a ++ b` → `concat(a, b)` (works on strings and lists).

**Unary minus** negates a numeric expression: `-x`, `-3.14`, `-(a + b)`. Use it directly — `0 - x` is unnecessary. A number with a fraction or an exponent (`6.02e23`) is a `Rat`.

**Multi-statement expressions:** Lambdas, `if`/`else` branches, `for...do` bodies, and handler arms each accept a single expression. Use `{ ... }` blocks to sequence multiple expressions, or chain `let` bindings (each `let` scopes over the next expression). For example: `fn(x) => { let y = x + 1  print(show(y))  y }` or `if cond then { print("yes")  42 } else 0`. Blocks are distinguished from records by lookahead: `{ ident: ... }` is a record, everything else is a block.

**`if` without `else`** gives `()`, so its `then` branch must too (error
**E302** otherwise; `discard f(x)` ignores a value). An `else` belongs to the
nearest `if`. `then` takes one expression, so a further line indented like a
part of it is a parse error, not code that always runs: use braces.

```clank
main : () -> <io> () = {
  let names = cli.args()
  if len(names) == 0 then print("no names given")
  for n in names do if str.len(n) > 8 then { print(n)  print("is long") }
}
```

## 3. Type System

### 3.1 Effects
Every function type includes an effect annotation: `T -> <effects> U`.

```
<>              # pure
<io>            # I/O (print, fs, http, proc, env)
<exn>           # may raise, any type
<exn[Str]>      # may raise, but only a Str
<async>         # async operations (spawn, await, channels)
```

Built-in effects: `io`, `exn`, `async`. User-defined via `effect Name { op : T -> U }`. Effect aliases: `effect alias Pure = <>`.

Effect rows are **inferred and enforced**, not decorative. Builtins carry
their rows (`print : Str -> <io> ()`, `fs.read : Str -> <io, exn> Str`,
`spawn : (() -> <E> A) -> <E, async> Future<A>`), and a function's declared
row must cover every effect its body performs — directly, transitively
through calls, or through a callback. Higher-order functions are
effect-polymorphic: `map : ([A], (A) -> <E> B) -> <E> [B]` propagates the
callback's effect. Declaring more effects than you perform is allowed
(`<> ⊆ <io>`); performing an undeclared effect is error **E401**. A `handle`
with an arm for every operation of an effect discharges that effect from the
row; if an arm is missing, the effect stays. Nothing runs `main` that could
handle a user-defined effect, so `main` may not declare one (**E403**).

`for` loops, `|>` pipelines, and every callback-taking builtin (`map`,
`col.*`, `iter.*`, `ref-modify`, `spawn`, `select-wait`, ...) propagate the
effects of the code they run. An uppercase name in a row (`<E>`) stands for
the effects of whichever callback the caller passes:

```
each : (xs: [A], f: (A) -> <E> ()) -> <E> () = {
  for x in xs do f(x)
  ()
}
both : (f: () -> <E> (), g: () -> <F> ()) -> <E, F> () = { f()  g() }
```

The function's own row must name every such variable it runs, plus its own
effects (`<io, E>`). Two callbacks may share one variable; it then stands for
both. Rules worth knowing:

- Lazy `iter.*` combinators are charged where the iterator is built, although
  the callback runs when it is pulled.
- `div` and `mod` are pure: division by zero can be caught with a `raise` arm
  but does not add `exn`. Likewise `<async>` already includes a closed channel
  or a failed task, so `recv` and `await` do not add `exn`, and `cli.parse`
  raises on wrong arguments without adding it.
- Registering a `srv.*` handler is pure; it runs under `srv.start`, and a
  raise inside it becomes a 500 response.
- Not tracked: a function that has become an `Any` value, for example one read
  out of an `Option` by an unannotated lambda.
- `exn[T]` names the type raised. The body may then raise nothing else (E401),
  and `e` in a handler's `raise e` arm has type `T`; under a plain `exn` it can
  be anything. Awaiting a failed task raises the text of its error, a `Str`.
  Library functions raise `Str` messages, so `<io, exn[Str]>` fits
  a function that calls `fs.read`. Runtime errors that no row shows, such as
  division by zero, reach a `raise` arm as a `Str` whatever `T` is.
- A name in a row must be a built-in effect, a declared or imported one, or an
  uppercase variable; anything else is error **E402**.

Each effect operation takes exactly one parameter — for multiple values,
declare a tuple type and perform with a tuple: `put : ((Str, Str)) -> ()`,
`perform put(("k", "v"))`.

Handlers interpret effects. The `return` arm transforms the final value; without it the value passes through. An operation arm binds the operation's argument, then `resume` and a name for the continuation. The arm's value is the value of the whole `handle`, so it must have the same type as the `return` arm:
```
handle computation {
  return x -> result-expr,
  op-name arg resume k -> k(value),   # resume with value
  other-op arg resume _ -> default    # abort (don't call k)
}
```

`k(value)` runs the rest of the computation, with `value` as the result of the `perform`, and returns what the `handle` would: the result of the `return` arm. `k` is an ordinary function, so an arm can do work after it, call it many times, pass it on, or return it. The handler stays in force while the rest runs:

```
effect gen { yield : Int -> () }
collect : (f: () -> <gen, E> ()) -> <E> [Int] =
  handle f() { return _ -> [], yield v resume k -> [v] ++ k(()) }

effect amb { flip : () -> Bool }
all : (f: () -> <amb, E> A) -> <E> [A] =
  handle f() { return x -> [x], flip _ resume k -> k(true) ++ k(false) }
```

State is a handler whose arms return functions of the state:

```
effect st { get : () -> Int, put : Int -> () }
run : (s: Int, f: () -> <st, E> Int) -> <E> Int = {
  let g = handle f() {
    return x -> fn(_) => x,
    get _ resume k -> fn(s) => k(s)(s),
    put v resume k -> fn(_) => k(())(v)
  }
  g(s)
}
```

`for` loops, `map`, `filter`, `fold` and `flat-map` can be resumed into. Resuming twice into a loop over an iterator does not rewind the iterator. Any other library function that takes a callback (`col.sortby`, `iter.map`, …) stops when its callback performs an effect that is handled outside it: aborting works as usual, but calling `k` stops the program with E026.

A task started by `spawn` does not see the handlers around it; handle its
effects inside the task.

`perform op(arg)` takes exactly one call, so it can be part of a larger expression: `perform get(()) + 1`.

### 3.2 Records
Structural key-value maps with row polymorphism:
```
{name: "Ada", age: 30}         # literal
rec.name                        # access
{age: 31, ..rec}                # spread (new record, override age)
```

`type` gives a record type a name, with type parameters if needed:
```
type User = {name: Str, age: Int}
type Page<T> = {items: [T], next: Option<Int>}
older : (u: User) -> <> User = {age: u.age + 1, ..u}
```
The name is only an abbreviation: any record with exactly those fields is a
`User`, built with a plain literal and never with `User(...)`. For the same
reason it takes no `deriving` and can't have an `impl` of its own (E206). A
type that contains itself needs a constructor: `type Tree = Tree({kids: [Tree]})`
(E315).

A library function's name always wins over a field: in `let str = {len: 3}`,
`str.len` is still the string function. The checker reports the clash (E312)
so you can rename the variable; a local such as `json` or `env` that is not a
record with that field causes no trouble. Reading a field of a value that is
not a record is error E301.

A record type is closed: passing a record with other fields is error E303. End
it with `| R` to accept any further fields and keep them in the result:
`older : (p: {age: Int | R}) -> <> {age: Int | R} = {age: p.age + 1, ..p}`.

### 3.3 Interfaces & Deriving
```
interface Show { show : (Self) -> Str }
impl Show for MyType { show = fn(self) => ... }
type Color = Red | Green | Blue deriving (Show, Eq, Ord)
```
A function can ask for an impl: `largest : (xs: [A]) -> <> A where Ord A = ...`.

Built-in interfaces: `Show`, `Eq`, `Ord`, `Clone`, `Default`, `From`, `Into`.

### 3.4 Refinement Types
Predicates on numeric types verified at compile time (QF_LIA micro-solver):
```
div : (n: Int, d: Int{> 0}) -> <> Int
```

### 3.5 Affine Types
Resources that must be used at most once:
```
affine type File = File(Int)
```
Tracked via move semantics. Reuse requires an explicit clone through a
borrow — `clone x` would itself consume `x`, so the idiom is:
```
let f2 = clone &f     # f still usable; type must derive (Clone)
```

### 3.6 Type Inference
Hindley-Milner with: literal types, let-binding, if/match branch unification, lambda/application, exhaustiveness checking, path-sensitive refinement tracking.

## 4. Module System

```
mod math.stats
use mathlib (double, triple)       # unqualified: call as double(x)
use utils.format                    # qualified: call as format.func-name(x)
use utils.format as fmt             # aliased: call as fmt.func-name(x)

pub mean : (xs: [Rat]) -> <> Rat = ...
```

- **1:1 file mapping**: `math/stats.clk` → `mod math.stats`
- **Unqualified import**: `use foo (x, y)` — call as `x()`, `y()`
- **Qualified import**: `use foo` — call as `foo.x()`, `foo.y()`
- **Types of a module**: after `use foo`, write `foo.Account` in signatures and types; effects and interfaces work the same way (`<foo.audit>`, `impl foo.Label for Box`)
- **Aliased import**: `use foo as f` — call as `f.x()`, `f.y()`; `use foo (x as z)` — call as `z()`
- **Importing a type** automatically includes its constructors, importing an effect its operations, and importing an interface its methods
- **Visibility**: private by default, `pub` to export
- **Names**: each file sees its own functions and what it imports, nothing else. This covers types, constructors, effects and interfaces as well as functions. Files may reuse a name; two types of one name in different files are different types, unless their declarations are identical. A file's own definition wins over an import, and a name it neither defines nor imports is the builtin. `Option`, `Ordering`, their constructors and `raise` belong to the language: a file may repeat their declaration but not change it. A file may declare its own `Result`, `Ok` or `Err`, which then differs from the built-in one in that file and in files that use it
- **Type parameters**: an uppercase name in a signature that is no type of the file, of a module it uses or of the library is a type parameter (`T`, `Elem`). A lowercase name in a function signature that is no type is error **E313**
- **Duplicates**: defining a function, type, constructor or effect operation twice in one file is error **E309**
- **Builtins need no import**: `print`, `show`, `map`, `filter`, etc. and all `std.*` modules are always available
- **Cross-directory resolution**: modules resolve relative to the importing file, then to the entry file's directory, then to `src/` and the root of the project (where `clank.pkg` is), so a file under `test/` can import what it tests

## 5. Built-in Functions (always available)

### Core
| Category | Functions |
|----------|-----------|
| Arithmetic | `add`, `sub`, `mul`, `div`, `mod`, `negate` |
| Comparison | `eq`, `neq`, `lt`, `gt`, `lte`, `gte` |
| Logic | `and`, `or`, `not` |
| Strings | `str.cat`, `show`, `print`, `eprint` (stderr), `split`, `join`, `trim`, `str.len`, `str.chr`, `str.ord`, `str.get`, `str.slc`, `str.has`, `str.idx`, `str.ridx`, `str.pfx`, `str.sfx`, `str.up`, `str.lo`, `str.rep`, `str.rep1`, `str.pad`, `str.lpad`, `str.rev`, `str.lines`, `str.words`, `str.chars`, `str.int`, `str.rat`, `str.fixed(x, digits)` (rounds halves away from zero, as `math.round`), `str.b64`, `str.unb64`, `str.url-enc`, `str.url-dec` |
| Lists | `len`, `head`, `tail`, `cons`, `cat`, `rev`, `get`, `map`, `filter`, `fold`, `flat-map`, `range`, `zip` |

Notes: `len` is list length — use `str.len` for strings. `range(a, b)` and
`iter.range(a, b)` are both inclusive of `b`; so is `a..=b`, while `a..b` stops
before it. Match patterns cover
literals, variables, tuples, records, variants, lists, and `_`; all of
them nest, so `Some(true)`, `Ok("done")`, and `Some([1, x])` are valid
arms. Arms are separated by newlines or optional commas. When the
subject is `Any`, an arm whose pattern needs a different runtime shape
(list vs tuple vs record vs variant) simply doesn't match. When no arm
matches, the program stops with E023 and shows the value and the line; the
same holds for a pattern in `let` or `for`.

List patterns match on structure and length:

```clank
sum : (xs: [Int]) -> <> Int =
  match xs {
    [] => 0                      # empty list
    [x, ..rest] => x + sum(rest) # head + remainder (rest is a [Int])
  }

match xs {
  [x] => ...                # exactly one element
  [a, b, ..rest] => ...     # at least two; rest may be []
  [.., last] => ...         # last element, any non-empty list
  [first, ..mid, last] => . # both ends; mid binds the middle
  [" ", ..rest] => ...      # nested patterns work: literals, tuples, variants
}
```

At most one `..` per pattern; `..` alone discards the remainder, `..name`
binds it as a list. Elements after the `..` match from the end of the list.

**Conditions and alternatives.** `pattern if condition => ...` runs the arm
only when the condition, which sees the pattern's variables, is true;
otherwise the next arm is tried. `p | q` matches what either pattern matches,
also inside another pattern. All alternatives must bind the same names at the
same types (**E316**). The first alternative that matches is the one used: a
false condition moves on to the next arm, not to the next alternative.

```clank
size : (n: Int) -> <> Str =
  match n {
    0 | 1 => "tiny"
    x if x > 100 => "big: ${x}"
    _ => "normal"
  }

value : (r: Result<Int, Int>) -> <> Int = match r { Ok(n) | Err(n) => n }
```

**Patterns in `let`.** `let` takes any pattern that fits every value of its
type: `let (a, b) = p`, `let {name, age} = user`, and `let Entry(id, _) = e`
when `Entry` is the only constructor of its type. A lone constructor name, as
in `let None = x`, is error **E317**. Lambda parameters and `fold` take such
patterns too: `map(pairs, fn((a, b)) => a + b)`,
`for x in xs fold (lo, hi) = (0, 0) do ...`.

Types are inferred; `let xs: [Int] = []` states one where that helps.

A constructor in a pattern must belong to the matched value's type, and is
written without its module: `Red`, not `colors.Red`.

**Matches must be exhaustive.** A value no arm covers is error **E308**,
which names an example (`missing None`, `missing Some(false)`, `missing
[_, _]`). Nested patterns are checked too. Lists need a `[..rest]`-style arm
for the lengths the fixed-length arms leave out; Int, Rat and Str literals
always need a `_` or variable arm. An arm with a condition covers nothing,
since the condition may be false. The same applies to a refutable pattern in
`let` and `for`, except that a list pattern in `for`
(`for [name, age] in csv.dec(text) do ...`) is accepted: only the data can say
how long each list is, and a row of another length stops the program with
E023. Over an `Any` subject whose arms have different shapes the checker
cannot tell, so add a `_` arm.

**Any.** Dynamic values (`json.dec`, iterators) have type `Any`, which fits
everywhere and is not checked. A function declared to return `Any` may return
different types from its branches; elsewhere branches must agree.

**Ordering.** `<`, `<=`, `>`, `>=`, `cmp`, `col.sort`, `col.min` and `col.max`
take two values of one type: numbers (Int and Rat mix), Str, Bool, and tuples
and lists of those. Ordering functions is error **E205**.

`col.sum`, `col.prod` and `iter.sum` return an `Int` while every element is
one, and a `Rat` otherwise. The comparator of `col.sortby` returns an `Int`
(negative, zero, positive) or an `Ordering`, so `fn(a, b) => cmp(a, b)` works.
`json.dec` gives an `Int` for a number written without a decimal point or
exponent, and the nearest `Rat` for others and for those outside the `Int`
range. A `Rat` is always written as a decimal, by `show` and `json.enc` alike:
`1.0`, not `1`. `json.as` takes `5.0` where the template has an `Int`.

| Category | Functions |
|----------|-----------|
| Tuples | `fst`, `snd`, `tuple.get` |
| Concat | `concat` (`++` operator — works on strings and lists) |
| Effects | `raise` |
| Assertions | `assert(cond)`, `assert-eq(actual, expected)` — failure stops the program with both values shown; `handle` cannot catch it, so no effect is needed |
| For-loops | `for x in list do expr`, `for x in list if pred do expr`, `for x in list fold acc = init do expr` |

### Dicts

`Dict<K, V>` maps keys to values when the keys are only known at run time;
records are for fixed, known fields. Keys are `Str` or `Int`. A dict never
changes: `set`, `del` and `update` return a new one, which is cheap at any
size. It keeps the order in which keys were first set.

```clank
let ages = dict.of([("ada", 36), ("bob", 41)])   # Dict<Str, Int>; dict.new() is empty
dict.get(ages, "ada")                            # Some(36)
dict.get-or(ages, "eve", 0)                      # 0
dict.set(ages, "eve", 29)                        # a new dict; ages is unchanged
for (name, age) in ages do print("${name}: ${age}")

count : (words: [Str]) -> <> Dict<Str, Int> =
  for w in words fold m = dict.new() do dict.update(m, w, 0, fn(n) => n + 1)
```

| Function | Type |
|----------|------|
| `dict.new`, `dict.of` | `() -> Dict<K, V>`, `[(K, V)] -> Dict<K, V>` |
| `dict.get`, `dict.get-or`, `dict.has` | `(Dict<K, V>, K) -> Option<V>`, `(Dict<K, V>, K, V) -> V`, `(Dict<K, V>, K) -> Bool` |
| `dict.set`, `dict.del` | `(Dict<K, V>, K, V) -> Dict<K, V>`, `(Dict<K, V>, K) -> Dict<K, V>` |
| `dict.update` | `(Dict<K, V>, K, V, V -> <E> V) -> <E> Dict<K, V>` — the third argument stands in for a missing value |
| `dict.keys`, `dict.vals`, `dict.pairs`, `dict.len` | `[K]`, `[V]`, `[(K, V)]`, `Int` |
| `dict.merge` | `(Dict<K, V>, Dict<K, V>) -> Dict<K, V>` — the second wins |
| `dict.map-vals`, `dict.filter` | `(Dict<K, V>, V -> <E> W) -> <E> Dict<K, W>`, `(Dict<K, V>, (K, V) -> <E> Bool) -> <E> Dict<K, V>` |
| `col.count-by` | `([A], A -> <E> K) -> <E> Dict<K, Int>` |

Two dicts are equal when they have equal values for the same keys, in any
order. `json.enc` writes a dict as an object. To decode an object with unknown
keys, give `json.as` a dict with one example entry:
`json.as(raw, dict.of([("", 0)]))` is a `Dict<Str, Int>`.

### Standard Library (module-qualified, always available)

| Module | Functions | Purpose |
|--------|-----------|---------|
| `fs` | `fs.read`, `fs.write`, `fs.exists`, `fs.ls`, `fs.mkdir`, `fs.rm`, `fs.append`, `fs.mv`, `fs.cp`, `fs.stat`, `fs.walk` | File I/O. `fs.cp` copies a directory with its contents, and symbolic links in it as links; `fs.stat` returns `{size: Int, modified: Int, dir: Bool, link: Bool}` with the time in unix seconds, and for a symbolic link describes its target, with `link` true; `fs.walk` lists every file below a directory |
| `path` | `path.base`, `path.dir`, `path.ext`, `path.join(a, b)` | File paths, with the system's separator |
| `json` | `json.enc`, `json.dec`, `json.get`, `json.set`, `json.keys`, `json.del`, `json.merge`, `json.type`, `json.pretty`, `json.as`, `json.or` | JSON encode/decode; `json.as(raw, template)` is the typed decode: the template value doubles as the schema (`json.as(json.dec(body), {name: "", age: 0, nick: Some("")})` returns `{name: Str, age: Int, nick: Option<Str>}`; mismatches raise with a path like `user.roles[1]: expected Str, got Int`). `json.or` is the lenient variant: missing/mismatched fields take the template's defaults. `json.enc` writes `Some(x)` as `x` and `None` as `null` |
| `env` | `env.get`, `env.set`, `env.has`, `env.all` | Environment variables |
| `proc` | `proc.run`, `proc.sh`, `proc.exit` | Process execution |
| `http` | `http.get`, `http.post`, `http.put`, `http.del`, `http.req`, `http.set-timeout` | HTTP client. `http.req({url: u, method: "POST", headers: [("Authorization", "Bearer x")], body: b, timeout: 5000})` sends any request; all but `url` are optional |
| `rx` | `rx.ok`, `rx.find`, `rx.replace`, `rx.split`, `rx.groups`, `rx.groups-all` | Regex (`rx.groups(s, pat)` returns `[whole, g1, g2, ...]` of the first match, `[]` if none — pairs well with list patterns) |
| `math` | `math.abs`, `math.min`, `math.max`, `math.floor`, `math.ceil`, `math.round`, `math.sqrt`, `math.pow` | Math |
| `rand`, `hash` | `rand.int(lo, hi)` (both included), `hash.sha256` (hex) | Random numbers, hashing |
| `col` | `col.sort`, `col.sortby`, `col.sort-by`, `col.uniq`, `col.unzip`, `col.flat`, `col.take`, `col.drop`, `col.nth`, `col.find`, `col.any`, `col.all`, `col.count`, `col.enum`, `col.chunk`, `col.win`, `col.intersperse`, `col.rep`, `col.sum`, `col.prod`, `col.min`, `col.max`, `col.group`, `col.count-by`, `col.scan` | Collection operations, next to the list functions above (`rev`, `zip`, `flat-map`). `col.sort-by(xs, fn(x) => x.age)` sorts by a key, `col.sortby` with a comparator |
| `iter` | `iter.of`, `iter.range`, `iter.collect`, `iter.map`, `iter.filter`, `iter.take`, `iter.drop`, `iter.fold`, `iter.count`, `iter.sum`, `iter.any`, `iter.all`, `iter.find`, `iter.each`, `iter.drain`, `iter.enumerate`, `iter.chain`, `iter.zip`, `iter.take-while`, `iter.drop-while`, `iter.flatmap`, `iter.first`, `iter.last`, `iter.join`, `iter.repeat`, `iter.once`, `iter.empty`, `iter.unfold`, `iter.scan`, `iter.dedup`, `iter.chunk`, `iter.window`, `iter.intersperse`, `iter.cycle`, `iter.nth`, `iter.min`, `iter.max`, `iter.generate` | Lazy iterators |
| `dt` | `dt.now`, `dt.unix`, `dt.unix-ms` (for measuring time), `dt.from`, `dt.to`, `dt.parse`, `dt.fmt`, `dt.add`, `dt.sub`, `dt.tz`, `dt.iso`, `dt.ms`, `dt.sec`, `dt.min`, `dt.hr`, `dt.day` | Date/time. Formats are written `YYYY-MM-DD HH:mm:ss` or `%Y-%m-%d %H:%M:%S` |
| `csv` | `csv.dec`, `csv.enc`, `csv.decf`, `csv.encf`, `csv.hdr`, `csv.rows`, `csv.maps`, `csv.opts` | CSV encode/decode; `csv.opts({delim: ";"}, text)` parses with another separator. Rows must all have as many fields as the first; others raise |
| `log` | `log.trace`, `log.debug`, `log.info`, `log.warn`, `log.error`, `log.level`, `log.ctx`, `log.json` | Structured logging (stderr) |
| `cli` | `cli.args`, `cli.parse`, `cli.opt`, `cli.switch`, `cli.req`, `cli.def`, `cli.get`, `cli.flag`, `cli.pos` | CLI argument parsing. `cli.opt(name, short, desc)` declares an option with a value (`cli.get`), `cli.switch(name, short, desc)` one without (`cli.flag`). `cli.parse` raises on an option that is not declared, lacks its value, or is required (`cli.req`) and missing |
| `srv` | `srv.new`, `srv.get`, `srv.post`, `srv.put`, `srv.del`, `srv.start`, `srv.stop`, `srv.res`, `srv.json`, `srv.hdr`, `srv.mw` | HTTP server. A handler takes `{method, path, headers, body, params, query}` and returns `srv.res(status, text)` or `srv.json(status, value)`; the path `/users/:id` puts `id` in `params`. `srv.mw(server, fn(req, next) => next(req))` wraps every handler. `srv.start` returns at once; when `main` ends, `clank run` keeps serving until `srv.stop`, `proc.exit` or Ctrl-C |
| streaming | `fs.stream-lines`, `http.stream-lines`, `proc.stream`, `io.stdin-lines` | Lazy line iterators |

### Async & Concurrency

Each `spawn` launches a real goroutine — spawned tasks run in parallel. This means I/O-bound work (HTTP requests, file reads, process execution) in separate tasks executes concurrently. Cancellation (by `with-timeout`, or by a `task-group` that ends or fails) interrupts blocked I/O operations (sleep, HTTP, process execution, channel recv/send) immediately. A program run by `proc.*` is then killed with the programs it started; so it is when the script calls `proc.exit` or is told to stop (Ctrl-C, SIGTERM).

| Function | Signature | Purpose |
|----------|-----------|---------|
| `spawn` | `(() -> <E> A) -> <E, async> Future<A>` | Spawn task (runs in parallel goroutine) |
| `await` | `Future<A> -> <async> A` | Wait for result |
| `channel` | `Int -> <async> (Sender<A>, Receiver<A>)` | Create channel with buffer capacity n; `channel(0)` is a rendezvous channel (send blocks until a receiver is ready — real backpressure) |
| `send` | `(Sender<A>, A) -> <async> ()` | Send value (blocks when buffer full; raises `"channel closed"` if closed) |
| `recv` | `Receiver<A> -> <async> A` | Receive value (blocks until available; raises `"channel closed"` when closed and drained) |
| `try-recv` | `Receiver<A> -> <async> Option<A>` | Non-blocking receive |
| `recv-opt` | `Receiver<A> -> <async> Option<A>` | Blocking receive: `Some(v)`, or `None` once closed and drained — the idiomatic drain loop |
| `iter-recv` | `Receiver<A> -> <async> Iterator<A>` | Channel as lazy iterator (receivers also work directly in `for x in rx` and all `iter.*` combinators) |
| `select-wait` | `[(Source, A -> <E> B)] -> <E, async> B` | Block until first ready arm; `Source` is a `Receiver` (handler gets value), `Future` (handler gets result), or `Int` timeout in ms (handler gets `()`). Raises `"channel closed"` if every channel arm closes with no timeout arm |
| `close-sender` | `Sender<A> -> <async> ()` | Close sender half (wakes blocked senders/receivers) |
| `close-receiver` | `Receiver<A> -> <async> ()` | Close receiver half |
| `par-map` | `([A], Int, A -> <E> B) -> <E, async> [B]` | Map with at most that many calls running at once; keeps the order, and a raise cancels the rest (`shield` holds that off) |
| `sleep` | `Int -> <async> ()` | Sleep milliseconds (interruptible) |
| `check-cancel` | `() -> <async> ()` | Stop here if this task was cancelled; a long computation otherwise only notices at its next wait |
| `task-group` | `(() -> <E> A) -> <E, async> A` | Run the body, then stop the tasks it spawned that are still running; a task that fails by itself stops the body and fails the group |
| `with-timeout` | `(Int, () -> <E> A) -> <E, async> Option<A>` | Run a function for at most that many milliseconds: `Some(result)`, or `None` when time runs out. Then the function and the tasks it spawned stop wherever they are (handlers don't see it); a `shield` in it finishes first |
| `shield` | `(() -> <E> A) -> <E, async> A` | Cancellation protection |
| `http.set-timeout` | `Int -> <io> ()` | Set HTTP timeout in ms (default: 30000) |

### Mutable State (Refs)

Refs are mutable reference cells that tasks can share. Changes to a ref take turns, so `ref-modify(r, fn(n) => n + 1)` loses no update of another task, while a `ref-read` followed by a `ref-write` can. The function given to `ref-modify` runs once and must not wait for another task that changes the same ref; tasks that change several refs inside each other in different orders can stop with E027. Put values that change together in one ref, as a record or dict.

| Function | Signature | Purpose |
|----------|-----------|---------|
| `ref-new` | `A -> Ref<A>` | Create mutable ref |
| `ref-read` | `Ref<A> -> A` | Read current value |
| `ref-write` | `(Ref<A>, A) -> ()` | Overwrite value |
| `ref-cas` | `(Ref<A>, A, A) -> (Bool, A)` | Compare-and-swap: if current == expected, set new; returns (success, old) |
| `ref-modify` | `(Ref<A>, A -> <E> A) -> <E> A` | Replace the value with what the function makes of it, return the new value; a raise in it leaves the value |
| `ref-close` | `Ref<A> -> ()` | Close ref (affine cleanup) |
| `ref-swap` | `(Ref<A>, A) -> A` | Swap value, return old |

### Common Types

`Option`, `Result` and `Ordering` are built in: construct them and match on them without declaring them.

```
type Option<A> = Some(A) | None
type Result<T, E> = Ok(T) | Err(E)
type Ordering = Lt | Eq_ | Gt
```

The library itself never returns a `Result`: it returns an `Option` or raises. See Error Handling for turning a raise into a `Result`.

Functions that return `Option`: `dict.get`, `json.get`, `env.get`, `col.nth`, `col.find`, `iter.find`, `iter.first`, `iter.last`, `iter.nth`, `iter.min`, `iter.max`, `str.int`, `str.rat`, `cli.get`, `cli.pos`, `try-recv`, `recv-opt`. Unwrap the result before using it: `col.nth(xs, 0) + 1` is a type error. By contrast `head`, `get`, `str.get`, `col.min` and `col.max` stop the program when there is no such element, and `str.idx`/`str.ridx` return -1.

Record results: `proc.run` returns `{code: Int, stdout: Str, stderr: Str}`, the `http` calls `{status: Int, body: Str, headers: [(Str, Str)]}`, and `dt` functions `{year, month, day, hour, min, sec: Int, tz: Str}`.

### Error Handling

Clank uses algebraic effects for errors, not try/catch. The `raise` effect propagates errors; `handle` blocks catch them:

```
# Safe division — returns Option
safe-div : (n: Int, d: Int) -> <> Option<Int> =
  handle div(n, d) {
    return x -> Some(x),
    raise _ resume _ -> None
  }

# Any failure as a Result, keeping the type of the error
attempt : (f: () -> <exn[E], F> T) -> <F> Result<T, E> =
  handle f() {
    return x -> Ok(x),
    raise e resume _ -> Err(e)
  }
# attempt(fn() => fs.read(path)) : Result<Str, Str>

# HTTP with error recovery
fetch : (url: Str) -> <io> Str =
  handle http.get(url) {
    return resp -> resp.body,
    raise msg resume _ -> "error: " ++ msg
  }
```

A `raise` that no `handle` catches stops the program with exit code 1 and
`uncaught raise: <message>`. `proc.exit(code)` ends the program from any
task: printed output is kept, handlers do not see it, and with `--json` the
envelope carries `"exit_code"`.

### Testing

```
test "adds" = assert-eq(add(1, 2), 3)
test "positive" = add(1, 2) > 0
```

`clank test` runs every `test` declaration and every `test_*` function. A
test fails when its body is `false`, when an assertion fails, or when it
stops with an error. Test bodies are type-checked and may perform any
effect. A file that does not parse, link or type-check fails the run. With
no arguments it covers all files under `test/` plus any other `.clk` file
in the project that declares tests.

### Package Management

Packages are declared in `clank.pkg` at the project root:

```
name = "my-project"
version = "0.1.0"
clank = "0.3.0"

[deps]
utils = { github = "user/clank-utils", version = "1.2.0" }
nightly = { github = "user/nightly", rev = "main" }
utils as other-utils = { github = "someone/utils", version = "0.3.0" }
local-lib = { path = "../lib" }

[dev-deps]
check = { github = "user/check" }
```

Dependencies come straight from GitHub URLs or local paths — no registry,
no package manager account. `clank pkg add user/repo` picks the newest
release, downloads it with everything it needs, and prints the `use` line and
the exported functions. `clank pkg install` restores everything after a clone.

- `clank` is the Clank version the code was written for: this or later. An
  older Clank refuses the package (`E509`). A newer one never does; if the
  package fails to compile there, a note says how old it is.
- `version` is always one full `X.Y.Z` and means "this or later, same major".
  The highest minimum anyone asks for is used, never something newer. Ranges
  are errors. Two majors of one repository in one program are a conflict.
- `rev` is one exact tag, branch or commit; with neither, the newest release
  (or the default branch, if there are none), unless another package asks for
  a version. A `rev` in your own `clank.pkg` overrides what packages ask for.
- `clank.lock` records the commit and content hash of every package. Commit
  it. `run`, `check` and `test` use exactly what it says and never change it;
  `pkg add`, `install`, `update` and `remove` do.
- `[dev-deps]` are importable only from `clank test`.
- A program can import only what its own `clank.pkg` declares.

Importing an external package uses the `&` sigil, keeping external names
visually distinct from local modules. A package is one flat namespace —
its internal file layout is invisible to consumers:

```
use &utils                       # qualified: utils.format-date
use &utils as u                  # aliased:   u.format-date
use &utils (format-date)         # selective: format-date
```

## 6. CLI

See `clank --help` for the current command list and `clank <command> --help`
for per-command documentation. This specification intentionally does not
duplicate CLI reference material — the binary's help system is the
source of truth.

All commands support `--json` for structured output suitable for agents. Everything after the file in `clank run <file>` is the program's own arguments, flags included, so `--json` goes before the file.

## 7. Example

```
type Shape = Circle(Rat) | Rect(Rat, Rat)

area : (s: Shape) -> <> Rat =
  match s {
    Circle(r) => r * r * 3.14159
    Rect(w, h) => w * h
  }

main : () -> <io, exn> () =
  let shapes = [Circle(5.0), Rect(3.0, 4.0)]
  let areas = map(shapes, fn(s) => area(s))
  for a in areas do print("area: ${a}")

  let data = fs.read("config.json")
  let config = json.as(json.dec(data), {name: "", port: 8080, debug: Some(false)})
  print("Hello, ${config.name} on port ${config.port}")
```

## 8. Contributing

If you encounter a bug, missing feature, or have an improvement to suggest for the Clank language, you are encouraged to implement the fix or feature yourself and open a pull request at https://github.com/dalurness/clank. Include tests for any new functionality. The codebase is Go — see `internal/` for the compiler and VM, and `test/` for integration tests.
