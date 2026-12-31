package pkg

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// ClankVersion is the running version, which packages' `clank` fields are
// compared with. It defaults to "dev" and is set by cmd/clank's main.go at startup
// to the version the binary was built with.
var ClankVersion = "dev"

// currentLockVersion is the clank.lock format this binary reads and writes.
// Version 1 recorded only short names and versions, which is not enough to
// restore the same code, so it cannot be upgraded in place.
const currentLockVersion = 2

// LockPackage is one downloaded package in clank.lock.
type LockPackage struct {
	Name    string            `json:"name"`              // the package's own name
	Version string            `json:"version,omitempty"` // release version; absent for branch and commit snapshots
	Rev     string            `json:"rev,omitempty"`     // tag, branch or commit asked for with `rev`
	Commit  string            `json:"commit"`            // full commit hash
	Hash    string            `json:"hash"`              // hash of the package's files
	Deps    map[string]string `json:"deps,omitempty"`    // import name → address of the package's own dependencies
	Dev     bool              `json:"dev,omitempty"`     // needed only through [dev-deps]
}

// Lockfile is a parsed clank.lock. Packages is keyed by full address, such
// as "github.com/owner/repo". Path dependencies are not listed: they are read
// from disk as they are.
type Lockfile struct {
	LockVersion int                    `json:"lock_version"`
	Packages    map[string]LockPackage `json:"packages"`
}

// SerializeLockfile produces a deterministic JSON representation.
func SerializeLockfile(lock *Lockfile) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	enc.Encode(lock) // cannot fail: plain strings, maps and bools
	return buf.String()
}

var errOldLock = &PkgError{"E507", "clank.lock uses an older format that doesn't record which commits were used.\nRun `clank pkg install` to regenerate it, then commit the new file"}

// ParseLockfile parses and validates clank.lock.
func ParseLockfile(source string) (*Lockfile, error) {
	var lock Lockfile
	if err := json.Unmarshal([]byte(source), &lock); err != nil {
		return nil, &PkgError{"E507", fmt.Sprintf("clank.lock is not valid JSON (%s). Restore it from version control, or delete it and run `clank pkg install`", err)}
	}
	switch {
	case lock.LockVersion < currentLockVersion:
		return nil, errOldLock
	case lock.LockVersion > currentLockVersion:
		return nil, &PkgError{"E507", fmt.Sprintf("clank.lock has format version %d, newer than this clank understands. Run `clank update`", lock.LockVersion)}
	}
	for _, id := range sortedKeys(lock.Packages) {
		p := lock.Packages[id]
		if _, err := slugFromID(id); err != nil {
			return nil, &PkgError{"E507", fmt.Sprintf("clank.lock: %s", err)}
		}
		if !commitRe.MatchString(p.Commit) || p.Hash == "" {
			return nil, &PkgError{"E507", fmt.Sprintf("clank.lock: the entry for %s has no valid commit and hash", id)}
		}
	}
	if lock.Packages == nil {
		lock.Packages = make(map[string]LockPackage)
	}
	return &lock, nil
}

func lockPathFor(manifestPath string) string {
	return filepath.Join(filepath.Dir(manifestPath), "clank.lock")
}

// ReadLockfile reads clank.lock. It returns nil and no error when the file
// does not exist.
func ReadLockfile(lockPath string) (*Lockfile, error) {
	data, err := os.ReadFile(lockPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseLockfile(string(data))
}

// writeLockfile updates clank.lock when its contents changed, and reports
// whether it did. A project with nothing to lock doesn't get a new file.
func writeLockfile(manifestPath string, lock *Lockfile) (bool, error) {
	path := lockPathFor(manifestPath)
	next := []byte(SerializeLockfile(lock))
	prev, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	if bytes.Equal(prev, next) || (prev == nil && len(lock.Packages) == 0) {
		return false, nil
	}
	return true, writeFileAtomic(path, next)
}

// writeFileAtomic replaces path in one step, so an interrupted write never
// leaves a half-written file.
func writeFileAtomic(path string, data []byte) error {
	mode := os.FileMode(0644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err != nil {
		return err
	}
	return patiently(func() error { return os.Rename(tmp.Name(), path) })
}

// patiently repeats a file operation that is denied. Windows refuses to
// replace a file while another process (a second clank, a virus scanner)
// has it open, which is over in moments.
func patiently(op func() error) error {
	err := op()
	for wait := time.Millisecond; runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) && wait < time.Second; wait *= 2 {
		time.Sleep(wait)
		err = op()
	}
	return err
}
