package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/checker"
	"github.com/dalurness/clank/internal/compiler"
	"github.com/dalurness/clank/internal/lexer"
	"github.com/dalurness/clank/internal/loader"
	"github.com/dalurness/clank/internal/parser"
	"github.com/dalurness/clank/internal/pkg"
	"github.com/dalurness/clank/internal/pretty"
	"github.com/dalurness/clank/internal/token"
	"github.com/dalurness/clank/internal/vm"
)

// evalRequest carries everything `clank eval` needs. eval is the single
// inline-execution command; its inputs compose:
//
//	expr only            evaluate the expression (bare exprs are wrapped
//	                     in main; full programs run as-is)
//	--stdin              read the expression from stdin instead
//	--file f             no expression: evaluate the file itself
//	--file f + expr      evaluate the expression with the file's
//	                     definitions in scope (its main is replaced)
//	--type               print the inferred type instead of running
type evalRequest struct {
	expr     string
	file     string
	stdin    bool
	typeMode bool
	jsonOut  bool
	pretty   bool
}

// evalData is the data section of eval's --json envelope. Value is the
// result as native JSON when it has a clean JSON form (data values);
// Display is always the clank rendering. Type/Effects come from the
// checker; Type is null when there is no main to infer.
type evalData struct {
	Value   json.RawMessage `json:"value"`
	Display string          `json:"display"`
	Type    *string         `json:"type"`
	Effects []string        `json:"effects"`
}

type evalTiming struct {
	TotalMs int64 `json:"total_ms"`
}

// evalEnvelope is eval's --json output. ExitCode is set only when the code
// called proc.exit, in which case there is no Data.
type evalEnvelope struct {
	OK          bool              `json:"ok"`
	Data        *evalData         `json:"data,omitempty"`
	ExitCode    *int              `json:"exit_code,omitempty"`
	Error       *structuredError  `json:"error,omitempty"`
	Stdout      []string          `json:"stdout"`
	Diagnostics []structuredError `json:"diagnostics"`
	Timing      evalTiming        `json:"timing"`
}

// typeEnvelope is eval --type's --json output.
type typeEnvelope struct {
	OK          bool              `json:"ok"`
	Data        *typeData         `json:"data,omitempty"`
	Diagnostics []structuredError `json:"diagnostics"`
}

type typeData struct {
	Type    string   `json:"type"`
	Effects []string `json:"effects"`
}

func cmdEval(req evalRequest) int {
	start := time.Now()

	exprSrc := req.expr
	if req.stdin {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return reportError(req.jsonOut, structuredError{Stage: "io", Message: err.Error()})
		}
		exprSrc = string(stripBOM(b))
	}

	var baseDir string
	var scopeProgram *ast.Program // --file's parsed program when an expression is present
	evalName := ""                // file name attached to the eval source for error locations

	if req.file != "" {
		absPath, _ := filepath.Abs(req.file)
		baseDir = filepath.Dir(absPath)
		if strings.TrimSpace(exprSrc) == "" {
			// No expression: the file itself is the code to evaluate.
			b, err := os.ReadFile(req.file)
			if err != nil {
				return reportError(req.jsonOut, structuredError{Stage: "io", Message: err.Error()})
			}
			exprSrc = string(stripBOM(b))
			evalName = filepath.ToSlash(req.file)
		} else {
			p, se := parseSourceFile(req.file)
			if se != nil {
				return reportError(req.jsonOut, *se)
			}
			scopeProgram = p
		}
	} else {
		baseDir, _ = os.Getwd()
	}

	if strings.TrimSpace(exprSrc) == "" {
		return reportError(req.jsonOut, structuredError{
			Stage:   "io",
			Message: "eval requires an expression, --file <file>, or --stdin",
		})
	}

	source := wrapExprSource(exprSrc)
	bareExpr := source != exprSrc
	if req.pretty {
		source = pretty.Transform(source, pretty.Pretty).Source
	}

	// Errors in a bare expression should point into what the user typed, not
	// into the `main` wrapped around it.
	shift := 0
	if bareExpr {
		shift = len(exprWrapper)
	}
	tokens, lexErr := lexer.LexNamed(source, evalName)
	for i := range tokens {
		tokens[i].Loc = unwrapLoc(tokens[i].Loc, shift)
	}
	if lexErr != nil {
		lexErr.Location = unwrapLoc(lexErr.Location, shift)
		return reportError(req.jsonOut, structuredError{
			Stage:   "lex",
			Code:    lexErr.Code,
			Message: withFloorHint(lexErr.Message, req.file),
			File:    lexErr.Location.File,
			Line:    lexErr.Location.Line,
			Col:     lexErr.Location.Col,
		})
	}
	exprProgram, parseErr := parser.Parse(tokens)
	if parseErr != nil {
		return reportError(req.jsonOut, structuredError{
			Stage:   "parse",
			Code:    parseErr.Code,
			Message: withFloorHint(parseErr.Message, req.file),
			File:    parseErr.Location.File,
			Line:    parseErr.Location.Line,
			Col:     parseErr.Location.Col,
		})
	}

	merged := exprProgram
	if scopeProgram != nil {
		merged = mergeEvalPrograms(scopeProgram, exprProgram)
	}
	desugared := desugarProgram(merged)

	linked := loader.LinkWithPackages(desugared, baseDir, resolvePackageFiles(baseDir))
	if linked.Error != nil {
		return reportError(req.jsonOut, structuredError{
			Stage:   "link",
			Code:    pkg.ErrorCode(linked.Error),
			Message: withFloorHint(linked.Error.Error(), baseDir),
		})
	}

	if req.typeMode {
		return evalTypeMode(linked.Program, baseDir, bareExpr, req.jsonOut)
	}
	return evalRunMode(linked.Program, baseDir, bareExpr, req.jsonOut, start)
}

