package pkg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ── Manifest parsing ──

func TestParseMinimalManifest(t *testing.T) {
	m, err := ParseManifest("name = \"my-app\"\nversion = \"1.0.0\"\n", "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "my-app" {
		t.Errorf("name: got %q, want 'my-app'", m.Name)
	}
	if m.Version != "1.0.0" {
		t.Errorf("version: got %q, want '1.0.0'", m.Version)
	}
}

func TestParseFullManifest(t *testing.T) {
	source := `
name = "my-app"
version = "1.0.0"
entry = "main"
description = "A test app"
license = "MIT"
repository = "https://github.com/test/my-app"
authors = ["alice", "bob"]
clank = ">= 0.2.0"
keywords = ["http", "server"]

[deps]
net-http = "1.2"
json-schema = "0.3"

[dev-deps]
test-helpers = "0.1"

[effects]
io = true
async = true

[exports]
modules = ["main", "lib.parser"]
`
	m, err := ParseManifest(source, "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "my-app" {
		t.Errorf("name: %q", m.Name)
	}
	if m.Entry != "main" {
		t.Errorf("entry: %q", m.Entry)
	}
	if m.Description != "A test app" {
		t.Errorf("description: %q", m.Description)
	}
	if m.License != "MIT" {
		t.Errorf("license: %q", m.License)
	}
	if len(m.Authors) != 2 {
		t.Errorf("authors count: %d", len(m.Authors))
	}
	if m.Authors[0] != "alice" {
		t.Errorf("first author: %q", m.Authors[0])
	}
	if len(m.Keywords) != 2 {
		t.Errorf("keywords count: %d", len(m.Keywords))
	}
	if len(m.Deps) != 2 {
		t.Errorf("deps count: %d", len(m.Deps))
	}
	if dep, ok := m.Deps["net-http"]; !ok || dep.Constraint != "1.2" {
		t.Errorf("net-http dep: %+v", m.Deps["net-http"])
	}
	if len(m.DevDeps) != 1 {
		t.Errorf("dev-deps count: %d", len(m.DevDeps))
	}
	if len(m.Effects) != 2 {
		t.Errorf("effects count: %d", len(m.Effects))
	}
	if !m.Effects["io"] {
		t.Error("io effect should be true")
	}
	if len(m.Exports) != 2 {
		t.Errorf("exports count: %d", len(m.Exports))
	}
	if m.Exports[0] != "main" {
		t.Errorf("first export: %q", m.Exports[0])
	}
}

func TestParsePathDep(t *testing.T) {
	m, err := ParseManifest("name = \"app\"\nversion = \"0.1.0\"\n\n[deps]\nmy-lib = { path = \"../my-lib\" }\n", "")
	if err != nil {
		t.Fatal(err)
	}
	dep, ok := m.Deps["my-lib"]
	if !ok {
		t.Fatal("missing my-lib dep")
	}
	if dep.Path != "../my-lib" {
		t.Errorf("path: %q", dep.Path)
	}
	if dep.Constraint != "*" {
		t.Errorf("default constraint: %q", dep.Constraint)
	}
}

func TestParseComments(t *testing.T) {
	m, err := ParseManifest("# This is a comment\nname = \"app\" # inline comment\nversion = \"1.0.0\"\n", "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "app" {
		t.Errorf("name: %q", m.Name)
	}
}

func TestParseEmptySections(t *testing.T) {
	m, err := ParseManifest("name = \"app\"\nversion = \"1.0.0\"\n\n[deps]\n\n[effects]\n", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Deps) != 0 {
		t.Errorf("deps: %d", len(m.Deps))
	}
	if len(m.Effects) != 0 {
		t.Errorf("effects: %d", len(m.Effects))
	}
}

func TestErrorMissingName(t *testing.T) {
	_, err := ParseManifest("version = \"1.0.0\"\n", "")
	if err == nil {
		t.Fatal("expected error")
	}
	pkgErr, ok := err.(*PkgError)
	if !ok {
		t.Fatalf("expected PkgError, got %T", err)
	}
	if pkgErr.Code != "E508" {
		t.Errorf("code: %q", pkgErr.Code)
	}
}

