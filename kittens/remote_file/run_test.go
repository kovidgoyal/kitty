// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package remote_file

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/kittens/ssh"
)

// TestRunOnRemoteCommand checks that all login shells pass the path on to the
// program unchanged and do not run anything in it
//
//kitty:race
func TestRunOnRemoteCommand(t *testing.T) {
	dir := t.TempDir()
	write := func(name, script string) string {
		ans := filepath.Join(dir, name)
		if err := os.WriteFile(ans, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
		return ans
	}
	editor := write("editor", `printf '%s\0' "$@" > "$KITTY_TEST_ARGS"`)
	// Like sshd, runs the arguments after the hostname in the login shell
	conn := &SSHConnectionData{Hostname: "host", Binary: write("ssh", `while [ "$1" != "--" ]; do shift; done; shift 2; exec "$KITTY_TEST_SHELL" -c "$*"`)}
	all_bytes := make([]byte, 0, 256)
	for i := 1; i < 256; i++ {
		all_bytes = append(all_bytes, byte(i))
	}
	paths := []string{
		"/plain", "/with space", "/it's", `/a"b`, `/trailing\`, "/-x", "/+x", "/~", "/*", "/%s%b", `/\0101_0101`, "/newline at end\n", "/a!b!!",
		"/$(touch marker)", "/`touch marker`", "/a;touch marker", "/a\ntouch marker\nb", `/a\'"; touch marker; #`, "/a' ; touch marker; '",
		"/" + string(all_bytes), "/" + strings.Repeat("long", 1000),
	}
	found := false
	for _, shell := range []string{"sh", "bash", "zsh", "dash", "ksh", "fish", "tcsh", "csh"} {
		exe, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		found = true
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			cwd := t.TempDir()
			args, marker := filepath.Join(cwd, "args"), filepath.Join(cwd, "marker")
			for _, tc := range []struct{ command, extra_arg string }{
				{ssh.NewConfig().Remote_file_command, "--wait"},
				{`x='it'\''s!\'; "$KITTY_TEST_EDITOR" "$x"`, `it's!\`},
			} {
				for _, path := range paths {
					_ = os.Remove(args)
					argv := conn.run_command(tc.command, path)
					cmd := exec.Command(argv[0], argv[1:]...)
					cmd.Dir = cwd
					cmd.Env = append(os.Environ(), "HOME="+cwd, "VISUAL=", "PATH="+dir+":"+os.Getenv("PATH"), "EDITOR=editor --wait", "KITTY_TEST_EDITOR="+editor, "KITTY_TEST_ARGS="+args, "KITTY_TEST_SHELL="+exe)
					if output, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("running with path %#v failed: %v\n%s", path, err, output)
					}
					if data, err := os.ReadFile(args); err != nil || string(data) != tc.extra_arg+"\x00"+path+"\x00" {
						t.Fatalf("incorrect arguments for path %#v: %#v %v", path, string(data), err)
					}
					if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
						t.Fatalf("something in the path %#v was run", path)
					}
				}
			}
		})
	}
	if !found {
		t.Skip("no shells found")
	}
}

func TestRunOnRemoteErrors(t *testing.T) {
	conn := &SSHConnectionData{Hostname: "host", Binary: filepath.Join(t.TempDir(), "missing")}
	for _, path := range []string{"", "-x", "+x", "a/b"} {
		if err := run_on_remote(conn, path, "", nil); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Errorf("the path %#v was not rejected: %v", path, err)
		}
	}
	if err := run_on_remote(&SSHConnectionData{Domain: "docker:x"}, "/x", "", nil); err == nil {
		t.Error("running in a domain that does not use ssh did not fail")
	}
}
