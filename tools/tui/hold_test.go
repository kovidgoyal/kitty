// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tui

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

func TestProcessExitToken(t *testing.T) {
	is_open := func(fd int) bool {
		var st unix.Stat_t
		return unix.Fstat(fd, &st) == nil
	}
	pid := os.Getpid()
	// the value kitty sets for a file descriptor, in a process with pid
	identity_for := func(fd, pid int) string {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d:%d:%d:%d", fd, st.Dev, st.Ino, pid)
	}
	identity := func(fd int) string { return identity_for(fd, pid) }
	// the read end of a pipe with data in it, the write end closed unless keep_open
	pipe := func(data string, keep_open bool) int {
		fds := make([]int, 2)
		if err := unix.Pipe(fds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Close(fds[0]) })
		if data != "" {
			if _, err := unix.Write(fds[1], []byte(data)); err != nil {
				t.Fatal(err)
			}
		}
		if keep_open {
			t.Cleanup(func() { unix.Close(fds[1]) })
		} else {
			unix.Close(fds[1])
		}
		return fds[0]
	}
	take := func(val string) string {
		t.Setenv(PROCESS_EXIT_TOKEN_FD_ENV_VAR, val)
		ans := TakeProcessExitToken()
		if _, found := os.LookupEnv(PROCESS_EXIT_TOKEN_FD_ENV_VAR); found {
			t.Fatalf("%s=%#v left in the environment", PROCESS_EXIT_TOKEN_FD_ENV_VAR, val)
		}
		return ans
	}

	fd := pipe("ab12CD", false)
	if actual := take(identity(fd)); actual != "ab12CD" {
		t.Fatalf("token: %#v", actual)
	}
	if is_open(fd) {
		t.Fatalf("the pipe with the token was not closed")
	}
	// invalid tokens, the pipe is closed as it is the one from kitty
	for _, data := range []string{"", "ab\x1b\\x", "a:b", strings.Repeat("a", 128)} {
		fd := pipe(data, false)
		if actual := take(identity(fd)); actual != "" {
			t.Fatalf("token for %#v: %#v", data, actual)
		}
		if is_open(fd) {
			t.Fatalf("the pipe with %#v was not closed", data)
		}
	}
	// reading does not block on a pipe that is still open and empty
	if actual := take(identity(pipe("", true))); actual != "" {
		t.Fatalf("token from an empty pipe: %#v", actual)
	}
	// a stale value, for a different pipe, file or process, which is left alone
	other := pipe("ab12", true)
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	devnull := int(f.Fd())
	stale := []string{
		identity_for(other, pid+1), fmt.Sprintf("%d:1:2:%d", other, pid), identity(devnull), "x", "1:2:3:4",
		fmt.Sprint(other), "-5:1:1:" + fmt.Sprint(pid), "100000:1:1:" + fmt.Sprint(pid), identity(other) + ":x",
		strings.Replace(identity(devnull), fmt.Sprint(devnull), fmt.Sprint(other), 1),
	}
	for _, val := range stale {
		if actual := take(val); actual != "" {
			t.Fatalf("token for %#v: %#v", val, actual)
		}
	}
	if !is_open(other) || !is_open(devnull) {
		t.Fatalf("a file descriptor that is not the pipe from kitty was closed")
	}
	buf := make([]byte, 16)
	if n, err := unix.Read(other, buf); err != nil || string(buf[:n]) != "ab12" {
		t.Fatalf("a pipe that is not the one from kitty was read from: %#v %v", string(buf[:n]), err)
	}
	os.Unsetenv(PROCESS_EXIT_TOKEN_FD_ENV_VAR)
	if actual := TakeProcessExitToken(); actual != "" {
		t.Fatalf("token without env var: %#v", actual)
	}

	if actual, expected := ProgramStatusProcessExited(256, "ab12"), "\x1b]7501;process-exited:status=256:token=ab12\x1b\\"; actual != expected {
		t.Fatalf("%#v != %#v", actual, expected)
	}
	if actual, expected := ProgramStatusProcessExited(9, ""), PROGRAM_STATUS_PROCESS_EXITED; actual != expected {
		t.Fatalf("%#v != %#v", actual, expected)
	}
}
