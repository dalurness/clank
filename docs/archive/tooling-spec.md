# Clank Tooling Specification v1.0

> **Archived.** A design document kept as history. It does not describe Clank as it is; read [SPEC.md](../../SPEC.md) for that.

**Task:** TASK-060
**Mode:** Spec
**Date:** 2026-03-17
**Dependencies:** plan/SPEC.md, plan/features/module-system.md

---

## 1. Overview

Clank's tooling is agent-native: every tool emits structured JSON, accepts structured input, and is designed for programmatic consumption first. Human-readable output is an optional presentation layer, never the primary interface.

### Design Goals

1. **Structured I/O** — all output is JSON; all input accepts flags or stdin JSON
2. **Queryable** — docs, types, and symbols are searchable by type signature, effect, and name
3. **Incremental** — verify one function at a time; cache and reuse previous results
4. **Composable** — tools are Unix-style: small, pipeable, combinable
5. **Context-minimal** — an agent should never need to load an entire codebase to accomplish a task

---

## 2. CLI Structure

The Clank CLI is a single binary `clank` with subcommands.

```
clank <command> [flags] [args]
```

### 2.1 Global Flags

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| `--format` | `json\|human` | `json` | Output format |
| `--quiet` | bool | false | Suppress non-error output |
| `--color` | `auto\|always\|never` | `auto` | Color in human mode |
| `--project` | path | auto-detected | Project root (walks up to find `clank.pkg`) |

Default is `json`. The `human` format is a pretty-printed rendering of the same JSON structure — it adds no information, only formatting. Tools and agents should always use `json`.

### 2.2 Subcommands

| Command | Purpose |
|---------|---------|
| `clank run <file>` | Interpret a `.clk` file |
| `clank check <file\|dir>` | Type-check without running |
| `clank build <dir>` | Compile to bytecode |
| `clank eval <expr>` | Evaluate a single expression |
| `clank doc [target]` | List / search / show documentation |
| `clank pkg <subcommand>` | Package management |
| `clank test [glob]` | Run test modules |
| `clank fmt <file\|dir>` | Canonical formatting |
| `clank lint <file\|dir>` | Lint beyond type-checking |

---

## 3. Structured Error Format

All errors, warnings, and diagnostics share a single JSON schema. This is already partially implemented in the reference interpreter.

### 3.1 Diagnostic Schema

```json
{
  "severity": "error" | "warning" | "info",
  "code": "E301",
  "phase": "lex" | "parse" | "desugar" | "check" | "eval" | "link",
  "message": "type mismatch: expected Int, got Str",
  "location": {
    "file": "src/math/stats.clk",
    "line": 12,
    "col": 5,
    "end_line": 12,
    "end_col": 18
  },
  "context": "in definition of mean",
  "related": [
    {
      "message": "expected type declared here",
      "location": { "file": "src/math/stats.clk", "line": 11, "col": 10, "end_line": 11, "end_col": 13 }
    }
  ],
  "fix": {
    "description": "change argument type to Int",
    "edits": [
      { "file": "src/math/stats.clk", "line": 12, "col": 5, "end_col": 8, "replacement": "Int" }
    ]
  }
}
```

### 3.2 Field Definitions

| Field | Required | Description |
|-------|----------|-------------|
| `severity` | yes | `error`, `warning`, or `info` |
| `code` | yes | Stable identifier (e.g., `E301`). Never changes meaning across versions. |
| `phase` | yes | Which compiler phase produced this diagnostic |
| `message` | yes | One-line description. No ANSI codes, no line-art. |
| `location` | yes | Source span. `end_line`/`end_col` optional (default to `line`/`col`). |
| `context` | no | Enclosing scope (e.g., `in definition of foo`, `in handler for MyEffect`) |
| `related` | no | Array of related locations with explanatory messages |
| `fix` | no | Suggested fix with concrete text edits |

### 3.3 Error Code Ranges

| Range | Phase |
|-------|-------|
| E100–E199 | Lexer errors |
| E200–E299 | Parse errors |
| E300–E399 | Type errors |
| E400–E499 | Effect errors |
| E500–E599 | Module/import errors |
| E600–E699 | Affine/ownership errors |
| E700–E799 | Refinement errors (SMT) |
| W100–W499 | Warnings (same ranges, W prefix) |

### 3.4 Command Output Envelope

Every command wraps its output in a standard envelope:

