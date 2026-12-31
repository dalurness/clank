package pkg

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ── Find manifest ──

// FindManifest walks up the directory tree looking for a clank.pkg file.
func FindManifest(startDir string) string {
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return ""
	}
	for {
		candidate := filepath.Join(dir, "clank.pkg")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// LoadManifest reads and parses a clank.pkg file.
func LoadManifest(manifestPath string) (*Manifest, error) {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	return ParseManifest(string(data), manifestPath)
}

// ── Module discovery ──

// DiscoverPackageFiles returns the sorted list of .clk files under a
// package's src/ directory, recursively. Internal subdirectory structure
// is invisible to consumers — the whole set contributes to one flat
// package namespace. Returns an empty slice if there's no src/ dir.
func DiscoverPackageFiles(packageDir string) []string {
	srcDir := filepath.Join(packageDir, "src")
	if _, err := os.Stat(srcDir); os.IsNotExist(err) {
		return nil
	}
	var files []string
	walkPackageFiles(srcDir, &files)
	return files
}

func walkPackageFiles(dir string, out *[]string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		fullPath := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			walkPackageFiles(fullPath, out)
		} else if strings.HasSuffix(entry.Name(), ".clk") {
			*out = append(*out, fullPath)
		}
	}
}

// ── Resolved graph ──

// ResolvedDep is one package in the resolved graph.
type ResolvedDep struct {
	ID       string            // "github.com/owner/repo", or "path:<absolute dir>"
	Name     string            // the package's own name
	Version  string            // release version, or the manifest's version when it isn't a tagged release
	Commit   string            // empty for path dependencies
	Rev      string            // tag, branch or commit asked for with `rev`
	Path     string            // absolute path to the package root
	Origin   string            // how it was declared: "path:../x" or "github.com/owner/repo"
	Files    []string          // absolute paths to every .clk file under src/
	Imports  map[string]string // the package's own dependencies: import name → ID
	Dev      bool              // needed only through the project's [dev-deps]
	Manifest *Manifest
	hash     string
	release  bool // Version came from a release tag
}

// PackageResolution is everything a project's manifest resolves to.
type PackageResolution struct {
	Root     string            // directory holding the project's clank.pkg
	Packages []ResolvedDep     // breadth-first from the project's direct dependencies
	Imports  map[string]string // the project's own dependencies: import name → ID
	DevOnly  map[string]bool   // [dev-deps] import names left out of Imports
}

// Find returns the package with the given ID, or nil.
func (r *PackageResolution) Find(id string) *ResolvedDep {
	for i := range r.Packages {
		if r.Packages[i].ID == id {
			return &r.Packages[i]
		}
	}
	return nil
}

func (r *PackageResolution) lockfile() *Lockfile {
	lock := &Lockfile{LockVersion: currentLockVersion, Packages: map[string]LockPackage{}}
	for _, p := range r.Packages {
		if p.Commit == "" {
			continue
		}
		version := ""
		if p.release {
			version = p.Version
		}
		lock.Packages[p.ID] = LockPackage{
			Name: p.Name, Version: version, Rev: p.Rev, Commit: p.Commit,
			Hash: p.hash, Deps: p.Imports, Dev: p.Dev,
		}
	}
	return lock
}

// ResolvePackages resolves a project from clank.lock without changing it.
// Locked packages missing from the cache are downloaded. It fails when the
// manifest asks for something the lock file doesn't cover.
func ResolvePackages(manifestPath string, includeDev bool) (*PackageResolution, error) {
	return resolveLocked(manifestPath, includeDev, false, false)
}

// ResolveCached is ResolvePackages without any network access, for reading
// packages rather than running them: they may need a newer Clank.
func ResolveCached(manifestPath string, includeDev bool) (*PackageResolution, error) {
	return resolveLocked(manifestPath, includeDev, true, true)
}

func resolveLocked(manifestPath string, includeDev, offline, anyClank bool) (*PackageResolution, error) {
	m, err := LoadManifest(manifestPath)
	if err != nil {
		return nil, err
	}
	r, err := newResolver(manifestPath, m)
	if err != nil {
		return nil, err
	}
	r.locked = true
	r.anyClank = anyClank
	r.includeDev = includeDev
	r.offline = r.offline || offline
	return r.resolve()
}

// ── Resolver ──

