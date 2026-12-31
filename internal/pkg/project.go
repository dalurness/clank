package pkg

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ── pkg init ──

// PkgInitOptions configures a pkg init operation.
type PkgInitOptions struct {
	Name  string
	Entry string
	Dir   string
}

// PkgInitResult is the result of a pkg init.
type PkgInitResult struct {
	Ok           bool
	Package      string
	CreatedFiles []string
	Error        string
}

// initialClank returns the value PkgInit seeds into a new manifest's `clank`
// field: the version of this binary, without the "v" of its release tag.
// A dev build has no version to state, so the field is left out.
func initialClank(ver string) string {
	if v := parseSemver(ver); v != nil {
		return v.String()
	}
	return ""
}

// PkgInit initializes a new package directory.
func PkgInit(opts PkgInitOptions) PkgInitResult {
	dir := opts.Dir
	if dir == "" {
		dir = "."
	}
	dir, _ = filepath.Abs(dir)
	name := opts.Name
	if name == "" {
		name = filepath.Base(dir)
	}

	if !nameRe.MatchString(name) {
		return PkgInitResult{Ok: false, Error: fmt.Sprintf("Invalid package name '%s': must match [a-z][a-z0-9-]*", name)}
	}

	manifestPath := filepath.Join(dir, "clank.pkg")
	if _, err := os.Stat(manifestPath); err == nil {
		return PkgInitResult{Ok: false, Error: fmt.Sprintf("clank.pkg already exists at %s", manifestPath)}
	}

	m := &Manifest{
		Name:     name,
		Version:  "0.1.0",
		Clank:    initialClank(ClankVersion),
		Authors:  []string{},
		Keywords: []string{},
		Deps:     make(map[string]Dependency),
		DevDeps:  make(map[string]Dependency),
		Effects:  make(map[string]bool),
		Exports:  []string{},
	}

	if opts.Entry != "" {
		m.Entry = opts.Entry
	}

	var createdFiles []string

	if err := os.WriteFile(manifestPath, []byte(SerializeManifest(m)), 0644); err != nil {
		return PkgInitResult{Ok: false, Error: err.Error()}
	}
	createdFiles = append(createdFiles, "clank.pkg")

	srcDir := filepath.Join(dir, "src")
	os.MkdirAll(srcDir, 0755)

	if opts.Entry != "" {
		entryFile := filepath.Join(srcDir, opts.Entry+".clk")
		if _, err := os.Stat(entryFile); os.IsNotExist(err) {
			content := fmt.Sprintf("mod %s\n\nmain : () -> <io> () =\n  print(\"hello from %s\")\n", opts.Entry, name)
			os.WriteFile(entryFile, []byte(content), 0644)
			createdFiles = append(createdFiles, "src/"+opts.Entry+".clk")
		}
	}

	return PkgInitResult{Ok: true, Package: name, CreatedFiles: createdFiles}
}

// ── Shared by add, remove, install and update ──

// project is an opened clank.pkg. Changes are resolved in memory first and
// written only when the whole result is consistent.
type project struct {
	manifestPath string
	source       string
	manifest     *Manifest
}

