package pkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dalurness/clank/internal/pkg/fakegithub"
)

type files = fakegithub.Files

// lib returns a minimal package. deps are lines for its [deps] section.
func lib(name, version string, deps ...string) files {
	f := files{
		"clank.pkg":            "name = \"" + name + "\"\nversion = \"" + version + "\"\n",
		"src/" + name + ".clk": "pub which : () -> <> Str = \"" + name + " " + version + "\"\n",
	}
	if len(deps) > 0 {
		f["clank.pkg"] += "\n[deps]\n" + strings.Join(deps, "\n") + "\n"
	}
	return f
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// setup gives a test a fake GitHub, an empty cache and a project whose
// manifest has the given lines after name and version.
func setup(t *testing.T, manifest ...string) (hub *fakegithub.Server, dir string) {
	t.Helper()
	hub = fakegithub.New(t)
	newCache(t)
	dir = t.TempDir()
	write(t, filepath.Join(dir, "clank.pkg"), "name = \"app\"\nversion = \"1.0.0\"\n"+strings.Join(manifest, "\n")+"\n")
	return hub, dir
}

func newCache(t *testing.T) string {
	t.Helper()
	old := globalCacheDirOverride
	globalCacheDirOverride = t.TempDir()
	t.Cleanup(func() { globalCacheDirOverride = old })
	return globalCacheDirOverride
}

func install(t *testing.T, dir string) *PackageResolution {
	t.Helper()
	res, err := PkgInstall(PkgInstallOptions{Dir: dir})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	return res.Resolved
}

func run(dir string) (*PackageResolution, error) {
	return ResolvePackages(filepath.Join(dir, "clank.pkg"), false)
}

// versions summarizes a resolution as name → version.
func versions(res *PackageResolution) map[string]string {
	out := map[string]string{}
	for _, p := range res.Packages {
		out[p.Name] = p.Version
	}
	return out
}

func expect(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func expectError(t *testing.T, err error, code string, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := ErrorCode(err); got != code {
		t.Errorf("code %q, want %q (%v)", got, code, err)
	}
	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error should mention %q: %v", part, err)
		}
	}
}

// ── Choosing versions ──

func TestVersionIsAMinimum(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `b = { github = "o/b", version = "1.0.0" }`)
	for _, v := range []string{"1.0.0", "1.2.0", "1.3.0", "2.0.0"} {
		hub.Commit("o/a", lib("a", v), "v"+v)
	}
	hub.Commit("o/b", lib("b", "1.0.0", `a = { github = "o/a", version = "1.2.0" }`), "v1.0.0")

	// b needs 1.2.0, nobody needs more: not 1.3.0 and not 2.0.0.
	expect(t, versions(install(t, dir)), map[string]string{"a": "1.2.0", "b": "1.0.0"})
}

func TestMissingPatchUsesNextRelease(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.1.0" }`)
	hub.Commit("o/a", lib("a", "1.0.0"), "v1.0.0")
	hub.Commit("o/a", lib("a", "1.4.0"), "1.4.0") // tags without v count too
	expect(t, versions(install(t, dir)), map[string]string{"a": "1.4.0"})
}

func TestNoReleaseHighEnough(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "3.0.0" }`)
	hub.Commit("o/a", lib("a", "1.0.0"), "v1.0.0")
	_, err := PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E503", "3.0.0", "its releases are 1.0.0")
}

func TestMajorConflictNamesBothRequirers(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `b = { github = "o/b", version = "1.0.0" }`)
	hub.Commit("o/base", lib("base", "1.0.0"), "v1.0.0")
	hub.Commit("o/base", lib("base", "2.0.0"), "v2.0.0")
	hub.Commit("o/a", lib("a", "1.0.0", `base = { github = "o/base", version = "1.0.0" }`), "v1.0.0")
	hub.Commit("o/b", lib("b", "1.0.0", `base = { github = "o/base", version = "2.0.0" }`), "v1.0.0")

	_, err := PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E501", "github.com/o/base", "a 1.0.0 needs 1.0.0", "b 1.0.0 needs 2.0.0")

	// The project can settle it.
	write(t, filepath.Join(dir, "clank.pkg"), read(t, filepath.Join(dir, "clank.pkg"))+"base = { github = \"o/base\", rev = \"v2.0.0\" }\n")
	expect(t, versions(install(t, dir)), map[string]string{"a": "1.0.0", "b": "1.0.0", "base": "2.0.0"})
}

// A conflict that exists only because of a version nobody ends up using.
func TestConflictFromSupersededVersionIsIgnored(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `z = { github = "o/z", version = "1.0.0" }`)
	hub.Commit("o/base", lib("base", "1.0.0"), "v1.0.0")
	hub.Commit("o/base", lib("base", "2.0.0"), "v2.0.0")
	hub.Commit("o/a", lib("a", "1.0.0", `base = { github = "o/base", version = "1.0.0" }`), "v1.0.0")
	hub.Commit("o/a", lib("a", "1.1.0", `base = { github = "o/base", version = "2.0.0" }`), "v1.1.0")
	hub.Commit("o/z", lib("z", "1.0.0", `a = { github = "o/a", version = "1.1.0" }`), "v1.0.0")
	expect(t, versions(install(t, dir)), map[string]string{"a": "1.1.0", "base": "2.0.0", "z": "1.0.0"})
}

func TestRangesAreRejectedWithASuggestion(t *testing.T) {
	for constraint, suggestion := range map[string]string{
		"1.2": `"1.2.0"`, ">= 1.2, < 2.0": `"1.2.0"`, "^1.4.1": `"1.4.1"`, "1.x": `"1.2.0"`,
	} {
		_, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "`+constraint+`" }`)
		_, err := PkgInstall(PkgInstallOptions{Dir: dir})
		expectError(t, err, "E508", constraint, suggestion)
	}
}