// selection is the commit chosen for one repository.
type selection struct {
	version  string // set when chosen by release tag
	rev      string // set when chosen by `rev`
	commit   string
	hash     string // from clank.lock until fetched, then verified
	dir      string
	manifest *Manifest
}

// requirement is one package's demand on a repository.
type requirement struct {
	by   string // who asks, for messages
	root bool   // asked by the project itself
	dep  Dependency
}

type resolver struct {
	manifestPath string
	manifest     *Manifest
	lock         *Lockfile
	lockErr      error           // why there is no usable lock file
	locked       bool            // only use what clank.lock says
	includeDev   bool            // follow [dev-deps]
	offline      bool            // never touch the network
	anyClank     bool            // accept packages that need a newer Clank
	refresh      map[string]bool // IDs to choose again instead of keeping the locked commit
	refreshAll   bool

	refs     map[string]*remoteRefs
	skipped  map[string]*SkippedRelease // releases passed over, by package ID
	selected map[string]*selection

	// Rebuilt on every pass over the graph.
	reqs     map[string][]requirement
	unmet    map[string]error // repositories with no usable choice so far
	packages map[string]*ResolvedDep
	order    []string
}

func newResolver(manifestPath string, m *Manifest) (*resolver, error) {
	manifestPath, err := filepath.Abs(manifestPath)
	if err != nil {
		return nil, err
	}
	r := &resolver{
		manifestPath: manifestPath, manifest: m, includeDev: true, offline: offlineEnv(),
		refresh: map[string]bool{}, refs: map[string]*remoteRefs{},
		skipped: map[string]*SkippedRelease{}, selected: map[string]*selection{},
	}
	r.lock, r.lockErr = ReadLockfile(lockPathFor(manifestPath))
	return r, nil
}

// resolve walks the graph, choosing one commit per repository, until the
// choices are stable. Each repository gets the highest of the minimum
// versions asked for (minimal version selection), so adding a package never
// moves another one further than something actually needs. A dependency
// without a version goes along with whatever the others ask for.
func (r *resolver) resolve() (*PackageResolution, error) {
	const maxPasses = 100
	if err := CheckClank(r.manifest); err != nil && !r.anyClank {
		return nil, err
	}
	for pass := 0; pass < maxPasses; pass++ {
		r.reqs = map[string][]requirement{}
		r.unmet = map[string]error{}
		r.packages = map[string]*ResolvedDep{}
		r.order = nil
		r.requireDirect(r.manifest.Deps)
		r.requireDirect(r.manifest.DevDeps)

		root := filepath.Dir(r.manifestPath)
		imports, err := r.visitDeps(r.manifest.Name, true, r.manifest.Deps, root, []string{root})
		if err != nil {
			return nil, err
		}
		devImports := map[string]string{}
		if r.includeDev {
			if devImports, err = r.visitDeps(r.manifest.Name, true, r.manifest.DevDeps, root, []string{root}); err != nil {
				return nil, err
			}
		}
		stable, err := r.settle(pass)
		if err != nil {
			return nil, err
		}
		if stable {
			return r.finish(root, imports, devImports)
		}
	}
	return nil, &PkgError{"E501", "could not settle on a set of package versions: the packages' requirements keep changing each other"}
}

// requireDirect notes the project's own requirements before anything is
// chosen, because its `rev` outranks everyone else's. Those of [dev-deps]
// count even when dev-deps are not followed: the lock file was written with
// them in mind.
func (r *resolver) requireDirect(deps map[string]Dependency) {
	for _, dep := range sortedDeps(deps) {
		if dep.GitHub != "" && checkDependency(r.manifest.Name, dep) == nil {
			id := packageID(dep.GitHub)
			r.reqs[id] = append(r.reqs[id], requirement{by: r.manifest.Name, root: true, dep: dep})
		}
	}
}

