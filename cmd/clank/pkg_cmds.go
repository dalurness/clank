package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/dalurness/clank/internal/ast"
	"github.com/dalurness/clank/internal/doc"
	"github.com/dalurness/clank/internal/lexer"
	"github.com/dalurness/clank/internal/linter"
	"github.com/dalurness/clank/internal/loader"
	"github.com/dalurness/clank/internal/parser"
	"github.com/dalurness/clank/internal/pkg"
)

// resolvePackageFiles returns the external packages available to a program
// in baseDir: the [deps] of the nearest clank.pkg, as locked in clank.lock.
// Nothing is resolved until the program turns out to import one.
func resolvePackageFiles(baseDir string) loader.PackageSource {
	return packageSource(baseDir, false)
}

// resolveTestPackages is resolvePackageFiles for test files, which can also
// use [dev-deps].
func resolveTestPackages(baseDir string) loader.PackageSource {
	return packageSource(baseDir, true)
}

func packageSource(baseDir string, includeDev bool) loader.PackageSource {
	manifestPath := pkg.FindManifest(baseDir)
	if manifestPath == "" {
		return nil
	}
	return func() (*pkg.PackageResolution, error) {
		return pkg.ResolvePackages(manifestPath, includeDev)
	}
}

func cmdPkg(args []string, jsonOut bool, rawArgs []string) int {
	if len(args) == 0 {
		fmt.Print(helpTopics["pkg"])
		return 1
	}
	target := ""
	if len(args) > 1 {
		target = args[1]
	}
	if len(args) > 2 {
		return pkgError(jsonOut, fmt.Errorf("unexpected argument %q\nsee `clank pkg %s --help`", args[2], args[0]))
	}

	if hasFlag(rawArgs, "--offline") {
		os.Setenv("CLANK_OFFLINE", "1")
	}
	switch args[0] {
	case "init":
		return cmdPkgInit(target, jsonOut, rawArgs)
	case "add":
		return cmdPkgAdd(target, jsonOut, rawArgs)
	case "remove":
		return cmdPkgRemove(target, jsonOut, rawArgs)
	case "install":
		return cmdPkgInstall(target, jsonOut, rawArgs)
	case "update":
		return cmdPkgUpdate(target, jsonOut)
	case "list":
		return cmdPkgList(jsonOut)
	case "versions":
		return cmdPkgVersions(target, jsonOut)
	}
	return pkgError(jsonOut, fmt.Errorf("unknown pkg subcommand: %s\nsee `clank pkg --help`", args[0]))
}

// pkgError reports a failed pkg command and returns its exit code. JSON
// output keeps the message under "error", with the code beside it.
func pkgError(jsonOut bool, err error) int {
	code := pkg.ErrorCode(err)
	if jsonOut {
		out := map[string]interface{}{"ok": false, "error": err.Error()}
		if code != "" {
			out["code"] = code
		}
		emitJSON(out)
		return 1
	}
	if code != "" {
		code = " " + code
	}
	fmt.Fprintf(os.Stderr, "Error%s: %s\n", code, err)
	return 1
}

func cmdPkgInit(name string, jsonOut bool, rawArgs []string) int {
	result := pkg.PkgInit(pkg.PkgInitOptions{
		Name:  name,
		Entry: getFlagValue(rawArgs, "--entry"),
		Dir:   ".",
	})
	if !result.Ok {
		return pkgError(jsonOut, fmt.Errorf("%s", result.Error))
	}
	if jsonOut {
		emitJSON(map[string]interface{}{
			"ok": true, "package": result.Package, "created_files": result.CreatedFiles,
		})
		return 0
	}
	fmt.Printf("Initialized package '%s'\n", result.Package)
	for _, f := range result.CreatedFiles {
		fmt.Printf("  created %s\n", f)
	}
	return 0
}

// changesJSON lists lock file changes for --json output.
func changesJSON(changes []pkg.PkgChange) []map[string]interface{} {
	out := make([]map[string]interface{}, len(changes))
	for i, c := range changes {
		out[i] = map[string]interface{}{"name": c.Name, "source": c.ID, "old": c.Old, "new": c.New}
	}
	return out
}

func printChanges(changes []pkg.PkgChange) {
	for _, c := range changes {
		switch {
		case c.Old == "":
			fmt.Printf("  locked   %s %s  %s\n", c.Name, c.New, c.ID)
		case c.New == "":
			fmt.Printf("  dropped  %s %s  %s\n", c.Name, c.Old, c.ID)
		default:
			fmt.Printf("  moved    %s %s -> %s  %s\n", c.Name, c.Old, c.New, c.ID)
		}
	}
}

