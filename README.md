# Clank

Clank is a strongly-typed programming language designed for AI agent authorship. It targets the bottlenecks agents actually face — context window pressure, token cost, generation reliability, and cold-start learning — rather than the human readability concerns that shaped every prior language.

The result: **concatenative-level density with dependent-type-level contracts and a toolchain small enough for an agent to hold in working memory.**

## Why Clank?

Every existing language optimizes for humans. Clank optimizes for agents:

| Human optimization | Clank's agent optimization |
|---|---|
| Verbose identifiers for scannability | Terse identifiers for density |
| Implicit side effects for convenience | Tracked effects for static reasoning |
| Runtime assertions for contracts | Refinement types for compile-time verification |
| Manual memory management or hidden GC | GC + affine types (memory is free, resources are tracked) |
| Large ecosystem with package discovery | Comprehensive stdlib eliminating dependency decisions |
| Opaque optimizing backends (LLVM) | Transparent toolchain that fits in context |
| Spec as reference manual (read on demand) | Spec fits in one load (cold-start learning) |

The full language spec is about 10,000 tokens — readable in a single context window. See [RATIONALE.md](RATIONALE.md) for the reasoning behind every design decision.

## Install

### One-liner (macOS / Linux)

```bash
curl -fsSL https://raw.githubusercontent.com/dalurness/clank/main/install.sh | sh
```

### From source

```bash
git clone https://github.com/dalurness/clank.git && cd clank
go build -o clank ./cmd/clank
```

### Windows (PowerShell)

```powershell
irm https://raw.githubusercontent.com/dalurness/clank/main/install.ps1 | iex
```

## Quick Start

```bash
clank run test/examples/01-factorial.clk
```

### Run the test suite

```bash
go test ./...
```

### For agents

Working in a Clank project with an AI agent? One command teaches it the
language and toolchain:

```bash
clank skill install        # writes .agents/skills/clank/SKILL.md
```

