package pkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxPackageFileSize = 50 << 20  // one file
	maxPackageSize     = 200 << 20 // all files of one package
	maxPackageFiles    = 20000
	maxRefsSize        = 32 << 20
)

var (
	slugRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

var httpClient = &http.Client{
	Timeout: 5 * time.Minute,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return errors.New("refusing a redirect from https to http")
		}
		return nil
	},
}

// githubBaseURL is where repositories are fetched from. CLANK_GITHUB_URL
// points it at a mirror; the token is never sent to one.
func githubBaseURL() string {
	if v := os.Getenv("CLANK_GITHUB_URL"); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "https://github.com"
}

func isGitHubHost(u *url.URL) bool {
	return u.Scheme == "https" && (u.Host == "github.com" || strings.HasSuffix(u.Host, ".github.com"))
}

// githubGet performs a GET, sending GITHUB_TOKEN to github.com only. A token
// that GitHub rejects doesn't block access to public repositories.
func githubGet(rawURL string) (*http.Response, error) {
	token := os.Getenv("GITHUB_TOKEN")
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "clank-pkg")
	if token != "" && isGitHubHost(req.URL) {
		req.SetBasicAuth("x-access-token", token)
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 400 || resp.StatusCode >= 500 {
			return resp, nil
		}
		resp.Body.Close()
		req = req.Clone(req.Context())
		req.Header.Del("Authorization")
	}
	return httpClient.Do(req)
}

func httpStatusError(slug string, status int) error {
	switch status {
	case 401, 403, 404:
		return &PkgError{"E502", fmt.Sprintf("github.com/%s was not found, or it is private. Check the address, or set GITHUB_TOKEN to a token that can read it", slug)}
	}
	return &PkgError{"E502", fmt.Sprintf("GitHub returned status %d for github.com/%s", status, slug)}
}

// ── Addresses ──

// packageID is a repository's address, used as its identity. GitHub treats
// owner and repository names case-insensitively, so the ID is lowercase.
func packageID(slug string) string {
	return "github.com/" + strings.ToLower(slug)
}

func checkSlug(slug string) error {
	name := slug[strings.Index(slug, "/")+1:]
	if !slugRe.MatchString(slug) || name == "." || name == ".." {
		return fmt.Errorf("%q is not a GitHub repository (expected user/repo)", slug)
	}
	return nil
}

func slugFromID(id string) (string, error) {
	slug := strings.TrimPrefix(id, "github.com/")
	if slug == id {
		return "", fmt.Errorf("unknown package address %q", id)
	}
	return slug, checkSlug(slug)
}

// NormalizeGitHubTarget accepts any of the common GitHub identifier forms
// and returns a canonical (slug, ref) pair. Supported inputs:
//
//	user/repo                    → ("user/repo", "")
//	user/repo@v1.2.3             → ("user/repo", "v1.2.3")
//	github.com/user/repo         → ("user/repo", "")
//	https://github.com/user/repo → ("user/repo", "")
//	https://github.com/user/repo.git
//	git@github.com:user/repo.git
//
// Returns an error for inputs that don't look like github targets. Local
// paths ("./foo") and non-github URLs should be detected by the caller
// before calling this function.
func NormalizeGitHubTarget(raw string) (slug, ref string, err error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "git@github.com:") {
		s = strings.TrimPrefix(s, "git@github.com:")
	} else {
		s = strings.TrimPrefix(s, "https://")
		s = strings.TrimPrefix(s, "http://")
		s = strings.TrimPrefix(s, "github.com/")
	}
	if i := strings.Index(s, "@"); i > 0 {
		s, ref = s[:i], s[i+1:]
		if ref == "" {
			return "", "", fmt.Errorf("%q has nothing after '@' (expected a version, tag, branch or commit)", raw)
		}
	}
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git")
	if err := checkSlug(s); err != nil {
		return "", "", fmt.Errorf("not a github target: %q (expected user/repo)", raw)
	}
	return s, ref, nil
}

// ── Refs ──

// remoteRefs is what a repository offers: its default-branch commit and
// every tag and branch, with annotated tags resolved to their commits.
type remoteRefs struct {
	head     string
	tags     map[string]string
	branches map[string]string
}

