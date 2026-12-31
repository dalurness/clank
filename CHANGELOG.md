# Changelog

## 0.3.0

### What to change in existing programs

- **Effects are enforced.** A function that prints, reads files or can raise must say so in its signature (E401). `clank check` names what is missing.
- **A `match` must cover every case** (E308), and lookups such as `col.nth` and `str.int` return an `Option`.
- **Packages:** run `clank pkg install` once in each project; it replaces the old `clank.lock`. A version in `clank.pkg` now means "this or later within the same major version".
- **`clank` in `clank.pkg` is enforced.** It is the version the code was written for, such as `clank = "0.3.0"`. An older Clank refuses the project or package (E509). Ranges are errors in your own `clank.pkg`, except the `>= 0.2.0` that `pkg init` used to write.
- **Removed:** transactions (`TVar`, `atomically`, `or-else`, `retry`) in favour of `ref-modify`; `col.zip`, `col.rev` and `col.flatmap` in favour of `zip`, `rev` and `flat-map`. The error for each says what to use.
- **Type parameters are uppercase** in signatures: `[A]`, not `[a]` (E313).
- **`cli.parse` raises on options that aren't declared.** Declare flags without a value with `cli.switch`.
- **A program with a running HTTP server keeps running** after `main` ends, until `srv.stop`, `proc.exit` or Ctrl-C.
- **Decimals print as decimals:** `1.0`, not `1`. `str.lines` gives no empty last line.
- Everything after the file in `clank run <file>` goes to the program: write `clank --json run x.clk`.

### New in the language

- `Dict<K, V>`: `dict.new`, `dict.get`, `dict.set`, `dict.update`, `for (k, v) in d` and more
- `with-timeout(ms, f)`, `par-map(xs, limit, f)`, and refs that are safe to change from several tasks
- Named record types (`type User = {name: Str, age: Int}`), a built-in `Result`, types through a module name (`ledger.Account`), and `exn[T]` for what a function raises
- Conditions and alternatives in `match` (`x if x > 9`, `1 | 2`), `if` without `else`
- Patterns in `let`, lambda parameters and `fold`: `map(pairs, fn((a, b)) => a + b)`; types on `let`: `let xs: [Int] = []`
- Handlers can resume more than once, and from inside `for`, `map`, `filter`, `fold` and `flat-map`

### New in the library and tools

- `fs.append/mv/cp/stat/walk`, `path.*`, `http.req`, `json.del/type/pretty`, `math.round/pow`, `str.fixed`, base64 and URL escaping, `hash.sha256`, `rand.int`, `eprint`, `col.sort-by`, `col.count-by`
- `assert` and `assert-eq` for tests
- `clank doc sleep` and `clank doc dt` show a function or a module, and `clank doc search` also looks in descriptions
- Packages are locked to exact commits and checked by content; `--offline` never uses the network
- Packages state the Clank version they were written for. A newer Clank always accepts them, and mentions their age only if they fail to compile. `pkg add` and `pkg update` choose the newest release your Clank can use.
- `clank fmt` keeps comments and never changes what a program means

### Fixed

- Whole numbers are exact 64-bit, and overflow stops the program. Sorting and comparing agree for all types.
- Stopping a task, Ctrl-C and `proc.exit` also stop the programs a script started.
- Programs with large lists or types with many constructors compile correctly.
- Files and packages no longer clash over names they don't share.