func TestErrorMissingVersion(t *testing.T) {
	_, err := ParseManifest("name = \"app\"\n", "")
	if err == nil {
		t.Fatal("expected error")
	}
	if _, ok := err.(*PkgError); !ok {
		t.Fatalf("expected PkgError, got %T", err)
	}
}

func TestErrorInvalidName(t *testing.T) {
	_, err := ParseManifest("name = \"MyApp\"\nversion = \"1.0.0\"\n", "")
	if err == nil {
		t.Fatal("expected error")
	}
	if _, ok := err.(*PkgError); !ok {
		t.Fatalf("expected PkgError, got %T", err)
	}
}

func TestErrorUnknownSection(t *testing.T) {
	_, err := ParseManifest("name = \"app\"\nversion = \"1.0.0\"\n\n[unknown]\n", "")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestErrorMalformedLine(t *testing.T) {
	_, err := ParseManifest("name = \"app\"\nversion = \"1.0.0\"\nbadline\n", "")
	if err == nil {
		t.Fatal("expected error")
	}
}

// ── Serialization ──

func TestRoundTripMinimal(t *testing.T) {
	source := "name = \"my-app\"\nversion = \"1.0.0\"\n"
	m, err := ParseManifest(source, "")
	if err != nil {
		t.Fatal(err)
	}
	serialized := SerializeManifest(m)
	m2, err := ParseManifest(serialized, "")
	if err != nil {
		t.Fatal(err)
	}
	if m2.Name != m.Name {
		t.Errorf("name: %q vs %q", m2.Name, m.Name)
	}
	if m2.Version != m.Version {
		t.Errorf("version: %q vs %q", m2.Version, m.Version)
	}
}

func TestRoundTripWithDeps(t *testing.T) {
	source := "name = \"app\"\nversion = \"1.0.0\"\n\n[deps]\nfoo = \"1.0\"\nbar = { path = \"../bar\" }\n"
	m, err := ParseManifest(source, "")
	if err != nil {
		t.Fatal(err)
	}
	serialized := SerializeManifest(m)
	m2, err := ParseManifest(serialized, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.Deps) != 2 {
		t.Errorf("deps preserved: %d", len(m2.Deps))
	}
	if dep, ok := m2.Deps["bar"]; !ok || dep.Path != "../bar" {
		t.Errorf("path dep preserved: %+v", m2.Deps["bar"])
	}
}

// ── Local dependency resolution ──

func resolveProject(dir string) ([]ResolvedDep, error) {
	res, err := ResolvePackages(filepath.Join(dir, "clank.pkg"), false)
	if err != nil {
		return nil, err
	}
	return res.Packages, nil
}

func TestResolveSingleLocalDep(t *testing.T) {
	tmp := t.TempDir()

	// Create root package
	os.MkdirAll(filepath.Join(tmp, "root"), 0755)
	os.WriteFile(filepath.Join(tmp, "root", "clank.pkg"),
		[]byte("name = \"my-app\"\nversion = \"1.0.0\"\n\n[deps]\nmy-lib = { path = \"../my-lib\" }\n"), 0644)

	// Create dep package
	os.MkdirAll(filepath.Join(tmp, "my-lib", "src"), 0755)
	os.WriteFile(filepath.Join(tmp, "my-lib", "clank.pkg"),
		[]byte("name = \"my-lib\"\nversion = \"0.2.0\"\n"), 0644)
	os.WriteFile(filepath.Join(tmp, "my-lib", "src", "utils.clk"),
		[]byte("mod my-lib.utils\n"), 0644)

	resolved, err := resolveProject(filepath.Join(tmp, "root"))
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 1 {
		t.Fatalf("expected 1 resolved dep, got %d", len(resolved))
	}
	if resolved[0].Name != "my-lib" {
		t.Errorf("name: %q", resolved[0].Name)
	}
	if resolved[0].Manifest.Version != "0.2.0" {
		t.Errorf("version: %q", resolved[0].Manifest.Version)
	}
	// Flat-package model: we just assert the utils file landed in the
	// discovered file list. Internal module path is no longer a concept.
	found := false
	for _, f := range resolved[0].Files {
		if strings.HasSuffix(f, "utils.clk") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected utils.clk in Files, got %v", resolved[0].Files)
	}
}

func TestResolveTransitiveDeps(t *testing.T) {
	tmp := t.TempDir()

	// root -> lib-a -> lib-b
	os.MkdirAll(filepath.Join(tmp, "root"), 0755)
	os.WriteFile(filepath.Join(tmp, "root", "clank.pkg"),
		[]byte("name = \"app\"\nversion = \"1.0.0\"\n\n[deps]\nlib-a = { path = \"../lib-a\" }\n"), 0644)

	os.MkdirAll(filepath.Join(tmp, "lib-a", "src"), 0755)
	os.WriteFile(filepath.Join(tmp, "lib-a", "clank.pkg"),
		[]byte("name = \"lib-a\"\nversion = \"0.1.0\"\n\n[deps]\nlib-b = { path = \"../lib-b\" }\n"), 0644)
	os.WriteFile(filepath.Join(tmp, "lib-a", "src", "a.clk"), []byte("mod lib-a.a\n"), 0644)

	os.MkdirAll(filepath.Join(tmp, "lib-b", "src"), 0755)
	os.WriteFile(filepath.Join(tmp, "lib-b", "clank.pkg"),
		[]byte("name = \"lib-b\"\nversion = \"0.1.0\"\n"), 0644)
	os.WriteFile(filepath.Join(tmp, "lib-b", "src", "b.clk"), []byte("mod lib-b.b\n"), 0644)

	resolved, err := resolveProject(filepath.Join(tmp, "root"))
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 2 {
		t.Fatalf("expected 2 deps (transitive), got %d", len(resolved))
	}
	names := make(map[string]bool)
	for _, r := range resolved {
		names[r.Name] = true
	}
	if !names["lib-a"] || !names["lib-b"] {
		t.Error("missing lib-a or lib-b")
	}
}

func TestCircularDependency(t *testing.T) {
	tmp := t.TempDir()

	os.MkdirAll(filepath.Join(tmp, "a"), 0755)
	os.WriteFile(filepath.Join(tmp, "a", "clank.pkg"),
		[]byte("name = \"a\"\nversion = \"1.0.0\"\n\n[deps]\nb = { path = \"../b\" }\n"), 0644)

	os.MkdirAll(filepath.Join(tmp, "b"), 0755)
	os.WriteFile(filepath.Join(tmp, "b", "clank.pkg"),
		[]byte("name = \"b\"\nversion = \"1.0.0\"\n\n[deps]\na = { path = \"../a\" }\n"), 0644)

	_, err := resolveProject(filepath.Join(tmp, "a"))
	if err == nil {
		t.Fatal("expected circular dependency error")
	}
	pkgErr, ok := err.(*PkgError)
	if !ok {
		t.Fatalf("expected PkgError, got %T", err)
	}
	if pkgErr.Code != "E505" {
		t.Errorf("error code: %q", pkgErr.Code)
	}
}

func TestMissingDep(t *testing.T) {
	tmp := t.TempDir()

	os.MkdirAll(filepath.Join(tmp, "root"), 0755)
	os.WriteFile(filepath.Join(tmp, "root", "clank.pkg"),
		[]byte("name = \"app\"\nversion = \"1.0.0\"\n\n[deps]\nmissing = { path = \"../missing\" }\n"), 0644)

	_, err := resolveProject(filepath.Join(tmp, "root"))
	if err == nil {
		t.Fatal("expected error")
	}
	pkgErr, ok := err.(*PkgError)
	if !ok {
		t.Fatalf("expected PkgError, got %T", err)
	}
	if pkgErr.Code != "E502" {
		t.Errorf("error code: %q", pkgErr.Code)
	}
}

func TestNameMismatch(t *testing.T) {
	tmp := t.TempDir()

	os.MkdirAll(filepath.Join(tmp, "root"), 0755)
	os.WriteFile(filepath.Join(tmp, "root", "clank.pkg"),
		[]byte("name = \"app\"\nversion = \"1.0.0\"\n\n[deps]\nfoo = { path = \"../wrong-name\" }\n"), 0644)

	os.MkdirAll(filepath.Join(tmp, "wrong-name"), 0755)
	os.WriteFile(filepath.Join(tmp, "wrong-name", "clank.pkg"),
		[]byte("name = \"bar\"\nversion = \"1.0.0\"\n"), 0644)

	_, err := resolveProject(filepath.Join(tmp, "root"))
	if err == nil {
		t.Fatal("expected error")
	}
	pkgErr, ok := err.(*PkgError)
	if !ok {
		t.Fatalf("expected PkgError, got %T", err)
	}
	if pkgErr.Code != "E508" {
		t.Errorf("error code: %q", pkgErr.Code)
	}
}

// A dependency with no source used to be skipped, and only failed later as an
// unknown package at the import.
func TestDepWithoutSourceIsAnError(t *testing.T) {
	tmp := t.TempDir()
	os.WriteFile(filepath.Join(tmp, "clank.pkg"),
		[]byte("name = \"app\"\nversion = \"1.0.0\"\n\n[deps]\nremote-pkg = \"1.0\"\n"), 0644)

	_, err := resolveProject(tmp)
	if ErrorCode(err) != "E508" || !strings.Contains(err.Error(), "doesn't say where to get it") {
		t.Errorf("got %v", err)
	}
}

// ── Module discovery ──

func TestDiscoverPackageFiles(t *testing.T) {
	tmp := t.TempDir()
	os.MkdirAll(filepath.Join(tmp, "pkg", "src", "lib"), 0755)
	os.WriteFile(filepath.Join(tmp, "pkg", "src", "main.clk"), []byte(""), 0644)
	os.WriteFile(filepath.Join(tmp, "pkg", "src", "lib", "parser.clk"), []byte(""), 0644)
	os.WriteFile(filepath.Join(tmp, "pkg", "src", "lib", "types.clk"), []byte(""), 0644)

	files := DiscoverPackageFiles(filepath.Join(tmp, "pkg"))
	if len(files) != 3 {
		t.Fatalf("expected 3 files, got %d: %v", len(files), files)
	}
	// Files include every .clk recursively; internal module-path is
	// no longer visible to consumers.
	expectedSuffixes := []string{"main.clk", "parser.clk", "types.clk"}
	for _, suffix := range expectedSuffixes {
		found := false
		for _, f := range files {
			if strings.HasSuffix(f, suffix) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected %s in files list", suffix)
		}
	}
}

func TestDiscoverPackageFilesEmpty(t *testing.T) {
	tmp := t.TempDir()
	os.MkdirAll(filepath.Join(tmp, "pkg", "src"), 0755)
	files := DiscoverPackageFiles(filepath.Join(tmp, "pkg"))
	if len(files) != 0 {
		t.Errorf("expected 0 files, got %d", len(files))
	}
}

func TestDiscoverPackageFilesNoSrc(t *testing.T) {
	tmp := t.TempDir()
	os.MkdirAll(filepath.Join(tmp, "pkg"), 0755)
	files := DiscoverPackageFiles(filepath.Join(tmp, "pkg"))
	if len(files) != 0 {
		t.Errorf("expected 0 files, got %d", len(files))
	}
}

// ── pkg init ──

func TestPkgInit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new-pkg")
	os.MkdirAll(dir, 0755)
	result := PkgInit(PkgInitOptions{Name: "my-app", Dir: dir})
	if !result.Ok {
		t.Fatalf("expected ok, got error: %s", result.Error)
	}
	if result.Package != "my-app" {
		t.Errorf("package: %q", result.Package)
	}
	if _, err := os.Stat(filepath.Join(dir, "clank.pkg")); os.IsNotExist(err) {
		t.Error("clank.pkg not created")
	}
	if _, err := os.Stat(filepath.Join(dir, "src")); os.IsNotExist(err) {
		t.Error("src/ not created")
	}
	m, _ := LoadManifest(filepath.Join(dir, "clank.pkg"))
	if m.Name != "my-app" {
		t.Errorf("parsed name: %q", m.Name)
	}
	if m.Version != "0.1.0" {
		t.Errorf("default version: %q", m.Version)
	}
}