// fetchRefs asks for a repository's refs over git's own HTTP protocol. One
// request returns everything, and it isn't subject to API rate limits.
func fetchRefs(slug string) (*remoteRefs, error) {
	resp, err := githubGet(githubBaseURL() + "/" + slug + ".git/info/refs?service=git-upload-pack")
	if err != nil {
		return nil, fmt.Errorf("listing versions of github.com/%s: %w", slug, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, httpStatusError(slug, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRefsSize))
	if err != nil {
		return nil, fmt.Errorf("listing versions of github.com/%s: %w", slug, err)
	}
	refs, err := parseRefs(data)
	if err != nil {
		return nil, fmt.Errorf("listing versions of github.com/%s: %w", slug, err)
	}
	return refs, nil
}

// parseRefs decodes a ref advertisement: length-prefixed lines of
// "<commit> <ref>", where "<tag>^{}" gives an annotated tag's commit.
func parseRefs(data []byte) (*remoteRefs, error) {
	refs := &remoteRefs{tags: map[string]string{}, branches: map[string]string{}}
	malformed := errors.New("unexpected reply from the server")
	if !bytes.HasPrefix(data, []byte("001e# service=git-upload-pack\n")) {
		return nil, malformed
	}
	for len(data) > 0 {
		if len(data) < 4 {
			return nil, malformed
		}
		n, err := strconv.ParseUint(string(data[:4]), 16, 16)
		if err != nil || (n != 0 && n < 4) || int(n) > len(data) {
			return nil, malformed
		}
		if n == 0 {
			data = data[4:]
			continue
		}
		line := string(data[4:n])
		data = data[n:]
		line, _, _ = strings.Cut(line, "\x00") // drop capabilities
		commit, ref, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !ok || !commitRe.MatchString(commit) {
			continue
		}
		switch {
		case ref == "HEAD":
			refs.head = commit
		case strings.HasPrefix(ref, "refs/heads/"):
			refs.branches[strings.TrimPrefix(ref, "refs/heads/")] = commit
		case strings.HasPrefix(ref, "refs/tags/"):
			// The peeled form follows the tag itself, so it wins.
			refs.tags[strings.TrimSuffix(strings.TrimPrefix(ref, "refs/tags/"), "^{}")] = commit
		}
	}
	return refs, nil
}

type release struct {
	version semver
	commit  string
}

// releases returns the repository's X.Y.Z tags, oldest first. When both
// "v1.2.3" and "1.2.3" exist the v-prefixed tag counts.
func (r *remoteRefs) releases() []release {
	byVersion := map[semver]string{}
	for tag, commit := range r.tags {
		v := parseSemver(tag)
		if v == nil {
			continue
		}
		if _, dup := byVersion[*v]; !dup || strings.HasPrefix(tag, "v") {
			byVersion[*v] = commit
		}
	}
	out := make([]release, 0, len(byVersion))
	for v, c := range byVersion {
		out = append(out, release{v, c})
	}
	sort.Slice(out, func(i, j int) bool { return compareSemver(out[i].version, out[j].version) < 0 })
	return out
}

// lookup finds the commit for an exact tag, branch or full commit hash.
func (r *remoteRefs) lookup(rev string) string {
	if c := r.tags[rev]; c != "" {
		return c
	}
	if c := r.branches[rev]; c != "" {
		return c
	}
	if commitRe.MatchString(rev) {
		return rev
	}
	return ""
}

// describeReleases lists the newest releases for error messages.
func (r *remoteRefs) describeReleases() string {
	rels := r.releases()
	if len(rels) == 0 {
		return "it has no releases (tags like v1.2.3)"
	}
	var names []string
	for i := len(rels) - 1; i >= 0 && len(names) < 10; i-- {
		names = append(names, rels[i].version.String())
	}
	s := "its releases are " + strings.Join(names, ", ")
	if len(rels) > len(names) {
		s += ", ..."
	}
	return s
}

// ── Download ──

// downloadPackage extracts a repository snapshot at one commit into destDir.
func downloadPackage(slug, commit, destDir string) error {
	resp, err := githubGet(githubBaseURL() + "/" + slug + "/archive/" + commit + ".tar.gz")
	if err != nil {
		return fmt.Errorf("downloading github.com/%s: %w", slug, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return &PkgError{"E502", fmt.Sprintf("github.com/%s has no commit %s, or the repository is private (set GITHUB_TOKEN)", slug, commit)}
	}
	if resp.StatusCode != 200 {
		return httpStatusError(slug, resp.StatusCode)
	}
	if err := extractTarGz(resp.Body, destDir); err != nil {
		return fmt.Errorf("extracting github.com/%s: %w", slug, err)
	}
	return nil
}

// extractTarGz unpacks a GitHub archive into destDir, dropping the archive's
// single top-level directory. Only plain files and directories are created:
// links are skipped, so nothing can be written or read through one, and a
// name that would leave destDir fails the whole extraction.
func extractTarGz(r io.Reader, destDir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()

	// Bounds what is decompressed in all, skipped entries included.
	content := &io.LimitedReader{R: gz, N: maxPackageSize + maxPackageFiles*2048}
	tr := tar.NewReader(content)
	files, total := 0, int64(0)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			// Reading to the end verifies the archive's checksum.
			if _, err := io.Copy(io.Discard, content); err != nil {
				return err
			}
			if content.N == 0 {
				return fmt.Errorf("package is too large (limit: %d MB)", maxPackageSize>>20)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if files++; files > maxPackageFiles {
			return fmt.Errorf("package is too large (limit: %d files)", maxPackageFiles)
		}
		if header.Typeflag != tar.TypeDir && header.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimSuffix(header.Name, "/")
		for _, part := range strings.Split(name, "/") {
			if part == ".." {
				return fmt.Errorf("archive contains an unsafe path %q", header.Name)
			}
		}
		_, rel, nested := strings.Cut(name, "/")
		if !nested {
			if header.Typeflag == tar.TypeReg {
				return fmt.Errorf("archive has a file %q outside its top-level directory", header.Name)
			}
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(rel)) || strings.Contains(rel, `\`) {
			return fmt.Errorf("archive contains an unsafe path %q", header.Name)
		}
		target := filepath.Join(destDir, filepath.FromSlash(rel))
		if header.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}

		total += header.Size
		if header.Size > maxPackageFileSize || total > maxPackageSize {
			return fmt.Errorf("package is too large at %q (limits: %d MB a file, %d MB in all)",
				rel, maxPackageFileSize>>20, maxPackageSize>>20)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		if err := writeStream(target, tr); err != nil {
			return err
		}
	}
}

func writeStream(target string, r io.Reader) error {
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