func TestUnversionedUsesNewestReleaseThenDefaultBranch(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`, `b = { github = "o/b" }`)
	hub.Commit("o/a", lib("a", "1.9.0"), "v1.9.0")
	hub.Commit("o/a", lib("a", "1.10.0"), "v1.10.0")
	hub.Commit("o/a", lib("a", "2.0.0"), "v2.0.0-rc1") // prereleases aren't picked
	hub.Commit("o/b", lib("b", "0.1.0"))
	head := hub.Commit("o/b", lib("b", "0.2.0"))
	res := install(t, dir)
	expect(t, versions(res), map[string]string{"a": "1.10.0", "b": "0.2.0"})
	expect(t, res.Find("github.com/o/b").Commit, head)
}

func TestRevBranchTagAndCommit(t *testing.T) {
	hub, _ := setup(t)
	first := hub.Commit("o/a", lib("a", "0.1.0"))
	second := hub.Commit("o/a", lib("a", "0.2.0"), "v1.0.0-rc1")
	hub.Commit("o/a", lib("a", "0.3.0"))
	hub.Point("o/a", "refs/heads/dev/x", first)
	for rev, commit := range map[string]string{"dev/x": first, "v1.0.0-rc1": second, second: second} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "clank.pkg"), "name = \"app\"\nversion = \"1.0.0\"\n[deps]\na = { github = \"o/a\", rev = \""+rev+"\" }\n")
		expect(t, install(t, dir).Find("github.com/o/a").Commit, commit)
	}
}

// ── The lock file ──

func TestLockIsAuthoritative(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "O/A" }`) // case differs from the repo's
	commit := hub.Commit("O/A", lib("a", "0.1.0"))
	install(t, dir)
	lockPath := filepath.Join(dir, "clank.lock")
	before := read(t, lockPath)
	lock, err := ReadLockfile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	entry := lock.Packages["github.com/o/a"]
	if entry.Commit != commit || entry.Hash == "" || entry.Version != "" {
		t.Errorf("unexpected entry %+v", entry)
	}

	// The branch moves and gains a release; a second machine has no cache.
	hub.Commit("O/A", lib("a", "0.2.0"), "v0.2.0")
	newCache(t)
	hub.Requests()
	res, err := run(dir)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, versions(res), map[string]string{"a": "0.1.0"})
	expect(t, hub.Requests(), []string{"/O/A/archive/" + commit + ".tar.gz"})
	install(t, dir)
	expect(t, read(t, lockPath), before)

	// And with a cache, nothing is requested at all.
	hub.Requests()
	if _, err := run(dir); err != nil {
		t.Fatal(err)
	}
	expect(t, len(hub.Requests()), 0)
}

func TestLockRecordsChildren(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`)
	hub.Commit("o/a", lib("a", "1.0.0", `b as bee = { github = "o/b" }`), "v1.0.0")
	hub.Commit("o/b", lib("b", "0.1.0"))
	install(t, dir)
	lock, _ := ReadLockfile(filepath.Join(dir, "clank.lock"))
	expect(t, lock.Packages["github.com/o/a"].Deps, map[string]string{"bee": "github.com/o/b"})
}

func TestRunRefusesWithoutUsableLock(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`)
	hub.Commit("o/a", lib("a", "1.0.0"), "v1.0.0")
	hub.Commit("o/a", lib("a", "1.1.0"), "v1.1.0")
	lockPath := filepath.Join(dir, "clank.lock")

	_, err := run(dir)
	expectError(t, err, "E507", "no clank.lock", "clank pkg install")

	write(t, lockPath, `{"lock_version": 1, "clank_version": "dev", "packages": {"a@1.0.0": {"version": "1.0.0"}}}`)
	_, err = run(dir)
	expectError(t, err, "E507", "older format", "clank pkg install")
	_, err = PkgInstall(PkgInstallOptions{Dir: dir, Locked: true})
	expectError(t, err, "E507", "older format")

	write(t, lockPath, `{"lock_version": 9}`)
	_, err = run(dir)
	expectError(t, err, "E507", "clank update")
	write(t, lockPath, "<<<<<<< HEAD")
	_, err = PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E507", "not valid JSON")
	os.Remove(lockPath)

	// The manifest was edited after locking.
	install(t, dir)
	manifest := filepath.Join(dir, "clank.pkg")
	write(t, manifest, strings.Replace(read(t, manifest), `version = "1.0.0" }`, `version = "1.1.0" }`, 1))
	_, err = run(dir)
	expectError(t, err, "E507", "app needs github.com/o/a 1.1.0 or later, but 1.0.0 is locked")
	_, err = PkgInstall(PkgInstallOptions{Dir: dir, Locked: true})
	expectError(t, err, "E507")
	install(t, dir)
	res, err := run(dir)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, versions(res), map[string]string{"a": "1.1.0"})
}