// visitDeps follows one manifest's dependencies and returns its import map.
// stack is the chain of path dependencies being visited.
func (r *resolver) visitDeps(by string, root bool, deps map[string]Dependency, dir string, stack []string) (map[string]string, error) {
	imports := map[string]string{}
	for _, dep := range sortedDeps(deps) {
		if err := checkDependency(by, dep); err != nil {
			return nil, err
		}
		var id string
		var err error
		if dep.Path != "" {
			id, err = r.visitPath(dep, dir, stack)
		} else {
			id = packageID(dep.GitHub)
			if !root {
				r.reqs[id] = append(r.reqs[id], requirement{by: by, dep: dep})
			}
			err = r.visitGitHub(id, dep, stack)
		}
		if err != nil {
			return nil, err
		}
		if r.packages[id] == nil {
			continue // settle reports it, if it still matters by then
		}
		if got := r.packages[id].Name; got != dep.Package {
			return nil, &PkgError{"E508", fmt.Sprintf(
				"%s declares a dependency on '%s', but the package at %s calls itself '%s'. Write `%s`, or `%s as %s` to keep using the other name",
				by, dep.Package, r.packages[id].Origin, got, got, got, dep.Name)}
		}
		imports[dep.Name] = id
	}
	return imports, nil
}

func (r *resolver) visitPath(dep Dependency, dir string, stack []string) (string, error) {
	path, err := filepath.Abs(resolveDepPath(dir, dep.Path))
	if err != nil {
		return "", err
	}
	id := "path:" + filepath.ToSlash(path)
	for _, parent := range stack {
		if parent == path {
			return "", &PkgError{"E505", fmt.Sprintf("Circular dependency detected: %s at %s", dep.Name, path)}
		}
	}
	if _, seen := r.packages[id]; seen {
		return id, nil
	}
	m, err := LoadManifest(filepath.Join(path, "clank.pkg"))
	if os.IsNotExist(err) {
		return "", &PkgError{"E502", fmt.Sprintf("Dependency '%s' not found: no clank.pkg at %s", dep.Name, path)}
	}
	if err != nil {
		return "", err
	}
	p := &ResolvedDep{
		ID: id, Name: m.Name, Version: m.Version, Manifest: m, Path: path,
		Files: DiscoverPackageFiles(path), Origin: "path:" + filepath.ToSlash(dep.Path),
	}
	r.packages[id] = p
	r.order = append(r.order, id)
	next := append(append([]string{}, stack...), path)
	p.Imports, err = r.visitDeps(m.Name, false, m.Deps, path, next)
	return id, err
}

func (r *resolver) visitGitHub(id string, dep Dependency, stack []string) error {
	if _, seen := r.packages[id]; seen || r.unmet[id] != nil {
		return nil
	}
	if r.selected[id] == nil {
		sel, err := r.firstChoice(id)
		if mayPass(err) {
			r.unmet[id] = err
			return nil
		}
		if err != nil {
			return err
		}
		r.selected[id] = sel
	}
	sel := r.selected[id]
	if sel.manifest == nil {
		dir, hash, err := ensureCached(id, dep.GitHub, sel.commit, sel.hash, r.offline)
		if err != nil {
			return err
		}
		m, err := LoadManifest(filepath.Join(dir, "clank.pkg"))
		if err != nil {
			return &PkgError{"E508", fmt.Sprintf("%s at %s: %s", id, shortCommit(sel.commit), err)}
		}
		if err := checkFetchedPathDeps(id, m); err != nil {
			return err
		}
		sel.dir, sel.hash, sel.manifest = dir, hash, m
	}
	m := sel.manifest
	p := &ResolvedDep{
		ID: id, Name: m.Name, Version: m.Version, Commit: sel.commit, Rev: sel.rev, Manifest: m,
		Path: sel.dir, Files: DiscoverPackageFiles(sel.dir), Origin: id, hash: sel.hash,
	}
	if sel.version != "" {
		p.Version, p.release = sel.version, true
	}
	r.packages[id] = p
	r.order = append(r.order, id)
	var err error
	p.Imports, err = r.visitDeps(m.Name+" "+p.Version, false, m.Deps, sel.dir, stack)
	return err
}

// mayPass reports whether an error can go away once more of the graph is
// known: whoever asks for the impossible version may itself be superseded.
func mayPass(err error) bool {
	code := ErrorCode(err)
	return err != nil && (code == "E501" || code == "E503")
}

// firstChoice picks a commit to go on with before all requirements are
// known.
func (r *resolver) firstChoice(id string) (*selection, error) {
	reqs := r.reqs[id]
	if !r.locked {
		w, err := combine(id, reqs)
		if err != nil {
			if w, err = combine(id, reqs[:1]); err != nil {
				return nil, err
			}
		}
		return r.choose(id, w, reqs)
	}
	if r.lock == nil {
		return nil, r.outOfDate(id, reqs)
	}
	p, ok := r.lock.Packages[id]
	if !ok {
		return nil, r.outOfDate(id, reqs)
	}
	// Don't download something the project itself has moved away from.
	var direct []requirement
	for _, q := range reqs {
		if q.root {
			direct = append(direct, q)
		}
	}
	if w, err := combine(id, direct); err == nil && (w != want{}) && !w.accepts(p.Version, p.Rev) {
		return nil, r.outOfDate(id, direct)
	}
	return &selection{version: p.Version, rev: p.Rev, commit: p.Commit, hash: p.Hash}, nil
}

