// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// Return a name for a temporary file in the same directory as path. The name
// is kept short so that it fits within the filesystem's file name length limit
// even when the basename of path is at that limit, while still containing a
// prefix of the basename so that stray temporary files can be identified.
func AtomicTempName(path string) string {
	dir, base := filepath.Split(path)
	const max_prefix_len = 32
	if len(base) > max_prefix_len {
		n := max_prefix_len
		for n > 0 && !utf8.RuneStart(base[n]) {
			n--
		}
		base = base[:n]
	}
	return dir + "." + base + ".kitty-tmp-" + RandomFilename()
}

// Create a link at newname using create() and atomically rename it into place,
// so that if anything fails any existing file at newname is left untouched.
func atomic_create_link(newname string, create func(tempname string) error) (err error) {
	for {
		tempname := AtomicTempName(newname)
		if err = create(tempname); err == nil {
			if err = os.Rename(tempname, newname); err != nil {
				os.Remove(tempname)
				if st, serr := os.Lstat(newname); serr == nil && st.IsDir() {
					err = &fs.PathError{Op: "replace", Path: newname, Err: syscall.EISDIR}
				}
			}
			return err
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
}

func AtomicCreateSymlink(oldname, newname string) (err error) {
	err = os.Symlink(oldname, newname)
	if err == nil {
		return nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	if et, err := os.Readlink(newname); err == nil && et == oldname {
		return nil
	}
	return atomic_create_link(newname, func(tempname string) error { return os.Symlink(oldname, tempname) })
}

// Create a hard link at newname pointing to oldname, atomically replacing any
// existing file at newname.
func AtomicCreateHardlink(oldname, newname string) (err error) {
	err = os.Link(oldname, newname)
	if err == nil {
		return nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	// rename() is a no-op when both names refer to the same file, which would
	// leave the temporary link behind, so check for that first.
	if src, serr := os.Lstat(oldname); serr == nil {
		if dest, derr := os.Lstat(newname); derr == nil && os.SameFile(src, dest) {
			return nil
		}
	}
	return atomic_create_link(newname, func(tempname string) error { return os.Link(oldname, tempname) })
}

func AtomicWriteFile(path string, data io.Reader, perm os.FileMode) (err error) {
	return atomic_write_file(path, data, perm, nil)
}

var errCannotReplace = errors.New("the file cannot be replaced without losing something")

// If existing is not nil, it is the current file at path. errCannotReplace is
// returned, with that file unchanged, when replacing it would lose its owner,
// ACLs, etc. or is not possible, for example, as it is a mount point.
func atomic_write_file(path string, data io.Reader, perm os.FileMode, existing *os.File) (err error) {
	npath, err := EvalSymlinksThatExist(path)
	if err == nil {
		path = npath
		path, err = filepath.Abs(path)
		if err == nil {
			var f *os.File
			f, err = os.OpenFile(AtomicTempName(path), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
			if err == nil {
				removed := false
				defer func() {
					if err == nil {
						err = f.Close()
					} else {
						f.Close()
					}
					if !removed {
						if os.Remove(f.Name()) != nil && existing != nil {
							// the changed owner can prevent removal
							_ = os.Lchown(f.Name(), os.Geteuid(), os.Getegid())
							os.Remove(f.Name())
						}
						removed = true
					}
				}()
				if existing != nil && !can_replace_with(existing, f) {
					return errCannotReplace
				}
				if _, err = io.Copy(f, data); err == nil {
					if err = f.Chmod(perm); err == nil {
						if err = f.Sync(); err == nil { // Sync before rename to ensure we dont end up with a zero sized file
							if err = os.Rename(f.Name(), path); err == nil {
								removed = true
							} else if existing != nil && errors.Is(err, syscall.EBUSY) {
								err = errCannotReplace // the file is a mount point
							}
						}
					} else if existing != nil {
						err = errCannotReplace // no longer permitted after changing the owner
					}
				}
			} else if existing != nil {
				err = errCannotReplace // the directory is not writable
			}
		}
	}
	return
}

func AtomicUpdateFile(path string, data io.Reader, perms ...fs.FileMode) (err error) {
	perm := fs.FileMode(0o644)
	if len(perms) > 0 {
		perm = perms[0]
	}
	s, err := os.Stat(path)
	if err == nil {
		perm = s.Mode().Perm()
	}
	return AtomicWriteFile(path, data, perm)
}

// same_links_and_owner reports whether existing is a regular file that has no
// other hard links and the same owner and group as staged
func same_links_and_owner(existing, staged *os.File) (bool, error) {
	est, err := existing.Stat()
	if err != nil {
		return false, err
	}
	sst, err := staged.Stat()
	if err != nil {
		return false, err
	}
	e, eok := est.Sys().(*syscall.Stat_t)
	s, sok := sst.Sys().(*syscall.Stat_t)
	return est.Mode().IsRegular() && eok && sok && e.Nlink == 1 && e.Uid == s.Uid && e.Gid == s.Gid, nil
}

// CanReplaceFile reports whether existing can be replaced by renaming staged, a
// new file in the same directory, over it without losing anything: its inode
// identity (hard links), ownership, extended attributes, ACLs and file flags.
func CanReplaceFile(existing, staged *os.File) (bool, error) {
	if ans, err := same_links_and_owner(existing, staged); !ans || err != nil {
		return false, err
	}
	return preserved_by_replacing(existing, staged)
}

// How long write_in_place() waits for the lock, changed in tests
var in_place_lock_timeout = 2 * time.Second

// Write data to the existing regular file f, keeping everything else about it.
// The part that extends the file is written first, so that running out of
// space, the likeliest cause of failure, normally leaves the existing contents
// intact. The file is shortened last, so that the existing contents can be
// restored if anything fails before that. Closes f on success.
func write_in_place(f *os.File, data []byte) error {
	// Prevent simultaneous edits of the file from being mixed together. Give up
	// eventually, as some program could be keeping the file locked.
	for deadline := time.Now().Add(in_place_lock_timeout); ; time.Sleep(50 * time.Millisecond) {
		if err := lock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB, f.Name()); !errors.Is(err, unix.EWOULDBLOCK) {
			break // locked, or the filesystem does not support locking
		}
		if time.Now().After(deadline) {
			return errors.New("the file is locked by another program")
		}
	}
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if current, err := os.Stat(f.Name()); err != nil || !os.SameFile(st, current) {
		return errors.New("the file was replaced by another program")
	}
	common := len(data)
	if st.Size() < int64(common) {
		common = int(st.Size())
	}
	original := make([]byte, common)
	if _, err = f.ReadAt(original, 0); err != nil {
		return err
	}
	_, err = f.WriteAt(data[common:], int64(common))
	if err == nil {
		_, err = f.WriteAt(data[:common], 0)
	}
	if err == nil {
		err = f.Sync()
	}
	if err == nil && int64(len(data)) < st.Size() {
		err = f.Truncate(int64(len(data)))
	}
	if err != nil {
		_, werr := f.WriteAt(original, 0)
		if rerr := errors.Join(werr, f.Truncate(st.Size())); rerr != nil {
			err = errors.Join(err, fmt.Errorf("restoring the old contents failed, the file may be damaged: %w", rerr))
		}
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

// can_replace_with reports whether existing can be replaced by staged, after
// giving staged the same owner and group, if permitted
func can_replace_with(existing, staged *os.File) bool {
	if st, err := existing.Stat(); err == nil {
		if s, ok := st.Sys().(*syscall.Stat_t); ok {
			_ = staged.Chown(int(s.Uid), int(s.Gid))
		}
	}
	check := CanReplaceFile
	if runtime.GOOS != "linux" {
		// ACLs, etc. cannot be detected, so CanReplaceFile() is always false.
		// Prefer an atomic save to preserving them.
		check = same_links_and_owner
	}
	ans, err := check(existing, staged)
	return ans && err == nil
}

// Change the contents of the file at path without losing its owner, hard links
// and, on Linux, ACLs, etc. This is done atomically if possible, otherwise it is
// written in place. The file is created with the specified permissions if it does not exist.
func UpdateFileContents(path string, data []byte, perm fs.FileMode) (err error) {
	if path, err = EvalSymlinksThatExist(path); err != nil {
		return err
	}
	if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
		existing, err := os.OpenFile(path, os.O_RDWR, 0)
		var busy error
		if errors.Is(err, syscall.ETXTBSY) {
			// A running program can be replaced, but not written to
			busy = err
			existing, err = os.Open(path)
		}
		if err != nil {
			return err
		}
		defer existing.Close()
		if err = atomic_write_file(path, bytes.NewReader(data), st.Mode().Perm(), existing); err == errCannotReplace {
			if busy != nil {
				return busy
			}
			err = write_in_place(existing, data)
		}
		return err
	}
	return AtomicWriteFile(path, bytes.NewReader(data), perm)
}