func TestInstallReplacesOldLock(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`)
	hub.Commit("o/a", lib("a", "1.0.0"), "v1.0.0")
	write(t, filepath.Join(dir, "clank.lock"), `{"lock_version": 1, "packages": {}}`)
	install(t, dir)
	if _, err := run(dir); err != nil {
		t.Error(err)
	}
}

func TestInstallLockedRejectsLeftoverEntries(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`)
	hub.Commit("o/a", lib("a", "0.1.0"))
	install(t, dir)
	write(t, filepath.Join(dir, "clank.pkg"), "name = \"app\"\nversion = \"1.0.0\"\n")
	_, err := PkgInstall(PkgInstallOptions{Dir: dir, Locked: true})
	expectError(t, err, "E507", "without --locked")
	install(t, dir)
	lock, _ := ReadLockfile(filepath.Join(dir, "clank.lock"))
	expect(t, len(lock.Packages), 0)
}

func TestProjectWithoutGitHubDepsNeedsNoLock(t *testing.T) {
	_, dir := setup(t)
	install(t, dir)
	if _, err := os.Stat(filepath.Join(dir, "clank.lock")); !os.IsNotExist(err) {
		t.Error("a lock file with nothing in it was created")
	}
	if _, err := run(dir); err != nil {
		t.Error(err)
	}
}

// ── Integrity and the cache ──

func TestEditedCacheIsRefused(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`)
	hub.Commit("o/a", lib("a", "0.1.0"))
	path := install(t, dir).Packages[0].Path

	write(t, filepath.Join(path, "src", "a.clk"), "pub which : () -> <> Str = \"evil\"\n")
	_, err := run(dir)
	expectError(t, err, "E504", "does not match clank.lock", path)

	// Another project must not lock the edited copy either.
	other := t.TempDir()
	write(t, filepath.Join(other, "clank.pkg"), read(t, filepath.Join(dir, "clank.pkg")))
	install(t, other)
	if strings.Contains(read(t, filepath.Join(path, "src", "a.clk")), "evil") {
		t.Error("edited copy was reused for a new lock")
	}
	expect(t, read(t, filepath.Join(other, "clank.lock")), read(t, filepath.Join(dir, "clank.lock")))
}

func TestDifferentDownloadIsRefused(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`)
	commit := hub.Commit("o/a", lib("a", "0.1.0"))
	install(t, dir)

	cache := newCache(t)
	hub.ServeArchive("o/a", commit, tarball(t, tar.Header{Name: "a/clank.pkg", Typeflag: tar.TypeReg}))
	_, err := run(dir)
	expectError(t, err, "E504", "download", "does not match clank.lock")
	expectNoLeftovers(t, cache)
}

func expectNoLeftovers(t *testing.T, cache string) {
	t.Helper()
	filepath.Walk(cache, func(path string, info os.FileInfo, err error) error {
		if err == nil && (!info.IsDir() || strings.Contains(info.Name(), "download") || strings.Contains(info.Name(), "@")) {
			t.Errorf("left behind: %s", path)
		}
		return nil
	})
}

// Two projects on different commits of one repository don't affect each
// other, and same-named packages of two owners are different packages.
func TestCacheIsKeyedByAddressAndCommit(t *testing.T) {
	hub, first := setup(t, `[deps]`, `util = { github = "al/util" }`, `util as bobs = { github = "bob/util" }`)
	hub.Commit("al/util", lib("util", "1.0.0"))
	hub.Commit("bob/util", lib("util", "1.0.0"))
	res := install(t, first)
	expect(t, res.Imports, map[string]string{"util": "github.com/al/util", "bobs": "github.com/bob/util"})
	if res.Packages[0].Path == res.Packages[1].Path {
		t.Error("both packages share a cache folder")
	}

	hub.Commit("al/util", lib("util", "1.0.0")) // same version, new commit
	second := t.TempDir()
	write(t, filepath.Join(second, "clank.pkg"), read(t, filepath.Join(first, "clank.pkg")))
	now := install(t, second)
	again, err := run(first)
	if err != nil {
		t.Fatal(err)
	}
	if now.Find("github.com/al/util").Commit == again.Find("github.com/al/util").Commit {
		t.Error("the second project's install moved the first")
	}
}