// fits reports whether a chosen version or rev meets w. When dev-deps are
// not followed, the one who asked for a rev may be out of sight.
func (r *resolver) fits(w want, version, rev string) bool {
	return w.accepts(version, rev) || (!r.includeDev && w == want{})
}

// settle chooses again with the full set of requirements found in this
// pass, and reports whether that changed anything. Choosing afresh, rather
// than keeping whatever is still acceptable, keeps the order in which
// packages were visited out of the result, unless packages that require each
// other allow more than one stable answer.
func (r *resolver) settle(pass int) (stable bool, err error) {
	// Packages whose versions undo each other's requirements would go round
	// in circles. After this many passes versions only change when they
	// have to.
	const settleAfter = 20

	stable = true
	var problem error
	note := func(err error) {
		// A choice that is still changing may remove the problem.
		if problem == nil {
			problem = err
		}
	}
	for _, id := range sortedKeys(r.reqs) {
		old := r.selected[id]
		if old == nil && r.unmet[id] == nil {
			continue // a dev-dep that isn't followed
		}
		if old != nil && r.packages[id] == nil {
			continue // chosen in an earlier pass, not needed any more
		}
		w, err := combine(id, r.reqs[id])
		if err != nil {
			note(err)
			continue
		}
		fits := old != nil && r.fits(w, old.version, old.rev)
		if r.locked {
			if !fits {
				return false, r.outOfDate(id, r.reqs[id])
			}
			continue
		}
		if fits && pass >= settleAfter {
			continue
		}
		sel, err := r.choose(id, w, r.reqs[id])
		if mayPass(err) {
			note(err)
			continue
		}
		if err != nil {
			return false, err
		}
		if old != nil && sel.commit == old.commit && sel.version == old.version && sel.rev == old.rev {
			continue
		}
		r.selected[id] = sel
		stable = false
	}
	if stable && problem != nil {
		return false, problem
	}
	return stable, nil
}

// choose picks a commit that meets w: the locked one when it still fits,
// otherwise one looked up on GitHub.
func (r *resolver) choose(id string, w want, reqs []requirement) (*selection, error) {
	if r.lock != nil && !r.refreshAll && !r.refresh[id] {
		if p, ok := r.lock.Packages[id]; ok && w.accepts(p.Version, p.Rev) {
			return &selection{version: p.Version, rev: p.Rev, commit: p.Commit, hash: p.Hash}, nil
		}
	}
	refs, err := r.remote(id, reqs[0].dep.GitHub)
	if err != nil {
		return nil, err
	}
	sel, skipped, err := w.pickUsable(id, reqs[0].dep.GitHub, refs, r.offline)
	if skipped != nil {
		r.skipped[id] = skipped
	}
	return sel, err
}

func (r *resolver) remote(id, slug string) (*remoteRefs, error) {
	if refs := r.refs[id]; refs != nil {
		return refs, nil
	}
	if r.offline {
		return nil, &PkgError{"E502", fmt.Sprintf("choosing a version of %s needs the network, and downloading is off (--offline or CLANK_OFFLINE)", id)}
	}
	refs, err := fetchRefs(slug)
	if err != nil {
		return nil, err
	}
	r.refs[id] = refs
	return refs, nil
}

func (r *resolver) outOfDate(id string, reqs []requirement) error {
	if r.lockErr != nil {
		return r.lockErr
	}
	if r.lock == nil {
		return &PkgError{"E507", fmt.Sprintf("%s depends on %s, but the project has no clank.lock. Run `clank pkg install`", reqs[0].by, id)}
	}
	if p, ok := r.lock.Packages[id]; ok {
		unmet := reqs[0]
		for _, q := range reqs {
			if w, err := combine(id, []requirement{q}); err == nil && !w.accepts(p.Version, p.Rev) {
				unmet = q
				break
			}
		}
		have := p.Version
		if have == "" {
			have = "commit " + shortCommit(p.Commit)
		}
		return &PkgError{"E507", fmt.Sprintf("clank.lock is out of date: %s needs %s %s, but %s is locked. Run `clank pkg install`", unmet.by, id, describeWant(unmet.dep), have)}
	}
	return &PkgError{"E507", fmt.Sprintf("clank.lock is out of date: it has no entry for %s, which %s depends on. Run `clank pkg install`", id, reqs[0].by)}
}