```json
{
  "ok": true,
  "data": { ... },
  "diagnostics": [ ... ],
  "timing": { "total_ms": 42, "phases": { "lex": 2, "parse": 8, "check": 30, "eval": 2 } }
}
```

When `ok` is `false`, `data` is `null` and `diagnostics` contains at least one error. Warnings may appear even when `ok` is `true`. The `timing` field is always present — agents use it to detect performance regressions.

> **Implemented today:** every command run with `--json` emits exactly one
> JSON object with a top-level `"ok"`. Diagnostics use the flat shape
> `{ "stage", "code", "message", "file", "line", "col" }` where `stage` is
> `io | lex | parse | link | type | vm | note`; the richer
> severity/related/fix schema above is aspirational. Command shapes:
> `check` → `{ "ok", "diagnostics" }`; `run` → `{ "ok", "stdout": [lines],
> "diagnostics" }` (program output is wrapped so the command still emits one
> JSON document; `"exit_code"` is added when the program called `proc.exit`);
> `test` → `{ "ok", "summary", "tests", "diagnostics" }` (§8.2); `eval` → the full data envelope (§7.1); errors from any
> command → `{ "ok": false, "diagnostics": [...] }`. Exceptions: `spec` and
> `skill` print documents as-is, and `update` is interactive.

---

## 4. Queryable Documentation System

### 4.1 `clank doc`

Lists, searches, or shows documentation for a **target**. A target is any
of:

| Target form                   | Meaning                                                           |
|-------------------------------|-------------------------------------------------------------------|
| *(omitted)*                   | The current project (directory containing `clank.pkg`)            |
| `/cmd/main.clk`               | File or directory, project-root-relative                          |
| `./path`, `../path`           | File or directory, cwd-relative                                   |
| `github.com/user/repo[@ref]`  | Remote repo — fetched into `~/.clank/cache/` after a `y/N` prompt |
| `user/repo`                   | Same as above (bare slug form)                                    |
| `<lib>[@version]`             | Installed dependency, resolved via `clank.pkg` then cache         |

```bash
clank doc                                # list current project (public only)
clank doc ./examples/expense-tracker     # list a subtree
clank doc search fold                    # search in the current project + builtins
clank doc search fold ./utils            # scoped search
clank doc show map                       # show a single entry in detail
clank doc http                           # docs for an installed dep
clank doc github.com/foo/bar             # prompts y/N, then lists
```

Flags:

- `--all` — include private (non-`pub`) declarations. Default is public only.
- `--yes` — skip the y/N fetch prompt. Required when fetching in `--json`
  mode (agents must confirm downloads explicitly).
- `--json` — structured output (see below).

Builtins are always included in `search` and `show` so agents can discover
stdlib from any invocation. They are excluded from plain `list` mode (where
the user is asking "what's in *this* library").

### 4.2 Module Documentation Output

```json
{
  "module": "std.list",
  "package": "std",
  "exports": [
    {
      "name": "map",
      "kind": "function",
      "type": "([a], (a) -> <e> b) -> <e> [b]",
      "effects": ["e"],
      "constraints": [],
      "doc": "Apply f to each element of xs."
    },
    {
      "name": "filter",
      "kind": "function",
      "type": "([a], (a) -> <> Bool) -> <> [a]",
      "effects": [],
      "constraints": [],
      "doc": "Keep elements where predicate returns true."
    }
  ],
  "types": [],
  "effects": [],
  "interfaces": [],
  "re_exports": []
}
```

Every export includes its full type signature with effect row. The `kind` field is one of: `function`, `type`, `effect`, `interface`, `constructor`.

### 4.3 `clank query` — Type-Directed Search

Agents need to find functions by what they do, not what they're called. `clank query` supports multiple search modes:

```bash
clank query --type "([a], (a) -> b) -> [b]"      # type signature search
clank query --name "map"                          # name search (substring)
clank query --effect "io"                         # functions with io effect
clank query --accepts "List<Int>"                 # functions accepting this type
clank query --returns "Option<a>"                 # functions returning this type
clank query --module "std.*"                      # restrict to modules
clank query --constraint "Ord a"                  # functions requiring constraint
```

**Type search uses unification**, not string matching. `([a], (a) -> b) -> [b]` matches `map` even though `map`'s actual signature includes an effect variable. Type variables in the query are universally quantified.

Output:

