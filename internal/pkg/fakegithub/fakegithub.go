// Package fakegithub is an in-process stand-in for GitHub, for tests. It
// serves the two requests clank makes: a repository's refs and the archive
// of one commit.
package fakegithub

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Files maps paths in a repository to their contents.
type Files map[string]string

// Server is a running fake. Repositories can change while it runs.
type Server struct {
	URL string

	mu       sync.Mutex
	repos    map[string]*repo
	requests []string
}

type repo struct {
	head     string
	refs     map[string]string // full ref name → commit
	commits  map[string]Files
	archives map[string][]byte // commit → bytes served instead of a real archive
}

// New starts a server and points CLANK_GITHUB_URL at it for the test.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{repos: map[string]*repo{}}
	hs := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(hs.Close)
	s.URL = hs.URL
	t.Setenv("CLANK_GITHUB_URL", hs.URL)
	t.Setenv("CLANK_OFFLINE", "")
	t.Setenv("GITHUB_TOKEN", "")
	return s
}

// Commit adds a commit to a repository's default branch, tags it with each
// of tags, and returns its hash. Equal contents still give distinct commits.
func (s *Server) Commit(slug string, files Files, tags ...string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.repo(slug)
	commit := fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("%s#%d", slug, len(r.commits)))))
	r.commits[commit] = files
	r.head = commit
	r.refs["refs/heads/trunk"] = commit
	for _, tag := range tags {
		r.refs["refs/tags/"+tag] = commit
	}
	return commit
}

// Point makes any ref, such as "refs/heads/dev", refer to a commit.
func (s *Server) Point(slug, ref, commit string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repo(slug).refs[ref] = commit
}

// ServeArchive replaces the archive of one commit with arbitrary bytes.
func (s *Server) ServeArchive(slug, commit string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repo(slug).archives[commit] = data
}

// Delete removes a repository.
func (s *Server) Delete(slug string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.repos, slug)
}

// Requests returns the paths requested since the last call.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.requests
	s.requests = nil
	return out
}

func (s *Server) repo(slug string) *repo {
	if s.repos[slug] == nil {
		s.repos[slug] = &repo{refs: map[string]string{}, commits: map[string]Files{}, archives: map[string][]byte{}}
	}
	return s.repos[slug]
}

func (s *Server) serve(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req.URL.Path)
	path := strings.TrimPrefix(req.URL.Path, "/")
	if slug, ok := strings.CutSuffix(path, ".git/info/refs"); ok {
		r := s.repos[slug]
		if r == nil {
			w.WriteHeader(401) // what GitHub says for a repository it won't show
			return
		}
		pkt := func(line string) { fmt.Fprintf(w, "%04x%s", len(line)+4, line) }
		pkt("# service=git-upload-pack\n")
		fmt.Fprint(w, "0000")
		pkt(r.head + " HEAD\x00side-band-64k symref=HEAD:refs/heads/trunk\n")
		names := make([]string, 0, len(r.refs))
		for name := range r.refs {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if strings.HasPrefix(name, "refs/tags/") {
				// Every tag is annotated: its own hash, then the commit.
				pkt(fmt.Sprintf("%x %s\n", sha1.Sum([]byte(name)), name))
				name += "^{}"
				pkt(r.refs[strings.TrimSuffix(name, "^{}")] + " " + name + "\n")
				continue
			}
			pkt(r.refs[name] + " " + name + "\n")
		}
		fmt.Fprint(w, "0000")
		return
	}
	if parts := strings.Split(path, "/"); len(parts) == 4 && parts[2] == "archive" {
		commit := strings.TrimSuffix(parts[3], ".tar.gz")
		if r := s.repos[parts[0]+"/"+parts[1]]; r != nil {
			if data, ok := r.archives[commit]; ok {
				w.Write(data)
				return
			}
			if files, ok := r.commits[commit]; ok {
				writeArchive(w, parts[1]+"-"+commit, files)
				return
			}
		}
	}
	w.WriteHeader(404)
}

func writeArchive(w http.ResponseWriter, top string, files Files) {
	gz := gzip.NewWriter(w)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": top}})
	tw.WriteHeader(&tar.Header{Name: top + "/", Typeflag: tar.TypeDir, Mode: 0755})
	for name, content := range files {
		tw.WriteHeader(&tar.Header{Name: top + "/" + name, Typeflag: tar.TypeReg, Mode: 0644, Size: int64(len(content))})
		tw.Write([]byte(content))
	}
}