// unwrapLoc moves a location on the first line left by the width of the
// wrapper put in front of a bare expression.
func unwrapLoc(loc token.Loc, shift int) token.Loc {
	if loc.Line == 1 && loc.Col > shift {
		loc.Col -= shift
	}
	if loc.EndLine == 1 && loc.EndCol > shift {
		loc.EndCol -= shift
	}
	return loc
}

// parseSourceFile reads and parses a source file, reporting failures with
// their location.
func parseSourceFile(file string) (*ast.Program, *structuredError) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, &structuredError{Stage: "io", Message: err.Error()}
	}
	tokens, lexErr := lexer.LexNamed(string(stripBOM(b)), filepath.ToSlash(file))
	if lexErr != nil {
		return nil, &structuredError{
			Stage:   "lex",
			Code:    lexErr.Code,
			Message: withFloorHint(lexErr.Message, file),
			File:    lexErr.Location.File,
			Line:    lexErr.Location.Line,
			Col:     lexErr.Location.Col,
		}
	}
	program, parseErr := parser.Parse(tokens)
	if parseErr != nil {
		return nil, &structuredError{
			Stage:   "parse",
			Code:    parseErr.Code,
			Message: withFloorHint(parseErr.Message, file),
			File:    parseErr.Location.File,
			Line:    parseErr.Location.Line,
			Col:     parseErr.Location.Col,
		}
	}
	return program, nil
}

// mergeEvalPrograms brings the scope file's top-levels into the
// expression program. The scope file's own main is dropped — the
// expression's main is the entry point. Everything else (including
// non-pub definitions) is visible, the same as writing the expression
// inside that file.
func mergeEvalPrograms(scope, expr *ast.Program) *ast.Program {
	out := &ast.Program{}
	for _, tl := range scope.TopLevels {
		if d, ok := tl.(ast.TopDefinition); ok && d.Name == "main" {
			continue
		}
		out.TopLevels = append(out.TopLevels, tl)
	}
	out.TopLevels = append(out.TopLevels, expr.TopLevels...)
	return out
}

// checkEval type-checks an eval program and infers main's type and effects.
//
// A bare expression has no signature to declare effects or a return type in,
// so its effects are reported, never rejected. Everything that does have a
// signature — the definitions brought in by --file, or a full program
// including its main — is held to it, exactly as `clank check` would.
func checkEval(program *ast.Program, baseDir string, bareExpr bool) (*checker.InferredInfo, []checker.TypeError) {
	info, typeErrors := checker.InferDefinition(program, nil, makeEffectAliasResolver(baseDir), "main")
	if !bareExpr {
		typeErrors = checker.TypeCheckWithResolvers(program, nil, makeEffectAliasResolver(baseDir))
	}
	return info, typeErrors
}