func TestPkgInitWithEntry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new-pkg")
	os.MkdirAll(dir, 0755)
	result := PkgInit(PkgInitOptions{Name: "my-app", Entry: "main", Dir: dir})
	if !result.Ok {
		t.Fatalf("expected ok, got error: %s", result.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, "src", "main.clk")); os.IsNotExist(err) {
		t.Error("entry file not created")
	}
	m, _ := LoadManifest(filepath.Join(dir, "clank.pkg"))
	if m.Entry != "main" {
		t.Errorf("entry: %q", m.Entry)
	}
}

func TestPkgInitAlreadyExists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "existing")
	os.MkdirAll(dir, 0755)
	os.WriteFile(filepath.Join(dir, "clank.pkg"), []byte("name = \"existing\"\nversion = \"1.0.0\"\n"), 0644)
	result := PkgInit(PkgInitOptions{Name: "existing", Dir: dir})
	if result.Ok {
		t.Error("expected failure")
	}
	if !strings.Contains(result.Error, "already exists") {
		t.Errorf("error: %q", result.Error)
	}
}

func TestPkgInitSeedsClankFloor(t *testing.T) {
	// A real semver binary version seeds a ">= X.Y.Z" constraint.
	prev := ClankVersion
	ClankVersion = "0.5.0"
	defer func() { ClankVersion = prev }()

	dir := filepath.Join(t.TempDir(), "real-ver")
	os.MkdirAll(dir, 0755)
	result := PkgInit(PkgInitOptions{Name: "my-app", Dir: dir})
	if !result.Ok {
		t.Fatalf("expected ok, got: %s", result.Error)
	}
	m, err := LoadManifest(filepath.Join(dir, "clank.pkg"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if m.Clank != ">= 0.5.0" {
		t.Errorf("clank field: %q, want %q", m.Clank, ">= 0.5.0")
	}
}

func TestPkgInitOmitsClankFloorOnDev(t *testing.T) {
	// A dev-version binary writes no clank field at all — seeding
	// "dev" as a constraint would be meaningless.
	prev := ClankVersion
	ClankVersion = "dev"
	defer func() { ClankVersion = prev }()

	dir := filepath.Join(t.TempDir(), "dev-ver")
	os.MkdirAll(dir, 0755)
	result := PkgInit(PkgInitOptions{Name: "my-app", Dir: dir})
	if !result.Ok {
		t.Fatalf("expected ok, got: %s", result.Error)
	}
	m, err := LoadManifest(filepath.Join(dir, "clank.pkg"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if m.Clank != "" {
		t.Errorf("clank field: %q, want empty", m.Clank)
	}
}

func TestPkgInitInvalidName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bad")
	os.MkdirAll(dir, 0755)
	result := PkgInit(PkgInitOptions{Name: "BadName", Dir: dir})
	if result.Ok {
		t.Error("expected failure")
	}
}

func TestResolveDepPathAbsolute(t *testing.T) {
	tmp := t.TempDir()
	// Absolute paths must be used as-is, not joined onto the base dir.
	if got := resolveDepPath(`C:\some\project`, tmp); got != filepath.Clean(tmp) {
		t.Errorf("absolute path mangled: %s", got)
	}
	// Relative paths resolve against the base dir.
	got := resolveDepPath(tmp, "../lib")
	want := filepath.Join(tmp, "../lib")
	if got != want {
		t.Errorf("relative path: got %s, want %s", got, want)
	}
}