```json
{
  "results": [
    {
      "module": "std.col",
      "name": "map",
      "type": "([a], (a) -> <e> b) -> <e> [b]",
      "score": 1.0
    },
    {
      "module": "std.col",
      "name": "flatmap",
      "type": "([a], (a) -> <e> [b]) -> <e> [b]",
      "score": 0.72
    }
  ]
}
```

Results are ranked by unification closeness. Exact match = 1.0. Partial match (extra args, slightly different structure) gets lower scores.

### 4.4 Documentation Source

Docs are extracted from source annotations. Clank uses `##` comments (double-hash) as doc comments, placed directly above the definition:

```
## Apply f to each element of xs.
pub map : ([a], (a) -> <e> b) -> <e> [b] = ...
```

Single `#` is a regular comment (ignored). Double `##` is attached to the next definition. The doc system extracts these at parse time — they are part of the AST.

---

## 5. Incremental Verification Workflow

### 5.1 `clank check` — Incremental Type Checking

```bash
clank check src/math/stats.clk         # check one file
clank check src/                        # check all files under src/
clank check --function mean src/math/stats.clk  # check single function
clank check --watch src/                # re-check on file change
```

### 5.2 Incremental Caching

The checker maintains a cache at `.clank/cache/check/`. Cache keys are content-hashes of:
- The source file
- All directly imported modules' public signatures
- The compiler version

When a module's **public signature** (exported types + effect rows) hasn't changed, downstream modules are not re-checked even if the implementation changed. This is the **signature stability** property — it makes incremental checking O(changed files + dependents with changed signatures) instead of O(all transitively dependent files).

Cache layout:

```
.clank/
  cache/
    check/
      <content-hash>.json     # per-module check result
    build/
      <content-hash>.clkb     # compiled bytecode
    docs/
      <content-hash>.json     # extracted documentation
```

### 5.3 Per-Function Verification

For maximum incrementality, `--function` checks a single definition against its declared signature and the signatures of its imports. This is the tightest feedback loop: an agent editing one function can verify it in isolation without checking the rest of the module.

```bash
clank check --function safe-div src/app/main.clk
```

Output:

```json
{
  "ok": true,
  "function": "safe-div",
  "declared_type": "(Int, Int) -> <DivError> Int",
  "inferred_effects": ["DivError"],
  "diagnostics": [],
  "timing": { "total_ms": 5 }
}
```

### 5.4 Refinement Verification

Refinement type checks invoke the SMT solver. These are cached aggressively:

```json
{
  "ok": false,
  "diagnostics": [
    {
      "severity": "error",
      "code": "E701",
      "phase": "check",
      "message": "refinement unsatisfiable: cannot prove v > 0 for argument d",
      "location": { "file": "src/math.clk", "line": 5, "col": 30 },
      "context": "in call to div",
      "related": [
        { "message": "refinement declared here", "location": { "file": "std/arith.clk", "line": 3, "col": 20 } }
      ],
      "smt_query": "(assert (not (> v 0)))",
      "smt_result": "sat",
      "smt_model": { "v": 0 }
    }
  ]
}
```

The `smt_query`, `smt_result`, and `smt_model` fields are refinement-specific extensions. They let an agent understand exactly what the solver tried and why it failed — no guessing.

---

## 6. Package Manager

### 6.1 `clank pkg` Subcommands

```bash
clank pkg init [<name>]           # create clank.pkg in current dir
clank pkg add <target>            # add a dep, or change its version
clank pkg install                 # download everything, bring clank.lock up to date
clank pkg update [<name>]         # newest release with the same major version
clank pkg list                    # every package in use (direct + transitive)
clank pkg versions <repo>         # a repository's releases
clank pkg remove <name>           # remove a dep
```

`pkg add` takes one target and works out the rest:

```bash
clank pkg add user/repo                   # newest release, or the default branch if there are none
clank pkg add user/repo@1.2.0             # a release (v1.2.0 is the same)
clank pkg add user/repo@main              # any other tag, a branch, or a full commit hash
clank pkg add https://github.com/user/repo
clank pkg add git@github.com:user/repo.git
clank pkg add ./libs/util                 # local path (..\util and C:\util work on Windows)
clank pkg add user/repo --as other        # import name, when two packages share one
clank pkg add user/repo --dev             # [dev-deps]: importable only from `clank test`
```

