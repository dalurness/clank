package pkg

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dalurness/clank/internal/pkg/fakegithub"
)

// runningClank sets the running version for one test.
func runningClank(t *testing.T, version string) {
	t.Helper()
	old := ClankVersion
	ClankVersion = version
	t.Cleanup(func() { ClankVersion = old })
}

// libFor is lib with a `clank` field.
func libFor(clank, name, version string, deps ...string) files {
	f := lib(name, version, deps...)
	f["clank.pkg"] = "clank = \"" + clank + "\"\n" + f["clank.pkg"]
	return f
}

func commitFor(hub *fakegithub.Server, name string, clankByVersion ...[2]string) {
	for _, vc := range clankByVersion {
		hub.Commit("o/"+name, libFor(vc[1], name, vc[0]), "v"+vc[0])
	}
}

func TestNewerClankNeverRefusesAPackage(t *testing.T) {
	for _, field := range []string{"0.2.0", ">= 0.2.0", ">= 0.2.0, < 0.3.0", "< 0.3.0", "0.2", "banana"} {
		hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`)
		runningClank(t, "v9.0.0")
		hub.Commit("o/a", libFor(field, "a", "1.0.0"), "v1.0.0")
		install(t, dir)
		if _, err := run(dir); err != nil {
			t.Errorf("clank = %q: %v", field, err)
		}
	}
}

func TestOlderClankRefusesAPackage(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `b = { github = "o/b", version = "1.0.0" }`)
	hub.Commit("o/a", libFor("0.5.0", "a", "1.0.0"), "v1.0.0")
	hub.Commit("o/b", lib("b", "1.0.0", `a = { github = "o/a", version = "1.0.0" }`), "v1.0.0")

	runningClank(t, "0.4.9")
	_, err := PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E509", "a 1.0.0", "b 1.0.0 depends on", "needs Clank 0.5.0", "this is Clank 0.4.9", "clank update")

	// The same goes for a project that somebody else locked.
	runningClank(t, "0.5.0")
	install(t, dir)
	runningClank(t, "0.4.9")
	_, err = run(dir)
	expectError(t, err, "E509", "needs Clank 0.5.0")

	// Development builds can use anything.
	runningClank(t, "dev")
	if _, err := run(dir); err != nil {
		t.Error(err)
	}
}

func TestOnlyTheChosenVersionsClankCounts(t *testing.T) {
	// a 1.0.0 is visited first and then superseded by 1.1.0.
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `b = { github = "o/b", version = "1.0.0" }`)
	runningClank(t, "0.3.0")
	commitFor(hub, "a", [2]string{"1.0.0", "0.9.0"}, [2]string{"1.1.0", "0.3.0"})
	hub.Commit("o/b", lib("b", "1.0.0", `a = { github = "o/a", version = "1.1.0" }`), "v1.0.0")
	expect(t, versions(install(t, dir)), map[string]string{"a": "1.1.0", "b": "1.0.0"})
}

func TestProjectNeedsNewerClank(t *testing.T) {
	_, dir := setup(t, `clank = "0.5.0"`)
	runningClank(t, "0.4.0")
	_, err := PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E509", "app needs Clank 0.5.0")
	_, err = PkgAdd(PkgAddOptions{Target: "o/a", Dir: dir})
	expectError(t, err, "E509", "app needs Clank 0.5.0")
}

func TestAddPicksNewestUsableRelease(t *testing.T) {
	hub, dir := setup(t, `clank = "0.3.0"`)
	runningClank(t, "0.3.0")
	commitFor(hub, "a", [2]string{"1.0.0", "0.2.0"}, [2]string{"1.1.0", "0.3.0"}, [2]string{"1.2.0", "0.4.0"}, [2]string{"1.3.0", "0.5.0"})

	res, err := PkgAdd(PkgAddOptions{Target: "o/a", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, res.Package.Version, "1.1.0")
	expect(t, *res.Skipped, SkippedRelease{"a", "1.3.0", "0.5.0"})

	// A release that was asked for by number is not replaced by another.
	before := read(t, filepath.Join(dir, "clank.pkg"))
	_, err = PkgAdd(PkgAddOptions{Target: "o/a@1.2.0", Dir: dir})
	expectError(t, err, "E509", "a 1.2.0 needs Clank 0.4.0", "clank pkg versions o/a")
	expect(t, read(t, filepath.Join(dir, "clank.pkg")), before)
}

func TestAddWhenNoReleaseIsUsable(t *testing.T) {
	hub, dir := setup(t)
	runningClank(t, "0.3.0")
	commitFor(hub, "a", [2]string{"1.0.0", "0.4.0"}, [2]string{"1.1.0", "0.5.0"})
	_, err := PkgAdd(PkgAddOptions{Target: "o/a", Dir: dir})
	expectError(t, err, "E509", "a 1.1.0 needs Clank 0.5.0")
}

func TestUpdatePicksNewestUsableRelease(t *testing.T) {
	hub, dir := setup(t, `clank = "0.3.0"`, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `b = { github = "o/b" }`)
	runningClank(t, "0.3.0")
	commitFor(hub, "a", [2]string{"1.0.0", "0.2.0"})
	commitFor(hub, "b", [2]string{"1.0.0", "0.2.0"})
	install(t, dir)
	for _, name := range []string{"a", "b"} {
		commitFor(hub, name, [2]string{"1.1.0", "0.3.0"}, [2]string{"1.2.0", "0.4.0"})
	}
	res, err := PkgUpdate("", dir)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, res.Skipped, []SkippedRelease{{"a", "1.2.0", "0.4.0"}, {"b", "1.2.0", "0.4.0"}})
	expect(t, versions(install(t, dir)), map[string]string{"a": "1.1.0", "b": "1.1.0"})

	res, err = PkgUpdate("", dir) // nothing left that this Clank can use
	if err != nil {
		t.Fatal(err)
	}
	expect(t, len(res.Changes), 0)
	expect(t, len(res.Skipped), 2)
}

func TestProjectClankFollowsItsPackages(t *testing.T) {
	hub, dir := setup(t, `clank = ">= v0.2.0"  # oldest we support`)
	manifest := filepath.Join(dir, "clank.pkg")
	runningClank(t, "0.5.0")
	commitFor(hub, "a", [2]string{"1.0.0", "0.2.0"}, [2]string{"1.1.0", "0.3.0"})
	commitFor(hub, "t", [2]string{"1.0.0", "0.5.0"})

	add := func(opts PkgAddOptions) *ClankChange {
		t.Helper()
		opts.Dir = dir
		res, err := PkgAdd(opts)
		if err != nil {
			t.Fatal(err)
		}
		return res.Clank
	}
	if c := add(PkgAddOptions{Target: "o/a@1.0.0"}); c != nil {
		t.Errorf("changed without need: %v", c)
	}
	if c := add(PkgAddOptions{Target: "o/t", Dev: true}); c != nil { // its users don't get dev-deps
		t.Errorf("changed for a dev-dep: %v", c)
	}
	expect(t, *add(PkgAddOptions{Target: "o/a"}), ClankChange{"0.3.0", "a 1.1.0 needs it"})
	if got := read(t, manifest); !strings.Contains(got, "clank = \"0.3.0\"  # oldest we support\n") {
		t.Errorf("manifest:\n%s", got)
	}
}

func TestProjectWithoutClankFieldGetsOne(t *testing.T) {
	hub, dir := setup(t)
	manifest := filepath.Join(dir, "clank.pkg")
	hub.Commit("o/a", lib("a", "1.0.0"), "v1.0.0")

	runningClank(t, "v0.3.0")
	before := read(t, manifest)
	res, err := PkgInstall(PkgInstallOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, res.Clank.Version, "0.3.0")
	expect(t, read(t, manifest), before) // install only suggests

	if _, err := PkgAdd(PkgAddOptions{Target: "o/a", Dir: dir}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, manifest); !strings.HasPrefix(got, "name = \"app\"\nversion = \"1.0.0\"\nclank = \"0.3.0\"\n") {
		t.Errorf("manifest:\n%s", got)
	}
}

func TestOwnClankFieldMustBeOneVersion(t *testing.T) {
	for field, want := range map[string]string{">= 0.2.0, < 0.4.0": `"0.2.0"`, "0.2": `"0.2.0"`, "banana": `"0.3.0"`} {
		_, dir := setup(t, `clank = "`+field+`"`)
		runningClank(t, "0.3.0")
		_, err := PkgInstall(PkgInstallOptions{Dir: dir})
		expectError(t, err, "E508", field, want, "any later one")
	}
}

func TestSetClankText(t *testing.T) {
	expect(t, setClankText("name = \"a\"\r\nversion = \"1.0.0\"\r\n\r\n[deps]\r\nclank = { path = \"x\" }\r\n", "0.3.0"),
		"name = \"a\"\r\nversion = \"1.0.0\"\r\nclank = \"0.3.0\"\r\n\r\n[deps]\r\nclank = { path = \"x\" }\r\n")
	expect(t, setClankText("name = \"a\"\nclank=\"0.1.0\" # c\nversion = \"1.0.0\"", "0.3.0"),
		"name = \"a\"\nclank = \"0.3.0\"  # c\nversion = \"1.0.0\"")
	expect(t, setClankText("clank = \"0.1.0\"\nclank = \"0.2.0\"\n", "0.3.0"), "clank = \"0.1.0\"\nclank = \"0.3.0\"\n")
}

func TestAgeNote(t *testing.T) {
	dep := func(clank string) *ResolvedDep {
		return &ResolvedDep{ID: "github.com/o/a", Name: "a", Version: "1.0.0", Commit: "c", Manifest: &Manifest{Clank: clank}}
	}
	for _, c := range []struct{ running, clank, want string }{
		{"0.3.0", "0.2.0", "was written for Clank 0.2.0"},
		{"1.0.0", "0.3.0", "was written for Clank 0.3.0"},
		{"0.3.0", "", "doesn't say which"},
		{"0.3.4", "0.3.0", ""},
		{"0.3.0", "0.3.0", ""},
		{"dev", "0.2.0", ""},
	} {
		runningClank(t, c.running)
		got := dep(c.clank).AgeNote()
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("running %s, written for %q: %q", c.running, c.clank, got)
		}
	}
}

