// Package testrunner implements the clank test subcommand: discovery of test
// declarations (test "name" = expr) and test_* functions, execution, filtering,
// and structured result reporting.
package testrunner

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/dalurness/clank/internal/ast"
)

// TestResult is the result of running a single test.
type TestResult struct {
	Name       string   `json:"name"`
	Module     string   `json:"module"`
	Status     string   `json:"status"` // "pass" or "fail"
	DurationMs float64  `json:"duration_ms"`
	Failure    *Failure `json:"failure,omitempty"`
}

// Failure describes why a test failed.
type Failure struct {
	Message  string    `json:"message"`
	Location *Location `json:"location,omitempty"`
	Expected string    `json:"expected,omitempty"` // assert-eq only
	Actual   string    `json:"actual,omitempty"`   // assert-eq only
}

func (f *Failure) Error() string { return f.Message }

// Location is the source position a failure came from.
type Location struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
}

// Summary contains aggregate test counts.
type Summary struct {
	Total  int `json:"total"`
	Passed int `json:"passed"`
	Failed int `json:"failed"`
}

// RunResult is the full result of a test run.
type RunResult struct {
	Ok      bool         `json:"ok"`
	Summary Summary      `json:"summary"`
	Tests   []TestResult `json:"tests"`
	TotalMs float64      `json:"total_ms"`
}

// TestCase is a discovered test to run.
type TestCase struct {
	Name   string
	Module string
	Body   ast.Expr
}

// ── Discovery ──

// DiscoverTests extracts test cases from a parsed program.
// It finds both `test "name" = expr` declarations and `test_* : () -> ...` functions.
func DiscoverTests(program ast.Program, module string) []TestCase {
	var tests []TestCase
	for _, tl := range program.TopLevels {
		switch tl := tl.(type) {
		case ast.TopTestDecl:
			tests = append(tests, TestCase{
				Name:   tl.Name,
				Module: module,
				Body:   tl.Body,
			})
		case ast.TopDefinition:
			if strings.HasPrefix(tl.Name, "test_") {
				tests = append(tests, TestCase{
					Name:   tl.Name,
					Module: module,
					Body:   tl.Body,
				})
			}
		}
	}
	return tests
}

// FilterTests returns only tests whose names contain the filter string.
func FilterTests(tests []TestCase, filter string) []TestCase {
	if filter == "" {
		return tests
	}
	var filtered []TestCase
	for _, tc := range tests {
		if strings.Contains(tc.Name, filter) {
			filtered = append(filtered, tc)
		}
	}
	return filtered
}

// ── File discovery ──

// testDeclRe matches a line that declares a test, so that files outside test/
// can be recognised without parsing the whole project.
var testDeclRe = regexp.MustCompile(`(?m)^(test\s+"|(pub\s+)?test_[A-Za-z0-9_-]*\s*:)`)

// DiscoverProjectTestFiles finds the files `clank test` runs by default:
// every .clk file under root/test, plus any other .clk file below root that
// declares tests. Hidden directories and nested packages (directories with
// their own clank.pkg) are skipped.
func DiscoverProjectTestFiles(root string) ([]string, error) {
	testDir := filepath.Join(root, "test")
	var files []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "clank.pkg")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".clk") {
			return nil
		}
		if !strings.HasPrefix(path, testDir+string(filepath.Separator)) {
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !testDeclRe.Match(source) {
				return nil
			}
		}
		files = append(files, path)
		return nil
	})
	return files, err
}

// DiscoverTestFiles finds .clk files in a directory, recursively.
func DiscoverTestFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Don't descend into hidden directories (.git, .agents, ...).
			if name := d.Name(); strings.HasPrefix(name, ".") && path != dir {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".clk") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// IsDirectory returns true if the given path is a directory.
func IsDirectory(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.IsDir()
}

// ── Execution ──

// EvalFunc is a function that evaluates an expression and returns an error
// (nil on success). An error that is a *Failure is reported as it stands. The
// test runner does not depend on any specific evaluator.
type EvalFunc func(expr ast.Expr) error

// RunTests executes a set of test cases using the provided evaluator.
func RunTests(tests []TestCase, eval EvalFunc) RunResult {
	start := time.Now()
	var results []TestResult
	passed, failed := 0, 0

	for _, tc := range tests {
		tStart := time.Now()
		err := eval(tc.Body)
		dur := time.Since(tStart).Seconds() * 1000

		if err != nil {
			failed++
			failure := &Failure{Message: err.Error()}
			var f *Failure
			if errors.As(err, &f) {
				failure = f
			}
			results = append(results, TestResult{
				Name:       tc.Name,
				Module:     tc.Module,
				Status:     "fail",
				DurationMs: dur,
				Failure:    failure,
			})
		} else {
			passed++
			results = append(results, TestResult{
				Name:       tc.Name,
				Module:     tc.Module,
				Status:     "pass",
				DurationMs: dur,
			})
		}
	}

	totalMs := time.Since(start).Seconds() * 1000
	ok := failed == 0 && len(tests) > 0

	return RunResult{
		Ok: ok,
		Summary: Summary{
			Total:  len(tests),
			Passed: passed,
			Failed: failed,
		},
		Tests:   results,
		TotalMs: totalMs,
	}
}

// Summarize counts results by status.
func Summarize(results []TestResult) Summary {
	s := Summary{Total: len(results)}
	for _, r := range results {
		if r.Status == "pass" {
			s.Passed++
		} else {
			s.Failed++
		}
	}
	return s
}

// ExtractModule extracts the module name from the program's mod declaration.
func ExtractModule(program ast.Program) string {
	for _, tl := range program.TopLevels {
		if mod, ok := tl.(ast.TopModDecl); ok {
			return strings.Join(mod.Path, ".")
		}
	}
	return ""
}