It resolves everything the package needs before writing anything, so a
failure leaves `clank.pkg` and `clank.lock` as they were. Edits to `clank.pkg`
keep comments and layout. It then prints the `use` line and the package's
public functions and types.

Only `add`, `install`, `update` and `remove` change `clank.lock`. `run`,
`check`, `eval`, `test` and `list` follow it exactly, download locked packages
that aren't cached, and fail with `E507` when it doesn't cover what
`clank.pkg` asks for. A program that imports no external package needs no
lock file and no network.

- `install --locked` fails instead of changing `clank.lock` (for CI).
- `--offline` with any `pkg` command, or `CLANK_OFFLINE=1` for any command, never downloads.
- `GITHUB_TOKEN` gives access to private repositories. It is sent only to
  github.com, over HTTPS.
- `CLANK_GITHUB_URL` fetches from a mirror of github.com instead. The token is
  not sent to it.

### 6.1.0 Versioning model

A package is identified by its repository, not by its name: `al/util` and
`bob/util` are different packages. Releases are tags of the form `v1.2.3` or
`1.2.3`; other tags, including prereleases, are reachable only with `rev`.

- `version = "1.2.0"` is a minimum: 1.2.0 or any later 1.x. Ranges, `1.2`
  and `^1.2.0` are errors that suggest the full version to write.
- Resolution is minimal version selection. Each repository gets the highest
  minimum that any package in the program asks for, and never anything newer.
- A program contains one version of each repository. When packages need
  different majors, `E501` names both; `rev` in the project's own `clank.pkg`
  settles it for everyone.
- `update` moves the project's own deps to the newest release with the same
  major and writes the new minimum to `clank.pkg`. It reports newer majors
  without moving to them.

Downloads are cached in `~/.clank/cache/github.com/<owner>/<repo>@<commit>/`
and shared by all projects. The contents are hashed each time they are used
and compared with `clank.lock`; a mismatch is `E504`, and the code is not run.
Archives are unpacked without links, and names that leave the package folder
are refused.

### 6.1.1 Consuming a dependency

External imports use the `&` sigil so they're visually distinct from
local file imports. A package is a single flat namespace from the
consumer's perspective — internal subdirectory layout is invisible.

```clank
use &hello-clank                 # all public symbols as hello-clank.X
use &hello-clank as hc           # alias: hc.X
use &hello-clank (greet)         # selective, unqualified
```

Only packages declared in the importing project's (or package's) own
`clank.pkg` can be imported. A package that is present because another one
needs it is an error until it is added.

Names of different packages, or of different files in a project, never clash,
private ones included. That holds for functions, types, constructors, effects
and interfaces. Declarations that are written the same, such as two packages
each declaring `type Pair = Pair(Int, Int)`, are one type; declarations that
differ are different types, even under one name. Only the language's own
`Option`, `Ordering`, their constructors and `raise` cannot be redefined with
another meaning. Importing one name unqualified from two places is an error.

If two files in the same package declare the same `pub` name (function,
type, variant, effect, or op), the `duplicate-pub-name` linter (rule
`W220`) flags it at `pkg install` time — consumers never hit these
collisions at use site.

### 6.2 Package Manifest (`clank.pkg`)

The manifest uses a simple key-value format (not JSON, not TOML — minimal syntax):

```
name = "my-app"
version = "0.1.0"
entry = "main"
license = "MIT"
repository = "https://github.com/user/my-app"

[deps]
net-http = { github = "user/net-http", version = "1.2.0" }
json-schema = { github = "user/json-schema", rev = "main" }
util as bobs-util = { github = "bob/util" }     # imported as &bobs-util
shared = { path = "../shared" }

[dev-deps]
test-helpers = { github = "user/test-helpers", version = "0.1.0" }
```

A dependency has `github` or `path`. With `github`, `version` (a minimum) or
`rev` (one exact tag, branch or commit) is optional. The left side is the
package's own name; `name as other` imports it as `&other`. `#` starts a
comment outside quotes.

Path deps are read from disk as they are and may have path and GitHub deps of
their own. A package published on GitHub can't have path deps.

### 6.3 Lock File (`clank.lock`)

The lock file is JSON, written by clank and meant to be committed:

```json
{
  "lock_version": 2,
  "packages": {
    "github.com/user/net-http": {
      "name": "net-http",
      "version": "1.2.3",
      "commit": "a167aef2cf8aa0f4e0712399b261967e383b8958",
      "hash": "sha256:62420abb16c94c85...",
      "deps": { "strx": "github.com/user/strx" }
    }
  }
}
```