func TestManifestFromTheFuture(t *testing.T) {
	// A later Clank may add fields and sections that this one can't read.
	future := func(version string) files {
		f := libFor("0.9.0", "a", version)
		f["clank.pkg"] += "shiny = { x = 1 }\n[shinier]\nwhat is this\n"
		return f
	}
	hub, dir := setup(t)
	runningClank(t, "0.5.0")
	hub.Commit("o/a", libFor("0.3.0", "a", "1.0.0"), "v1.0.0")
	hub.Commit("o/a", future("1.1.0"), "v1.1.0")
	res, err := PkgAdd(PkgAddOptions{Target: "o/a", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, res.Package.Version, "1.0.0")
	expect(t, *res.Skipped, SkippedRelease{"a", "1.1.0", "0.9.0"})
	_, err = PkgAdd(PkgAddOptions{Target: "o/a@1.1.0", Dir: dir})
	expectError(t, err, "E509", "a 1.1.0 needs Clank 0.9.0")

	write(t, filepath.Join(dir, "clank.pkg"), future("1.0.0")["clank.pkg"])
	for _, f := range []func() error{
		func() error { _, err := PkgInstall(PkgInstallOptions{Dir: dir}); return err },
		func() error { _, err := PkgRemove("a", false, dir); return err },
		func() error { _, err := run(dir); return err },
	} {
		expectError(t, f(), "E509", "a needs Clank 0.9.0")
	}
	// Without a newer version to explain it, an unknown field is a mistake.
	runningClank(t, "0.9.0")
	_, err = PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E508", "shiny")
}

func TestUpdateGoesAroundWhatIsTooNew(t *testing.T) {
	hub, dir := setup(t, `clank = "0.3.0"`, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `c = { github = "o/c", version = "1.0.0" }`)
	runningClank(t, "0.5.0")
	b := func(v string) string { return `b = { github = "o/b", version = "` + v + `" }` }
	commitFor(hub, "b", [2]string{"1.0.0", "0.3.0"}, [2]string{"1.1.0", "0.9.0"})
	hub.Commit("o/a", lib("a", "1.0.0", b("1.0.0")), "v1.0.0")
	hub.Commit("o/a", lib("a", "1.1.0", b("1.1.0")), "v1.1.0")
	commitFor(hub, "c", [2]string{"1.0.0", "0.3.0"}, [2]string{"1.1.0", "0.3.0"})

	before := read(t, filepath.Join(dir, "clank.pkg"))
	_, err := PkgUpdate("a", dir)
	expectError(t, err, "E509", "b 1.1.0 (which a 1.1.0 depends on) needs Clank 0.9.0")
	expect(t, read(t, filepath.Join(dir, "clank.pkg")), before)

	res, err := PkgUpdate("", dir)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, len(res.Kept), 1)
	expect(t, res.Kept[0].Name, "a")
	expect(t, versions(install(t, dir)), map[string]string{"a": "1.0.0", "b": "1.0.0", "c": "1.1.0"})
}