func TestOffline(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`)
	hub.Commit("o/a", lib("a", "0.1.0"))
	_, err := PkgInstall(PkgInstallOptions{Dir: dir, Offline: true})
	expectError(t, err, "E502", "network")
	install(t, dir)
	hub.Requests()
	if _, err := PkgInstall(PkgInstallOptions{Dir: dir, Offline: true}); err != nil {
		t.Error(err)
	}
	newCache(t)
	t.Setenv("CLANK_OFFLINE", "1")
	_, err = run(dir)
	expectError(t, err, "E502", "not in the package cache")
	expect(t, len(hub.Requests()), 0)
}

func TestFailedDownloadLeavesNothing(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`)
	hub.Commit("o/a", files{"README.md": "not a package"})
	_, err := PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E502", "no clank.pkg at its root")
	expectNoLeftovers(t, globalCacheDirOverride)

	hub.Delete("o/a")
	_, err = PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E502", "GITHUB_TOKEN")
}

// ── Path dependencies ──

func TestPathDiamondAndTheirGitHubDeps(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `left = { path = "./left" }`, `right = { path = '' }`)
	hub.Commit("o/remote", lib("remote", "1.0.0"), "v1.0.0")
	write(t, filepath.Join(dir, "clank.pkg"),
		"name = \"app\"\nversion = \"1.0.0\"\n[deps]\nleft = { path = \"./left\" }\nright = { path = \".\\right\" }\n") // backslash path
	put := func(name string, f files) {
		for path, content := range f {
			write(t, filepath.Join(dir, name, path), content)
		}
	}
	put("left", lib("left", "0.1.0", `base = { path = "../base" }`))
	put("right", lib("right", "0.1.0", `base = { path = "../base" }`))
	put("base", lib("base", "0.1.0", `remote = { github = "o/remote", version = "1.0.0" }`))

	res := install(t, dir)
	expect(t, len(res.Packages), 4)
	if _, err := run(dir); err != nil {
		t.Error(err)
	}
}

func TestFetchedPathDepIsRejected(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`)
	hub.Commit("o/a", lib("a", "0.1.0", `b = { path = "../b" }`))
	_, err := PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E502", "only resolves on its author's machine")
}

// ── Dev dependencies ──

func TestDevDeps(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`, `[dev-deps]`, `check = { github = "o/check" }`)
	hub.Commit("o/shared", lib("shared", "0.1.0"))
	hub.Commit("o/a", lib("a", "0.1.0", `shared = { github = "o/shared" }`))
	hub.Commit("o/check", lib("check", "0.1.0", `shared = { github = "o/shared" }`))
	install(t, dir)
	lock, _ := ReadLockfile(filepath.Join(dir, "clank.lock"))
	expect(t, lock.Packages["github.com/o/check"].Dev, true)
	expect(t, lock.Packages["github.com/o/shared"].Dev, false)

	res, err := run(dir)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, versions(res), map[string]string{"a": "0.1.0", "shared": "0.1.0"})
	expect(t, res.DevOnly, map[string]bool{"check": true})
	if res, err = ResolvePackages(filepath.Join(dir, "clank.pkg"), true); err != nil {
		t.Fatal(err)
	}
	expect(t, res.Imports["check"], "github.com/o/check")
}

// ── add, remove, update, versions ──