Packages are keyed by full address. `version` is present for releases and
`rev` for `rev` deps; `deps` maps the package's own import names to
addresses; `dev: true` marks packages needed only through `[dev-deps]`. Path
deps are not listed. There are no timestamps, so the file changes only when a
package does.

Lock files written by clank 0.x before this format (`lock_version` 1) didn't
record commits. They are never used: `clank pkg install` replaces them.

### 6.4 Registry Protocol

The package registry exposes a JSON API. All responses follow the standard envelope.

```bash
# Search
clank pkg search --type "([a]) -> Option<a>"     # search by type signature
clank pkg search --name "http"                    # search by name
clank pkg search --effect "async"                 # packages using async effects
```

Search output:

```json
{
  "results": [
    {
      "name": "net-http",
      "version": "1.2.3",
      "description": "HTTP client and server",
      "exports_summary": { "functions": 15, "types": 4, "effects": 2 },
      "effects_used": ["io", "async", "exn"],
      "downloads": 1200,
      "score": 0.95
    }
  ]
}
```

Agents can evaluate packages by their type-level API summary and effect usage without downloading or reading source code. The `exports_summary` and `effects_used` fields are computed at publish time and stored in the registry index.

### 6.5 `clank pkg info` — Deep Package Inspection

```bash
clank pkg info net-http
```

Returns full export list, dependency tree, effect profile, and compatibility info:

```json
{
  "name": "net-http",
  "version": "1.2.3",
  "exports": [
    { "module": "net-http.client", "name": "fetch", "type": "(Str) -> <io, async, exn[HttpErr]> Response" },
    { "module": "net-http.client", "name": "get", "type": "(Str) -> <io, async, exn[HttpErr]> Str" }
  ],
  "types": [
    { "module": "net-http.types", "name": "Response", "kind": "record", "fields": ["status: Int", "body: Str", "headers: Map<Str, Str>"] }
  ],
  "effects": [
    { "module": "net-http", "name": "HttpErr", "ops": ["timeout: () -> ()", "status: (Int) -> ()"] }
  ],
  "deps": { "std": "0.1.0" },
  "clank_version": ">= 0.2.0"
}
```

This lets an agent fully understand a package's API without downloading it or reading its source.

### 6.6 Dependency Resolution

Resolution uses **minimal version selection** (MVS, as in Go modules). Given a version constraint like `"1.2"`, the resolver picks the lowest version satisfying the constraint. This makes builds reproducible without a lock file (the lock file provides integrity verification, not version pinning).

Conflict resolution: if two packages require incompatible versions of the same dependency, the resolver emits a structured error:

```json
{
  "severity": "error",
  "code": "E501",
  "phase": "link",
  "message": "version conflict: my-app requires json >= 0.3, net-http requires json < 0.3",
  "packages": ["my-app", "net-http"],
  "dependency": "json",
  "constraints": [">= 0.3", "< 0.3"]
}
```

---

## 7. Eval Surface

### 7.1 `clank eval` — Single Expression Evaluation

```bash
clank eval "2 + 3"
clank eval "map([1,2,3], fn(x) => x * 2)"
echo 'str.up("hi")' | clank eval --stdin         # code on stdin — immune to shell quoting
clank eval --file snippet.clk                    # eval a file, print the result
clank eval --file src/app/main.clk "mean([1,2,3])"  # eval expr with file's definitions in scope
clank eval --type "map"                          # print type of symbol (see 7.2)
```

`clank eval` is the single inline-execution command: a bare expression is
wrapped in `main` automatically, and a full program (top-level
definitions) runs as-is. `run` and `check` take files only. Prefer
`--stdin` for any snippet containing quotes — PowerShell in particular
rewrites inner double quotes before the process sees them.

