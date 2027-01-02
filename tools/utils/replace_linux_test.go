// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func file_for_update(t *testing.T, contents []byte, perm os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, contents, perm); err != nil {
		t.Fatal(err)
	}
	return path
}

const sleep_env_var = "KITTY_TEST_SLEEP"
const file_size_limit_env_var = "KITTY_TEST_FILE_SIZE_LIMIT"

// The test binary is used as a program that stays running, as system programs
// such as sleep can be multi-call binaries that refuse to run when renamed
func init() {
	if os.Getenv(sleep_env_var) != "" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
}

// Run the copy of the test binary at path until the end of the test
func run_program(t *testing.T, path string) {
	t.Helper()
	for range 100 {
		cmd := exec.Command(path)
		cmd.Env = append(os.Environ(), sleep_env_var+"=1")
		err := cmd.Start()
		if err == nil {
			t.Cleanup(func() {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			})
			return
		}
		// another process being started can briefly hold it open for writing
		if !errors.Is(err, unix.ETXTBSY) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("Could not run %s", path)
}

func TestUpdateFileContentsKeepsXattrs(t *testing.T) {
	path := file_for_update(t, []byte("original"), 0o600)
	if err := unix.Setxattr(path, "user.kitty", []byte("value"), 0); err != nil {
		if errors.Is(err, unix.ENOTSUP) {
			t.Skip("The filesystem does not support extended attributes")
		}
		t.Fatal(err)
	}
	if err := UpdateFileContents(path, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	assert_file_contents(t, path, "changed")
	buf := make([]byte, 64)
	if n, err := unix.Getxattr(path, "user.kitty", buf); err != nil || string(buf[:n]) != "value" {
		t.Fatalf("The extended attribute was lost: %v", err)
	}
}

// A new file can inherit an ACL from the directory that the old one lacks
func TestCanReplaceFileWithStagedXattrs(t *testing.T) {
	path := file_for_update(t, nil, 0o600)
	existing, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer existing.Close()
	staged, err := os.Create(path + "-staged")
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	if err = unix.Fsetxattr(int(staged.Fd()), "user.kitty", []byte("value"), 0); err != nil {
		t.Skip("The filesystem does not support extended attributes")
	}
	if ok, err := CanReplaceFile(existing, staged); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestSameSELinuxAccess(t *testing.T) {
	const label = "system_u:object_r:etc_t:s0"
	for other, expected := range map[string]bool{
		label:                            true,
		"unconfined_u:object_r:etc_t:s0": true,
		"system_u:object_r:shadow_t:s0":  false,
		"system_u:object_r:etc_t:s0:c1":  false,
		"":                               false,
	} {
		if same_selinux_access(label, other) != expected {
			t.Fatalf("Wrong result for: %#v", other)
		}
	}
}

func TestUpdateFileContentsOfRunningProgram(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	path := file_for_update(t, program, 0o700)
	run_program(t, path)
	skip_if_not_replaceable(t, path)
	// it can be replaced
	if err = UpdateFileContents(path, []byte("changed"), 0o700); err != nil {
		t.Fatal(err)
	}
	assert_file_contents(t, path, "changed")
	// but not written in place, which a hard link requires
	path = file_for_update(t, program, 0o700)
	if err = os.Link(path, path+"2"); err != nil {
		t.Fatal(err)
	}
	run_program(t, path)
	if err = UpdateFileContents(path, []byte("changed"), 0o700); !errors.Is(err, unix.ETXTBSY) {
		t.Fatalf("Unexpected error: %v", err)
	}
	assert_file_contents(t, path, string(program))
}

func TestUpdateFileContentsInPlaceFailures(t *testing.T) {
	path := file_for_update(t, []byte("original"), 0o600)
	if err := os.Link(path, path+"2"); err != nil { // force writing in place
		t.Fatal(err)
	}
	t.Run("locked", func(t *testing.T) {
		defer func(orig time.Duration) { in_place_lock_timeout = orig }(in_place_lock_timeout)
		in_place_lock_timeout = time.Millisecond
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err = unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
			t.Skip("The filesystem does not support locking")
		}
		if err = UpdateFileContents(path, []byte("changed"), 0o600); err == nil {
			t.Fatal("No error when the file is locked")
		}
		assert_file_contents(t, path, "original")
	})
	t.Run("restored", func(t *testing.T) {
		// A file size limit makes the write fail part way through. The limit
		// applies to the whole process, including to the log file go test has
		// the test binary write, so use it only in a child process, which has
		// no such log file.
		if os.Getenv(file_size_limit_env_var) == "" {
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(exe, "-test.run", "^TestUpdateFileContentsInPlaceFailures$/^restored$")
			cmd.Env = append(os.Environ(), file_size_limit_env_var+"=1")
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
			return
		}
		var orig unix.Rlimit
		if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &orig); err != nil {
			t.Fatal(err)
		}
		limit := orig
		limit.Cur = 16
		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
			t.Fatal(err)
		}
		err := UpdateFileContents(path, []byte("longer than the file size limit"), 0o600)
		if rerr := unix.Setrlimit(unix.RLIMIT_FSIZE, &orig); rerr != nil {
			t.Fatal(rerr)
		}
		if !errors.Is(err, unix.EFBIG) {
			t.Fatalf("Unexpected error: %v", err)
		}
		assert_file_contents(t, path, "original")
	})
}
