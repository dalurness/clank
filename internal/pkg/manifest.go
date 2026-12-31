// Package pkg implements clank's package system: the clank.pkg manifest,
// GitHub and path dependencies, version selection, the clank.lock file and
// the machine-wide download cache.
package pkg

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Manifest represents a parsed clank.pkg file.
type Manifest struct {
	Name        string
	Version     string
	Entry       string
	Description string
	License     string
	Repository  string
	Authors     []string
	Clank       string
	Keywords    []string
	Deps        map[string]Dependency // preserves insertion order in Go 1.22+ but we use sorted keys
	DevDeps     map[string]Dependency
	Effects     map[string]bool
	Exports     []string
}

// Dependency is a single dependency declaration.
//
// A GitHub dependency asks for a minimum release (Constraint "1.2.0"), for
// one exact tag, branch or commit (Rev), or for neither, meaning the newest
// release — or the default branch when the repository has no releases.
type Dependency struct {
	Name       string // import name, as in `use &name`
	Package    string // the package's own name; differs from Name only when renamed with `as`
	Constraint string // minimum version "X.Y.Z", or "*" when none is stated
	Rev        string // exact tag, branch or commit (GitHub deps only)
	Path       string // local path dependency (empty if not local)
	GitHub     string // GitHub repo slug (empty if not GitHub dep)
}

// HasVersion reports whether the dependency states a minimum version.
func (d Dependency) HasVersion() bool {
	return d.Constraint != "" && d.Constraint != "*"
}

// PkgError is a structured error with an error code.
type PkgError struct {
	Code    string
	Message string
}

func (e *PkgError) Error() string {
	return e.Message
}

// notAPackage is the error for a repository without a clank.pkg.
type notAPackage struct{ *PkgError }

func (e notAPackage) Unwrap() error { return e.PkgError }

// ErrorCode returns the E5xx code carried by err, or "".
func ErrorCode(err error) string {
	var pe *PkgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

type section int

const (
	sectionRoot section = iota
	sectionDeps
	sectionDevDeps
	sectionEffects
	sectionExports
)

// ParseManifest parses a clank.pkg manifest from source text.
//
// A manifest meant for a newer Clank may hold fields this one doesn't know.
// It then yields just its name, version and `clank`, so that the reason given
// for not using it is the version and not the field.
func ParseManifest(source string, filePath string) (*Manifest, error) {
	m, err := parseManifest(source, filePath)
	if err != nil {
		if newer := skimManifest(source); newer.Name != "" && needsNewerClank(newer) != nil {
			return newer, nil
		}
	}
	return m, err
}

// skimManifest reads the fields that identify a package, whatever else the
// manifest contains.
func skimManifest(source string) *Manifest {
	m := &Manifest{}
	for _, raw := range strings.Split(source, "\n") {
		code, _ := splitComment(raw)
		if strings.HasPrefix(strings.TrimSpace(code), "[") {
			break
		}
		key, value, _ := strings.Cut(code, "=")
		value = strings.Trim(strings.TrimSpace(value), `"`)
		switch strings.TrimSpace(key) {
		case "name":
			m.Name = value
		case "version":
			m.Version = value
		case "clank":
			m.Clank = value
		}
	}
	return m
}

func parseManifest(source string, filePath string) (*Manifest, error) {
	lines := strings.Split(source, "\n")
	sec := sectionRoot

	m := &Manifest{
		Authors:  []string{},
		Keywords: []string{},
		Deps:     make(map[string]Dependency),
		DevDeps:  make(map[string]Dependency),
		Effects:  make(map[string]bool),
		Exports:  []string{},
	}

	for i, raw := range lines {
		lineNum := i + 1

		code, _ := splitComment(raw)
		line := strings.TrimSpace(code)
		if line == "" {
			continue
		}

		// Section header
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			name := strings.TrimSpace(line[1 : len(line)-1])
			switch name {
			case "deps":
				sec = sectionDeps
			case "dev-deps":
				sec = sectionDevDeps
			case "effects":
				sec = sectionEffects
			case "exports":
				sec = sectionExports
			default:
				return nil, &PkgError{"E508", fmt.Sprintf("Unknown section [%s] at line %d", name, lineNum)}
			}
			continue
		}

		// Key = value
		eqIdx := strings.Index(line, "=")
		if eqIdx < 0 {
			return nil, &PkgError{"E508", fmt.Sprintf("Expected key = value at line %d: %s", lineNum, line)}
		}

		key := strings.TrimSpace(line[:eqIdx])
		valueRaw := strings.TrimSpace(line[eqIdx+1:])

		switch sec {
		case sectionRoot:
			if err := parseRootField(m, key, valueRaw, lineNum); err != nil {
				return nil, err
			}
		case sectionDeps:
			if err := addDep(m.Deps, key, valueRaw, lineNum); err != nil {
				return nil, err
			}
		case sectionDevDeps:
			if err := addDep(m.DevDeps, key, valueRaw, lineNum); err != nil {
				return nil, err
			}
		case sectionEffects:
			val, err := parseBool(valueRaw, key, lineNum)
			if err != nil {
				return nil, err
			}
			m.Effects[key] = val
		case sectionExports:
			if key == "modules" {
				list, err := parseList(valueRaw, lineNum)
				if err != nil {
					return nil, err
				}
				m.Exports = list
			} else {
				return nil, &PkgError{"E508", fmt.Sprintf("Unknown exports field '%s' at line %d", key, lineNum)}
			}
		}
	}

	// Validate required fields
	if filePath == "" {
		filePath = "clank.pkg"
	}
	if m.Name == "" {
		return nil, &PkgError{"E508", fmt.Sprintf("Missing required field 'name' in %s", filePath)}
	}
	if m.Version == "" {
		return nil, &PkgError{"E508", fmt.Sprintf("Missing required field 'version' in %s", filePath)}
	}

	// Validate name format
	if !nameRe.MatchString(m.Name) {
		return nil, &PkgError{"E508", fmt.Sprintf("Invalid package name '%s': must match [a-z][a-z0-9-]* (max 64 chars)", m.Name)}
	}
	if len(m.Name) > 64 {
		return nil, &PkgError{"E508", fmt.Sprintf("Package name '%s' exceeds 64 character limit", m.Name)}
	}

	return m, nil
}