// clankChangeJSON describes a change to the project's `clank` field.
func clankChangeJSON(c *pkg.ClankChange) map[string]interface{} {
	return map[string]interface{}{"version": c.Version, "reason": c.Why}
}

func printClankChange(c *pkg.ClankChange) {
	if c != nil {
		fmt.Printf("  set clank = \"%s\" in clank.pkg: %s\n", c.Version, c.Why)
	}
}

func skippedJSON(s pkg.SkippedRelease) map[string]interface{} {
	return map[string]interface{}{"name": s.Name, "version": s.Version, "needs_clank": s.Clank}
}

func printSkipped(s pkg.SkippedRelease) {
	fmt.Printf("%s has a newer release, %s, but it needs Clank %s. To use it, run `clank update` first.\n", s.Name, s.Version, s.Clank)
}

// packageExports reads a package's public functions, types and effects.
func packageExports(dep pkg.ResolvedDep) []doc.DocEntry {
	var entries []doc.DocEntry
	for _, file := range dep.Files {
		source, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		tokens, lexErr := lexer.Lex(string(source))
		if lexErr != nil {
			continue
		}
		var program *ast.Program
		program, parseErr := parser.Parse(tokens)
		if parseErr != nil {
			continue
		}
		entries = append(entries, doc.ExtractProgramEntries(*program, file)...)
	}
	return filterPublicEntries(entries)
}

func displayVersion(p pkg.ResolvedDep) string {
	if p.Commit == "" {
		return p.Version
	}
	label := p.Version
	if p.Rev != "" && p.Rev != p.Commit {
		label += " " + p.Rev
	}
	return fmt.Sprintf("%s (%.7s)", label, p.Commit)
}

// cmdPkgAdd implements: clank pkg add <target> [--as <name>] [--dev]
func cmdPkgAdd(target string, jsonOut bool, rawArgs []string) int {
	if target == "" {
		return pkgError(jsonOut, fmt.Errorf("usage: clank pkg add <target>\n  target: user/repo, user/repo@1.2.0, a GitHub URL, or ./path"))
	}
	if hasFlag(rawArgs, "--as") && getFlagValue(rawArgs, "--as") == "" {
		return pkgError(jsonOut, fmt.Errorf("--as needs the import name, as in `clank pkg add %s --as name`", target))
	}
	result, err := pkg.PkgAdd(pkg.PkgAddOptions{
		Target: target,
		As:     getFlagValue(rawArgs, "--as"),
		Dev:    hasFlag(rawArgs, "--dev"),
	})
	if err != nil {
		return pkgError(jsonOut, err)
	}
	importLine := "use &" + result.Dep.Name
	exports := packageExports(result.Package)
	lint := lintPackages(result.Resolved)

	if jsonOut {
		api := make([]map[string]interface{}, len(exports))
		for i, e := range exports {
			api[i] = map[string]interface{}{"name": e.Name, "kind": e.Kind, "signature": e.Signature}
		}
		out := map[string]interface{}{
			"ok":          true,
			"name":        result.Dep.Name,
			"package":     result.Package.Name,
			"import":      importLine,
			"section":     result.Section,
			"updated":     result.Updated,
			"version":     result.Package.Version,
			"commit":      result.Package.Commit,
			"github":      result.Dep.GitHub,
			"path":        result.Dep.Path,
			"changes":     changesJSON(result.Changes),
			"exports":     api,
			"lint_issues": lint,
		}
		if result.Clank != nil {
			out["clank_set"] = clankChangeJSON(result.Clank)
		}
		if result.Skipped != nil {
			out["skipped_release"] = skippedJSON(*result.Skipped)
		}
		emitJSON(out)
		return 0
	}

	verb := "Added"
	if result.Updated {
		verb = "Updated"
	}
	fmt.Printf("%s %s %s in [%s]\n", verb, result.Dep.Name, displayVersion(result.Package), result.Section)
	printChanges(result.Changes)
	printClankChange(result.Clank)
	if result.Skipped != nil {
		printSkipped(*result.Skipped)
	}
	fmt.Printf("\nImport it with:\n  %s\n", importLine)
	if len(exports) > 0 {
		fmt.Println("\nIt exports:")
		for _, e := range exports {
			if e.Kind == "function" {
				fmt.Printf("  %s.%s : %s\n", result.Dep.Name, e.Name, e.Signature)
			} else {
				fmt.Printf("  %s\n", e.Signature)
			}
		}
	}
	printLint(lint)
	return 0
}