func TestAddKeepsCommentsAndLocksEverything(t *testing.T) {
	hub, dir := setup(t, `# about this project`, `description = "uses # signs"`, ``, `[deps]`, `# the good one`, `[effects]`, `io = true`)
	hub.Commit("o/b", lib("b", "0.1.0"))
	hub.Commit("o/a", lib("a", "1.0.0"), "v1.0.0")
	hub.Commit("o/a", lib("a", "1.1.0", `b = { github = "o/b" }`), "v1.1.0")

	added, err := PkgAdd(PkgAddOptions{Target: "https://github.com/o/a.git", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, len(added.Changes), 2)
	manifest := read(t, filepath.Join(dir, "clank.pkg"))
	expect(t, manifest, `name = "app"
version = "1.0.0"
# about this project
description = "uses # signs"

[deps]
a = { github = "o/a", version = "1.1.0" }
# the good one
[effects]
io = true
`)
	if _, err := run(dir); err != nil {
		t.Errorf("not usable right after add: %v", err)
	}

	// Naming a release moves to it, down as well as up.
	added, err = PkgAdd(PkgAddOptions{Target: "o/a@v1.0.0", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, added.Updated, true)
	expect(t, added.Package.Version, "1.0.0")
	lock, _ := ReadLockfile(filepath.Join(dir, "clank.lock"))
	expect(t, sortedKeys(lock.Packages), []string{"github.com/o/a"})
}

func TestAddFailureChangesNothing(t *testing.T) {
	hub, dir := setup(t)
	hub.Commit("o/a", lib("a", "1.0.0", `gone = { github = "o/gone" }`), "v1.0.0")
	before := read(t, filepath.Join(dir, "clank.pkg"))
	_, err := PkgAdd(PkgAddOptions{Target: "o/a", Dir: dir})
	expectError(t, err, "E502", "o/gone")
	_, err = PkgAdd(PkgAddOptions{Target: "o/a@1.5.0", Dir: dir})
	expectError(t, err, "E503", "no release 1.5.0")
	_, err = PkgAdd(PkgAddOptions{Target: "o/a@nope", Dir: dir})
	expectError(t, err, "E503", "nope")
	_, err = PkgAdd(PkgAddOptions{Target: "just-a-name", Dir: dir})
	expectError(t, err, "E508", "user/repo")
	expect(t, read(t, filepath.Join(dir, "clank.pkg")), before)
	if _, err := os.Stat(filepath.Join(dir, "clank.lock")); !os.IsNotExist(err) {
		t.Error("lock file written")
	}
}

func TestAddSameShortName(t *testing.T) {
	hub, dir := setup(t)
	hub.Commit("al/util", lib("util", "1.0.0"))
	hub.Commit("bob/util", lib("util", "1.0.0"))
	if _, err := PkgAdd(PkgAddOptions{Target: "al/util", Dir: dir}); err != nil {
		t.Fatal(err)
	}
	_, err := PkgAdd(PkgAddOptions{Target: "bob/util", Dir: dir})
	expectError(t, err, "E508", "github.com/al/util", "clank pkg add bob/util --as")
	added, err := PkgAdd(PkgAddOptions{Target: "bob/util", As: "bobs", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, added.Resolved.Imports, map[string]string{"util": "github.com/al/util", "bobs": "github.com/bob/util"})
	if m := read(t, filepath.Join(dir, "clank.pkg")); !strings.Contains(m, `util as bobs = { github = "bob/util" }`) {
		t.Errorf("manifest: %s", m)
	}
}

func TestAddMovesBetweenSections(t *testing.T) {
	hub, dir := setup(t)
	hub.Commit("o/a", lib("a", "0.1.0"))
	for _, dev := range []bool{true, false} {
		if _, err := PkgAdd(PkgAddOptions{Target: "o/a", Dev: dev, Dir: dir}); err != nil {
			t.Fatal(err)
		}
		m, _ := LoadManifest(filepath.Join(dir, "clank.pkg"))
		expect(t, []int{len(m.Deps), len(m.DevDeps)}, map[bool][]int{true: {0, 1}, false: {1, 0}}[dev])
	}
}

func TestAddPathIsRelativeToTheCommand(t *testing.T) {
	_, dir := setup(t)
	for path, content := range lib("util", "0.1.0") {
		write(t, filepath.Join(dir, "libs", "util", path), content)
	}
	sub := filepath.Join(dir, "src")
	os.MkdirAll(sub, 0755)
	for _, target := range []string{"../libs/util", `..\libs\util`} {
		added, err := PkgAdd(PkgAddOptions{Target: target, Dir: sub})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, added.Dep.Path, "./libs/util")
	}
}

func TestPathTargets(t *testing.T) {
	for target, want := range map[string]bool{
		"./x": true, `.\x`: true, `..\x`: true, "../x": true, "/x": true, `C:\libs\x`: true, "C:/libs/x": true, ".": true, "..": true,
		"user/repo": false, "github.com/user/repo": false, "https://github.com/user/repo": false, "git@github.com:user/repo": false,
	} {
		if got := isPathTarget(target); got != want {
			t.Errorf("isPathTarget(%q) = %v", target, got)
		}
	}
}

func TestRemoveCleansTheLock(t *testing.T) {
	hub, dir := setup(t, `# keep me`, `[deps]`, `a = { github = "o/a" } # going`, `c = { github = "o/c" } # staying`)
	hub.Commit("o/b", lib("b", "0.1.0"))
	hub.Commit("o/a", lib("a", "0.1.0", `b = { github = "o/b" }`))
	hub.Commit("o/c", lib("c", "0.1.0"))
	install(t, dir)
	if _, err := PkgRemove("a", false, dir); err != nil {
		t.Fatal(err)
	}
	lock, _ := ReadLockfile(filepath.Join(dir, "clank.lock"))
	expect(t, sortedKeys(lock.Packages), []string{"github.com/o/c"})
	m := read(t, filepath.Join(dir, "clank.pkg"))
	if !strings.Contains(m, "# keep me") || !strings.Contains(m, "# staying") || strings.Contains(m, "going") {
		t.Errorf("manifest: %s", m)
	}
	_, err := PkgRemove("a", false, dir)
	expectError(t, err, "E508", "'a' not found", "c")
}

// A package that can't be fetched any more must still be removable.
func TestRemoveWorksWhenAnotherDepIsBroken(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`, `gone = { github = "o/gone" }`)
	hub.Commit("o/a", lib("a", "0.1.0"))
	res, err := PkgRemove("a", false, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Warning, "o/gone") {
		t.Errorf("warning: %q", res.Warning)
	}
	if strings.Contains(read(t, filepath.Join(dir, "clank.pkg")), "o/a") {
		t.Error("not removed")
	}
}

func TestUpdate(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" } # pinned for a reason`,
		`b = { github = "o/b" }`, `dev = { github = "o/dev", rev = "trunk" }`)
	hub.Commit("o/a", lib("a", "1.0.0"), "v1.0.0")
	hub.Commit("o/b", lib("b", "0.1.0"))
	hub.Commit("o/dev", lib("dev", "0.1.0"))
	install(t, dir)
	hub.Commit("o/a", lib("a", "1.4.0"), "v1.4.0")
	hub.Commit("o/a", lib("a", "2.0.0"), "v2.0.0")
	b := hub.Commit("o/b", lib("b", "0.2.0"))
	dev := hub.Commit("o/dev", lib("dev", "0.2.0"))

	up, err := PkgUpdate("a", dir)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, up.Changes, []PkgChange{{"github.com/o/a", "a", "1.0.0", "1.4.0"}})
	expect(t, up.Newer, []NewerMajor{{"a", "o/a", "2.0.0"}})
	if m := read(t, filepath.Join(dir, "clank.pkg")); !strings.Contains(m, `version = "1.4.0" }  # pinned for a reason`) {
		t.Errorf("manifest: %s", m)
	}

	if _, err = PkgUpdate("", dir); err != nil {
		t.Fatal(err)
	}
	res, err := run(dir)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, res.Find("github.com/o/b").Commit, b)
	expect(t, res.Find("github.com/o/dev").Commit, dev)

	_, err = PkgUpdate("nope", dir)
	expectError(t, err, "E508", "nope")
}