func parseRootField(m *Manifest, key, valueRaw string, lineNum int) error {
	switch key {
	case "name":
		s, err := parseString(valueRaw, key, lineNum)
		if err != nil {
			return err
		}
		m.Name = s
	case "version":
		s, err := parseString(valueRaw, key, lineNum)
		if err != nil {
			return err
		}
		m.Version = s
	case "entry":
		s, err := parseString(valueRaw, key, lineNum)
		if err != nil {
			return err
		}
		m.Entry = s
	case "description":
		s, err := parseString(valueRaw, key, lineNum)
		if err != nil {
			return err
		}
		m.Description = s
	case "license":
		s, err := parseString(valueRaw, key, lineNum)
		if err != nil {
			return err
		}
		m.License = s
	case "repository":
		s, err := parseString(valueRaw, key, lineNum)
		if err != nil {
			return err
		}
		m.Repository = s
	case "authors":
		list, err := parseList(valueRaw, lineNum)
		if err != nil {
			return err
		}
		m.Authors = list
	case "clank":
		s, err := parseString(valueRaw, key, lineNum)
		if err != nil {
			return err
		}
		m.Clank = s
	case "keywords":
		list, err := parseList(valueRaw, lineNum)
		if err != nil {
			return err
		}
		m.Keywords = list
	default:
		return &PkgError{"E508", fmt.Sprintf("Unknown field '%s' at line %d", key, lineNum)}
	}
	return nil
}

// splitComment splits a manifest line at the first '#' that is not inside a
// quoted string. The comment part keeps its '#'.
func splitComment(line string) (code, comment string) {
	inString := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			inString = !inString
		case '#':
			if !inString {
				return line[:i], line[i:]
			}
		}
	}
	return line, ""
}