func TestRefusalNamesWhoIsResponsible(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`, `b = { github = "o/b", version = "1.0.0" }`)
	runningClank(t, "0.5.0")
	commitFor(hub, "b", [2]string{"1.0.0", "0.3.0"}, [2]string{"1.1.0", "0.9.0"})
	hub.Commit("o/a", lib("a", "1.0.0", `b = { github = "o/b", version = "1.1.0" }`), "v1.0.0")
	_, err := PkgInstall(PkgInstallOptions{Dir: dir})
	expectError(t, err, "E509", "b 1.1.0 (which a 1.0.0 depends on)")
	if strings.Contains(err.Error(), "older release") {
		t.Errorf("an older b would not help: %v", err)
	}
}

func TestTagsFromBeforeThePackage(t *testing.T) {
	hub, dir := setup(t)
	runningClank(t, "0.5.0")
	hub.Commit("o/a", files{"README.md": "soon"}, "v0.1.0")
	commitFor(hub, "a", [2]string{"1.0.0", "0.9.0"})
	_, err := PkgAdd(PkgAddOptions{Target: "o/a", Dir: dir})
	expectError(t, err, "E509", "a 1.0.0 needs Clank 0.9.0")
}

func TestReadingPackagesNeedsNoParticularClank(t *testing.T) {
	hub, dir := setup(t, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`)
	commitFor(hub, "a", [2]string{"1.0.0", "0.9.0"})
	install(t, dir)
	runningClank(t, "0.5.0")
	if _, err := ResolveCached(filepath.Join(dir, "clank.pkg"), true); err != nil { // as `clank doc` does
		t.Error(err)
	}
}

