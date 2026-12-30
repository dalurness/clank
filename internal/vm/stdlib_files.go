package vm

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ── More of std.fs, and http.req ──

var fileBuiltins = map[string]NativeFunc{
	"fs.append": onPaths("fs.append", func(vm *VM, path, text string) (Value, error) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return Value{}, err
		}
		_, err = f.WriteString(text)
		return ValUnit(), errors.Join(err, f.Close())
	}),
	"fs.mv": onPaths("fs.mv", func(vm *VM, from, to string) (Value, error) {
		renameErr := os.Rename(from, to)
		if renameErr == nil {
			return ValUnit(), nil
		}
		// A rename can't cross file systems. Anything else fails here too,
		// before the original is touched.
		if _, err := os.Lstat(from); err != nil || !crossesDevices(renameErr) {
			return Value{}, renameErr
		}
		// Finish the copy beside the destination, then rename it, so that
		// this replaces what a rename would and nothing on a failure.
		copied := fmt.Sprintf("%s.%d.tmp", filepath.Clean(to), os.Getpid())
		if err := copyEntry(from, copied); err != nil {
			os.RemoveAll(copied)
			return Value{}, err
		}
		if err := os.Rename(copied, to); err != nil {
			os.RemoveAll(copied)
			return Value{}, err
		}
		return ValUnit(), os.RemoveAll(from)
	}),
	"fs.cp": onPaths("fs.cp", func(vm *VM, from, to string) (Value, error) {
		return ValUnit(), copyTree(from, to)
	}),
	"fs.stat": onPath("fs.stat", func(vm *VM, path string) (Value, error) {
		info, err := os.Stat(path)
		if err != nil {
			return Value{}, err
		}
		entry, err := os.Lstat(path)
		if err != nil {
			return Value{}, err
		}
		return ValRecord(map[string]Value{
			"size":     ValInt(int(info.Size())),
			"modified": ValInt(int(info.ModTime().Unix())),
			"dir":      ValBool(info.IsDir()),
			"link":     ValBool(entry.Mode()&fs.ModeSymlink != 0),
		}, []string{"size", "modified", "dir", "link"}), nil
	}),
	"fs.walk": onPath("fs.walk", func(vm *VM, root string) (Value, error) {
		files := []Value{}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				files = append(files, ValStr(path))
			}
			return err
		})
		return ValList(files), err
	}),
	"http.req": func(vm *VM, args []Value) (Value, error) { return vm.httpReq(args[0]) },
}

// onPath makes a builtin of a function on a path. Errors of the operating
// system are raised.
func onPath(name string, fn func(vm *VM, path string) (Value, error)) NativeFunc {
	return func(vm *VM, args []Value) (Value, error) {
		path, err := vm.strArg(name, args[0])
		if err != nil {
			return Value{}, err
		}
		v, osErr := fn(vm, path)
		if osErr != nil {
			return Value{}, vm.raise("E900", fmt.Sprintf("%s: %v", name, osErr))
		}
		return v, nil
	}
}

func onPaths(name string, fn func(vm *VM, a, b string) (Value, error)) NativeFunc {
	return func(vm *VM, args []Value) (Value, error) {
		second, err := vm.strArg(name, args[1])
		if err != nil {
			return Value{}, err
		}
		return onPath(name, func(vm *VM, first string) (Value, error) { return fn(vm, first, second) })(vm, args)
	}
}

// copyTree copies a file, or a directory with everything in it, over
// whatever files are at the destination.
func copyTree(from, to string) error {
	info, err := os.Stat(from)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return copyFile(from, to, info)
	}
	if inside, err := isWithin(to, from); err != nil || inside {
		return errors.Join(err, fmt.Errorf("cannot copy %s into itself", from))
	}
	_, err = os.Stat(to)
	created := err != nil
	if err := os.MkdirAll(to, 0o700|info.Mode().Perm()); err != nil {
		return err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyEntry(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
			return err
		}
	}
	if created {
		return os.Chmod(to, info.Mode().Perm())
	}
	return nil
}

// copyEntry is copyTree, except that a symbolic link is copied as a link:
// following those inside a directory could go round in circles.
func copyEntry(from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return copyTree(from, to)
	}
	target, err := os.Readlink(from)
	if err != nil {
		return err
	}
	if old, err := os.Lstat(to); err == nil && !old.IsDir() {
		if err := os.Remove(to); err != nil {
			return err
		}
	}
	return os.Symlink(target, to)
}

// isWithin reports whether path is dir or below it, whatever links lead
// there. The path need not exist yet.
func isWithin(path, dir string) (bool, error) {
	path, err := realPath(path)
	if err != nil {
		return false, err
	}
	if dir, err = realPath(dir); err != nil {
		return false, err
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false, nil // on different drives
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
}

// realPath is the absolute path without links, as far as the path exists.
func realPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real, nil
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path, nil
	}
	real, err := realPath(parent)
	return filepath.Join(real, filepath.Base(path)), err
}

func copyFile(from, to string, info fs.FileInfo) error {
	if existing, err := os.Stat(to); err == nil {
		if os.SameFile(info, existing) {
			return fmt.Errorf("%s and %s are the same file", from, to)
		}
		if existing.IsDir() {
			return fmt.Errorf("%s is a directory; name the file to write in it", to)
		}
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", from)
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
