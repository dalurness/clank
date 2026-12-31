package pkg

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The cache holds one directory per downloaded commit:
//
//	~/.clank/cache/github.com/owner/repo@<commit>/
//	~/.clank/cache/github.com/owner/repo@<commit>.hash
//
// The .hash file records what was downloaded, so a later project that locks
// the same commit notices if the directory has been edited since.

// globalCacheDirOverride allows tests to redirect the cache to a temp directory.
var globalCacheDirOverride string

// GlobalCacheDir returns the machine-level package cache directory (~/.clank/cache/).
func GlobalCacheDir() string {
	if globalCacheDirOverride != "" {
		return globalCacheDirOverride
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".clank", "cache")
}

func cachePath(id, commit string) string {
	return filepath.Join(GlobalCacheDir(), filepath.FromSlash(id)+"@"+commit)
}

// hashPackage hashes every file under dir: names and contents, in sorted
// order, independent of platform and file times.
func hashPackage(dir string) (string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", rel)
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	total := sha256.New()
	for _, rel := range files {
		f, err := os.Open(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(total, "%x  %q\n", h.Sum(nil), rel)
	}
	return "sha256:" + hex.EncodeToString(total.Sum(nil)), nil
}

// ensureCached returns the cache directory and content hash for one commit,
// downloading it if needed. wantHash is the hash from clank.lock, or empty
// when the commit is being locked for the first time. Contents that don't
// match wantHash are never returned.
func ensureCached(id, slug, commit, wantHash string, offline bool) (dir, hash string, err error) {
	if GlobalCacheDir() == "" {
		return "", "", fmt.Errorf("cannot find the home directory for the package cache")
	}
	dir = cachePath(id, commit)
	if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
		hash, err = hashPackage(dir)
		if wantHash != "" {
			if err != nil || hash != wantHash {
				return "", "", &PkgError{"E504", fmt.Sprintf(
					"the cached copy of %s does not match clank.lock, so it was not used.\n  expected %s\n  found    %s\n  folder   %s\nIf nobody meant to edit that folder, delete it and run the command again to download a clean copy",
					id, wantHash, hash, dir)}
			}
			return dir, hash, nil
		}
		var recorded []byte
		readErr := patiently(func() (err error) {
			recorded, err = os.ReadFile(dir + ".hash")
			return err
		})
		if readErr != nil && !os.IsNotExist(readErr) {
			return "", "", readErr
		}
		if err == nil && hash == strings.TrimSpace(string(recorded)) {
			return dir, hash, nil
		}
		if offline {
			return "", "", offlineError(id, commit)
		}
		// Edited or incomplete, and no lock vouches for it: download again.
		if err := os.RemoveAll(dir); err != nil {
			return "", "", err
		}
	}
	if offline {
		return "", "", offlineError(id, commit)
	}

	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return "", "", fmt.Errorf("creating the package cache: %w", err)
	}
	removeAbandonedDownloads(parent)
	tmp, err := os.MkdirTemp(parent, downloadPrefix+"*")
	if err != nil {
		return "", "", fmt.Errorf("creating the package cache: %w", err)
	}
	defer os.RemoveAll(tmp) // no-op after the rename
	if err := downloadPackage(slug, commit, tmp); err != nil {
		return "", "", err
	}
	if hash, err = hashPackage(tmp); err != nil {
		return "", "", err
	}
	if wantHash != "" && hash != wantHash {
		return "", "", &PkgError{"E504", fmt.Sprintf(
			"the download of %s at %s does not match clank.lock, so it was not used.\n  expected %s\n  found    %s",
			id, shortCommit(commit), wantHash, hash)}
	}
	if _, err := os.Stat(filepath.Join(tmp, "clank.pkg")); err != nil {
		return "", "", notAPackage{&PkgError{"E502", fmt.Sprintf("%s at %s is not a clank package: it has no clank.pkg at its root", id, shortCommit(commit))}}
	}
	if err := os.Chmod(tmp, 0755); err != nil {
		return "", "", err
	}
	if err := writeFileAtomic(dir+".hash", []byte(hash+"\n")); err != nil {
		return "", "", err
	}
	if err := patiently(func() error {
		if _, err := os.Stat(dir); err == nil {
			return os.ErrExist // renaming onto it would only be denied
		}
		return os.Rename(tmp, dir)
	}); err != nil {
		// Another clank may have finished the same download first.
		if got, hashErr := hashPackage(dir); hashErr == nil && got == hash {
			return dir, hash, nil
		}
		return "", "", fmt.Errorf("saving %s to the package cache: %w", id, err)
	}
	return dir, hash, nil
}

const downloadPrefix = ".download-"

// removeAbandonedDownloads clears what killed processes left behind. A
// download lasts minutes at most, so an hour-old folder is nobody's.
func removeAbandonedDownloads(parent string) {
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), downloadPrefix) {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
			os.RemoveAll(filepath.Join(parent, e.Name()))
		}
	}
}

func offlineError(id, commit string) error {
	return &PkgError{"E502", fmt.Sprintf("%s at %s is not in the package cache, and downloading is off (--offline or CLANK_OFFLINE)", id, shortCommit(commit))}
}

func offlineEnv() bool {
	v := os.Getenv("CLANK_OFFLINE")
	return v != "" && v != "0" && v != "false"
}

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// FindCachedPackage looks through the cache for a package that calls itself
// name, optionally at one version, and returns the most recently downloaded.
func FindCachedPackage(name, version string) (dir, foundVersion string) {
	manifests, _ := filepath.Glob(filepath.Join(GlobalCacheDir(), "github.com", "*", "*@*", "clank.pkg"))
	var newest int64
	for _, path := range manifests {
		m, err := LoadManifest(path)
		if err != nil || m.Name != name || (version != "" && m.Version != strings.TrimPrefix(version, "v")) {
			continue
		}
		info, err := os.Stat(filepath.Dir(path))
		if err != nil {
			continue
		}
		if t := info.ModTime().UnixNano(); dir == "" || t > newest {
			dir, foundVersion, newest = filepath.Dir(path), m.Version, t
		}
	}
	return dir, foundVersion
}