// splitOutsideQuotes splits s on sep, ignoring separators inside strings.
func splitOutsideQuotes(s string, sep byte) []string {
	var parts []string
	start, inString := 0, false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"':
			inString = !inString
		case s[i] == sep && !inString:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

// parseDepKey reads the left side of a dependency line: `util`, or
// `util as bob-util` to import package util under another name.
func parseDepKey(key string, lineNum int) (pkgName, importName string, err error) {
	fields := strings.Fields(key)
	switch {
	case len(fields) == 1:
		pkgName, importName = fields[0], fields[0]
	case len(fields) == 3 && fields[1] == "as":
		pkgName, importName = fields[0], fields[2]
	default:
		return "", "", &PkgError{"E508", fmt.Sprintf("Expected `name` or `name as other-name` before '=' at line %d, got: %s", lineNum, key)}
	}
	for _, n := range []string{pkgName, importName} {
		if !nameRe.MatchString(n) {
			return "", "", &PkgError{"E508", fmt.Sprintf("Invalid dependency name '%s' at line %d: must match [a-z][a-z0-9-]*", n, lineNum)}
		}
	}
	return pkgName, importName, nil
}

func addDep(deps map[string]Dependency, key, valueRaw string, lineNum int) error {
	pkgName, importName, err := parseDepKey(key, lineNum)
	if err != nil {
		return err
	}
	if _, dup := deps[importName]; dup {
		return &PkgError{"E508", fmt.Sprintf(
			"Dependency '%s' is declared twice (second time at line %d). To use two packages with the same name, rename one: `%s as other-name = { ... }`",
			importName, lineNum, pkgName)}
	}
	dep, err := parseDep(importName, valueRaw, lineNum)
	if err != nil {
		return err
	}
	dep.Package = pkgName
	deps[importName] = dep
	return nil
}

func parseDep(name, valueRaw string, lineNum int) (Dependency, error) {
	// Inline table: { path = "..." } or { github = "user/repo", version = "1.2.3" }
	if strings.HasPrefix(valueRaw, "{") {
		if !strings.HasSuffix(valueRaw, "}") {
			return Dependency{}, &PkgError{"E508", fmt.Sprintf("Unclosed inline table for '%s' at line %d", name, lineNum)}
		}
		fields, err := parseInlineTable(valueRaw[1:len(valueRaw)-1], lineNum)
		if err != nil {
			return Dependency{}, err
		}
		for _, k := range sortedKeys(fields) {
			switch k {
			case "github", "path", "version", "rev":
			default:
				return Dependency{}, &PkgError{"E508", fmt.Sprintf("Unknown field '%s' in dependency '%s' at line %d (known fields: github, path, version, rev)", k, name, lineNum)}
			}
		}
		dep := Dependency{Name: name, Constraint: "*", GitHub: fields["github"], Path: fields["path"], Rev: fields["rev"]}
		if v := fields["version"]; v != "" {
			dep.Constraint = v
		}
		switch {
		case dep.GitHub != "" && dep.Path != "":
			return Dependency{}, &PkgError{"E508", fmt.Sprintf("Dependency '%s' has both 'github' and 'path' at line %d; keep one", name, lineNum)}
		case dep.GitHub == "" && dep.Path == "":
			return Dependency{}, &PkgError{"E508", fmt.Sprintf("Dependency '%s' missing 'path' or 'github' field at line %d", name, lineNum)}
		case dep.Rev != "" && (dep.Path != "" || dep.HasVersion()):
			return Dependency{}, &PkgError{"E508", fmt.Sprintf("Dependency '%s' at line %d: 'rev' names one exact tag, branch or commit, so it goes with 'github' and without 'version'", name, lineNum)}
		}
		return dep, nil
	}

	// Regular version constraint
	s, err := parseString(valueRaw, name, lineNum)
	if err != nil {
		return Dependency{}, err
	}
	return Dependency{Name: name, Constraint: s}, nil
}

func parseInlineTable(source string, lineNum int) (map[string]string, error) {
	result := make(map[string]string)
	for _, part := range splitOutsideQuotes(source, ',') {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		eqIdx := strings.Index(trimmed, "=")
		if eqIdx < 0 {
			return nil, &PkgError{"E508", fmt.Sprintf("Expected key = value in inline table at line %d", lineNum)}
		}
		k := strings.TrimSpace(trimmed[:eqIdx])
		v := strings.TrimSpace(trimmed[eqIdx+1:])
		s, err := parseString(v, k, lineNum)
		if err != nil {
			return nil, err
		}
		result[k] = s
	}
	return result, nil
}

func parseString(raw, field string, lineNum int) (string, error) {
	if len(raw) >= 2 && strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) {
		return raw[1 : len(raw)-1], nil
	}
	return "", &PkgError{"E508", fmt.Sprintf("Expected quoted string for '%s' at line %d, got: %s", field, lineNum, raw)}
}