// cmdPkgRemove implements: clank pkg remove <name> [--dev]
func cmdPkgRemove(name string, jsonOut bool, rawArgs []string) int {
	if name == "" {
		return pkgError(jsonOut, fmt.Errorf("usage: clank pkg remove <name>"))
	}
	result, err := pkg.PkgRemove(name, hasFlag(rawArgs, "--dev"), "")
	if err != nil {
		return pkgError(jsonOut, err)
	}
	if jsonOut {
		out := map[string]interface{}{
			"ok": true, "name": result.Name, "section": result.Section, "changes": changesJSON(result.Changes),
		}
		if result.Warning != "" {
			out["warning"] = result.Warning
		}
		emitJSON(out)
		return 0
	}
	fmt.Printf("Removed %s from [%s]\n", result.Name, result.Section)
	printChanges(result.Changes)
	if result.Warning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", result.Warning)
	}
	return 0
}

// lintPackages runs the package-level linter over each resolved package, so
// that faults such as duplicate exports show up before the first import.
func lintPackages(res *pkg.PackageResolution) []string {
	issues := []string{}
	for _, dep := range res.Packages {
		for _, d := range linter.LintPackage(dep.Files) {
			issues = append(issues, fmt.Sprintf("[%s] %s: %s", dep.Name, d.Code, d.Message))
		}
	}
	return issues
}

func printLint(issues []string) {
	if len(issues) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "\nPackage lint issues found:\n")
	for _, issue := range issues {
		fmt.Fprintf(os.Stderr, "  %s\n", issue)
	}
}

// packageJSON describes one resolved package for --json output.
func packageJSON(p pkg.ResolvedDep, importedAs string) map[string]interface{} {
	out := map[string]interface{}{
		"name": p.Name, "version": p.Version, "source": p.Origin,
		"direct": importedAs != "", "dev": p.Dev, "path": p.Path, "files": p.Files,
	}
	if importedAs != "" {
		out["import"] = "use &" + importedAs
	}
	if v := p.WrittenFor(); v != "" {
		out["clank"] = v
	}
	if p.Commit != "" {
		out["commit"] = p.Commit
	}
	if p.Rev != "" {
		out["rev"] = p.Rev
	}
	return out
}

func packagesJSON(res *pkg.PackageResolution) []map[string]interface{} {
	names := importNames(res)
	out := make([]map[string]interface{}, len(res.Packages))
	for i, p := range res.Packages {
		out[i] = packageJSON(p, names[p.ID])
	}
	return out
}

// importNames maps package ID to the name the project imports it under.
func importNames(res *pkg.PackageResolution) map[string]string {
	names := map[string]string{}
	for name, id := range res.Imports {
		if names[id] == "" || name < names[id] {
			names[id] = name
		}
	}
	return names
}

// cmdPkgInstall implements: clank pkg install [--locked] [--offline]
func cmdPkgInstall(extra string, jsonOut bool, rawArgs []string) int {
	if extra != "" {
		return pkgError(jsonOut, fmt.Errorf("clank pkg install takes no package name; to add one, run `clank pkg add %s`", extra))
	}
	result, err := pkg.PkgInstall(pkg.PkgInstallOptions{
		Locked:  hasFlag(rawArgs, "--locked"),
		Offline: hasFlag(rawArgs, "--offline"),
	})
	if err != nil {
		return pkgError(jsonOut, err)
	}
	lint := lintPackages(result.Resolved)
	exit := 0
	if len(lint) > 0 {
		exit = 1
	}
	if jsonOut {
		out := map[string]interface{}{
			"ok":           exit == 0,
			"packages":     packagesJSON(result.Resolved),
			"changes":      changesJSON(result.Changes),
			"lock_changed": result.LockChanged,
			"lint_issues":  lint,
		}
		if result.Clank != nil {
			out["clank_suggested"] = clankChangeJSON(result.Clank)
		}
		emitJSON(out)
		return exit
	}
	if len(result.Resolved.Packages) == 0 {
		fmt.Println("No dependencies to install.")
	} else {
		state := "clank.lock is up to date"
		if result.LockChanged {
			state = "updated clank.lock"
		}
		fmt.Printf("%d package(s) ready, %s.\n", len(result.Resolved.Packages), state)
		printChanges(result.Changes)
	}
	if result.Clank != nil {
		fmt.Printf("clank.pkg should say clank = \"%s\": %s.\n", result.Clank.Version, result.Clank.Why)
	}
	printLint(lint)
	return exit
}