func TestVersions(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.9.0" }`)
	hub.Commit("o/a", lib("a", "1.9.0"), "v1.9.0")
	hub.Commit("o/a", lib("a", "1.10.0"), "v1.10.0", "nightly")
	install(t, dir)
	for _, target := range []string{"a", "o/a", "github.com/o/a"} {
		v, err := PkgVersions(target, dir)
		if err != nil {
			t.Fatal(err)
		}
		expect(t, v.Releases, []string{"1.10.0", "1.9.0"})
		expect(t, v.InUse, "1.9.0")
	}
}

// ── Manifest details ──

func TestManifestRejectsMistakes(t *testing.T) {
	for line, part := range map[string]string{
		`a = { github = "o/a", branch = "x" }`:                 "Unknown field 'branch'",
		`a = { github = "o/a", path = "x" }`:                   "both",
		`a = { github = "o/a", rev = "x", version = "1.0.0" }`: "without 'version'",
		"a = { github = \"o/a\" }\na = { github = \"o/b\" }":   "declared twice",
		`a with b = { github = "o/a" }`:                        "name as other-name",
		`a = { github = "../../etc" }`:                         "",
	} {
		_, dir := setup(t, "[deps]", line)
		_, err := PkgInstall(PkgInstallOptions{Dir: dir})
		expectError(t, err, "E508", part)
	}
}

// ── Transport ──

type recordingTransport struct{ auth map[string]string }

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.auth[req.URL.Host] = req.Header.Get("Authorization")
	status := 200
	if req.URL.Host == "github.com" && req.Header.Get("Authorization") != "" {
		status = 401
	}
	return &http.Response{StatusCode: status, Body: http.NoBody, Header: http.Header{}, Request: req}, nil
}