func TestFailedDownloadIsNotSkippedOver(t *testing.T) {
	hub, dir := setup(t)
	runningClank(t, "0.5.0")
	commitFor(hub, "a", [2]string{"1.0.0", "0.3.0"})
	hub.ServeArchive("o/a", hub.Commit("o/a", libFor("0.3.0", "a", "1.1.0"), "v1.1.0"), []byte("broken"))
	commitFor(hub, "a", [2]string{"1.2.0", "0.9.0"})
	if res, err := PkgAdd(PkgAddOptions{Target: "o/a", Dir: dir}); err == nil {
		t.Errorf("settled for %s", res.Package.Version)
	}
}

func TestUpdateKeepsBackOnlyTheCulprits(t *testing.T) {
	// a and c have to move to x 2.0.0 together. d and e each bring something
	// that is too new.
	dep := func(name, v string) string { return name + ` = { github = "o/` + name + `", version = "` + v + `" }` }
	hub, dir := setup(t, `clank = "0.3.0"`, `[deps]`, dep("a", "1.0.0"), dep("c", "1.0.0"), dep("d", "1.0.0"), `[dev-deps]`, dep("e", "1.0.0"))
	runningClank(t, "0.5.0")
	commitFor(hub, "x", [2]string{"1.0.0", "0.3.0"}, [2]string{"2.0.0", "0.3.0"})
	commitFor(hub, "y", [2]string{"1.0.0", "0.9.0"})
	commitFor(hub, "z", [2]string{"1.0.0", "0.9.0"})
	for _, n := range []string{"a", "c"} {
		hub.Commit("o/"+n, lib(n, "1.0.0", dep("x", "1.0.0")), "v1.0.0")
		hub.Commit("o/"+n, lib(n, "1.1.0", dep("x", "2.0.0")), "v1.1.0")
	}
	for n, needs := range map[string]string{"d": "y", "e": "z"} {
		hub.Commit("o/"+n, lib(n, "1.0.0"), "v1.0.0")
		hub.Commit("o/"+n, lib(n, "1.1.0", dep(needs, "1.0.0")), "v1.1.0")
	}
	install(t, dir)
	res, err := PkgUpdate("", dir)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, k := range res.Kept {
		kept = append(kept, k.Name)
	}
	expect(t, kept, []string{"d", "e"})
	expect(t, versions(install(t, dir)), map[string]string{"a": "1.1.0", "c": "1.1.0", "d": "1.0.0", "e": "1.0.0", "x": "2.0.0"})
}

func TestUpdateOfTheOnlyDependency(t *testing.T) {
	hub, dir := setup(t, `clank = "0.3.0"`, `[deps]`, `a = { github = "o/a", version = "1.0.0" }`)
	runningClank(t, "0.5.0")
	commitFor(hub, "b", [2]string{"1.0.0", "0.9.0"})
	hub.Commit("o/a", lib("a", "1.0.0"), "v1.0.0")
	hub.Commit("o/a", lib("a", "1.1.0", `b = { github = "o/b", version = "1.0.0" }`), "v1.1.0")
	res, err := PkgUpdate("", dir)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, len(res.Kept), 1)
	expect(t, versions(install(t, dir)), map[string]string{"a": "1.0.0"})
}
