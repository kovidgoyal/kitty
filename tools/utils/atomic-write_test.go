// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"
)

func TestAtomicWriteFileSymlinkChain(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, name := range []string{"nested", "real"} {
		if err := os.Mkdir(name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// nested/link -> link -> parent/target where parent -> real and real/target does not exist
	links := []struct{ path, target string }{{"nested/link", "../link"}, {"link", "parent/target"}, {"parent", "real"}}
	for _, l := range links {
		if err := os.Symlink(l.target, l.path); err != nil {
			t.Fatal(err)
		}
	}
	if err := AtomicWriteFile(filepath.Join("nested", "link"), strings.NewReader("new contents"), 0o640); err != nil {
		t.Fatal(err)
	}
	for _, l := range links {
		if actual, err := os.Readlink(l.path); err != nil || actual != l.target {
			t.Errorf("Symlink %s changed: %q %v", l.path, actual, err)
		}
	}
	target := filepath.Join("real", "target")
	assert_file_contents(t, target, "new contents")
	if st, err := os.Stat(target); err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("Incorrect target permissions: %v %v", st, err)
	}
	if entries, err := os.ReadDir("real"); err != nil || len(entries) != 1 || entries[0].Name() != "target" {
		t.Fatalf("Stray files left behind after write: %v %v", entries, err)
	}
}

func TestAtomicWriteFileSymlinkFailure(t *testing.T) {
	for _, link := range []string{"missing/target", "link"} {
		t.Run(link, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "link")
			if err := os.Symlink(link, dest); err != nil {
				t.Fatal(err)
			}
			if err := AtomicWriteFile(dest, strings.NewReader("new contents"), 0o600); err == nil {
				t.Error("Expected write to fail with a missing parent directory or a symlink loop")
			}
			if actual, err := os.Readlink(dest); err != nil || actual != link {
				t.Errorf("Symlink at destination changed: %q %v", actual, err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "link" {
				t.Fatalf("Stray files left behind after failed write: %v %v", entries, err)
			}
		})
	}
}

func TestUpdateFileContents(t *testing.T) {
	check := func(name string, must_be_in_place bool, setup func(t *testing.T, path string) error) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("original"), 0o640); err != nil {
				if errors.Is(err, syscall.ENAMETOOLONG) {
					t.Skip("The filesystem does not support such long file names")
				}
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o640); err != nil { // in case of an unusual umask
				t.Fatal(err)
			}
			if err := setup(t, path); err != nil {
				t.Fatal(err)
			}
			before, serr := os.Stat(path)
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, contents := range []string{"longer than the original", "short", ""} {
				if err := UpdateFileContents(path, []byte(contents), 0o640); err != nil {
					t.Fatal(err)
				}
				assert_file_contents(t, path, contents)
			}
			after, err := os.Stat(path)
			if err != nil || after.Mode().Perm() != 0o640 {
				t.Fatalf("Incorrect permissions: %v %v", after, err)
			}
			if must_be_in_place && !os.SameFile(before, after) {
				t.Fatal("The file was replaced instead of being written in place")
			}
			expected := len(entries)
			if serr != nil {
				expected++ // the file was created
			} else {
				b, a := before.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
				if a.Uid != b.Uid || a.Gid != b.Gid {
					t.Fatalf("Owner changed from %d:%d to %d:%d", b.Uid, b.Gid, a.Uid, a.Gid)
				}
			}
			if entries, err = os.ReadDir(dir); err != nil || len(entries) != expected {
				t.Fatalf("Stray files left behind: %v %v", entries, err)
			}
		})
	}
	nothing := func(*testing.T, string) error { return nil }
	check("plain", false, nothing)
	check(strings.Repeat("a", 255), false, nothing)
	check("other-group", false, func(t *testing.T, path string) error {
		groups, err := os.Getgroups()
		for _, gid := range groups {
			// changing the group can fail in a user namespace
			if gid != os.Getegid() && os.Chown(path, -1, gid) == nil {
				break
			}
		}
		return err
	})
	check("missing", false, func(_ *testing.T, path string) error { return os.Remove(path) })
	check("hardlinked", true, func(_ *testing.T, path string) error { return os.Link(path, path+"2") })
	t.Run("replaced", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(path, []byte("original"), 0o640); err != nil {
			t.Fatal(err)
		}
		original, err := os.Open(path) // while it is open its inode cannot be reused
		if err != nil {
			t.Fatal(err)
		}
		defer original.Close()
		skip_if_not_replaceable(t, path)
		if err = UpdateFileContents(path, []byte("changed"), 0o640); err != nil {
			t.Fatal(err)
		}
		if data, err := io.ReadAll(original); err != nil || string(data) != "original" {
			t.Fatalf("The file was written in place instead of being replaced: %q %v", data, err)
		}
	})
	if os.Geteuid() != 0 { // root can write to all directories
		check("unwritable-dir", true, func(t *testing.T, path string) error {
			dir := filepath.Dir(path)
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			return os.Chmod(dir, 0o500)
		})
	}
}

// For example, a default ACL on the temporary directory prevents replacing
func skip_if_not_replaceable(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		return // files are replaced even though ACLs, etc. cannot be checked
	}
	existing, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer existing.Close()
	sibling, err := os.Create(path + "-sibling")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(sibling.Name())
	defer sibling.Close()
	if ok, err := CanReplaceFile(existing, sibling); err != nil {
		t.Fatal(err)
	} else if !ok {
		t.Skip("Files in the temporary directory cannot be replaced")
	}
}

func TestAtomicTempName(t *testing.T) {
	dir := t.TempDir()
	for _, base := range []string{"short", strings.Repeat("a", 255), strings.Repeat("a", 31) + "é" + strings.Repeat("b", 200)} {
		name := AtomicTempName(filepath.Join(dir, base))
		if filepath.Dir(name) != dir {
			t.Fatalf("Temp name %q not in the destination directory", name)
		}
		b := filepath.Base(name)
		if len(b) > 64 || !utf8.ValidString(b) || !strings.HasPrefix(b, "."+base[:min(len(base), 5)]) {
			t.Fatalf("Unexpected temp name: %q", b)
		}
	}
}

func TestAtomicCreateLinkErrors(t *testing.T) {
	for _, hardlink := range []bool{false, true} {
		dir := t.TempDir()
		target, dest := filepath.Join(dir, "target"), filepath.Join(dir, "dest")
		if err := os.WriteFile(target, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dest, "child"), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if hardlink {
			err = AtomicCreateHardlink(target, dest)
		} else {
			err = AtomicCreateSymlink(target, dest)
		}
		if !errors.Is(err, syscall.EISDIR) || !strings.Contains(err.Error(), dest) {
			t.Fatalf("Unexpected error replacing a directory with a link: %v", err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
			t.Fatalf("Stray files left behind after failed link: %v %v", entries, err)
		}
	}
}