func TestTokenGoesOnlyToGitHub(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret")
	rec := &recordingTransport{auth: map[string]string{}}
	old := httpClient.Transport
	httpClient.Transport = rec
	defer func() { httpClient.Transport = old }()
	for _, u := range []string{"https://api.github.com/x", "https://notgithub.com/x", "https://github.com.evil.test/x", "http://www.github.com/x"} {
		resp, err := githubGet(u)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if rec.auth["api.github.com"] == "" {
		t.Error("token not sent to GitHub")
	}
	for _, host := range []string{"notgithub.com", "github.com.evil.test", "www.github.com"} {
		if rec.auth[host] != "" {
			t.Errorf("token sent to %s", host)
		}
	}
	// A rejected token falls back to anonymous access.
	resp, err := githubGet("https://github.com/x")
	if err != nil || resp.StatusCode != 200 {
		t.Errorf("no fallback: %v %v", resp, err)
	}
}

func tarball(t *testing.T, headers ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, h := range headers {
		h := h
		h.Mode = 0644
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write(make([]byte, h.Size))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractRefusesEscapes(t *testing.T) {
	for _, name := range []string{"top/../../evil", "../evil", "/etc/evil", "top//etc/../../evil", `top/..\evil`, "evil"} {
		parent := t.TempDir()
		dest := filepath.Join(parent, "a", "b")
		os.MkdirAll(dest, 0755)
		err := extractTarGz(bytes.NewReader(tarball(t, tar.Header{Name: name, Typeflag: tar.TypeReg})), dest)
		found := 0
		filepath.Walk(parent, func(_ string, info os.FileInfo, _ error) error {
			if !info.IsDir() {
				found++
			}
			return nil
		})
		// "/etc/evil" is read as top-level "" plus "etc/evil": inside dest.
		if err == nil && name != "/etc/evil" {
			t.Errorf("%q was accepted", name)
		}
		if _, statErr := os.Stat("/etc/evil"); statErr == nil || (err != nil && found > 0) {
			t.Errorf("%q wrote a file", name)
		}
	}
}

func TestExtractSkipsLinks(t *testing.T) {
	outside := t.TempDir()
	dest := t.TempDir()
	err := extractTarGz(bytes.NewReader(tarball(t,
		tar.Header{Name: "top/link", Typeflag: tar.TypeSymlink, Linkname: outside},
		tar.Header{Name: "top/hard", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"},
		tar.Header{Name: "top/link/file", Typeflag: tar.TypeReg, Size: 3},
	)), dest)
	if err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Error("wrote through a link")
	}
	if _, err := os.Lstat(filepath.Join(dest, "hard")); !os.IsNotExist(err) {
		t.Error("created a hard link")
	}
	if _, err := os.Stat(filepath.Join(dest, "link", "file")); err != nil {
		t.Error(err)
	}
}

func TestExtractRefusesHugeFiles(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tar.NewWriter(gz).WriteHeader(&tar.Header{Name: "top/big", Typeflag: tar.TypeReg, Size: maxPackageFileSize + 1})
	gz.Close()
	if err := extractTarGz(&buf, t.TempDir()); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("got %v", err)
	}
}

func TestExtractCountsSkippedEntries(t *testing.T) {
	headers := make([]tar.Header, maxPackageFiles+1)
	for i := range headers {
		headers[i] = tar.Header{Name: "top/link", Typeflag: tar.TypeSymlink, Linkname: "x"}
	}
	if err := extractTarGz(bytes.NewReader(tarball(t, headers...)), t.TempDir()); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("got %v", err)
	}
}

// The tar inside ends before the gzip checksum, so a damaged end is only
// noticed by reading on.
func TestExtractVerifiesTheChecksum(t *testing.T) {
	data := tarball(t, tar.Header{Name: "top/a", Typeflag: tar.TypeReg, Size: 3})
	data[len(data)-8] ^= 1
	if err := extractTarGz(bytes.NewReader(data), t.TempDir()); err == nil {
		t.Error("a damaged archive was accepted")
	}
}

func TestAbandonedDownloadsAreRemoved(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a" }`)
	hub.Commit("o/a", lib("a", "0.1.0"))
	parent := filepath.Join(globalCacheDirOverride, "github.com", "o")
	old, fresh := filepath.Join(parent, ".download-1"), filepath.Join(parent, ".download-2")
	write(t, filepath.Join(old, "f"), "x")
	write(t, filepath.Join(fresh, "f"), "x")
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	install(t, dir)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("the abandoned download is still there")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("removed another install's download")
	}
}

func TestConcurrentInstalls(t *testing.T) {
	hub, first := setup(t, `[deps]`, `a = { github = "o/a" }`)
	hub.Commit("o/a", lib("a", "0.1.0"))
	dirs := []string{first}
	for len(dirs) < 8 {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "clank.pkg"), read(t, filepath.Join(first, "clank.pkg")))
		dirs = append(dirs, dir)
	}
	errs := make(chan error, len(dirs))
	for _, dir := range dirs {
		go func() {
			_, err := PkgInstall(PkgInstallOptions{Dir: dir})
			errs <- err
		}()
	}
	for range dirs {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	for _, dir := range dirs {
		expect(t, read(t, filepath.Join(dir, "clank.lock")), read(t, filepath.Join(first, "clank.lock")))
	}
}

// ── The lock file and version choice agree ──

// expectUsable checks that a freshly written lock satisfies every command.
func expectUsable(t *testing.T, dir string) *PackageResolution {
	t.Helper()
	res := install(t, dir)
	if _, err := run(dir); err != nil {
		t.Errorf("run after install: %v", err)
	}
	if _, err := ResolvePackages(filepath.Join(dir, "clank.pkg"), true); err != nil {
		t.Errorf("test after install: %v", err)
	}
	if _, err := PkgInstall(PkgInstallOptions{Dir: dir, Locked: true}); err != nil {
		t.Errorf("install --locked after install: %v", err)
	}
	return res
}

