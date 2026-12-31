package pkg

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// A manifest's `clank` field is one version: the Clank the package was
// written for, and so the oldest it can be expected to work with. An older
// Clank refuses the package. A newer one always accepts it, because most
// changes to the language don't affect most packages; only when a package
// turns out not to compile does its age get a mention (AgeNote).

var clankFieldRe = regexp.MustCompile(`^(>=\s*)?v?\d+\.\d+\.\d+$`)

// minClank reads a `clank` field. It is lenient, because a package that is
// already published can't be corrected by those who use it: ">= 0.2.0" (which
// `pkg init` used to write), "0.2" and ranges give their lower bound, and an
// upper bound is ignored. It returns nil when no minimum can be made out.
func minClank(field string) *semver {
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "<") {
			continue
		}
		part = strings.TrimSpace(strings.TrimLeft(part, "^~>="))
		if part == "" {
			continue
		}
		for strings.Count(part, ".") < 2 {
			part += ".0"
		}
		if v := parseSemver(part); v != nil {
			return v
		}
	}
	return nil
}

// checkClankField rejects, in a project's own manifest, what minClank merely
// tolerates in other people's.
func checkClankField(m *Manifest) error {
	if m.Clank == "" || clankFieldRe.MatchString(m.Clank) {
		return nil
	}
	suggested := minClank(m.Clank)
	if suggested == nil {
		suggested = parseSemver(ClankVersion)
	}
	if suggested == nil {
		suggested = &semver{0, 3, 0}
	}
	return &PkgError{"E508", fmt.Sprintf(
		"clank = \"%s\" in the clank.pkg of %s is not supported. Write the one full version the code was written for, such as \"%s\": it means that version or any later one, so ranges aren't needed",
		m.Clank, m.Name, suggested)}
}

// needsNewerClank returns the Clank version m asks for when the running one
// is older, and nil when m can be used. Development builds can use anything.
func needsNewerClank(m *Manifest) *semver {
	running, needed := parseSemver(ClankVersion), minClank(m.Clank)
	if running == nil || needed == nil || compareSemver(*needed, *running) <= 0 {
		return nil
	}
	return needed
}

// CheckClank reports an error when a project needs a newer Clank than this.
func CheckClank(m *Manifest) error {
	if needed := needsNewerClank(m); needed != nil {
		return &PkgError{"E509", fmt.Sprintf("%s needs Clank %s or later, and this is Clank %s. Update it with `clank update`",
			m.Name, needed, parseSemver(ClankVersion))}
	}
	return nil
}

// checkPackageClank is CheckClank for a package the project depends on.
func (r *resolver) checkPackageClank(p *ResolvedDep) error {
	needed := needsNewerClank(p.Manifest)
	if needed == nil {
		return nil
	}
	// Name whoever is responsible for this version: another package, or
	// nobody when it is the project's own choice.
	var highest *semver
	by := ""
	for i, q := range r.reqs[p.ID] {
		if q.root && q.dep.Rev != "" {
			by = ""
			break
		}
		var min *semver
		if q.dep.HasVersion() {
			min = parseSemver(q.dep.Constraint)
		}
		if i > 0 && (min == nil || (highest != nil && compareSemver(*min, *highest) < 0)) {
			continue
		}
		highest, by = min, ""
		if !q.root {
			by = fmt.Sprintf(" (which %s depends on)", q.by)
		}
	}
	msg := fmt.Sprintf("%s %s%s needs Clank %s or later, and this is Clank %s. Update it with `clank update`",
		p.Name, p.Version, by, needed, parseSemver(ClankVersion))
	if p.Commit != "" && by == "" {
		msg += fmt.Sprintf(", or use an older release of the package (`clank pkg versions %s` lists them)", strings.TrimPrefix(p.ID, "github.com/"))
	}
	return &PkgError{"E509", msg}
}