// evalTypeMode asks the checker for main's inferred body type and
// performed effects without executing anything.
func evalTypeMode(program *ast.Program, baseDir string, bareExpr, jsonOut bool) int {
	info, typeErrors := checkEval(program, baseDir, bareExpr)
	if hard := typeErrorsToStructured(typeErrors, false); len(hard) > 0 {
		if jsonOut {
			emitJSON(typeEnvelope{OK: false, Diagnostics: hard})
		} else {
			for _, se := range hard {
				printStructuredError(se)
			}
		}
		return 1
	}
	if info == nil {
		return reportError(jsonOut, structuredError{
			Stage:   "type",
			Message: "--type: nothing to infer (no expression or main definition)",
		})
	}
	if jsonOut {
		emitJSON(typeEnvelope{
			OK:          true,
			Data:        &typeData{Type: info.Type, Effects: info.Effects},
			Diagnostics: []structuredError{},
		})
		return 0
	}
	if len(info.Effects) > 0 {
		fmt.Printf("<%s> %s\n", strings.Join(info.Effects, ", "), info.Type)
	} else {
		fmt.Println(info.Type)
	}
	return 0
}

// evalRunMode type-checks, then compiles and runs the linked program. Hard
// type errors stop it before anything executes. Text mode prints the
// program's output then the result value; JSON mode wraps everything in one
// envelope.
func evalRunMode(program *ast.Program, baseDir string, bareExpr, jsonOut bool, start time.Time) int {
	info, typeErrors := checkEval(program, baseDir, bareExpr)
	if hard := typeErrorsToStructured(typeErrors, false); len(hard) > 0 {
		if hint := floorHintForFile(baseDir); hint != "" {
			hard = append(hard, structuredError{Stage: "note", Message: hint})
		}
		if jsonOut {
			emitJSON(evalEnvelope{
				Stdout:      []string{},
				Diagnostics: hard,
				Timing:      evalTiming{TotalMs: time.Since(start).Milliseconds()},
			})
		} else {
			for _, se := range hard {
				printStructuredError(se)
			}
		}
		return 1
	}

	mod := compiler.CompileProgram(program)
	var result *vm.Value
	var stdout []string
	var err error
	if mod.Err != nil || mod.EntryWordID != nil {
		result, stdout, err = vm.Execute(mod)
	}
	var exit *vm.ExitError
	exited := errors.As(err, &exit)

	if !jsonOut {
		for _, line := range stdout {
			fmt.Println(line)
		}
		switch {
		case exited:
			return exit.Code
		case err != nil:
			return reportVMError(false, err)
		case result != nil:
			fmt.Println(vm.ValueToString(*result))
		case mod.EntryWordID == nil:
			fmt.Println("()")
		}
		return 0
	}

	env := evalEnvelope{
		OK:          true,
		Stdout:      []string{},
		Diagnostics: typeErrorsToStructured(typeErrors, true),
		Timing:      evalTiming{TotalMs: time.Since(start).Milliseconds()},
	}
	if env.Diagnostics == nil {
		env.Diagnostics = []structuredError{}
	}
	if stdout != nil {
		env.Stdout = stdout
	}
	if exited {
		env.OK = exit.Code == 0
		env.ExitCode = &exit.Code
		emitJSON(env)
		return exit.Code
	}
	if err != nil {
		se := vmErrorToStructured(err)
		env.OK = false
		env.Error = &se
		emitJSON(env)
		return 1
	}

	data := evalData{Display: "()", Effects: []string{}}
	if info != nil {
		t := info.Type
		data.Type = &t
		if len(info.Effects) > 0 {
			data.Effects = info.Effects
		}
	}
	if result != nil {
		data.Display = vm.ValueToString(*result)
		if raw, ok := vm.ValueToJSON(*result); ok {
			data.Value = json.RawMessage(raw)
		}
	}
	env.Data = &data
	emitJSON(env)
	return 0
}