func (r *resolver) finish(root string, imports, devImports map[string]string) (*PackageResolution, error) {
	res := &PackageResolution{Root: root, Imports: imports, DevOnly: map[string]bool{}}
	for name := range r.manifest.DevDeps {
		if _, both := imports[name]; both {
			continue
		}
		if !r.includeDev {
			res.DevOnly[name] = true
		}
	}

	// List breadth-first, project dependencies before dev-only ones.
	seen := map[string]bool{}
	var queue []string
	push := func(m map[string]string, dev bool) {
		for _, name := range sortedKeys(m) {
			if id := m[name]; !seen[id] {
				seen[id] = true
				r.packages[id].Dev = dev
				queue = append(queue, id)
			}
		}
	}
	drain := func(dev bool) {
		for len(queue) > 0 {
			p := r.packages[queue[0]]
			queue = queue[1:]
			res.Packages = append(res.Packages, *p)
			push(p.Imports, dev)
		}
	}
	push(imports, false)
	drain(false)
	push(devImports, true)
	drain(true)
	// Only now is it certain which versions are used.
	for i := range res.Packages {
		if err := r.checkPackageClank(&res.Packages[i]); err != nil && !r.anyClank {
			return nil, err
		}
	}
	for name, id := range devImports {
		if other, both := imports[name]; both && other != id {
			return nil, &PkgError{"E508", fmt.Sprintf("'%s' names two different packages in [deps] and [dev-deps]; rename one with `as`", name)}
		}
		imports[name] = id
	}
	return res, nil
}

// ── Requirements ──

// want is what a set of requirements adds up to: one exact rev, a minimum
// version, or (when both are empty) the newest release.
type want struct {
	rev string
	min *semver
}

// combine merges everyone's requirements on one repository. A `rev` in the
// project's own manifest overrides all others, as a way out of conflicts.
func combine(id string, reqs []requirement) (want, error) {
	var w want
	var by requirement // whose requirement w holds
	for _, q := range reqs {
		if q.root && q.dep.Rev != "" {
			return want{rev: q.dep.Rev}, nil
		}
	}
	for _, q := range reqs {
		if q.dep.Rev == "" && !q.dep.HasVersion() {
			continue
		}
		next := want{rev: q.dep.Rev}
		if q.dep.HasVersion() {
			next.min = parseSemver(q.dep.Constraint)
		}
		switch {
		case w == want{}:
			w, by = next, q
		case w.rev != next.rev || (w.min != nil && w.min.Major != next.min.Major):
			return want{}, &PkgError{"E501", fmt.Sprintf(
				"%s is needed in two incompatible versions:\n  %s needs %s\n  %s needs %s\nA program can use only one. Move one of them to a version that agrees, or set `rev` for %s in your own clank.pkg to choose for everyone",
				id, by.by, describeWant(by.dep), q.by, describeWant(q.dep), id)}
		case w.min != nil && compareSemver(*next.min, *w.min) > 0:
			w, by = next, q
		}
	}
	return w, nil
}

// accepts reports whether an already chosen version or rev meets w.
func (w want) accepts(version, rev string) bool {
	if w.rev != "" || rev != "" {
		return w.rev == rev
	}
	if w.min == nil {
		return true
	}
	v := parseSemver(version)
	return v != nil && v.Major == w.min.Major && compareSemver(*v, *w.min) >= 0
}

// pick chooses among what the repository offers.
func (w want) pick(id string, refs *remoteRefs) (*selection, error) {
	if w.rev != "" {
		commit := refs.lookup(w.rev)
		if commit == "" {
			return nil, &PkgError{"E503", fmt.Sprintf("%s has no tag, branch or full commit hash '%s'; %s", id, w.rev, refs.describeReleases())}
		}
		return &selection{rev: w.rev, commit: commit}, nil
	}
	releases := refs.releases()
	if w.min != nil {
		for _, rel := range releases {
			if rel.version.Major == w.min.Major && compareSemver(rel.version, *w.min) >= 0 {
				return &selection{version: rel.version.String(), commit: rel.commit}, nil
			}
		}
		return nil, &PkgError{"E503", fmt.Sprintf("%s has no release %s or later within major version %d; %s", id, w.min, w.min.Major, refs.describeReleases())}
	}
	if len(releases) > 0 {
		newest := releases[len(releases)-1]
		return &selection{version: newest.version.String(), commit: newest.commit}, nil
	}
	if refs.head == "" {
		return nil, &PkgError{"E502", fmt.Sprintf("%s is empty", id)}
	}
	return &selection{commit: refs.head}, nil
}