The skill follows the [Agent Skills](https://agentskills.io) open
standard, installed at the cross-client `.agents/skills/` location — so
Claude Code, Codex, Copilot, Cursor, Gemini CLI, and any other
compliant harness picks it up automatically (`--user` installs to
`~/.agents/` for all projects). Beyond that, `clank spec` prints the
whole language spec in one context-window-sized read, and every command
supports `--json` for structured output.

## Examples

### Factorial with type annotations

```clank
factorial : (n: Int) -> <> Int =
  if n == 0 then 1 else n * factorial(n - 1)

main : () -> <io> () =
  print(show(factorial(10)))
```

Every function declares its effect row. `<>` means pure; `<io>` means performs I/O. Effect rows are inferred and enforced: the checker tracks the effects of builtin calls (`print`→`<io>`, `fs.read`→`<io, exn>`, `spawn`→`<async>`) and propagates them through calls and higher-order functions, so an under-declared row is a compile error (E401).

### Sum types and pattern matching

```clank
type Shape = Circle(Rat) | Rect(Rat, Rat)

area : (s: Shape) -> <> Rat =
  match s {
    Circle(r) => r * r * 3.14159
    Rect(w, h) => w * h
  }

main : () -> <io> () =
  let shapes = [Circle(5.0), Rect(3.0, 4.0)]
  for s in shapes do print(show(area(s)))
```

### Pipelines, lambdas, and stdlib

```clank
main : () -> <io, exn> () =
  # Read a JSON config file
  let data = fs.read("config.json")
  let config = json.dec(data)

  # Extract and display a field
  match json.get(config, "name") {
    Some(name) => print("Hello, " ++ show(name))
    None => print("no name found")
  }

  # Filter and transform a list
  let nums = range(1, 20)
  let evens = nums |> filter(fn(x) => x % 2 == 0) |> map(show)
  print(join(evens, ", "))
```

More examples in [`test/examples/`](test/examples/).

## Language Overview

### Syntax

- **Applicative-primary** with pipeline sugar (`|>`)
- All tokens are ASCII; each operator has exactly one meaning
- Short keywords: `fn`, `let`, `mod`, `pub`, `match`, `do`, `handle`
- All operators desugar to function calls (`++` = `str.cat`, `+` = `add`)
- Comments: `# line comment`

### Type System

Three orthogonal mechanisms:

**Refinement types** — value contracts verified at compile time:
```clank
div : (n: Int, d: Int{> 0}) -> <> Int
```

**Algebraic effects** (Koka-style) — behavioral contracts in signatures:
```clank
<>                  # pure
<io>                # I/O
<exn>               # may raise
<exn[Str]>          # may raise a Str
<async>             # async operations
```

**Affine types** — resource protocols (files, connections must be consumed):
```clank
affine type File = File(Int)
```

Plus: row polymorphism for records, interfaces with `deriving`, pattern matching with exhaustiveness checking.

### Standard Library (implemented)

All stdlib functions are available without imports, using module-qualified names:

| Module | Functions | Purpose |
|--------|-----------|---------|
| `fs` | `read`, `write`, `exists`, `ls`, `mkdir`, `rm`, `append`, `mv`, `cp`, `stat`, `walk` | File I/O |
| `dict` | `new`, `of`, `get`, `get-or`, `set`, `del`, `has`, `update`, + 7 more | Immutable maps from Str or Int keys |
| `json` | `enc`, `dec`, `get`, `set`, `del`, `keys`, `merge`, `as`, `or`, `type`, `pretty` | JSON encode/decode |
| `env` | `get`, `set`, `has`, `all` | Environment variables |
| `proc` | `run`, `sh`, `exit` | Process execution |
| `http` | `get`, `post`, `put`, `del`, `req` | HTTP client |
| `rx` | `ok`, `find`, `replace`, `split` | Regex |
| `math` | `abs`, `min`, `max`, `floor`, `ceil`, `round`, `sqrt`, `pow` | Math |
| `path` | `base`, `dir`, `ext`, `join` | File paths |
| `str` | `len`, `chr`, `ord`, `slc`, `pad`, `rep`, + 25 more | String ops |

Plus core builtins: arithmetic, comparison, logic, string ops, list ops (`map`, `filter`, `fold`, `flat-map`, `range`, `zip`, etc.), tuples, effects, async (`spawn`, `await`, `channel`, `send`, `recv`).

### Module System

```clank
mod math.stats
use mathlib (double, triple)

pub mean : (xs: [Rat]) -> <> Rat = ...
```

1:1 file mapping. Explicit imports only. Private by default, `pub` to export.

## CLI

```bash
clank run <file> [args...]             # Run a .clk file (args reach cli.args)
clank check <file>                     # Type-check without running
clank eval <expr>                      # Evaluate and print result
clank eval --type <expr>               # Print the inferred type, don't run
clank eval --file <f> [<expr>]         # Eval a file, or an expr in its scope
clank fmt <file>                       # Canonical formatting
clank lint <file>                      # Lint source code
clank test [files...]                  # Run tests
clank doc [target]                     # List/search/show docs
clank pkg init [<name>]                # Create a new clank.pkg
clank pkg add <target>                 # Add a dep (user/repo[@1.2.0] or ./path)
clank pkg install [--locked]           # Download what clank.lock lists
clank pkg update [<name>]              # Move deps to newest compatible release
clank pkg list                         # List every package in use
clank pkg versions <user/repo>         # List a repository's releases
clank pkg remove <name>                # Remove a dep
clank pretty <file>                    # Expand terse identifiers
clank terse <file>                     # Compress to terse form
clank spec                             # Print the language spec (about 10,000 tokens)
clank skill [install]                  # Print/install the agent skill
clank version                          # Print the clank version
clank update                           # Self-update to the latest release
```

All commands support `--json` for structured output. Use
`clank <command> --help` for per-command documentation.

Adding a GitHub dep downloads it and everything it needs, then prints how to
import it and what it exports:

```bash
clank pkg add user/repo                  # newest release
clank pkg add user/repo@1.2.0            # 1.2.0 or later, same major version
```

`clank.lock` records the exact commit and content hash of every package, so a
program runs with the same code everywhere. Commit it with `clank.pkg`.

`clank = "0.3.0"` in `clank.pkg` says which Clank a package was written for.
Older versions refuse it and say what to update; newer versions always accept
it. See [docs/packages.md](docs/packages.md#clank-versions).

Importing an external package uses the `&` sigil so it's always
visually distinct from local files:

```clank
use &hello-clank         # all public symbols as hello-clank.X
use &hello-clank as hc   # aliased
use &hello-clank (greet) # selective, unqualified
```

## Project Structure

```
cmd/clank/main.go            CLI entry point
internal/
  lexer/                     Tokenizer
  parser/                    Recursive descent parser
  ast/                       AST type definitions
  desugar/                   Pipeline/operator/do-block desugaring
  checker/                   Type checker (HM, affine, refinement, interfaces, effects)
  compiler/                  AST-to-bytecode compiler
  vm/                        Stack-based bytecode VM + stdlib builtins
  loader/                    Module resolution and import linking
  pretty/                    Terse/verbose identifier transformation
  formatter/                 Source code formatter
  linter/                    Lint rules
  doc/                       Documentation extraction and search
  pkg/                       Package manifest and dependency resolution
  testrunner/                Test discovery and execution
  token/                     Token types and source locations
test/
  phase1-7/                  Language feature tests by phase
  stdlib/                    Standard library tests
  examples/                  Example programs
```

## Documentation

- **[SPEC.md](SPEC.md)** — Complete language specification (about 10,000 tokens, fits in one context window)
- **[RATIONALE.md](RATIONALE.md)** — Design decisions and the reasoning behind them
- **[ROADMAP.md](ROADMAP.md)** — What's done, what's next
- **[CHANGELOG.md](CHANGELOG.md)** — What changed in each release, and what to change in existing programs
- **[docs/](docs/README.md)** — Packages in detail, affine and refinement types, and an archive of the original design documents

## Current Status

The Go implementation is the sole active codebase. Architecture: bytecode compiler + stack VM.

**Working:**
- Full pipeline: lexer, parser, desugarer, type checker, bytecode compiler, VM
- Algebraic data types, pattern matching, recursion, closures, pipelines
- Algebraic effects and handlers with resumptions
- Module system with imports, visibility, and transitive resolution
- Records with row polymorphism, tuples, lists, for-in loops
- Refinement type checking (QF_LIA micro-solver)
- Affine type enforcement (move/borrow/clone tracking)
- Interfaces with `deriving` (Show, Eq, Ord, Clone, Default, From, Into)
- Async: spawn, await, task groups, cancellation, channels
- Standard library: fs, json, env, proc, http, rx, math, str (19 string ops)
- Extended stdlib: col (25 collection ops), iter (38 lazy iterator combinators), dt, csv, log, cli, srv (HTTP server)
- Streaming I/O: fs.stream-lines, http.stream-lines, proc.stream, io.stdin-lines
- Package manager with manifest and lockfile
- CLI tooling with structured JSON diagnostics

**Not yet implemented:**
- WASM compilation backend
- `pkg search`, `pkg publish`, registry protocol

## License

MIT — see [LICENSE](LICENSE).