func openProject(dir string) (*project, error) {
	if dir == "" {
		dir = "."
	}
	path := FindManifest(dir)
	if path == "" {
		return nil, &PkgError{"E508", "No clank.pkg found in current directory or any parent (create one with `clank pkg init`)"}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m, err := ParseManifest(string(data), path)
	if err != nil {
		return nil, err
	}
	if err := CheckClank(m); err != nil {
		return nil, err
	}
	return &project{path, string(data), m}, nil
}

// resolver prepares to resolve the project as if its manifest were source.
func (p *project) resolver(source string) (*resolver, error) {
	m, err := ParseManifest(source, p.manifestPath)
	if err != nil {
		return nil, err
	}
	if err := checkClankField(m); err != nil {
		return nil, err
	}
	r, err := newResolver(p.manifestPath, m)
	if err != nil {
		return nil, err
	}
	if r.lockErr == errOldLock {
		r.lockErr = nil // these commands replace it
	}
	return r, r.lockErr
}

// save writes the manifest (if it changed) and the lock file.
func (p *project) save(source string, res *PackageResolution) (lockChanged bool, err error) {
	if source != p.source {
		if err := writeFileAtomic(p.manifestPath, []byte(source)); err != nil {
			return false, err
		}
	}
	return writeLockfile(p.manifestPath, res.lockfile())
}

// ── pkg add ──

// PkgAddOptions configures a pkg add operation.
type PkgAddOptions struct {
	Target string // user/repo[@ref], a GitHub URL, or a local path
	As     string // import name, when it should differ from the package's own
	Dev    bool
	Dir    string
}

// PkgAddResult is the result of a pkg add.
type PkgAddResult struct {
	Dep      Dependency      // as written to clank.pkg
	Section  string          // "deps" or "dev-deps"
	Package  ResolvedDep     // what it resolved to
	Updated  bool            // an existing entry was replaced
	Changes  []PkgChange     // every change to clank.lock
	Clank    *ClankChange    // set when the project's own `clank` field changed
	Skipped  *SkippedRelease // a newer release that needs a newer Clank
	Resolved *PackageResolution
}

// isPathTarget reports whether a pkg add target names a local directory.
func isPathTarget(target string) bool {
	t := strings.ReplaceAll(target, `\`, "/")
	drive := len(t) >= 3 && t[1] == ':' && t[2] == '/'
	return t == "." || t == ".." || strings.HasPrefix(t, "./") || strings.HasPrefix(t, "../") ||
		strings.HasPrefix(t, "/") || drive
}

// PkgAdd adds a dependency, or changes one that is already there. The
// package is fetched and everything it needs is resolved before any file is
// written, so a failure leaves the project as it was.
func PkgAdd(opts PkgAddOptions) (*PkgAddResult, error) {
	p, err := openProject(opts.Dir)
	if err != nil {
		return nil, err
	}
	if opts.As != "" && !nameRe.MatchString(opts.As) {
		return nil, &PkgError{"E508", fmt.Sprintf("Invalid import name '%s': must match [a-z][a-z0-9-]*", opts.As)}
	}

	var dep Dependency
	var id string
	var skipped *SkippedRelease
	refs := map[string]*remoteRefs{}
	if isPathTarget(opts.Target) {
		dep, id, err = p.pathDependency(opts)
	} else {
		dep, id, skipped, err = githubDependency(opts.Target, refs)
	}
	if err != nil {
		return nil, err
	}

	// Keep the name the project already imports this source under.
	existing, inDeps := findBySource(p.manifest.Deps, p.manifestPath, id)
	if !inDeps {
		existing, _ = findBySource(p.manifest.DevDeps, p.manifestPath, id)
	}
	switch {
	case opts.As != "":
		dep.Name = opts.As
	case existing != "":
		dep.Name = existing
	default:
		dep.Name = dep.Package
	}
	for _, deps := range []map[string]Dependency{p.manifest.Deps, p.manifest.DevDeps} {
		if other, taken := deps[dep.Name]; taken && dep.Name != existing {
			from := other.Path
			if other.GitHub != "" {
				from = "github.com/" + other.GitHub
			}
			if from == "" {
				from = "an entry that doesn't say where to get it"
			}
			return nil, &PkgError{"E508", fmt.Sprintf(
				"'%s' is already the import name for %s. Choose another name for the new package: clank pkg add %s --as <name>",
				dep.Name, from, opts.Target)}
		}
	}

	source := p.source
	if existing != "" {
		// One entry per source: drop it unless it is replaced in place.
		if inDeps == opts.Dev {
			source = removeDepText(source, !inDeps, existing)
		}
	}
	source = replaceDepText(source, opts.Dev, existing, dep)

	r, err := p.resolver(source)
	if err != nil {
		return nil, err
	}
	r.refresh[id] = true // asking for a package means moving it, not keeping the locked commit
	r.refs = refs
	res, err := r.resolve()
	if err != nil {
		return nil, err
	}
	source, clank := stateClank(source, r.manifest, res)
	if _, err := p.save(source, res); err != nil {
		return nil, err
	}
	return &PkgAddResult{
		Clank: clank, Skipped: skipped,
		Dep: dep, Section: sectionName(opts.Dev), Package: *res.Find(id), Updated: existing != "",
		Changes: lockChanges(r.lock, res), Resolved: res,
	}, nil
}

func (p *project) pathDependency(opts PkgAddOptions) (Dependency, string, error) {
	cwd, err := filepath.Abs(opts.Dir)
	if err != nil {
		return Dependency{}, "", err
	}
	path := resolveDepPath(cwd, opts.Target)
	m, err := LoadManifest(filepath.Join(path, "clank.pkg"))
	if os.IsNotExist(err) {
		return Dependency{}, "", &PkgError{"E502", fmt.Sprintf("No clank.pkg found at %s", path)}
	}
	if err != nil {
		return Dependency{}, "", err
	}
	root := filepath.Dir(p.manifestPath)
	if path == root {
		return Dependency{}, "", &PkgError{"E505", "A package cannot depend on itself"}
	}
	written := path
	if !filepath.IsAbs(filepath.FromSlash(strings.ReplaceAll(opts.Target, `\`, "/"))) {
		// The target is relative to where the command ran; the manifest's
		// paths are relative to the manifest.
		if rel, err := filepath.Rel(root, path); err == nil {
			written = rel
			if !strings.HasPrefix(rel, "..") {
				written = "." + string(filepath.Separator) + rel
			}
		}
	}
	return Dependency{Package: m.Name, Constraint: "*", Path: filepath.ToSlash(written)}, "path:" + filepath.ToSlash(path), nil
}

// githubDependency turns a pkg add target into a dependency: a version when
// a release was asked for (or is the newest this Clank can use), otherwise a
// rev or nothing.
func githubDependency(target string, refs map[string]*remoteRefs) (Dependency, string, *SkippedRelease, error) {
	slug, ref, err := NormalizeGitHubTarget(target)
	if err != nil {
		return Dependency{}, "", nil, &PkgError{"E508", fmt.Sprintf("unrecognized target %q: expected user/repo, a GitHub URL, or a local path like ./libs/util", target)}
	}
	id := packageID(slug)
	if offlineEnv() {
		return Dependency{}, "", nil, &PkgError{"E502", "adding a GitHub package needs the network, and CLANK_OFFLINE is set"}
	}
	remote, err := fetchRefs(slug)
	if err != nil {
		return Dependency{}, "", nil, err
	}
	refs[id] = remote

	dep := Dependency{GitHub: slug, Constraint: "*"}
	w := want{}
	if ref != "" && ref != "latest" {
		if v := parseSemver(ref); v != nil {
			// An exact release was named, so it has to exist.
			w.min = v
			sel, err := w.pick(id, remote)
			if err != nil {
				return Dependency{}, "", nil, err
			}
			if sel.version != v.String() {
				return Dependency{}, "", nil, &PkgError{"E503", fmt.Sprintf("%s has no release %s; %s", id, v, remote.describeReleases())}
			}
		} else {
			w.rev, dep.Rev = ref, ref
		}
	}
	sel, skipped, err := w.pickUsable(id, slug, remote, false)
	if err != nil {
		return Dependency{}, "", nil, err
	}
	if sel.version != "" {
		dep.Constraint = sel.version
	}
	dir, _, err := ensureCached(id, slug, sel.commit, "", false)
	if err != nil {
		return Dependency{}, "", nil, err
	}
	m, err := LoadManifest(filepath.Join(dir, "clank.pkg"))
	if err != nil {
		return Dependency{}, "", nil, &PkgError{"E508", fmt.Sprintf("%s at %s: %s", id, shortCommit(sel.commit), err)}
	}
	dep.Package = m.Name
	return dep, id, skipped, nil
}

// findBySource returns the import name under which deps declares a source.
func findBySource(deps map[string]Dependency, manifestPath, id string) (string, bool) {
	for _, dep := range sortedDeps(deps) {
		got := ""
		switch {
		case dep.GitHub != "":
			got = packageID(dep.GitHub)
		case dep.Path != "":
			got = "path:" + filepath.ToSlash(resolveDepPath(filepath.Dir(manifestPath), dep.Path))
		}
		if got == id {
			return dep.Name, true
		}
	}
	return "", false
}

// ── pkg remove ──

// PkgRemoveResult is the result of a pkg remove.
type PkgRemoveResult struct {
	Name    string
	Section string
	Changes []PkgChange
	Warning string // set when clank.lock could not be updated
}

// PkgRemove removes a dependency from clank.pkg, and from clank.lock
// whatever only it needed. Without dev, [deps] is searched first.
func PkgRemove(name string, dev bool, dir string) (*PkgRemoveResult, error) {
	p, err := openProject(dir)
	if err != nil {
		return nil, err
	}
	if _, ok := p.manifest.Deps[name]; !ok {
		dev = true
	}
	if _, ok := p.manifest.DevDeps[name]; dev && !ok {
		var have []string
		have = append(append(have, sortedKeys(p.manifest.Deps)...), sortedKeys(p.manifest.DevDeps)...)
		msg := fmt.Sprintf("Dependency '%s' not found in clank.pkg", name)
		if len(have) > 0 {
			msg += " (it has " + strings.Join(have, ", ") + ")"
		}
		return nil, &PkgError{"E508", msg}
	}
	source := removeDepText(p.source, dev, name)
	result := &PkgRemoveResult{Name: name, Section: sectionName(dev)}

	r, err := p.resolver(source)
	var res *PackageResolution
	if err == nil {
		res, err = r.resolve()
	}
	if err != nil {
		// Another dependency may be unreachable; that must not make this
		// one impossible to remove.
		if werr := writeFileAtomic(p.manifestPath, []byte(source)); werr != nil {
			return nil, werr
		}
		result.Warning = fmt.Sprintf("clank.lock was not updated: %s", err)
		return result, nil
	}
	if _, err := p.save(source, res); err != nil {
		return nil, err
	}
	result.Changes = lockChanges(r.lock, res)
	return result, nil
}

// ── pkg install ──

// PkgInstallOptions configures a pkg install operation.
type PkgInstallOptions struct {
	Locked  bool // fail instead of changing clank.lock
	Offline bool // use only the cache
	Dir     string
}

// PkgInstallResult is the result of a pkg install.
type PkgInstallResult struct {
	Resolved    *PackageResolution
	LockChanged bool
	Changes     []PkgChange
	Clank       *ClankChange // what the project's `clank` field should say, if not what it does
}

// PkgInstall downloads everything the project needs, [dev-deps] included,
// and brings clank.lock up to date with clank.pkg. Versions that are already
// locked stay where they are.
func PkgInstall(opts PkgInstallOptions) (*PkgInstallResult, error) {
	p, err := openProject(opts.Dir)
	if err != nil {
		return nil, err
	}
	var r *resolver
	if opts.Locked {
		r, err = newResolver(p.manifestPath, p.manifest)
	} else {
		r, err = p.resolver(p.source)
	}
	if err != nil {
		return nil, err
	}
	r.locked = opts.Locked
	r.offline = r.offline || opts.Offline
	res, err := r.resolve()
	if err != nil {
		return nil, err
	}
	result := &PkgInstallResult{Resolved: res, Changes: lockChanges(r.lock, res)}
	_, result.Clank = stateClank(p.source, p.manifest, res)
	if opts.Locked {
		if r.lockErr != nil {
			return nil, r.lockErr
		}
		if r.lock != nil && SerializeLockfile(r.lock) != SerializeLockfile(res.lockfile()) {
			return nil, &PkgError{"E507", "clank.lock is out of date: it doesn't match what clank.pkg needs. Run `clank pkg install` without --locked"}
		}
		return result, nil
	}
	result.LockChanged, err = p.save(p.source, res)
	return result, err
}

// ── pkg update ──

// PkgUpdateResult is the result of a pkg update.
type PkgUpdateResult struct {
	Changes []PkgChange
	Newer   []NewerMajor     // releases an update won't cross into by itself
	Skipped []SkippedRelease // releases that need a newer Clank
	Kept    []KeptBack       // dependencies not updated, because what they need isn't usable
	Clank   *ClankChange     // set when the project's own `clank` field changed
}

// KeptBack is a dependency that an update left alone.
type KeptBack struct {
	Name   string
	Reason string
}

// NewerMajor is a release with a higher major version than the one in use.
type NewerMajor struct {
	Name    string
	GitHub  string
	Version string
}

// PkgUpdate moves the project's own GitHub dependencies (or just the named
// one) to the newest release with the same major version, and dependencies
// without a version to the newest release or commit. The new minimums are
// written to clank.pkg, so it and clank.lock keep saying the same thing.
func PkgUpdate(name string, dir string) (*PkgUpdateResult, error) {
	p, err := openProject(dir)
	if err != nil {
		return nil, err
	}
	if name != "" {
		dep, ok := p.manifest.Deps[name]
		if !ok {
			dep, ok = p.manifest.DevDeps[name]
		}
		if !ok {
			return nil, &PkgError{"E508", fmt.Sprintf("Dependency '%s' is not declared in clank.pkg. Only the project's own dependencies can be updated; to raise a package that something else depends on, add it with `clank pkg add`", name)}
		}
		if dep.GitHub == "" {
			return nil, &PkgError{"E508", fmt.Sprintf("Dependency '%s' is a local path, so it is always current", name)}
		}
	}
	names := map[string]bool{name: true}
	if name == "" {
		names = map[string]bool{}
		for _, deps := range []map[string]Dependency{p.manifest.Deps, p.manifest.DevDeps} {
			for _, dep := range deps {
				if dep.GitHub != "" {
					names[dep.Name] = true
				}
			}
		}
	}
	refs := map[string]*remoteRefs{}
	up, err := p.planUpdate(names, name == "", refs)
	if ErrorCode(err) == "E509" && name == "" {
		up, err = p.updateAround(names, refs)
	}
	if err != nil {
		return nil, err
	}
	source, clank := stateClank(up.source, up.r.manifest, up.res)
	if _, err := p.save(source, up.res); err != nil {
		return nil, err
	}
	up.result.Clank = clank
	up.result.Changes = lockChanges(up.r.lock, up.res)
	return up.result, nil
}

// updateAround updates as many of names as it can when something that an
// update brings along needs a newer Clank. It leaves out one dependency after
// another, each time one that makes a difference to the error, so that those
// which have to move together still do.
func (p *project) updateAround(names map[string]bool, refs map[string]*remoteRefs) (*plannedUpdate, error) {
	without := func(name string) (*plannedUpdate, error) {
		delete(names, name)
		defer func() { names[name] = true }()
		return p.planUpdate(names, false, refs)
	}
	var kept []KeptBack
	up, err := p.planUpdate(names, false, refs)
	for ErrorCode(err) == "E509" {
		culprit := ""
		for _, n := range sortedKeys(names) {
			_, e := without(n)
			if e == nil {
				culprit = n
				break
			}
			if culprit == "" && ErrorCode(e) == "E509" && e.Error() != err.Error() {
				culprit = n
			}
		}
		if culprit == "" {
			return nil, err
		}
		delete(names, culprit)
		kept = append(kept, KeptBack{culprit, err.Error()})
		up, err = p.planUpdate(names, false, refs)
	}
	if err != nil {
		return nil, err
	}
	// With several causes, one may have been left out for another's fault.
	var still []KeptBack
	for _, k := range kept {
		names[k.Name] = true
		if again, err := p.planUpdate(names, false, refs); err == nil {
			up = again
		} else {
			delete(names, k.Name)
			still = append(still, k)
		}
	}
	up.result.Kept = still
	return up, nil
}

// plannedUpdate is a resolved update that is not written yet.
type plannedUpdate struct {
	source string
	r      *resolver
	res    *PackageResolution
	result *PkgUpdateResult
}

// planUpdate works out an update of the dependencies in names; all says that
// whatever they need may move too. refs keeps what GitHub said between calls.
func (p *project) planUpdate(names map[string]bool, all bool, refs map[string]*remoteRefs) (*plannedUpdate, error) {
	r, err := p.resolver(p.source)
	if err != nil {
		return nil, err
	}
	r.refreshAll = all
	r.refs = refs

	result := &PkgUpdateResult{}
	source := p.source
	for _, dev := range []bool{false, true} {
		deps := p.manifest.Deps
		if dev {
			deps = p.manifest.DevDeps
		}
		for _, dep := range sortedDeps(deps) {
			if dep.GitHub == "" || !names[dep.Name] {
				continue
			}
			if err := checkDependency(p.manifest.Name, dep); err != nil {
				return nil, err
			}
			id := packageID(dep.GitHub)
			r.refresh[id] = true
			if !dep.HasVersion() {
				continue
			}
			remote, err := r.remote(id, dep.GitHub)
			if err != nil {
				return nil, err
			}
			current := parseSemver(dep.Constraint)
			releases := remote.releases()
			var newer []release
			for _, rel := range releases {
				if rel.version.Major == current.Major && compareSemver(rel.version, *current) > 0 {
					newer = append(newer, rel)
				}
			}
			best, skipped, err := newestUsable(id, dep.GitHub, newer, r.offline)
			if err != nil {
				return nil, err
			}
			if skipped != nil {
				result.Skipped = append(result.Skipped, *skipped)
			}
			if best != nil {
				dep.Constraint = best.version.String()
				source = setDepText(source, dev, dep)
			}
			if n := len(releases); n > 0 && releases[n-1].version.Major > current.Major {
				result.Newer = append(result.Newer, NewerMajor{dep.Name, dep.GitHub, releases[n-1].version.String()})
			}
		}
	}
	if r.manifest, err = ParseManifest(source, p.manifestPath); err != nil {
		return nil, err
	}
	res, err := r.resolve()
	if err != nil {
		return nil, err
	}
	for _, id := range sortedKeys(r.skipped) {
		result.Skipped = append(result.Skipped, *r.skipped[id])
	}
	return &plannedUpdate{source, r, res, result}, nil
}

// ── Lock changes ──

// PkgChange is one difference between two lock files. Old is empty for an
// addition, New for a removal. Both read like "1.2.0" or "main (1a2b3c4)".
type PkgChange struct {
	ID   string
	Name string
	Old  string
	New  string
}

func (p LockPackage) describe() string {
	switch {
	case p.Version != "":
		return p.Version
	case p.Rev != "" && p.Rev != p.Commit:
		return fmt.Sprintf("%s (%s)", p.Rev, shortCommit(p.Commit))
	}
	return shortCommit(p.Commit)
}

func lockChanges(old *Lockfile, res *PackageResolution) []PkgChange {
	before := map[string]LockPackage{}
	if old != nil {
		before = old.Packages
	}
	after := res.lockfile().Packages
	var out []PkgChange
	for _, id := range sortedKeys(after) {
		was, had := before[id]
		switch now := after[id]; {
		case !had:
			out = append(out, PkgChange{id, now.Name, "", now.describe()})
		case was.Commit != now.Commit || was.describe() != now.describe():
			out = append(out, PkgChange{id, now.Name, was.describe(), now.describe()})
		}
	}
	for _, id := range sortedKeys(before) {
		if _, still := after[id]; !still {
			out = append(out, PkgChange{id, before[id].Name, before[id].describe(), ""})
		}
	}
	return out
}

// ── pkg versions ──

// PkgVersionsResult lists what a repository offers.
type PkgVersionsResult struct {
	GitHub   string
	Releases []string // newest first
	Head     string   // default-branch commit
	InUse    string   // locked version or commit, when the project uses it
}

// PkgVersions lists a repository's releases. target is a GitHub address or
// the import name of one of the project's dependencies.
func PkgVersions(target, dir string) (*PkgVersionsResult, error) {
	p, projectErr := openProject(dir)
	if ErrorCode(projectErr) == "E509" {
		return nil, projectErr
	}
	slug := ""
	if projectErr == nil {
		dep, ok := p.manifest.Deps[target]
		if !ok {
			dep = p.manifest.DevDeps[target]
		}
		slug = dep.GitHub
	}
	if slug == "" {
		var err error
		if slug, _, err = NormalizeGitHubTarget(target); err != nil {
			return nil, &PkgError{"E508", fmt.Sprintf("%q is neither user/repo nor a GitHub dependency of this project", target)}
		}
	}
	if offlineEnv() {
		return nil, &PkgError{"E502", "listing versions needs the network, and CLANK_OFFLINE is set"}
	}
	refs, err := fetchRefs(slug)
	if err != nil {
		return nil, err
	}
	result := &PkgVersionsResult{GitHub: slug, Head: refs.head}
	releases := refs.releases()
	for i := len(releases) - 1; i >= 0; i-- {
		result.Releases = append(result.Releases, releases[i].version.String())
	}
	if projectErr == nil {
		if lock, _ := ReadLockfile(lockPathFor(p.manifestPath)); lock != nil {
			if locked, ok := lock.Packages[packageID(slug)]; ok {
				result.InUse = locked.describe()
			}
		}
	}
	return result, nil
}

// FetchGitHub downloads a repository into the cache and returns its root.
// version may be empty or "latest" (newest release, or the default branch
// when there are none), a release, or a tag, branch or commit.
func FetchGitHub(slug, version string) (string, error) {
	if err := checkSlug(slug); err != nil {
		return "", err
	}
	id := packageID(slug)
	if offlineEnv() {
		return "", &PkgError{"E502", fmt.Sprintf("fetching %s needs the network, and CLANK_OFFLINE is set", id)}
	}
	refs, err := fetchRefs(slug)
	if err != nil {
		return "", err
	}
	w := want{}
	if version != "" && version != "latest" {
		if v := parseSemver(version); v != nil && refs.lookup(version) == "" {
			w.min = v
		} else {
			w.rev = version
		}
	}
	sel, err := w.pick(id, refs)
	if err != nil {
		return "", err
	}
	if w.min != nil && sel.version != w.min.String() {
		return "", &PkgError{"E503", fmt.Sprintf("%s has no release %s; %s", id, w.min, refs.describeReleases())}
	}
	dir, _, err := ensureCached(id, slug, sel.commit, "", false)
	return dir, err
}