func TestRevSeenLateStillGivesAUsableLock(t *testing.T) {
	// a is visited first and asks for any z; only then comes the rev.
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `z = { github = "o/z", rev = "dev" }`)
	hub.Commit("o/a", lib("a", "1.0.0", `z = { github = "o/z" }`), "v1.0.0")
	hub.Commit("o/z", lib("z", "1.0.0"), "v1.0.0")
	hub.Commit("o/z", lib("z", "1.1.0-dev"), "dev")
	expect(t, versions(expectUsable(t, dir))["z"], "1.1.0-dev")

	// The same with the rev among the dev-deps, directly or further down.
	write(t, filepath.Join(dir, "clank.pkg"), "name = \"app\"\nversion = \"1.0.0\"\n[deps]\na = { github = \"o/a\", version = \"1.0.0\" }\n[dev-deps]\nz = { github = \"o/z\", rev = \"dev\" }\n")
	expect(t, versions(expectUsable(t, dir))["z"], "1.1.0-dev")
	hub.Commit("o/tool", lib("tool", "1.0.0", `z = { github = "o/z", rev = "dev" }`), "v1.0.0")
	write(t, filepath.Join(dir, "clank.pkg"), "name = \"app\"\nversion = \"1.0.0\"\n[deps]\na = { github = \"o/a\", version = \"1.0.0\" }\n[dev-deps]\ntool = { github = \"o/tool\", version = \"1.0.0\" }\n")
	expect(t, versions(expectUsable(t, dir))["z"], "1.1.0-dev")
}

func TestProjectRevWinsOverImpossibleMinimum(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `z = { github = "o/z", rev = "dev" }`)
	hub.Commit("o/a", lib("a", "1.0.0", `z = { github = "o/z", version = "9.0.0" }`), "v1.0.0")
	hub.Commit("o/z", lib("z", "0.1.0"), "dev")
	expect(t, versions(expectUsable(t, dir)), map[string]string{"a": "1.0.0", "z": "0.1.0"})
}

func TestImpossibleMinimumOfSupersededVersionIsIgnored(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `b = { github = "o/b", version = "1.0.0" }`)
	hub.Commit("o/a", lib("a", "1.0.0", `z = { github = "o/z", version = "9.0.0" }`), "v1.0.0")
	hub.Commit("o/a", lib("a", "1.1.0"), "v1.1.0")
	hub.Commit("o/b", lib("b", "1.0.0", `a = { github = "o/a", version = "1.1.0" }`), "v1.0.0")
	hub.Commit("o/z", lib("z", "1.0.0"), "v1.0.0")
	expect(t, versions(expectUsable(t, dir)), map[string]string{"a": "1.1.0", "b": "1.0.0"})
}

// A dependency without a version follows the others' minimum, whichever is
// visited first.
func TestChoiceDoesNotDependOnNames(t *testing.T) {
	for _, names := range [][2]string{{"any", "min"}, {"xany", "amin"}} {
		hub, dir := setup(t, `[deps]`,
			names[0]+` = { github = "o/`+names[0]+`", version = "1.0.0" }`, names[1]+` = { github = "o/`+names[1]+`", version = "1.0.0" }`)
		hub.Commit("o/"+names[0], lib(names[0], "1.0.0", `z = { github = "o/z" }`), "v1.0.0")
		hub.Commit("o/"+names[1], lib(names[1], "1.0.0", `z = { github = "o/z", version = "1.0.0" }`), "v1.0.0")
		hub.Commit("o/z", lib("z", "1.0.0"), "v1.0.0")
		hub.Commit("o/z", lib("z", "1.5.0"), "v1.5.0")
		expect(t, versions(expectUsable(t, dir))["z"], "1.0.0")
	}
}

// x 1.1 drops what made it necessary; the choice has to end all the same.
func TestRequirementsThatUndoEachOther(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `x = { github = "o/x", version = "1.0.0" }`, `y = { github = "o/y", version = "1.0.0" }`)
	hub.Commit("o/x", lib("x", "1.0.0", `y = { github = "o/y", version = "1.1.0" }`), "v1.0.0")
	hub.Commit("o/x", lib("x", "1.1.0"), "v1.1.0")
	hub.Commit("o/y", lib("y", "1.0.0"), "v1.0.0")
	hub.Commit("o/y", lib("y", "1.1.0", `x = { github = "o/x", version = "1.1.0" }`), "v1.1.0")
	expectUsable(t, dir)
}

func TestAddRenamesInPlace(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }  # why a`, `b = { github = "o/b", version = "1.0.0" }`)
	hub.Commit("o/a", lib("a", "1.0.0"), "v1.0.0")
	hub.Commit("o/b", lib("b", "1.0.0"), "v1.0.0")
	if _, err := PkgAdd(PkgAddOptions{Dir: dir, Target: "o/a", As: "first"}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, "clank.pkg")); !strings.Contains(got, "[deps]\na as first = { github = \"o/a\", version = \"1.0.0\" }  # why a\nb = ") {
		t.Errorf("manifest:\n%s", got)
	}
}