func parseBool(raw, field string, lineNum int) (bool, error) {
	switch raw {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, &PkgError{"E508", fmt.Sprintf("Expected true/false for '%s' at line %d, got: %s", field, lineNum, raw)}
}

func parseList(raw string, lineNum int) ([]string, error) {
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return nil, &PkgError{"E508", fmt.Sprintf("Expected list [...] at line %d, got: %s", lineNum, raw)}
	}
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return []string{}, nil
	}
	parts := splitOutsideQuotes(inner, ',')
	result := make([]string, 0, len(parts))
	for _, item := range parts {
		trimmed := strings.TrimSpace(item)
		if len(trimmed) >= 2 && strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) {
			result = append(result, trimmed[1:len(trimmed)-1])
		} else {
			result = append(result, trimmed)
		}
	}
	return result, nil
}

// ── Serialization ──

func serializeDep(dep Dependency) string {
	key := dep.Name
	if dep.Package != "" && dep.Package != dep.Name {
		key = dep.Package + " as " + dep.Name
	}
	if dep.GitHub != "" {
		parts := []string{fmt.Sprintf(`github = "%s"`, dep.GitHub)}
		if dep.HasVersion() {
			parts = append(parts, fmt.Sprintf(`version = "%s"`, dep.Constraint))
		}
		if dep.Rev != "" {
			parts = append(parts, fmt.Sprintf(`rev = "%s"`, dep.Rev))
		}
		return fmt.Sprintf("%s = { %s }", key, strings.Join(parts, ", "))
	}
	if dep.Path != "" {
		return fmt.Sprintf(`%s = { path = "%s" }`, key, dep.Path)
	}
	return fmt.Sprintf(`%s = "%s"`, key, dep.Constraint)
}

// SerializeManifest converts a Manifest back to clank.pkg format.
func SerializeManifest(m *Manifest) string {
	var lines []string

	lines = append(lines, fmt.Sprintf(`name = "%s"`, m.Name))
	lines = append(lines, fmt.Sprintf(`version = "%s"`, m.Version))
	if m.Entry != "" {
		lines = append(lines, fmt.Sprintf(`entry = "%s"`, m.Entry))
	}
	if m.Description != "" {
		lines = append(lines, fmt.Sprintf(`description = "%s"`, m.Description))
	}
	if m.License != "" {
		lines = append(lines, fmt.Sprintf(`license = "%s"`, m.License))
	}
	if m.Repository != "" {
		lines = append(lines, fmt.Sprintf(`repository = "%s"`, m.Repository))
	}
	if len(m.Authors) > 0 {
		quoted := make([]string, len(m.Authors))
		for i, a := range m.Authors {
			quoted[i] = fmt.Sprintf(`"%s"`, a)
		}
		lines = append(lines, fmt.Sprintf("authors = [%s]", strings.Join(quoted, ", ")))
	}
	if m.Clank != "" {
		lines = append(lines, fmt.Sprintf(`clank = "%s"`, m.Clank))
	}
	if len(m.Keywords) > 0 {
		quoted := make([]string, len(m.Keywords))
		for i, k := range m.Keywords {
			quoted[i] = fmt.Sprintf(`"%s"`, k)
		}
		lines = append(lines, fmt.Sprintf("keywords = [%s]", strings.Join(quoted, ", ")))
	}

	if len(m.Deps) > 0 {
		lines = append(lines, "")
		lines = append(lines, "[deps]")
		for _, dep := range sortedDeps(m.Deps) {
			lines = append(lines, serializeDep(dep))
		}
	}

	if len(m.DevDeps) > 0 {
		lines = append(lines, "")
		lines = append(lines, "[dev-deps]")
		for _, dep := range sortedDeps(m.DevDeps) {
			lines = append(lines, serializeDep(dep))
		}
	}

	if len(m.Effects) > 0 {
		lines = append(lines, "")
		lines = append(lines, "[effects]")
		for _, name := range sortedKeys(m.Effects) {
			lines = append(lines, fmt.Sprintf("%s = %v", name, m.Effects[name]))
		}
	}

	if len(m.Exports) > 0 {
		lines = append(lines, "")
		lines = append(lines, "[exports]")
		quoted := make([]string, len(m.Exports))
		for i, e := range m.Exports {
			quoted[i] = fmt.Sprintf(`"%s"`, e)
		}
		lines = append(lines, fmt.Sprintf("modules = [%s]", strings.Join(quoted, ", ")))
	}

	lines = append(lines, "") // trailing newline
	return strings.Join(lines, "\n")
}