`--file` (short form `-f`) brings a file's definitions into scope: with an
expression argument, the expression is evaluated as if written inside that
file (the file's own `main` is replaced, non-`pub` definitions are
visible, and the file's imports/manifest resolve from its directory); with
no expression, the file itself is the code to evaluate.

Output with `--json` (text mode prints the program's output followed by
the result value):

```json
{
  "ok": true,
  "data": {
    "value": 5,
    "display": "5",
    "type": "Int",
    "effects": []
  },
  "stdout": [],
  "diagnostics": [],
  "timing": { "total_ms": 3 }
}
```

`value` is the result as native JSON when it has a clean JSON form and
`null` otherwise (closures, channels, ...); `display` is always the clank
rendering. `type`/`effects` come from the checker. On a runtime error the envelope
carries `"ok": false` and an `"error"` diagnostic alongside whatever
`stdout` was produced. If the code calls `proc.exit`, there is no `data`;
the envelope carries `"exit_code"`, and `ok` is true only for code 0.

The code is type-checked before it runs, in text and JSON mode alike. On a
type error nothing executes, the exit code is 1, and the errors are in
`diagnostics`. A bare expression may perform any effect, because it has no
signature to declare one in; its effects are reported in `data.effects`.
Definitions do have signatures, so those from `--file` and those in a full
program (including its `main`) are held to them, as `clank check` would.

### 7.2 `clank eval --type`

Print the checker's inferred type of an expression or symbol without
evaluating anything:

```bash
clank eval --type "fn(x: Int) => x + 1"      # (Int -> Int)
clank eval --type "map"                      # ([a] -> ((a -> b) -> [b]))
clank eval --type --file src/stats.clk "mean"  # type of a file's definition
```

Text mode prints the type on one line; effects, when performed, prefix it
as `<eff> T`. With `--json`:

```json
{
  "ok": true,
  "data": {
    "type": "(Int -> Int)",
    "effects": []
  },
  "diagnostics": []
}
```

`effects` lists every effect the expression performs, built in (`io`,
`exn`, `async`) or user-declared.

---

## 8. Test Runner

### 8.1 `clank test`

```bash
clank test                        # every test in the project (see 8.3)
clank test test/math              # a directory, recursively
clank test test/a.clk src/b.clk   # specific files
clank test --filter "mean"        # only tests whose name contains "mean"
```

```
use math.stats (mean, variance)

test "mean of single element" = assert-eq(mean([3]), 3)

test "variance is never negative" = variance([1, 5, 9]) >= 0
```

A test fails when its body evaluates to `false`, when `assert(cond)` or
`assert-eq(actual, expected)` fails, or when it stops with any other error,
including `proc.exit`. Assertion failures cannot be caught by a `handle` in
the code under test. Test bodies are type-checked, and may perform any
effect without declaring it.

A file that does not parse, link or type-check fails the run, with the
error in `diagnostics`; the other files still run. A type error inside one
test body fails only that test. The exit code is 0 only when at least one
test ran and nothing failed.

### 8.2 Test Output

```json
{
  "ok": false,
  "summary": { "total": 2, "passed": 1, "failed": 1 },
  "tests": [
    {
      "name": "mean of single element",
      "module": "test/math-stats.clk",
      "status": "pass",
      "duration_ms": 0.4
    },
    {
      "name": "variance of uniform",
      "module": "test/math-stats.clk",
      "status": "fail",
      "duration_ms": 0.3,
      "failure": {
        "message": "E025: assert-eq failed: expected 0, got 1 (at test/math-stats.clk:10:3)",
        "location": { "file": "test/math-stats.clk", "line": 10, "col": 3 },
        "expected": "0",
        "actual": "1"
      }
    }
  ],
  "diagnostics": []
}
```

### 8.3 Test Discovery

With no arguments, `clank test` runs `test "..." = ...` declarations and
`test_*` functions found in:

1. every `.clk` file under `test/`
2. any other `.clk` file below the current directory that declares tests

Hidden directories and nested packages (directories with their own
`clank.pkg`) are skipped.

---

## 9. Formatter

### 9.1 `clank fmt`

```bash
clank fmt src/app/main.clk         # format a file in place
clank fmt --check src/app/main.clk # exit 1 if it would change
clank fmt --stdin                  # read from stdin, write to stdout
```

There are **no configuration options** — this is deliberate. Agents never
spend tokens on style decisions or formatting flags.

The formatter changes whitespace only, plus the order of names in an import
list:

- 2-space indentation; lines indented deeper than their neighbours stay deeper
- One blank line between top-level definitions (consecutive `use` lines may
  stay together), at most one elsewhere
- Names in an import list sorted alphabetically
- Parameters one per line when the signature exceeds 80 characters
- Match arms aligned
- Standard spacing around operators, commas and brackets

Line breaks, comments and string literals (including `${...}`) stay as
written. Before writing, `fmt` checks that the result parses to the same
program with the same comments; if not, it reports an error and leaves the
file alone.

### 9.2 Format Output (`--json`)

```json
{ "ok": true, "changed": true, "file": "src/app/main.clk" }
```

With `--check`, `ok` is false when the file would change. With `--stdin`,
the result is in `source`. Failures are in `error`.

---

## 10. Linter

### 10.1 `clank lint`

The linter catches issues beyond what the type checker reports:

```bash
clank lint src/                   # lint all source files
clank lint --rule W201 src/       # check specific rule
clank lint --fix src/             # auto-fix where possible
```

### 10.2 Lint Rules

| Code | Description |
|------|-------------|
| W201 | Unused import |
| W202 | Unused local definition |
| W203 | Shadowing a built-in name |
| W204 | Orphan impl (see module system §6) |
| W301 | Missing type annotation on public function |
| W302 | Effect annotation on private function (unnecessary) |
| W401 | Unreachable match arm |
| W402 | Non-exhaustive match (promoted to error with `--strict`) |
| W501 | `discard` on affine value (potential resource leak) |
| W502 | Clone of non-affine value (unnecessary) |
| W601 | Refinement predicate always true (tautology) |
| W602 | Refinement predicate always false (dead code) |

Lint output uses the same diagnostic schema (§3.1). The `fix` field provides auto-fix edits where applicable.

---

## 11. Build and Compilation

### 11.1 `clank build`

```bash
clank build .                     # compile current package
clank build --target vm           # bytecode for Clank VM (default)
clank build --target wasm         # WebAssembly output
clank build --emit ast            # emit desugared AST as JSON
clank build --emit ir             # emit intermediate representation
clank build --emit bytecode       # emit bytecode as JSON (human-inspectable)
```

### 11.2 Build Output

```json
{
  "ok": true,
  "data": {
    "output": "build/my-app.clkb",
    "modules_compiled": 8,
    "bytecode_size": 4096,
    "type_check_cached": 5
  },
  "diagnostics": [],
  "timing": { "total_ms": 120, "phases": { "parse": 15, "check": 60, "compile": 40, "link": 5 } }
}
```

### 11.3 `--emit` Modes

The `--emit` flag lets agents inspect intermediate representations. This is critical for debugging and understanding compiler behavior:

- `ast`: Desugared AST as JSON. Every node includes source location.
- `ir`: Post-type-check intermediate representation with resolved types.
- `bytecode`: Bytecode as JSON array of `{ opcode, args, source_loc }` objects.

---

## 12. Project Initialization

### 12.1 `clank pkg init`

```bash
clank pkg init                    # interactive (for humans)
clank pkg init --name "my-app" --entry "main"  # non-interactive (for agents)
```

Creates:

```
my-app/
  clank.pkg
  src/
    main.clk
```

The generated `main.clk`:

```
mod main

use std.io (print)

main : () -> <io> () =
  print("hello")
```

---

## 13. Design Rationale

### Why JSON as default output?

Agents parse JSON natively. Human-readable output requires regex parsing or heuristic extraction — fragile and lossy. JSON-first means every tool is immediately composable with agent workflows. The `--format human` flag exists for the rare case where a human is reading terminal output directly.

### Why no formatter config?

Configuration is a token sink. Every style option is a decision an agent must make, a flag it must remember, and a divergence it must handle when reading unfamiliar code. One canonical style eliminates all of this. The style itself doesn't matter much — consistency does.

### Why minimal version selection?

MVS is deterministic without a lock file, simpler to reason about, and avoids the NP-hard resolution problem of SAT-based solvers. For agents, predictability is more valuable than "latest compatible" semantics.

### Why per-function checking?

Agents edit code one function at a time. Checking the entire module after each edit wastes cycles. Per-function checking gives tight feedback loops — change a function, verify it, move on. The signature stability property means this doesn't cascade.

### Why type-directed search in the package registry?

"Find me a function that takes a list and returns an option" is how agents think about APIs. Name-based search requires knowing the name first. Type-based search lets an agent discover functions by their shape — the same way Hoogle works for Haskell, but as a first-class registry feature.

### Why include SMT details in refinement errors?

When a refinement check fails, the agent needs to understand *why* — not just that it failed. The SMT query shows exactly what was asked, the result shows whether it was satisfiable/unsatisfiable/timeout, and the model (if sat) provides a counterexample. This turns "refinement error" from an opaque failure into actionable debugging information.