// cmdPkgUpdate implements: clank pkg update [<name>]
func cmdPkgUpdate(name string, jsonOut bool) int {
	result, err := pkg.PkgUpdate(name, "")
	if err != nil {
		return pkgError(jsonOut, err)
	}
	if jsonOut {
		newer := make([]map[string]interface{}, len(result.Newer))
		for i, n := range result.Newer {
			newer[i] = map[string]interface{}{"name": n.Name, "github": n.GitHub, "version": n.Version}
		}
		skipped := make([]map[string]interface{}, len(result.Skipped))
		for i, s := range result.Skipped {
			skipped[i] = skippedJSON(s)
		}
		out := map[string]interface{}{
			"ok": true, "changes": changesJSON(result.Changes), "newer_major": newer, "skipped_releases": skipped,
		}
		kept := make([]map[string]interface{}, len(result.Kept))
		for i, k := range result.Kept {
			kept[i] = map[string]interface{}{"name": k.Name, "reason": k.Reason}
		}
		out["kept_back"] = kept
		if result.Clank != nil {
			out["clank_set"] = clankChangeJSON(result.Clank)
		}
		emitJSON(out)
		return 0
	}
	if len(result.Changes) == 0 {
		fmt.Println("Nothing to update: every dependency is at the newest release this project can use.")
	} else {
		fmt.Println("Updated clank.pkg and clank.lock:")
		printChanges(result.Changes)
	}
	printClankChange(result.Clank)
	for _, s := range result.Skipped {
		printSkipped(s)
	}
	for _, k := range result.Kept {
		fmt.Printf("%s was not updated: %s\n", k.Name, k.Reason)
	}
	for _, n := range result.Newer {
		fmt.Printf("%s has a new major version, %s. To move to it: clank pkg add %s@%s\n", n.Name, n.Version, n.GitHub, n.Version)
	}
	return 0
}

// cmdPkgList implements: clank pkg list
func cmdPkgList(jsonOut bool) int {
	manifestPath := pkg.FindManifest(".")
	if manifestPath == "" {
		return pkgError(jsonOut, fmt.Errorf("No clank.pkg found in current directory or any parent"))
	}
	res, err := pkg.ResolvePackages(manifestPath, true)
	if err != nil {
		return pkgError(jsonOut, err)
	}
	if jsonOut {
		emitJSON(map[string]interface{}{"ok": true, "packages": packagesJSON(res)})
		return 0
	}
	if len(res.Packages) == 0 {
		fmt.Println("No dependencies.")
		return 0
	}
	names := importNames(res)
	for _, p := range res.Packages {
		kind := "transitive"
		if name := names[p.ID]; name != "" {
			kind = "use &" + name
		}
		if p.Dev {
			kind += ", dev"
		}
		if v := p.WrittenFor(); v != "" {
			kind += ", for Clank " + v
		}
		fmt.Printf("%s %s  %s  (%s)\n", p.Name, displayVersion(p), p.Origin, kind)
	}
	return 0
}

// cmdPkgVersions implements: clank pkg versions <repo or dependency name>
func cmdPkgVersions(target string, jsonOut bool) int {
	if target == "" {
		return pkgError(jsonOut, fmt.Errorf("usage: clank pkg versions <user/repo or dependency name>"))
	}
	result, err := pkg.PkgVersions(target, "")
	if err != nil {
		return pkgError(jsonOut, err)
	}
	if jsonOut {
		releases := result.Releases
		if releases == nil {
			releases = []string{}
		}
		emitJSON(map[string]interface{}{
			"ok": true, "github": result.GitHub, "releases": releases, "head": result.Head, "in_use": result.InUse,
		})
		return 0
	}
	if len(result.Releases) == 0 {
		fmt.Printf("github.com/%s has no releases (tags like v1.2.3). `clank pkg add %s` uses its newest commit, %.7s.\n", result.GitHub, result.GitHub, result.Head)
	}
	marked := false
	for _, v := range result.Releases {
		if v == result.InUse {
			fmt.Printf("%s  (in use)\n", v)
			marked = true
		} else {
			fmt.Println(v)
		}
	}
	if result.InUse != "" && !marked {
		fmt.Printf("in use: %s\n", strings.TrimSpace(result.InUse))
	}
	return 0
}