// pickUsable is pick, except that "the newest release" means the newest one
// this Clank can use. A minimum that somebody asked for is not second-guessed.
func (w want) pickUsable(id, slug string, refs *remoteRefs, offline bool) (*selection, *SkippedRelease, error) {
	if (w == want{}) {
		rel, skipped, err := newestUsable(id, slug, refs.releases(), offline)
		if err != nil {
			return nil, nil, err
		}
		if rel != nil {
			return &selection{version: rel.version.String(), commit: rel.commit}, skipped, nil
		}
		// None will do, or there are none: the newest gives the error.
	}
	sel, err := w.pick(id, refs)
	return sel, nil, err
}

func describeWant(dep Dependency) string {
	switch {
	case dep.Rev != "":
		return fmt.Sprintf("exactly '%s'", dep.Rev)
	case dep.HasVersion():
		return dep.Constraint + " or later"
	}
	return "any version"
}

// checkDependency rejects declarations that parse but can't be resolved.
func checkDependency(by string, dep Dependency) error {
	if dep.GitHub == "" && dep.Path == "" {
		return &PkgError{"E508", fmt.Sprintf(
			"dependency '%s' of %s doesn't say where to get it. Write `%s = { github = \"user/repo\", version = \"1.2.0\" }`, or run `clank pkg add user/repo`",
			dep.Name, by, dep.Name)}
	}
	if dep.GitHub == "" {
		return nil
	}
	if err := checkSlug(dep.GitHub); err != nil {
		return &PkgError{"E508", fmt.Sprintf("dependency '%s' of %s: %s", dep.Name, by, err)}
	}
	if dep.HasVersion() && parseSemver(dep.Constraint) == nil {
		return &PkgError{"E508", fmt.Sprintf(
			"dependency '%s' of %s has version \"%s\", which is not supported. Write one full version such as \"%s\": it means that version or any later one with the same major number, so ranges aren't needed. For a tag, branch or commit use `rev`",
			dep.Name, by, dep.Constraint, suggestVersion(dep.Constraint))}
	}
	return nil
}

// suggestVersion turns "1.2", "^1.2.0" or ">= 1.2, < 2" into "1.2.0".
func suggestVersion(constraint string) string {
	first, _, _ := strings.Cut(strings.TrimLeft(constraint, "^~>=< v"), ",")
	first = strings.TrimSpace(first)
	for strings.Count(first, ".") < 2 {
		first += ".0"
	}
	if parseSemver(first) == nil {
		return "1.2.0"
	}
	return first
}

// checkFetchedPathDeps rejects a downloaded package whose manifest declares a
// path dependency: the path exists only on its author's machine. Dev-deps
// are exempt because they are never followed for a dependency.
func checkFetchedPathDeps(id string, m *Manifest) error {
	for _, sub := range sortedDeps(m.Deps) {
		if sub.Path != "" {
			return &PkgError{"E502", fmt.Sprintf(
				"%s declares a path dependency %s = { path = %q }, which only resolves on its author's machine.\n"+
					"The package cannot be used from GitHub; its author should publish '%s' and depend on it with\n"+
					"  %s = { github = \"<user>/<repo>\", version = \"...\" }",
				id, sub.Name, sub.Path, sub.Name, sub.Name)}
		}
	}
	return nil
}

// resolveDepPath resolves a path dependency against baseDir, leaving
// absolute paths (e.g. "C:/lib" or "/home/x/lib") untouched. Manifests
// written with backslashes work on every system.
func resolveDepPath(baseDir, depPath string) string {
	depPath = filepath.FromSlash(strings.ReplaceAll(depPath, `\`, "/"))
	if filepath.IsAbs(depPath) {
		return filepath.Clean(depPath)
	}
	return filepath.Join(baseDir, depPath)
}
