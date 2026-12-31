package pkg

import "strings"

// Edits to clank.pkg work on the file's text rather than re-serializing the
// parsed manifest, so comments, ordering and spacing survive.

type depLine struct {
	index int    // line index in the file
	name  string // import name
}

// scanSection locates [section] in lines. header is -1 when it is absent;
// end is the index just past the section's last non-blank line.
func scanSection(lines []string, section string) (header, end int, deps []depLine) {
	header = -1
	current := ""
	for i, raw := range lines {
		code, _ := splitComment(raw)
		line := strings.TrimSpace(code)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			current = strings.TrimSpace(line[1 : len(line)-1])
			if current == section {
				header, end = i, i+1
			}
			continue
		}
		if current != section || line == "" {
			continue
		}
		end = i + 1
		if eq := strings.Index(line, "="); eq >= 0 {
			if _, name, err := parseDepKey(line[:eq], i+1); err == nil {
				deps = append(deps, depLine{i, name})
			}
		}
	}
	return header, end, deps
}

func sectionName(dev bool) string {
	if dev {
		return "dev-deps"
	}
	return "deps"
}

// setDepText adds dep to a manifest section, or replaces the line that
// declares the same import name, keeping that line's trailing comment.
func setDepText(source string, dev bool, dep Dependency) string {
	return replaceDepText(source, dev, dep.Name, dep)
}

// replaceDepText is setDepText for an entry that may get a new import name.
func replaceDepText(source string, dev bool, old string, dep Dependency) string {
	eol := "\n"
	if strings.Contains(source, "\r\n") {
		eol = "\r\n"
		source = strings.ReplaceAll(source, "\r\n", "\n")
	}
	lines := strings.Split(strings.TrimRight(source, "\n"), "\n")
	header, end, deps := scanSection(lines, sectionName(dev))
	text := serializeDep(dep)

	for _, d := range deps {
		if d.name == dep.Name || (old != "" && d.name == old) {
			if _, comment := splitComment(lines[d.index]); comment != "" {
				text += "  " + strings.TrimSpace(comment)
			}
			lines[d.index] = text
			return strings.Join(lines, eol) + eol
		}
	}
	if header < 0 {
		lines = append(lines, "", "["+sectionName(dev)+"]", text)
	} else {
		lines = append(lines[:end], append([]string{text}, lines[end:]...)...)
	}
	return strings.Join(lines, eol) + eol
}

// setClankText sets the manifest's `clank` field, keeping the line's trailing
// comment. A new field goes below `version`. The last of several `clank`
// lines is the one that counts, as when reading.
func setClankText(source, version string) string {
	eol := "\n"
	if strings.Contains(source, "\r\n") {
		eol = "\r\n"
		source = strings.ReplaceAll(source, "\r\n", "\n")
	}
	lines := strings.Split(source, "\n")
	text := `clank = "` + version + `"`
	after, found := 0, -1
	for i, raw := range lines {
		code, _ := splitComment(raw)
		if strings.HasPrefix(strings.TrimSpace(code), "[") {
			break
		}
		key, _, _ := strings.Cut(code, "=")
		switch strings.TrimSpace(key) {
		case "clank":
			found = i
		case "version":
			after = i + 1
		}
	}
	if found >= 0 {
		if _, comment := splitComment(lines[found]); comment != "" {
			text += "  " + strings.TrimSpace(comment)
		}
		lines[found] = text
		return strings.Join(lines, eol)
	}
	lines = append(lines[:after], append([]string{text}, lines[after:]...)...)
	return strings.Join(lines, eol)
}

// removeDepText deletes the line that declares an import name.
func removeDepText(source string, dev bool, name string) string {
	lines := strings.Split(source, "\n")
	_, _, deps := scanSection(lines, sectionName(dev))
	for _, d := range deps {
		if d.name == name {
			lines = append(lines[:d.index], lines[d.index+1:]...)
			break
		}
	}
	return strings.Join(lines, "\n")
}