// SkippedRelease is a package's newest release when it was passed over for
// needing a newer Clank.
type SkippedRelease struct {
	Name    string
	Version string
	Clank   string // the version it needs
}

// newestUsable returns the newest of releases (sorted oldest first) that this
// Clank can use, or nil if there is none, and the newest one if it had to be
// skipped.
func newestUsable(id, slug string, releases []release, offline bool) (*release, *SkippedRelease, error) {
	var skipped *SkippedRelease
	for i := len(releases) - 1; i >= 0; i-- {
		rel := &releases[i]
		if parseSemver(ClankVersion) == nil {
			return rel, nil, nil // a development build needs no download to know
		}
		dir, _, err := ensureCached(id, slug, rel.commit, "", offline)
		if errors.As(err, &notAPackage{}) && skipped != nil {
			continue // a tag from before the repository was a package
		}
		if err != nil {
			return nil, nil, err
		}
		m, err := LoadManifest(manifestIn(dir))
		if err != nil && skipped != nil {
			continue
		}
		if err != nil {
			return rel, skipped, nil // reported, with its context, when it is used
		}
		needed := needsNewerClank(m)
		if needed == nil {
			return rel, skipped, nil
		}
		if skipped == nil {
			skipped = &SkippedRelease{m.Name, rel.version.String(), needed.String()}
		}
	}
	return nil, skipped, nil
}

// neededClank is the newest `clank` among the packages a project's users get
// with it: the project can't work with anything older.
func (r *PackageResolution) neededClank() (needed *semver, by string) {
	for _, p := range r.Packages {
		if p.Dev {
			continue
		}
		if v := minClank(p.Manifest.Clank); v != nil && (needed == nil || compareSemver(*v, *needed) > 0) {
			needed, by = v, p.Name+" "+p.Version
		}
	}
	return needed, by
}

// properClank returns what a project's `clank` field should be raised or set
// to, and why, or nil when it is right as it is.
func properClank(m *Manifest, res *PackageResolution) (v *semver, why string) {
	declared := minClank(m.Clank)
	if declared == nil {
		return parseSemver(ClankVersion), "the version it is written with"
	}
	if needed, by := res.neededClank(); needed != nil && compareSemver(*needed, *declared) > 0 {
		return needed, by + " needs it"
	}
	return nil, ""
}

// ClankChange is a new value for a project's `clank` field.
type ClankChange struct {
	Version string
	Why     string
}

// stateClank updates the `clank` field in a manifest's text when needed.
func stateClank(source string, m *Manifest, res *PackageResolution) (string, *ClankChange) {
	v, why := properClank(m, res)
	if v == nil {
		return source, nil
	}
	return setClankText(source, v.String()), &ClankChange{v.String(), why}
}

// WrittenFor returns the Clank version a package was written for, or "" when
// it doesn't say.
func (p *ResolvedDep) WrittenFor() string {
	if v := minClank(p.Manifest.Clank); v != nil {
		return v.String()
	}
	return ""
}

// AgeNote explains why a package may not compile: it was written for an
// earlier Clank. It returns "" when that can't be the reason, which includes
// packages from the same minor version.
func (p *ResolvedDep) AgeNote() string {
	running := parseSemver(ClankVersion)
	if running == nil {
		return ""
	}
	since := "doesn't say which Clank version it was written for"
	if v := minClank(p.Manifest.Clank); v != nil {
		if (v.Major == running.Major && v.Minor == running.Minor) || compareSemver(*v, *running) > 0 {
			return ""
		}
		since = fmt.Sprintf("was written for Clank %s", v)
	}
	note := fmt.Sprintf("%s %s %s, and this is Clank %s, so a change in the language may be the cause.", p.Name, p.Version, since, running)
	if p.Commit == "" {
		return note + " Update the package's code, then the `clank` version in its clank.pkg"
	}
	return note + fmt.Sprintf(" See if it has a newer release: `clank pkg versions %s`", strings.TrimPrefix(p.ID, "github.com/"))
}
