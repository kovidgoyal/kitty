// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package transfer

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

func TestReceiveEmptyFile(t *testing.T) {
	tdir := t.TempDir()

	zlib_compress := func(data []byte) []byte {
		var b bytes.Buffer
		w := zlib.NewWriter(&b)
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}

	receive := func(name, compress string, size int64, expected_compression Compression, chunks ...[]byte) string {
		t.Helper()
		ftc := &FileTransmissionCommand{Action: Action_file, File_id: "0", Name: name, Ftype: FileType_regular, Size: size}
		f, err := new_remote_file(&Options{Compress: compress}, ftc, 1)
		if err != nil {
			t.Fatal(err)
		}
		if f.compression_type != expected_compression {
			t.Fatalf("Unexpected compression type for %s: %s != %s", name, f.compression_type, expected_compression)
		}
		f.expanded_local_path = filepath.Join(tdir, name)
		for i, chunk := range chunks {
			is_last := i == len(chunks)-1
			if _, err = f.write_data(chunk, is_last); err != nil {
				t.Fatalf("Writing chunk %d of %s failed with error: %s", i, name, err)
			}
		}
		if f.actual_file != nil {
			t.Fatalf("Output file for %s not closed after last chunk", name)
		}
		return f.expanded_local_path
	}

	assert_contents := func(path string, expected []byte) {
		t.Helper()
		actual, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("Failed to read %s with error: %s", path, err)
		}
		if !bytes.Equal(actual, expected) {
			t.Fatalf("Contents of %s incorrect: %q != %q", path, actual, expected)
		}
	}

	// A single end_data with no payload, as sent for empty files
	assert_contents(receive("empty", "never", 0, Compression_none, nil), nil)
	// Parent directories must be created for empty files too
	assert_contents(receive(filepath.Join("sub", "dir", "empty"), "never", 0, Compression_none, nil), nil)

	// An existing file must be truncated when the source is empty
	existing := filepath.Join(tdir, "existing")
	if err := os.WriteFile(existing, []byte("stale contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	assert_contents(receive("existing", "never", 0, Compression_none, nil), nil)

	// A zlib stream that decompresses to nothing, which happens when the
	// file shrinks to empty after its metadata was sent
	assert_contents(receive("zempty", "always", 8192, Compression_zlib, zlib_compress(nil)), nil)
	zstream := zlib_compress(nil)
	assert_contents(receive("zempty-split", "always", 8192, Compression_zlib, zstream[:1], zstream[1:]), nil)

	// Non-empty files continue to work, including when the last chunk is empty
	assert_contents(receive("nonempty", "never", 3, Compression_none, []byte("abc"), nil), []byte("abc"))
	assert_contents(receive("znonempty", "always", 8192, Compression_zlib, zlib_compress([]byte("abc"))), []byte("abc"))
}

func TestReceiveEmptyFileError(t *testing.T) {
	tdir := t.TempDir()
	// Make the destination impossible to create by having its parent be a regular file
	blocker := filepath.Join(tdir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ftc := &FileTransmissionCommand{Action: Action_file, File_id: "0", Name: "empty", Ftype: FileType_regular}
	f, err := new_remote_file(&Options{Compress: "never"}, ftc, 1)
	if err != nil {
		t.Fatal(err)
	}
	f.expanded_local_path = filepath.Join(blocker, "empty")
	_, err = f.write_data(nil, true)
	if err == nil {
		t.Fatalf("Receiving an empty file into an uncreatable path did not fail")
	}
	if !strings.Contains(err.Error(), f.expanded_local_path) {
		t.Fatalf("Error does not mention the destination path: %s", err)
	}
}

func receive_regular_file(t *testing.T, dest string, chunks ...[]byte) (*remote_file, error) {
	t.Helper()
	size := 0
	for _, c := range chunks {
		size += len(c)
	}
	f, err := new_remote_file(&Options{Compress: "never"}, &FileTransmissionCommand{
		File_id: "0", Ftype: FileType_regular, Size: int64(size), Permissions: 0o644,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	f.expanded_local_path = dest
	t.Cleanup(func() { _ = f.close() })
	for i, chunk := range chunks {
		if _, err = f.write_data(chunk, i == len(chunks)-1); err != nil {
			return f, err
		}
	}
	return f, nil
}

func assert_no_temp_files(t *testing.T, dir string, expected ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(expected)
	if !slices.Equal(names, expected) {
		t.Fatalf("Unexpected directory contents: %v != %v", names, expected)
	}
}

func TestReceiveReplacesExistingLinks(t *testing.T) {
	for _, link := range []struct {
		name          string
		create        func(string, string) error
		target_exists bool
	}{
		{"symlink", os.Symlink, true},
		{"hardlink", os.Link, true},
		{"dangling_symlink", os.Symlink, false},
	} {
		for _, data := range []string{"", "incoming contents"} {
			t.Run(fmt.Sprintf("%s/size=%d", link.name, len(data)), func(t *testing.T) {
				dir := t.TempDir()
				target := filepath.Join(dir, "unrelated")
				const original = "keep these contents"
				if link.target_exists {
					if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				dest := filepath.Join(dir, "received")
				if err := link.create(target, dest); err != nil {
					t.Fatal(err)
				}
				f, err := receive_regular_file(t, dest, []byte(data))
				if err != nil {
					t.Fatal(err)
				}
				m := manager{files: []*remote_file{f}}
				if err := m.finalize_transfer(); err != nil {
					t.Fatal(err)
				}
				st, err := os.Lstat(dest)
				if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o644 {
					t.Fatalf("Destination is not a regular file with correct permissions: %v, %v", st, err)
				}
				if actual, err := os.ReadFile(dest); err != nil || string(actual) != data {
					t.Fatalf("Incorrect received contents: %q, %v", actual, err)
				}
				if link.target_exists {
					if actual, err := os.ReadFile(target); err != nil || string(actual) != original {
						t.Fatalf("Link target was modified: %q, %v", actual, err)
					}
					if st, err := os.Stat(target); err != nil || st.Mode().Perm() != 0o600 {
						t.Fatalf("Link target permissions changed: %v, %v", st, err)
					}
					assert_no_temp_files(t, dir, "received", "unrelated")
				} else {
					assert_no_temp_files(t, dir, "received")
				}
			})
		}
	}
}

func TestReceiveSymlinkPreservesExistingFileOnError(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "existing")
	const original = "keep these contents"
	if err := os.WriteFile(dest, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	m := manager{files: []*remote_file{{
		ftype:                FileType_symlink,
		expanded_local_path:  dest,
		remote_symlink_value: strings.Repeat("directory/", 1024),
	}}}
	if err := m.finalize_transfer(); err == nil {
		t.Fatal("Receiving a symlink with an overlong target should fail")
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != original {
		t.Fatalf("Existing destination was not preserved: %q, %v", data, err)
	}
	assert_no_temp_files(t, dir, "existing")
}

func TestReceiveSymlinkReplacesLongBasename(t *testing.T) {
	dir := t.TempDir()
	name := strings.Repeat("a", 255)
	dest := filepath.Join(dir, name)
	if err := os.WriteFile(dest, []byte("old contents"), 0o600); err != nil {
		if errors.Is(err, syscall.ENAMETOOLONG) {
			t.Skip("Test filesystem does not support 255-byte filenames")
		}
		t.Fatal(err)
	}
	const target = "relative/target"
	m := manager{files: []*remote_file{{
		ftype:                FileType_symlink,
		expanded_local_path:  dest,
		remote_symlink_value: target,
		permissions:          0o777,
	}}}
	if err := m.finalize_transfer(); err != nil {
		t.Fatal(err)
	}
	if actual, err := os.Readlink(dest); err != nil || actual != target {
		t.Fatalf("Incorrect symlink target: %q, %v", actual, err)
	}
	assert_no_temp_files(t, dir, name)
}

func make_unwritable(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("Directory permissions are not enforced for root")
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// Use an empty staging directory for the duration of the test, returning it
func use_staging_dir(t *testing.T) string {
	t.Helper()
	staging := t.TempDir()
	orig := staging_dir
	staging_dir = func() string { return staging }
	t.Cleanup(func() { staging_dir = orig })
	return staging
}

func use_staging_file(t *testing.T, create func(int64) (*os.File, error)) {
	t.Helper()
	orig := create_staging_file
	create_staging_file = create
	t.Cleanup(func() { create_staging_file = orig })
}

func TestStagingFileRequiresSpace(t *testing.T) {
	use_staging_dir(t)
	if f, err := create_staging_file(1 << 62); err == nil {
		f.Close()
		t.Fatal("Creating a staging file larger than the available space should fail")
	}
	f, err := create_staging_file(10)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestReceiveInterruptedLeavesDestinationIntact(t *testing.T) {
	for _, tc := range []struct {
		name                string
		symlink, unwritable bool
	}{
		{name: "regular"},
		{name: "symlink", symlink: true},
		{name: "unwritable-directory", unwritable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			staging := use_staging_dir(t)
			target := filepath.Join(dir, "existing")
			const original = "keep these contents"
			if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			dest, expected := target, []string{"existing"}
			if tc.symlink {
				dest, expected = filepath.Join(dir, "link"), []string{"existing", "link"}
				if err := os.Symlink(target, dest); err != nil {
					t.Fatal(err)
				}
			}
			if tc.unwritable {
				make_unwritable(t, dir)
			}
			before, err := os.Lstat(dest)
			if err != nil {
				t.Fatal(err)
			}
			f, err := new_remote_file(&Options{Compress: "never"}, &FileTransmissionCommand{
				File_id: "0", Ftype: FileType_regular, Size: 100,
			}, 1)
			if err != nil {
				t.Fatal(err)
			}
			f.expanded_local_path = dest
			if _, err := f.write_data([]byte("partial"), false); err != nil {
				t.Fatal(err)
			}
			if actual, err := os.ReadFile(target); err != nil || string(actual) != original {
				t.Fatalf("Destination was modified before the transfer finished: %q, %v", actual, err)
			}
			if err := f.close(); err != nil {
				t.Fatal(err)
			}
			after, err := os.Lstat(dest)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("Destination was replaced by an incomplete transfer: %v", err)
			}
			if actual, err := os.ReadFile(target); err != nil || string(actual) != original {
				t.Fatalf("Destination was modified by an incomplete transfer: %q, %v", actual, err)
			}
			assert_no_temp_files(t, dir, expected...)
			assert_no_temp_files(t, staging)
		})
	}
}

func TestReceiveIntoUnwritableDirectory(t *testing.T) {
	dir := t.TempDir()
	staging := use_staging_dir(t)
	dest := filepath.Join(dir, "existing")
	if err := os.WriteFile(dest, []byte("stale contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "hardlink")
	if err := os.Link(dest, link); err != nil {
		t.Fatal(err)
	}
	make_unwritable(t, dir)
	// A hard linked file cannot be safely written in place
	if _, err := receive_regular_file(t, dest, []byte("new")); err == nil {
		t.Fatal("Receiving into a hard linked file in an unwritable directory should fail")
	}
	if actual, err := os.ReadFile(link); err != nil || string(actual) != "stale contents" {
		t.Fatalf("Hard linked file was modified: %q, %v", actual, err)
	}
	// A file with a single link is updated in place
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, chunks := range [][][]byte{
		{[]byte("new")}, // shrink
		{[]byte("much longer "), []byte("new contents")}, // grow
		{[]byte("x")}, // shrink again
		{},            // empty
	} {
		if _, err := receive_regular_file(t, dest, append(chunks, nil)...); err != nil {
			t.Fatal(err)
		}
		if actual, err := os.ReadFile(dest); err != nil || string(actual) != string(bytes.Join(chunks, nil)) {
			t.Fatalf("Incorrect received contents: %q, %v", actual, err)
		}
		after, err := os.Stat(dest)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("Destination was replaced: %v", err)
		}
		assert_no_temp_files(t, dir, "existing")
		assert_no_temp_files(t, staging)
	}
}

// A staging area that is out of space, writes to /dev/full fail with ENOSPC
func full_staging_file(t *testing.T) func(int64) (*os.File, error) {
	t.Helper()
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full is not available")
	}
	return func(int64) (*os.File, error) { return os.OpenFile("/dev/full", os.O_RDWR, 0) }
}

func unavailable_staging_file(int64) (*os.File, error) { return nil, fs.ErrPermission }

func TestReceiveIntoUnwritableDirectoryWithoutStaging(t *testing.T) {
	for _, tc := range []struct {
		name    string
		staging func(*testing.T) func(int64) (*os.File, error)
	}{
		{name: "staging-full", staging: full_staging_file},
		{name: "staging-unavailable", staging: func(*testing.T) func(int64) (*os.File, error) { return unavailable_staging_file }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			staging := tc.staging(t)
			const original = "some stale contents"
			setup := func(t *testing.T) (dir, dest string) {
				use_staging_file(t, staging)
				dir = t.TempDir()
				dest = filepath.Join(dir, "existing")
				if err := os.WriteFile(dest, []byte(original), 0o600); err != nil {
					t.Fatal(err)
				}
				make_unwritable(t, dir)
				return
			}
			t.Run("complete", func(t *testing.T) {
				dir, dest := setup(t)
				if _, err := receive_regular_file(t, dest, []byte("new "), []byte("data"), nil); err != nil {
					t.Fatal(err)
				}
				if actual, err := os.ReadFile(dest); err != nil || string(actual) != "new data" {
					t.Fatalf("Incorrect received contents: %q, %v", actual, err)
				}
				assert_no_temp_files(t, dir, "existing")
			})
			// The original contents cannot be preserved, but the result must
			// not look complete
			for _, partial := range []string{"", "new"} {
				t.Run(fmt.Sprintf("interrupted-%q", partial), func(t *testing.T) {
					_, dest := setup(t)
					f, err := new_remote_file(&Options{Compress: "never"}, &FileTransmissionCommand{
						File_id: "0", Ftype: FileType_regular, Size: 100,
					}, 1)
					if err != nil {
						t.Fatal(err)
					}
					f.expanded_local_path = dest
					if _, err := f.write_data([]byte(partial), false); err != nil {
						t.Fatal(err)
					}
					if err := f.close(); err != nil {
						t.Fatal(err)
					}
					expected := partial
					if partial == "" {
						expected = original
					}
					if actual, err := os.ReadFile(dest); err != nil || string(actual) != expected {
						t.Fatalf("Incorrect contents after interrupted transfer: %q != %q, %v", actual, expected, err)
					}
				})
			}
		})
	}
}

func TestReceivePreservesExistingDirectory(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(fmt.Sprintf("symlink=%t", symlink), func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "directory")
			if err := os.Mkdir(target, 0o755); err != nil {
				t.Fatal(err)
			}
			dest := target
			if symlink {
				dest = filepath.Join(dir, "link")
				if err := os.Symlink(target, dest); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(dest)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := receive_regular_file(t, dest, nil); err == nil {
				t.Fatal("Receiving a regular file over a directory should fail")
			}
			after, err := os.Lstat(dest)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("Directory or its symlink was replaced: %v", err)
			}
		})
	}
}

// Return a manager that will create a link at dest of the specified type
// pointing to target, which must be a regular file for hard links.
func link_manager(hardlink bool, target, dest string) manager {
	if hardlink {
		return manager{files: []*remote_file{
			{ftype: FileType_regular, remote_id: "1", expanded_local_path: target, permissions: 0o644},
			{ftype: FileType_link, remote_target: "1", expanded_local_path: dest},
		}}
	}
	return manager{files: []*remote_file{{
		ftype: FileType_symlink, expanded_local_path: dest, remote_symlink_value: target, permissions: 0o777}}}
}

func TestReceiveLinkReplacesEmptyDirectory(t *testing.T) {
	for _, hardlink := range []bool{false, true} {
		t.Run(fmt.Sprintf("hardlink=%t", hardlink), func(t *testing.T) {
			dir := t.TempDir()
			target, dest := filepath.Join(dir, "target"), filepath.Join(dir, "dest")
			if err := os.WriteFile(target, []byte("contents"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dest, 0o755); err != nil {
				t.Fatal(err)
			}
			m := link_manager(hardlink, target, dest)
			if err := m.finalize_transfer(); err != nil {
				t.Fatal(err)
			}
			if hardlink {
				a, aerr := os.Lstat(target)
				b, berr := os.Lstat(dest)
				if aerr != nil || berr != nil || !os.SameFile(a, b) {
					t.Fatalf("Destination is not a hard link to the target: %v %v", aerr, berr)
				}
			} else if actual, err := os.Readlink(dest); err != nil || actual != target {
				t.Fatalf("Incorrect symlink target: %q, %v", actual, err)
			}
			assert_no_temp_files(t, dir, "dest", "target")
		})
	}
}

func TestReceiveLinkPreservesNonEmptyDirectory(t *testing.T) {
	for _, hardlink := range []bool{false, true} {
		t.Run(fmt.Sprintf("hardlink=%t", hardlink), func(t *testing.T) {
			dir := t.TempDir()
			target, dest := filepath.Join(dir, "target"), filepath.Join(dir, "dest")
			if err := os.WriteFile(target, []byte("contents"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dest, 0o755); err != nil {
				t.Fatal(err)
			}
			child := filepath.Join(dest, "child")
			if err := os.WriteFile(child, []byte("keep"), 0o644); err != nil {
				t.Fatal(err)
			}
			m := link_manager(hardlink, target, dest)
			err := m.finalize_transfer()
			if err == nil {
				t.Fatal("Replacing a non-empty directory with a link should fail")
			}
			if !strings.Contains(err.Error(), dest) {
				t.Fatalf("Error does not mention the destination: %v", err)
			}
			if data, err := os.ReadFile(child); err != nil || string(data) != "keep" {
				t.Fatalf("Directory contents were not preserved: %q, %v", data, err)
			}
			assert_no_temp_files(t, dir, "dest", "target")
		})
	}
}

func TestReceiveHardlinkPreservesExistingFileOnError(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "existing")
	const original = "keep these contents"
	if err := os.WriteFile(dest, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	// The link target does not exist on disk, so linking to it fails
	m := manager{files: []*remote_file{
		{ftype: FileType_link, remote_target: "1", expanded_local_path: dest},
		{ftype: FileType_regular, remote_id: "1", expanded_local_path: filepath.Join(dir, "missing")},
	}}
	if err := m.finalize_transfer(); err == nil {
		t.Fatal("Creating a hard link to a missing file should fail")
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != original {
		t.Fatalf("Existing destination was not preserved: %q, %v", data, err)
	}
	assert_no_temp_files(t, dir, "existing")
}

func TestReceiveHardlinkOverExistingLinks(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprintf("same=%t", same), func(t *testing.T) {
			dir := t.TempDir()
			target, dest := filepath.Join(dir, "target"), filepath.Join(dir, "dest")
			if err := os.WriteFile(target, []byte("contents"), 0o644); err != nil {
				t.Fatal(err)
			}
			if same {
				if err := os.Link(target, dest); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(dest, []byte("other"), 0o644); err != nil {
				t.Fatal(err)
			}
			m := link_manager(true, target, dest)
			if err := m.finalize_transfer(); err != nil {
				t.Fatal(err)
			}
			a, aerr := os.Lstat(target)
			b, berr := os.Lstat(dest)
			if aerr != nil || berr != nil || !os.SameFile(a, b) {
				t.Fatalf("Destination is not a hard link to the target: %v %v", aerr, berr)
			}
			assert_no_temp_files(t, dir, "dest", "target")
		})
	}
}

func TestReceiveRefusesPathsViaCreatedSymlink(t *testing.T) {
	type env struct{ dest, outside, link string }
	setup := func(t *testing.T) env {
		t.Helper()
		dir := t.TempDir()
		e := env{dest: filepath.Join(dir, "dest"), outside: filepath.Join(dir, "outside")}
		e.link = filepath.Join(e.dest, "link")
		for _, d := range []string{e.dest, e.outside} {
			if err := os.Mkdir(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(e.outside, "secret"), []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.dest, "reg"), []byte("reg"), 0o644); err != nil {
			t.Fatal(err)
		}
		return e
	}
	assert_outside_untouched := func(t *testing.T, e env) {
		t.Helper()
		if entries, err := os.ReadDir(e.outside); err != nil || len(entries) != 1 || entries[0].Name() != "secret" {
			t.Fatalf("Directory outside the destination was modified: %v, %v", entries, err)
		}
		for _, x := range []string{e.outside, filepath.Join(e.outside, "secret")} {
			if st, err := os.Stat(x); err != nil || st.Mode().Perm() != utils.IfElse(x == e.outside, fs.FileMode(0o700), 0o600) {
				t.Fatalf("Permissions of %s outside the destination were changed: %v, %v", x, st, err)
			}
		}
	}
	// The symlink link -> outside followed by entries that try to use it
	files := func(e env, extra ...*remote_file) []*remote_file {
		return append([]*remote_file{
			{ftype: FileType_regular, remote_id: "reg", expanded_local_path: filepath.Join(e.dest, "reg"), permissions: 0o644},
			{ftype: FileType_symlink, remote_id: "link", expanded_local_path: e.link, remote_symlink_value: e.outside, permissions: 0o777},
		}, extra...)
	}

	for _, tc := range []struct {
		name, expected_error string
		entries              func(env) []*remote_file
	}{
		{"directory", "created earlier in this transfer", func(e env) []*remote_file {
			return []*remote_file{{ftype: FileType_directory, expanded_local_path: filepath.Join(e.link, "d"), permissions: 0o755}}
		}},
		{"symlink", "created earlier in this transfer", func(e env) []*remote_file {
			return []*remote_file{{ftype: FileType_symlink, expanded_local_path: filepath.Join(e.link, "s"), remote_symlink_value: "/", permissions: 0o777}}
		}},
		{"hardlink", "created earlier in this transfer", func(e env) []*remote_file {
			return []*remote_file{{ftype: FileType_link, expanded_local_path: filepath.Join(e.link, "h"), remote_target: "reg"}}
		}},
		{"regular_metadata", "created earlier in this transfer", func(e env) []*remote_file {
			return []*remote_file{{ftype: FileType_regular, expanded_local_path: filepath.Join(e.link, "secret"), permissions: 0o777}}
		}},
		{"hardlink_target", "created earlier in this transfer", func(e env) []*remote_file {
			return []*remote_file{
				{ftype: FileType_regular, remote_id: "secret", expanded_local_path: filepath.Join(e.link, "secret"), permissions: 0o600},
				{ftype: FileType_link, expanded_local_path: filepath.Join(e.dest, "h"), remote_target: "secret"},
			}
		}},
		{"hardlink_to_symlink", "is not a regular file", func(e env) []*remote_file {
			return []*remote_file{{ftype: FileType_link, expanded_local_path: filepath.Join(e.dest, "h"), remote_target: "link", permissions: 0o777}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			m := manager{files: files(e, tc.entries(e)...)}
			err := m.finalize_transfer()
			if err == nil || !strings.Contains(err.Error(), tc.expected_error) {
				t.Fatalf("Did not fail with %q: %v", tc.expected_error, err)
			}
			assert_outside_untouched(t, e)
			assert_no_temp_files(t, e.dest, "link", "reg")
		})
	}

	// Entries at the same path as a created symlink must not chmod its target
	for _, ftype := range []FileType{FileType_directory, FileType_regular} {
		t.Run(fmt.Sprintf("no_chmod_via_symlink/%s", ftype), func(t *testing.T) {
			e := setup(t)
			m := manager{files: files(e, &remote_file{ftype: ftype, expanded_local_path: e.link, permissions: 0o555})}
			if err := m.finalize_transfer(); err != nil {
				t.Fatal(err)
			}
			assert_outside_untouched(t, e)
		})
	}

	t.Run("no_metadata_on_failure", func(t *testing.T) {
		e := setup(t)
		ro := filepath.Join(e.dest, "ro")
		defer func() { _ = os.Chmod(ro, 0o755) }()
		m := manager{files: []*remote_file{
			{ftype: FileType_directory, expanded_local_path: ro, permissions: 0o555},
			{ftype: FileType_link, expanded_local_path: filepath.Join(ro, "h"), remote_target: "missing"},
		}}
		if err := m.finalize_transfer(); err == nil {
			t.Fatal("Hard link to a missing target did not fail")
		}
		if st, err := os.Stat(ro); err != nil || st.Mode().Perm() != 0o755 {
			t.Fatalf("Directory metadata was applied despite failure: %v, %v", st, err)
		}
	})

	t.Run("pre_existing_symlink_followed", func(t *testing.T) {
		e := setup(t)
		pre := filepath.Join(e.dest, "pre")
		if err := os.Symlink(e.outside, pre); err != nil {
			t.Fatal(err)
		}
		// The created symlink ensures the parent check is not skipped
		m := manager{files: files(e, &remote_file{ftype: FileType_directory, expanded_local_path: filepath.Join(pre, "ok"), permissions: 0o755})}
		if err := m.finalize_transfer(); err != nil {
			t.Fatal(err)
		}
		if st, err := os.Stat(filepath.Join(e.outside, "ok")); err != nil || !st.IsDir() {
			t.Fatalf("Directory was not created via a pre-existing symlink: %v, %v", st, err)
		}
	})

	t.Run("identical_pre_existing_symlink", func(t *testing.T) {
		// For example, mirror mode with overlapping specs
		e := setup(t)
		if err := os.Symlink(e.outside, e.link); err != nil {
			t.Fatal(err)
		}
		m := manager{files: files(e, &remote_file{ftype: FileType_regular, expanded_local_path: filepath.Join(e.link, "secret"), permissions: 0o600})}
		if err := m.finalize_transfer(); err != nil {
			t.Fatal(err)
		}
		assert_outside_untouched(t, e)
	})
}
