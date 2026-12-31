package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/checker"
	"github.com/dalurness/clank/internal/compiler"
	"github.com/dalurness/clank/internal/desugar"
	"github.com/dalurness/clank/internal/doc"
	"github.com/dalurness/clank/internal/formatter"
	"github.com/dalurness/clank/internal/lexer"
	"github.com/dalurness/clank/internal/linter"
	"github.com/dalurness/clank/internal/loader"
	"github.com/dalurness/clank/internal/parser"
	"github.com/dalurness/clank/internal/pkg"
	"github.com/dalurness/clank/internal/pretty"
	"github.com/dalurness/clank/internal/testrunner"
	"github.com/dalurness/clank/internal/vm"
)

// Version is set at build time via -ldflags.
var Version = "dev"

// structuredError is the JSON error output format.
type structuredError struct {
	Stage   string `json:"stage"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Col     int    `json:"col,omitempty"`
}

func main() {
	// Propagate the binary's build-time version into the pkg package so any
	// manifest or lockfile this process writes is stamped with the same
	// version the user sees in `clank version`.
	pkg.ClankVersion = Version
	os.Exit(run())
}

// helpTopics holds per-command help text keyed by space-joined command
// path. `clank pkg add --help` resolves to helpTopics["pkg add"]. Lookups
// fall back from the longest prefix match down to the empty string
// (top-level). Keep these next to the commands they document so flag
// changes are caught in review.
var helpTopics = map[string]string{
	"": `Clank — a small ML-ish language for agents.

Usage:
  clank [--json] <command> [flags] [args]

Core commands:
  run <file>              Run a program
  check <file>            Type-check without running
  eval <expr>             Evaluate an expression
  fmt <file>              Format source code
  lint <file>             Lint source code
  test [files...]         Run tests
  doc [target]            Search/show documentation
  pkg <subcommand>        Package management
  spec                    Print the language specification
  skill                   Print/install the agent skill for working with clank
  version                 Print the clank version
  update                  Update the clank binary to the latest release

Global flags:
  --json                  Structured output for agents/tools
  --pretty                Pretty-print (where supported)
  --help, -h              Show help for a command

See 'clank <command> --help' for per-command details.
`,

	"run": `clank run <file> [args...]

Run a Clank program. The file may import other modules via 'use'
(local or '&external') — they'll be resolved automatically. The
file's 'main' function, if present, is called as the entry point.

Everything after the file, flags included, is passed to the program
and is visible via cli.args() / cli.parse(). Clank's own flags go
before the file.

A program that started an HTTP server keeps running after 'main', until
srv.stop, proc.exit or Ctrl-C.

Flags:
  --json    Emit one JSON envelope when the program ends: {"ok",
            "stdout": [lines], "diagnostics": [errors]}, plus
            "exit_code" when the program called proc.exit
`,

	"check": `clank check <file>

Type-check a Clank program without running it. Reports type errors
with location info. Exits 0 on success, 1 on any hard error.

Flags:
  --json    Emit {"ok", "diagnostics": [...]} (same shape for lex,
            parse, link, and type errors)
`,

	"eval": `clank eval <expression>
clank eval --stdin
clank eval --file <file> [<expression>]
clank eval --type <expression>

Run inline Clank code and print the result. A bare expression is
wrapped in main automatically; a full program (top-level definitions)
runs as-is. This is the one inline-execution command — run and check
take files only.

The code is type-checked first; on a type error nothing runs and
the exit code is 1. A bare expression may perform any effect, since
it has no signature to declare one in. Definitions, whether from
--file or a full program, are held to their signatures.

--stdin reads the code from stdin, which sidesteps shell quoting
entirely (recommended for anything with quotes, e.g. under
PowerShell):

  echo 'str.up("hi")' | clank eval --stdin

--file (-f) brings a file's definitions into scope. With an
expression, the expression is evaluated as if written inside that
file (the file's own main is replaced); without one, the file itself
is evaluated:

  clank eval --file src/stats.clk 'mean([1,2,3])'
  clank eval --file snippet.clk

--type prints the checker's inferred type without running anything
(effects, when performed, prefix the type as '<eff> T'):

  clank eval --type 'fn(x: Int) => x + 1'    # (Int -> Int)
  clank eval --type --file src/stats.clk 'mean'

Flags:
  --json    Emit {"ok", "data": {"value", "display", "type",
            "effects"}, "stdout", "diagnostics", "timing"}; with
            --type just {"ok", "data": {"type", "effects"}}
`,

	"fmt": `clank fmt <file>

Canonical source formatting. Modifies the file in place. Use
--stdin to read from stdin instead. --check exits non-zero if the
file would be changed (useful in CI).

Only whitespace changes (and the order of names in an import list):
2-space indentation, one blank line between definitions, operator
and comma spacing, aligned match arms, one parameter per line in
signatures over 80 characters. Your line breaks, comments and
string literals stay as written.

Flags:
  --json    Emit {"ok", "changed", ...} instead of text
`,

	"lint": `clank lint <file>

Run all enabled lint rules on a single file. Rule codes start with
'W'. Use --rule <name> to enable/disable individual rules.

Flags:
  --json          JSON diagnostics
  --rule <name>   Enable a specific rule
`,

	"test": `clank test [files or dirs...] [--filter <substring>]

Run tests: every 'test "name" = expr' declaration and every
'test_*' function. A test fails when its body is false, when an
assertion fails, or when it stops with an error. A file that does
not parse, link or type-check also fails the run.

With no arguments, runs every .clk file under ./test/ plus any
other .clk file in the project that declares tests (hidden
directories and nested packages are skipped). With --filter, only
tests whose name contains the substring run.

  test "adds"  = assert-eq(add(1, 2), 3)   # actual, expected
  test "holds" = add(1, 2) == 3

Flags:
  --json    Emit {"ok", "summary", "tests", "diagnostics"}; a failed
            assert-eq has "expected" and "actual" in its "failure"
`,

	"doc": `clank doc [<target>]
clank doc search <query> [<target>]
clank doc show <name> [<target>]

List, search, or show documentation for a target.

Targets:
  (omitted)                    current project (containing clank.pkg)
  /cmd/main.clk                project-relative path (file or dir)
  ./libs                       cwd-relative path
  github.com/user/repo         remote repo (fetched after y/N prompt)
  user/repo                    same as above (bare slug)
  <lib>[@version]              installed dependency

Flags:
  --all       Include private (non-pub) declarations
  --yes       Skip the y/N prompt for remote fetches (required in --json mode)
  --json      Structured output

Examples:
  clank doc                                list current project
  clank doc ./examples/expense-tracker     list a subtree
  clank doc search fold                    search current project + builtins
  clank doc show map                       show one entry
  clank doc github.com/foo/bar             list a remote package
`,

	"pkg": `clank pkg <subcommand>

Subcommands:
  init [<name>]          Create a new clank.pkg in the current directory
  add <target>           Add a dependency (GitHub repository or local path)
  install                Download what clank.lock lists; bring it up to date
  update [<name>]        Move dependencies to their newest compatible release
  list                   List every package the project uses
  versions <repo>        List a repository's releases
  remove <name>          Remove a dependency

clank.pkg says what the project needs; clank.lock records the exact commit
and content hash of every package. Commit both. Only add, install, update
and remove change them. run, check, test and list use exactly what is
locked, downloading it if it isn't cached.

Environment:
  GITHUB_TOKEN       Read private repositories (sent to github.com only)
  CLANK_OFFLINE=1    Never download anything

See 'clank pkg <subcommand> --help' for details.
`,

	"pkg update": `clank pkg update [<name>]

Move the project's GitHub dependencies, or just <name>, to the newest
release with the same major version, and rewrite clank.pkg and clank.lock.
Dependencies without a version move to the newest release, or the newest
commit of the default branch if there are no releases. A dependency on a
branch ('rev') moves to that branch's newest commit.

Releases that need a newer Clank than this one are skipped and reported.
A new major version is reported but never applied. To accept it:

  clank pkg add user/repo@2.0.0

Flags:
  --json    Structured output
`,

	"pkg list": `clank pkg list

List every package the project uses, direct and transitive, with its
version, commit and source. Fails if clank.lock doesn't match clank.pkg.

Flags:
  --json    Structured output
`,

	"pkg versions": `clank pkg versions <user/repo | dependency name>

List a GitHub repository's releases (tags like v1.2.3), newest first, and
mark the one this project has locked.

Flags:
  --json    Structured output
`,

	"pkg init": `clank pkg init [<name>] [--entry <name>]

Create a new clank.pkg in the current directory. With no argument,
uses the directory's base name as the package name. --entry
<name> also creates src/<name>.clk with a stub main function.

The new manifest says which Clank it is for: clank = "<this version>".
Older versions refuse to use the package; newer ones never do. A
development build has no version and leaves the field out.
`,

	"pkg add": `clank pkg add <target> [--as <name>] [--dev] [--offline]

Add a dependency, download it and everything it needs, and print how to
import it and what it exports. Adding one that is already there changes
its version.

  clank pkg add user/repo                     newest release this Clank can use
  clank pkg add user/repo@1.2.0               1.2.0, or later 1.x if needed
  clank pkg add user/repo@main                a branch, tag or full commit
  clank pkg add https://github.com/user/repo  URL and SSH forms also work
  clank pkg add ./libs/util                   local path

If the package needs a newer Clank than clank.pkg states, the 'clank'
version there is raised to match. A repository without releases is
recorded at its default branch's newest commit. If anything fails,
clank.pkg and clank.lock are left unchanged.

Flags:
  --as <name>   Import it as <name>, when two packages share a name
  --dev         Add to [dev-deps]: only 'clank test' can use it
  --offline     Never use the network (for local paths)
  --json        Structured output
`,

	"pkg install": `clank pkg install [--locked] [--offline]

Download every package the project needs, including [dev-deps], and check
them against clank.lock. Run it after cloning a project, or after editing
clank.pkg by hand. Versions that are already locked don't move; clank.lock
changes only where clank.pkg asks for something else.

Flags:
  --locked    Fail instead of changing clank.lock (use this in CI)
  --offline   Use only packages that are already downloaded
  --json      Structured output
`,

	"pkg remove": `clank pkg remove <name> [--dev]

Remove a dependency by its import name, and drop packages that only it
needed from clank.lock. --dev looks only in [dev-deps].

Flags:
  --json    Structured output
`,

	"skill": `clank skill [show|install] [--user]

Print or install the agent skill for working with clank — a compact
SKILL.md covering the write/check/run/test loop, syntax essentials,
and package management. Uses the Agent Skills open standard
(agentskills.io), so any compliant harness picks it up: Claude Code,
Codex, Copilot, Cursor, Gemini CLI, and others.

  clank skill                  print to stdout
  clank skill install          write .agents/skills/clank/SKILL.md at
                               the project root
  clank skill install --user   install for all projects (~/.agents/)
`,

	"update": `clank update

Self-update: download the latest clank release for this platform
and replace the running binary in place. 'clank upgrade' is an
alias. Requires write access to the binary's directory (use sudo
or an elevated shell if it lives in a system path).
`,
}

func init() {
	// Command aliases share their primary command's help topic.
	helpTopics["upgrade"] = helpTopics["update"]
	helpTopics["docs"] = helpTopics["doc"]
}

// resolveHelpTopic walks positional args from longest prefix to shortest,
// returning the first matching help topic. Falls back to the top-level
// help text if nothing matches.
func resolveHelpTopic(positional []string) string {
	for i := len(positional); i > 0; i-- {
		key := strings.Join(positional[:i], " ")
		if topic, ok := helpTopics[key]; ok {
			return topic
		}
	}
	return helpTopics[""]
}

func usage() {
	fmt.Fprintf(os.Stderr, "Usage: clank [--json] [--pretty] [command] [flags] <file.clk>\n")
	fmt.Fprintf(os.Stderr, "       clank eval '<expr>'                  Evaluate inline code\n")
	fmt.Fprintf(os.Stderr, "       clank eval --stdin                   Evaluate code piped on stdin\n")
	fmt.Fprintf(os.Stderr, "       clank eval --file <f.clk> ['<expr>'] Evaluate a file, or an expr in its scope\n")
	fmt.Fprintf(os.Stderr, "       clank eval --type '<expr>'           Print the inferred type, don't run\n\n")
	fmt.Fprintf(os.Stderr, "Commands:\n")
	fmt.Fprintf(os.Stderr, "  run         Run a program file (default)\n")
	fmt.Fprintf(os.Stderr, "  check       Type-check a program file\n")
	fmt.Fprintf(os.Stderr, "  eval        Run inline code (expression or full program), print the result\n")
	fmt.Fprintf(os.Stderr, "  fmt         Format source code\n")
	fmt.Fprintf(os.Stderr, "  lint        Lint source code\n")
	fmt.Fprintf(os.Stderr, "  doc, docs   List/search/show docs for a target (project, /path, github URL, dep)\n")
	fmt.Fprintf(os.Stderr, "  test        Run tests\n")
	fmt.Fprintf(os.Stderr, "  pkg         Package management\n")
	fmt.Fprintf(os.Stderr, "  pretty      Expand terse identifiers to verbose form\n")
	fmt.Fprintf(os.Stderr, "  terse       Compress verbose identifiers to terse form\n")
	fmt.Fprintf(os.Stderr, "  spec        Print the language specification\n")
	fmt.Fprintf(os.Stderr, "  version     Print the Clank version\n")
	fmt.Fprintf(os.Stderr, "  update      Update to the latest version\n")
}

// getFlagValue returns the value following a flag in args, or "" if not found.
func getFlagValue(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// hasFlag returns true if a boolean flag is present in args.
func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

// isProgramFile reports whether the last of the positional arguments so far
// is the file that "clank run <file>" or "clank <file>" runs.
func isProgramFile(positional []string) bool {
	switch len(positional) {
	case 1:
		return strings.HasSuffix(positional[0], ".clk")
	case 2:
		return positional[0] == "run"
	}
	return false
}

func run() int {
	// Manual arg parsing to support: clank [--json] [cmd] [--vm] file.clk
	rawArgs := os.Args[1:]
	jsonOut := false
	checkMode := false
	stdinMode := false
	prettyMode := false
	typeMode := false
	helpRequested := false
	command := "run"
	var file string
	var evalFile string
	var ruleFlags []string

	var positional []string
	var programArgs []string // args after "--" or trailing run args, passed to cli.args
	for i := 0; i < len(rawArgs); i++ {
		if rawArgs[i] == "--" {
			// Everything after "--" belongs to the program under `run`,
			// not to clank.
			programArgs = append(programArgs, rawArgs[i+1:]...)
			break
		}
		switch rawArgs[i] {
		case "--json":
			jsonOut = true
		case "--check":
			checkMode = true
		case "--stdin":
			stdinMode = true
		case "--type":
			typeMode = true
		case "-f", "--file":
			if i+1 < len(rawArgs) {
				evalFile = rawArgs[i+1]
				i++
			} else {
				fmt.Fprintf(os.Stderr, "error: %s requires a file argument\n", rawArgs[i])
				return 1
			}
			continue
		case "--rule", "--filter", "--name", "--entry", "--path", "--version", "--github", "--as":
			if i+1 < len(rawArgs) {
				if rawArgs[i] == "--rule" {
					ruleFlags = append(ruleFlags, rawArgs[i+1])
				}
				i++ // skip the value
			}
		case "--pretty":
			prettyMode = true
		case "--dev", "--all", "--yes", "--locked", "--offline":
			// boolean flags for pkg/test/doc — just consume
		case "--help", "-h":
			// Don't dispatch to top-level usage here — let it fall
			// through so we can resolve a subcommand-specific help
			// topic from the collected positional args below.
			helpRequested = true
		default:
			if rawArgs[i] == "-c" {
				fmt.Fprintf(os.Stderr, "unknown flag: -c — inline code runs via 'clank eval '<code>'' (or 'clank eval --stdin')\n")
				return 1
			}
			if strings.HasPrefix(rawArgs[i], "-") {
				fmt.Fprintf(os.Stderr, "unknown flag: %s\n", rawArgs[i])
				return 1
			}
			positional = append(positional, rawArgs[i])
			if isProgramFile(positional) {
				// What follows is for the program, flags included. A "--"
				// before it is allowed and not passed on.
				rest := rawArgs[i+1:]
				if len(rest) > 0 && rest[0] == "--" {
					rest = rest[1:]
				}
				programArgs = append(programArgs, rest...)
				i = len(rawArgs)
			}
		}
	}

	// --help / -h resolution: look up the longest matching prefix of
	// positional args in helpTopics. `clank pkg add --help` matches
	// "pkg add", `clank pkg --help` matches "pkg", `clank --help`
	// falls through to the top-level topic.
	if helpRequested {
		fmt.Print(resolveHelpTopic(positional))
		return 0
	}

	if len(positional) == 0 && evalFile == "" {
		usage()
		return 1
	}

	// Determine which command we're running
	if len(positional) > 0 {
		switch positional[0] {
		// Commands that handle their own file loading
		case "doc", "docs":
			return cmdDoc(positional[1:], jsonOut, rawArgs)
		case "test":
			return cmdTest(positional[1:], jsonOut, rawArgs)
		case "pkg":
			return cmdPkg(positional[1:], jsonOut, rawArgs)
		case "spec":
			return cmdSpec()
		case "skill":
			return cmdSkill(positional[1:], jsonOut, rawArgs)
		case "version":
			if jsonOut {
				emitJSON(map[string]interface{}{"ok": true, "version": Version})
			} else {
				fmt.Println(Version)
			}
			return 0
		case "update", "upgrade":
			return cmdUpdate()

		case "eval":
			// eval: remaining positional args are the expression; --stdin
			// reads it from stdin instead; --file brings a file's
			// definitions into scope (or, with no expression, is the code
			// to evaluate).
			expr := strings.Join(positional[1:], " ")
			if expr == "" && evalFile == "" && !stdinMode {
				fmt.Fprintf(os.Stderr, "error: eval requires an expression, --file <file>, or --stdin\n")
				return 1
			}
			return cmdEval(evalRequest{
				expr:     expr,
				file:     evalFile,
				stdin:    stdinMode,
				typeMode: typeMode,
				jsonOut:  jsonOut,
				pretty:   prettyMode,
			})

		case "run", "check":
			command = positional[0]
			if len(positional) < 2 {
				fmt.Fprintf(os.Stderr, "error: %s requires a file argument (use 'clank eval' for inline code)\n", command)
				return 1
			}
			file = positional[1]
			// Positionals after the file are the program's args.
			programArgs = append(positional[2:], programArgs...)

		case "fmt", "lint", "pretty", "terse":
			command = positional[0]
			if (command == "fmt" || command == "pretty" || command == "terse") && stdinMode {
				// fmt/pretty/terse --stdin: no file arg needed
			} else if len(positional) < 2 {
				fmt.Fprintf(os.Stderr, "error: %s requires a file argument\n", command)
				return 1
			} else {
				file = positional[1]
			}

		default:
			// No command specified — default to "run" with file
			file = positional[0]
			if _, err := os.Stat(file); err != nil && !strings.HasSuffix(file, ".clk") {
				return reportError(jsonOut, structuredError{
					Stage:   "cli",
					Message: fmt.Sprintf("unknown command: %s — run 'clank --help' for the commands", file),
				})
			}
			programArgs = append(positional[1:], programArgs...)
		}
	} else if evalFile != "" {
		// clank --file <file> with no command — defaults to eval
		return cmdEval(evalRequest{
			file:     evalFile,
			stdin:    stdinMode,
			typeMode: typeMode,
			jsonOut:  jsonOut,
			pretty:   prettyMode,
		})
	}

	// --file/-f and --type only make sense with eval, which dispatched above
	if evalFile != "" {
		fmt.Fprintf(os.Stderr, "error: --file can only be used with eval\n")
		return 1
	}
	if typeMode {
		fmt.Fprintf(os.Stderr, "error: --type can only be used with eval\n")
		return 1
	}

	// Read source: stdin (--stdin) or file
	var source []byte
	var err error
	if stdinMode && file == "" {
		source, err = io.ReadAll(os.Stdin)
		source = stripBOM(source)
	} else {
		source, err = os.ReadFile(file)
	}
	if err != nil {
		return reportError(jsonOut, structuredError{
			Stage:   "io",
			Message: err.Error(),
		})
	}

	// Pretty/terse operate on raw source — dispatch before lex/parse
	if command == "pretty" || command == "terse" {
		return cmdPrettyTerse(string(source), command, file, jsonOut, stdinMode)
	}

	// --pretty: expand terse source to verbose form before processing
	if prettyMode {
		result := pretty.Transform(string(source), pretty.Pretty)
		source = []byte(result.Source)
	}

	// Set baseDir for module imports
	var baseDir string
	if file != "" {
		absPath, _ := filepath.Abs(file)
		baseDir = filepath.Dir(absPath)
	} else {
		baseDir, _ = os.Getwd()
	}

	// Before anything else: newer syntax would only give a confusing error.
	if se := clankTooOld(baseDir); se != nil {
		return reportError(jsonOut, *se)
	}

	// Lex
	tokens, lexErr := lexer.LexNamed(string(source), filepath.ToSlash(file))
	if lexErr != nil {
		return reportError(jsonOut, structuredError{
			Stage:   "lex",
			Code:    lexErr.Code,
			Message: lexErr.Message,
			File:    lexErr.Location.File,
			Line:    lexErr.Location.Line,
			Col:     lexErr.Location.Col,
		})
	}

	// Parse
	program, parseErr := parser.Parse(tokens)
	if parseErr != nil {
		return reportError(jsonOut, structuredError{
			Stage:   "parse",
			Code:    parseErr.Code,
			Message: parseErr.Message,
			File:    parseErr.Location.File,
			Line:    parseErr.Location.Line,
			Col:     parseErr.Location.Col,
		})
	}

	// Desugar
	desugared := desugarProgram(program)

	switch command {
	case "fmt":
		return cmdFmt(string(source), file, jsonOut, checkMode, stdinMode)
	case "lint":
		return cmdLint(program, file, jsonOut, ruleFlags)
	case "check":
		// Link imports first, same as run — checking only the entry file
		// would misreport imported modules and packages (unbound names,
		// unknown types). check and run must always agree.
		checkLinked := loader.LinkWithPackages(desugared, baseDir, resolvePackageFiles(baseDir))
		if checkLinked.Error != nil {
			return reportError(jsonOut, structuredError{
				Stage:   "link",
				Code:    pkg.ErrorCode(checkLinked.Error),
				Message: checkLinked.Error.Error(),
			})
		}
		return cmdCheck(checkLinked, baseDir, jsonOut)
	case "run":
		// Link imports first (resolves modules, expands type imports)
		linked := loader.LinkWithPackages(desugared, baseDir, resolvePackageFiles(baseDir))
		if linked.Error != nil {
			return reportError(jsonOut, structuredError{
				Stage:   "link",
				Code:    pkg.ErrorCode(linked.Error),
				Message: linked.Error.Error(),
			})
		}
		// Type-check the linked program
		typeErrors := checker.TypeCheckWithResolvers(linked.Program, nil, makeEffectAliasResolver(baseDir))
		hasErrors := false
		for _, te := range typeErrors {
			if !strings.HasPrefix(te.Code, "W") {
				hasErrors = true
				break
			}
		}
		if hasErrors {
			errs := withAgeNotes(typeErrorsToStructured(typeErrors, false), linked)
			if jsonOut {
				emitJSON(diagEnvelope{OK: false, Diagnostics: errs})
			} else {
				for _, se := range errs {
					printStructuredError(se)
				}
			}
			return 1
		}
		return cmdRun(linked.Program, programArgs, jsonOut)
	}
	return 0
}

// makeEffectAliasResolver builds a ModuleEffectAliasResolver that parses
// imported module files and extracts their pub effect alias declarations.
func makeEffectAliasResolver(baseDir string) checker.ModuleEffectAliasResolver {
	return func(modulePath []string) map[string]*checker.EffectAliasInfo {
		absPath, err := loader.ResolveLocalModule(modulePath, baseDir)
		if err != nil {
			return nil
		}

		source, err := os.ReadFile(absPath)
		if err != nil {
			return nil
		}

		tokens, lexErr := lexer.Lex(string(source))
		if lexErr != nil {
			return nil
		}

		program, parseErr := parser.Parse(tokens)
		if parseErr != nil {
			return nil
		}

		aliases := map[string]*checker.EffectAliasInfo{}
		for _, tl := range program.TopLevels {
			if ea, ok := tl.(ast.TopEffectAlias); ok && ea.Pub {
				aliases[ea.Name] = &checker.EffectAliasInfo{
					Params:  ea.Params,
					Effects: ea.Effects,
				}
			}
		}
		if len(aliases) == 0 {
			return nil
		}
		return aliases
	}
}

// desugarProgram applies desugaring to all definition bodies.
func desugarProgram(program *ast.Program) *ast.Program {
	out := &ast.Program{TopLevels: make([]ast.TopLevel, len(program.TopLevels))}
	for i, tl := range program.TopLevels {
		switch d := tl.(type) {
		case ast.TopDefinition:
			d.Body = desugar.Desugar(d.Body)
			out.TopLevels[i] = d
		case ast.TopTestDecl:
			d.Body = desugar.Desugar(d.Body)
			out.TopLevels[i] = d
		case ast.TopImplBlock:
			methods := make([]ast.ImplMethod, len(d.Methods))
			for j, m := range d.Methods {
				methods[j] = ast.ImplMethod{Name: m.Name, Body: desugar.Desugar(m.Body)}
			}
			d.Methods = methods
			out.TopLevels[i] = d
		default:
			out.TopLevels[i] = tl
		}
	}
	return out
}

// runEnvelope is run's --json output: program stdout wrapped in the
// uniform envelope so the command emits exactly one JSON document. ExitCode
// is set only when the program called proc.exit.
type runEnvelope struct {
	OK          bool              `json:"ok"`
	ExitCode    *int              `json:"exit_code,omitempty"`
	Stdout      []string          `json:"stdout"`
	Diagnostics []structuredError `json:"diagnostics,omitempty"`
}

// cmdRun compiles and executes via the bytecode VM.
func cmdRun(program *ast.Program, programArgs []string, jsonOut bool) int {
	mod := compiler.CompileProgram(program)
	if mod.Err == nil && mod.EntryWordID == nil {
		if jsonOut {
			emitJSON(runEnvelope{OK: true, Stdout: []string{}})
		}
		return 0 // no main function
	}
	var out io.Writer
	if !jsonOut {
		out = os.Stdout
	}
	_, stdout, err := vm.ExecuteArgs(mod, programArgs, out)
	if stdout == nil {
		stdout = []string{}
	}
	var exit *vm.ExitError
	exited := errors.As(err, &exit)
	if jsonOut {
		if exited {
			emitJSON(runEnvelope{OK: exit.Code == 0, ExitCode: &exit.Code, Stdout: stdout})
			return exit.Code
		}
		if err != nil {
			emitJSON(runEnvelope{OK: false, Stdout: stdout, Diagnostics: []structuredError{vmErrorToStructured(err)}})
			return 1
		}
		emitJSON(runEnvelope{OK: true, Stdout: stdout})
		return 0
	}
	if exited {
		return exit.Code
	}
	if err != nil {
		return reportVMError(jsonOut, err)
	}
	return 0
}

// cmdCheck runs the type checker and reports errors.
func cmdCheck(linked loader.LinkResult, baseDir string, jsonOut bool) int {
	typeErrors := checker.TypeCheckWithResolvers(linked.Program, nil, makeEffectAliasResolver(baseDir))
	if len(typeErrors) == 0 {
		if jsonOut {
			emitJSON(diagEnvelope{OK: true, Diagnostics: []structuredError{}})
		} else {
			fmt.Println("ok")
		}
		return 0
	}

	errs := withAgeNotes(typeErrorsToStructured(typeErrors, true), linked)
	if jsonOut {
		emitJSON(diagEnvelope{OK: false, Diagnostics: errs})
	} else {
		for _, te := range typeErrors {
			fmt.Fprintf(os.Stderr, "%s\n", te.Error())
		}
		for _, note := range errs[len(typeErrors):] {
			printStructuredError(note)
		}
	}
	return 1
}

// stripBOM removes a leading UTF-8 BOM. PowerShell prepends one when
// piping; eval may embed the source mid-line where the lexer's
// file-start BOM handling can't help.
func stripBOM(b []byte) []byte {
	return bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
}

// wrapExprSource wraps a bare expression in a main function for eval.
// If the source already contains a top-level definition (has ':' before '='),
// it is returned as-is.
// topLevelKeywords are keywords that can only appear at the start of a
// top-level declaration, never at the start of a bare expression.
var topLevelKeywords = map[string]bool{
	"type": true, "effect": true, "pub": true, "mod": true,
	"use": true, "interface": true, "impl": true, "test": true,
	"affine": true, "opaque": true, "alias": true,
}

// defLike reports whether a line looks like a top-level definition: a bare
// identifier immediately followed by ':' ("main : () -> <io> ()"). Checking
// only this shape keeps expressions containing colons — string literals
// ("a: b"), record literals ({a: 1}) — out of the definition path.
func defLike(line string) bool {
	i := 0
	for i < len(line) {
		c := line[i]
		if c == '_' || c == '-' || c == '.' ||
			(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') {
			i++
			continue
		}
		break
	}
	if i == 0 {
		return false
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i < len(line) && line[i] == ':'
}

// exprWrapper turns a bare expression into a program when put in front of it.
const exprWrapper = "main : () -> <> auto = "

func wrapExprSource(source string) string {
	trimmed := strings.TrimSpace(source)
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Check if line starts with a top-level keyword
		fields := strings.Fields(line)
		if len(fields) == 0 {
			break
		}
		firstWord := fields[0]
		if topLevelKeywords[firstWord] {
			return source
		}
		if defLike(line) {
			return source
		}
		break
	}
	// Wrap the expression as the body of main. cmdEval will print the result.
	return exprWrapper + trimmed
}

// clankTooOld returns an error when the project that dir belongs to needs a
// newer Clank than this one. A clank.pkg that can't be read is left to the
// commands that need it.
func clankTooOld(dir string) *structuredError {
	manifestPath := pkg.FindManifest(dir)
	if manifestPath == "" {
		return nil
	}
	m, err := pkg.LoadManifest(manifestPath)
	if err != nil {
		return nil
	}
	if err := pkg.CheckClank(m); err != nil {
		return &structuredError{Stage: "pkg", Code: pkg.ErrorCode(err), Message: err.Error()}
	}
	return nil
}

// withAgeNotes adds a note to errs for every package that has errors in its
// own code and was written for an earlier Clank.
func withAgeNotes(errs []structuredError, linked loader.LinkResult) []structuredError {
	noted := map[*pkg.ResolvedDep]bool{}
	out := errs
	for _, e := range errs {
		dep := linked.PackageOf(e.File)
		if dep == nil || noted[dep] || strings.HasPrefix(e.Code, "W") {
			continue
		}
		noted[dep] = true
		if note := dep.AgeNote(); note != "" {
			out = append(out, structuredError{Stage: "note", Message: note})
		}
	}
	return out
}

// diagEnvelope is the uniform --json error/diagnostic shape: every
// command that fails emits {"ok": false, "diagnostics": [...]} so agents
// parse one shape everywhere.
type diagEnvelope struct {
	OK          bool              `json:"ok"`
	Diagnostics []structuredError `json:"diagnostics"`
}

// emitJSON writes one indented JSON document to stdout — the single
// output of any command run with --json. HTML escaping is off so type
// strings like "(Int -> Int)" stay readable.
func emitJSON(v interface{}) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

// printStructuredError renders a diagnostic as the human-readable
// one-line form on stderr.
func printStructuredError(se structuredError) {
	var parts []string
	if se.Line > 0 && se.File != "" {
		parts = append(parts, fmt.Sprintf("%s:%d:%d", se.File, se.Line, se.Col))
	} else if se.Line > 0 {
		parts = append(parts, fmt.Sprintf("%d:%d", se.Line, se.Col))
	}
	parts = append(parts, se.Stage)
	if se.Code != "" {
		parts = append(parts, fmt.Sprintf("[%s]", se.Code))
	}
	parts = append(parts, se.Message)
	fmt.Fprintf(os.Stderr, "%s\n", strings.Join(parts, " "))
}

// typeErrorsToStructured converts checker diagnostics; warnings (W-codes)
// are dropped unless includeWarnings is set.
func typeErrorsToStructured(typeErrors []checker.TypeError, includeWarnings bool) []structuredError {
	var out []structuredError
	for _, te := range typeErrors {
		if !includeWarnings && strings.HasPrefix(te.Code, "W") {
			continue
		}
		out = append(out, structuredError{
			Stage:   "type",
			Code:    te.Code,
			Message: te.Message,
			File:    te.Location.File,
			Line:    te.Location.Line,
			Col:     te.Location.Col,
		})
	}
	return out
}

// reportError outputs a single structured error and returns exit code 1.
func reportError(jsonOut bool, se structuredError) int {
	if jsonOut {
		emitJSON(diagEnvelope{OK: false, Diagnostics: []structuredError{se}})
	} else {
		printStructuredError(se)
	}
	return 1
}

// vmErrorToStructured converts a VM error to the diagnostic shape.
func vmErrorToStructured(err error) structuredError {
	if trap, ok := err.(*vm.VMTrap); ok {
		msg := trap.Message
		if trap.Word != "" && trap.Word != "unknown" {
			msg = fmt.Sprintf("%s (in %s)", trap.Message, trap.Word)
		}
		return structuredError{
			Stage:   "vm",
			Code:    trap.Code,
			Message: msg,
			File:    trap.Loc.File,
			Line:    trap.Loc.Line,
			Col:     trap.Loc.Col,
		}
	}
	return structuredError{Stage: "vm", Message: err.Error()}
}

// reportVMError converts a VM error to structured output.
func reportVMError(jsonOut bool, err error) int {
	return reportError(jsonOut, vmErrorToStructured(err))
}

// fmtEnvelope is fmt's --json output. In --check mode ok mirrors the
// exit code (false when the file would change); otherwise ok is false
// only when formatting or writing failed.
type fmtEnvelope struct {
	OK      bool   `json:"ok"`
	Changed bool   `json:"changed"`
	File    string `json:"file,omitempty"`
	Source  string `json:"source,omitempty"`
	Error   string `json:"error,omitempty"`
}

// cmdFmt formats source code.
func cmdFmt(source string, file string, jsonOut bool, checkMode bool, stdinMode bool) int {
	formatted, err := formatter.Format(source)
	if err != nil {
		if jsonOut {
			emitJSON(fmtEnvelope{OK: false, File: file, Error: err.Error()})
		} else {
			fmt.Fprintf(os.Stderr, "error: %s: %v\n", file, err)
		}
		return 1
	}
	changed := formatted != source

	if checkMode {
		if jsonOut {
			emitJSON(fmtEnvelope{OK: !changed, Changed: changed, File: file})
		} else if changed && file != "" {
			fmt.Fprintf(os.Stderr, "%s: not formatted\n", file)
		}
		if changed {
			return 1
		}
		return 0
	}

	if stdinMode || file == "" {
		if jsonOut {
			emitJSON(fmtEnvelope{OK: true, Changed: changed, Source: formatted})
			return 0
		}
		fmt.Print(formatted)
		return 0
	}

	// Write back to file
	if changed {
		if err := os.WriteFile(file, []byte(formatted), 0644); err != nil {
			if jsonOut {
				emitJSON(fmtEnvelope{OK: false, Changed: changed, File: file, Error: fmt.Sprintf("writing %s: %v", file, err)})
			} else {
				fmt.Fprintf(os.Stderr, "error writing %s: %v\n", file, err)
			}
			return 1
		}
	}
	if jsonOut {
		emitJSON(fmtEnvelope{OK: true, Changed: changed, File: file})
	}
	return 0
}

// cmdLint runs the linter on a program.
func cmdLint(program *ast.Program, file string, jsonOut bool, ruleFlags []string) int {
	opts := linter.LintOptions{}

	// Parse rule flags
	for _, flag := range ruleFlags {
		if strings.HasPrefix(flag, "+") {
			if opts.EnabledRules == nil {
				opts.EnabledRules = make(map[string]bool)
			}
			opts.EnabledRules[flag[1:]] = true
		} else if strings.HasPrefix(flag, "-") {
			if opts.DisabledRules == nil {
				opts.DisabledRules = make(map[string]bool)
			}
			opts.DisabledRules[flag[1:]] = true
		}
	}

	diags := linter.Lint(program, opts)

	if jsonOut {
		type envelope struct {
			OK          bool                    `json:"ok"`
			Diagnostics []linter.LintDiagnostic `json:"diagnostics"`
		}
		env := envelope{
			OK:          len(diags) == 0,
			Diagnostics: diags,
		}
		if env.Diagnostics == nil {
			env.Diagnostics = []linter.LintDiagnostic{}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(env)
	} else {
		for _, d := range diags {
			fmt.Fprintf(os.Stderr, "%s %s [%s] %s\n", d.Location, "lint", d.Code, d.Message)
		}
	}

	return 0
}

// cmdPrettyTerse transforms source between terse and verbose forms.
func cmdPrettyTerse(source string, command string, file string, jsonOut bool, stdinMode bool) int {
	var direction pretty.Direction
	if command == "pretty" {
		direction = pretty.Pretty
	} else {
		direction = pretty.Terse
	}

	result := pretty.Transform(source, direction)

	if jsonOut {
		type envelope struct {
			OK              bool   `json:"ok"`
			Source          string `json:"source"`
			Transformations int    `json:"transformations"`
			Direction       string `json:"direction"`
		}
		emitJSON(envelope{
			OK:              true,
			Source:          result.Source,
			Transformations: result.Transformations,
			Direction:       result.Direction.String(),
		})
	} else if stdinMode || file == "" {
		fmt.Print(result.Source)
	} else {
		if result.Source != source {
			if err := os.WriteFile(file, []byte(result.Source), 0644); err != nil {
				fmt.Fprintf(os.Stderr, "error writing %s: %v\n", file, err)
				return 1
			}
		}
	}
	return 0
}

// parseFile reads, lexes, and parses a .clk file, returning the desugared program.
func parseFile(file string) (*ast.Program, error) {
	source, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}

	tokens, lexErr := lexer.LexNamed(string(source), filepath.ToSlash(file))
	if lexErr != nil {
		return nil, fmt.Errorf("lex error: %s", lexErr.Message)
	}

	program, parseErr := parser.Parse(tokens)
	if parseErr != nil {
		return nil, fmt.Errorf("parse error: %s", parseErr.Message)
	}

	return desugarProgram(program), nil
}

// collectClkFiles collects .clk files from a list of file/directory targets.
func collectClkFiles(targets []string) ([]string, error) {
	var files []string
	for _, t := range targets {
		info, err := os.Stat(t)
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			found, err := testrunner.DiscoverTestFiles(t)
			if err != nil {
				return nil, err
			}
			files = append(files, found...)
		} else {
			files = append(files, t)
		}
	}
	return files, nil
}

// ── Doc subcommand ──

// cmdDoc implements the target-based doc UX:
//
//	clank doc                          list current project (public only)
//	clank doc <target>                 list target
//	clank doc search <query> [target]  search within target
//	clank doc show <name> [target]     show a single entry
//
// Targets: empty = current project; "/path" = project-relative path;
// "github.com/user/repo" or "user/repo" = remote fetch (prompts y/N);
// "<name>[@version]" = manifest dep, falling back to ~/.clank/cache/.
//
// Flags: --all (include private), --yes (skip fetch prompt), --json.
func cmdDoc(args []string, jsonOut bool, rawArgs []string) int {
	includeAll := hasFlag(rawArgs, "--all")
	yes := hasFlag(rawArgs, "--yes")

	// Drop flags from positional args — ParseArgs already consumed them
	// from rawArgs, but they'll still appear in args as raw tokens.
	var positional []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		positional = append(positional, a)
	}

	mode := "list"
	var query, target string

	if len(positional) > 0 {
		switch positional[0] {
		case "search":
			if len(positional) < 2 {
				fmt.Fprintf(os.Stderr, "usage: clank doc search <query> [<target>]\n")
				return 1
			}
			mode = "search"
			query = positional[1]
			if len(positional) >= 3 {
				target = positional[2]
			}
		case "show":
			if len(positional) < 2 {
				fmt.Fprintf(os.Stderr, "usage: clank doc show <name> [<target>]\n")
				return 1
			}
			mode = "show"
			query = positional[1]
			if len(positional) >= 3 {
				target = positional[2]
			}
		default:
			target = positional[0]
		}
	}

	baseDir, err := os.Getwd()
	if err != nil {
		baseDir = "."
	}

	fetcher := makeDocFetcher(yes, jsonOut)

	resolved, err := doc.ResolveTarget(target, baseDir, fetcher)
	if err != nil {
		// Not a library: `clank doc dt` and `clank doc sleep` mean the builtins.
		builtins := doc.GetBuiltinEntries()
		if mode == "list" && doc.FindEntry(builtins, target) != nil {
			return docShow(target, builtins, jsonOut)
		}
		if module := doc.ModuleEntries(builtins, target); mode == "list" && len(module) > 0 {
			return printDocList(module, doc.ResolveResult{Label: target, Kind: "builtin"}, jsonOut)
		}
		return docError(jsonOut, err)
	}

	// Builtins are always included so agents can discover stdlib from any
	// invocation — they're filtered out of the "public only" test because
	// their Pub field is nil.
	entries := append([]doc.DocEntry{}, doc.GetBuiltinEntries()...)
	for _, f := range resolved.Files {
		program, err := parseFile(f)
		if err != nil {
			continue
		}
		entries = append(entries, doc.ExtractProgramEntries(*program, f)...)
	}

	if !includeAll {
		entries = filterPublicEntries(entries)
	}

	switch mode {
	case "list":
		return docList(entries, resolved, jsonOut)
	case "search":
		return docSearch(query, entries, resolved, jsonOut)
	case "show":
		return docShow(query, entries, jsonOut)
	}
	return 0
}

// makeDocFetcher returns a doc.Fetcher that prompts the user y/N before
// downloading. In --json mode there's no TTY to prompt on, so fetches are
// refused unless --yes was passed. The goal is that agents cannot silently
// pull code off the network.
func makeDocFetcher(yes, jsonOut bool) doc.Fetcher {
	return func(slug, version string) (string, error) {
		if !yes {
			if jsonOut {
				return "", fmt.Errorf("fetching %s requires --yes in --json mode", slug)
			}
			label := "github.com/" + slug
			if version != "" && version != "latest" {
				label += "@" + version
			}
			fmt.Fprintf(os.Stderr, "About to download %s. Continue? [y/N] ", label)
			var reply string
			fmt.Fscanln(os.Stdin, &reply)
			reply = strings.ToLower(strings.TrimSpace(reply))
			if reply != "y" && reply != "yes" {
				return "", fmt.Errorf("fetch cancelled")
			}
		}
		return pkg.FetchGitHub(slug, version)
	}
}

func filterPublicEntries(entries []doc.DocEntry) []doc.DocEntry {
	out := entries[:0]
	for _, e := range entries {
		if e.Pub == nil || *e.Pub {
			out = append(out, e)
		}
	}
	return out
}

func docList(entries []doc.DocEntry, resolved doc.ResolveResult, jsonOut bool) int {
	// Exclude builtins from the "list" view — users asking "what's in this
	// library" don't want the entire stdlib mixed in. Search and show still
	// see builtins.
	var listed []doc.DocEntry
	for _, e := range entries {
		if e.Kind == "builtin" {
			continue
		}
		listed = append(listed, e)
	}
	return printDocList(listed, resolved, jsonOut)
}

func printDocList(listed []doc.DocEntry, resolved doc.ResolveResult, jsonOut bool) int {
	if jsonOut {
		data := make([]map[string]interface{}, len(listed))
		for i, e := range listed {
			data[i] = doc.EntryToMap(e)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(map[string]interface{}{
			"ok": true,
			"data": map[string]interface{}{
				"target":  resolved.Label,
				"kind":    resolved.Kind,
				"count":   len(listed),
				"entries": data,
			},
		})
		return 0
	}

	if len(listed) == 0 {
		fmt.Printf("No public entries in %s\nFor the standard library: clank doc search <text>, clank doc show <name>, clank doc <module> (such as dt)\n", resolved.Label)
		return 0
	}
	fmt.Printf("%s (%d entries)\n", resolved.Label, len(listed))
	for _, entry := range listed {
		fmt.Println(doc.FormatEntryShort(entry))
	}
	return 0
}

func docSearch(query string, entries []doc.DocEntry, resolved doc.ResolveResult, jsonOut bool) int {
	results := doc.SearchEntries(entries, query)
	if jsonOut {
		data := make([]map[string]interface{}, len(results))
		for i, e := range results {
			data[i] = doc.EntryToMap(e)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(map[string]interface{}{
			"ok": true,
			"data": map[string]interface{}{
				"query":   query,
				"target":  resolved.Label,
				"count":   len(results),
				"entries": data,
			},
		})
		return 0
	}
	if len(results) == 0 {
		fmt.Printf("No results for %q\n", query)
		return 0
	}
	for _, entry := range results {
		fmt.Println(doc.FormatEntryShort(entry))
	}
	return 0
}

func docShow(name string, entries []doc.DocEntry, jsonOut bool) int {
	entry := doc.FindEntry(entries, name)
	if entry == nil {
		msg := checker.RemovedNameHint(name)
		if msg == "" {
			msg = fmt.Sprintf("no entry found for '%s'", name)
		}
		if jsonOut {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			enc.Encode(map[string]interface{}{
				"ok":    false,
				"error": msg,
			})
		} else {
			fmt.Fprintln(os.Stderr, msg)
		}
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(map[string]interface{}{"ok": true, "data": doc.EntryToMap(*entry)})
	} else {
		fmt.Println(doc.FormatEntryDetailed(*entry))
	}
	return 0
}

func docError(jsonOut bool, err error) int {
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(map[string]interface{}{"ok": false, "error": err.Error()})
	} else {
		fmt.Fprintf(os.Stderr, "error: %s\n", err)
	}
	return 1
}

// ── Test subcommand ──

// testEnvelope is test's --json output. Diagnostics holds errors that kept a
// whole file from running: they fail the run just as a failing test does.
type testEnvelope struct {
	OK          bool                    `json:"ok"`
	Summary     testrunner.Summary      `json:"summary"`
	Tests       []testrunner.TestResult `json:"tests"`
	Diagnostics []structuredError       `json:"diagnostics"`
	Error       string                  `json:"error,omitempty"`
}

// cmdTest implements: clank test [files...] [--filter <str>] [--json]
func cmdTest(args []string, jsonOut bool, rawArgs []string) int {
	filterFlag := getFlagValue(rawArgs, "--filter")

	fail := func(msg string) int {
		if jsonOut {
			emitJSON(testEnvelope{Tests: []testrunner.TestResult{}, Diagnostics: []structuredError{}, Error: msg})
		} else {
			fmt.Fprintf(os.Stderr, "error: %s\n", msg)
		}
		return 1
	}

	var files []string
	var err error
	if len(args) == 0 {
		files, err = testrunner.DiscoverProjectTestFiles(".")
	} else {
		files, err = collectClkFiles(args)
	}
	if err != nil {
		return fail(err.Error())
	}
	if len(files) == 0 {
		if len(args) == 0 {
			return fail("no test files found (looked in test/ and for tests in the project's other .clk files)")
		}
		return fail("no test files found")
	}

	results := []testrunner.TestResult{}
	diagnostics := []structuredError{}
	refused := map[string]bool{} // projects that need a newer Clank, each reported once
	for _, file := range files {
		absFile, _ := filepath.Abs(file)
		if se := clankTooOld(filepath.Dir(absFile)); se != nil {
			project := pkg.FindManifest(filepath.Dir(absFile))
			if !refused[project] {
				diagnostics = append(diagnostics, *se)
			}
			refused[project] = true
			continue
		}
		fileResults, fileDiags := runTestFile(file, filterFlag)
		results = append(results, fileResults...)
		diagnostics = append(diagnostics, fileDiags...)
	}

	summary := testrunner.Summarize(results)
	ok := summary.Failed == 0 && len(diagnostics) == 0 && summary.Total > 0

	if jsonOut {
		env := testEnvelope{OK: ok, Summary: summary, Tests: results, Diagnostics: diagnostics}
		if summary.Total == 0 && len(diagnostics) == 0 {
			env.Error = "no tests matched"
		}
		emitJSON(env)
	} else {
		for _, t := range results {
			if t.Status == "pass" {
				fmt.Printf("  ok - %s > %s\n", t.Module, t.Name)
				continue
			}
			fmt.Printf("  FAIL - %s > %s\n", t.Module, t.Name)
			if t.Failure != nil {
				fmt.Printf("    %s\n", t.Failure.Message)
			}
		}
		for _, d := range diagnostics {
			printStructuredError(d)
		}
		fmt.Printf("\n%d tests: %d passed, %d failed\n", summary.Total, summary.Passed, summary.Failed)
		if len(diagnostics) > 0 {
			fmt.Printf("some test files did not compile; their tests did not run\n")
		}
	}

	if ok {
		return 0
	}
	return 1
}

// runTestFile runs the tests in one file. Diagnostics are returned when the
// file itself does not parse, link or type-check, in which case none of its
// tests run. A type error inside one test body fails only that test.
func runTestFile(file, filter string) ([]testrunner.TestResult, []structuredError) {
	parsed, se := parseSourceFile(file)
	if se != nil {
		if se.File == "" {
			se.File = filepath.ToSlash(file)
		}
		return nil, []structuredError{*se}
	}
	program := desugarProgram(parsed)

	moduleName := testrunner.ExtractModule(*program)
	if moduleName == "" {
		moduleName = file
	}
	tests := testrunner.FilterTests(testrunner.DiscoverTests(*program, moduleName), filter)
	if len(tests) == 0 {
		return nil, nil
	}

	absFile, _ := filepath.Abs(file)
	fileDir := filepath.Dir(absFile)
	linked := loader.LinkWithPackages(program, fileDir, resolveTestPackages(fileDir))
	if linked.Error != nil {
		return nil, []structuredError{{
			Stage:   "link",
			Code:    pkg.ErrorCode(linked.Error),
			Message: linked.Error.Error(),
			File:    filepath.ToSlash(file),
		}}
	}

	// Linking binds references to imported functions, so run the linked test
	// bodies, not the ones parsed above.
	tests = testrunner.FilterTests(testrunner.DiscoverTests(*linked.Program, moduleName), filter)

	resolver := makeEffectAliasResolver(fileDir)
	typeErrors := checker.TypeCheckWithResolvers(linked.Program, nil, resolver)
	if hard := typeErrorsToStructured(typeErrors, false); len(hard) > 0 {
		return nil, withAgeNotes(hard, linked)
	}

	// Each test runs as the main of a program holding every other
	// declaration. Its body is checked there too: like a bare eval
	// expression it has no signature, so any effect is allowed.
	evalFn := func(expr ast.Expr) error {
		var tops []ast.TopLevel
		for _, tl := range linked.Program.TopLevels {
			switch d := tl.(type) {
			case ast.TopTestDecl:
				continue
			case ast.TopDefinition:
				if d.Name == "main" {
					continue
				}
			}
			tops = append(tops, tl)
		}
		tops = append(tops, ast.TopDefinition{
			Name: "main",
			Sig:  ast.TypeSig{ReturnType: ast.TypeName{Name: "auto"}},
			Body: expr,
		})
		testProgram := &ast.Program{TopLevels: tops}

		_, bodyErrors := checker.InferDefinition(testProgram, nil, resolver, "main")
		for _, te := range bodyErrors {
			if !strings.HasPrefix(te.Code, "W") {
				return &te
			}
		}

		result, _, err := vm.Execute(compiler.CompileProgram(testProgram))
		if err != nil {
			return testFailure(err)
		}
		if result != nil && result.Tag == vm.TagBOOL && !result.BoolVal {
			return errors.New("test body is false")
		}
		return nil
	}
	return testrunner.RunTests(tests, evalFn).Tests, nil
}

// testFailure turns a VM error into a test failure, keeping both sides of a
// failed assert-eq.
func testFailure(err error) error {
	var trap *vm.VMTrap
	if errors.As(err, &trap) {
		f := &testrunner.Failure{Message: trap.Error(), Expected: trap.Expected, Actual: trap.Actual}
		if trap.Loc.Line > 0 {
			if trap.Word == "main" { // the synthetic main around the test body
				f.Message = fmt.Sprintf("%s: %s (at %s)", trap.Code, trap.Message, trap.Loc)
			}
			f.Location = &testrunner.Location{File: trap.Loc.File, Line: trap.Loc.Line, Col: trap.Loc.Col}
		}
		return f
	}
	var exit *vm.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("test called proc.exit(%d)", exit.Code)
	}
	return err
}
