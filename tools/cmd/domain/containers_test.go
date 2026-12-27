// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/kittens/ssh"
)

var _ = fmt.Print

func TestDomainContainerCommands(t *testing.T) {
	t.Setenv("KITTY_PID", "1")
	for spec, expected := range map[string][]string{
		"podman://c":                         {"podman", "exec", "-i", "c", "sh"},
		"docker://u%3ag@c/x --context 'a b'": {"docker", "--context", "a b", "exec", "-i", "--user=u:g", "c", "sh"},
		"distrobox://c --root":               {"distrobox", "enter", "--root", "--no-tty", "--no-workdir", "--name", "c", "--", "sh"},
		"exec:x sudo podman exec -i 'c'":     {"sudo", "podman", "exec", "-i", "c", "sh"},
	} {
		a, err := ParseAddress(spec)
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := a.container_shell_command()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(cmd.Args, expected) {
			t.Errorf("Unexpected command for %s: %q", spec, cmd.Args)
		}
		if slices.Contains(cmd.Env, "KITTY_PID=1") {
			t.Error("The environment of kitty is used in the container")
		}
	}
	a := Address{Scheme: "distrobox", Host: "c", Options: "--clean-path -r"}
	if cmd, err := a.engine_command("list", "--no-color"); err != nil || !slices.Equal(cmd.Args, []string{"distrobox", "list", "-r", "--no-color"}) {
		t.Errorf("Unexpected command: %v with error: %v", cmd, err)
	}
	const output = `ID           | NAME                 | STATUS             | IMAGE
1c61c5c2d4c3 | up                   | Up 3 minutes       | debian
1c61c5c2d4c4 | down                 | Exited (0) 2 days  | debian
`
	for name, expected := range map[string]container_state{"up": container_running, "down": container_stopped, "u": container_missing, "debian": container_missing} {
		if state := parse_distrobox_list(output, name); state != expected {
			t.Errorf("Unexpected state of %s: %v", name, state)
		}
	}
}

type fake_container struct {
	io.Reader
	bytes.Buffer
}

func (f *fake_container) Read(p []byte) (int, error) { return f.Reader.Read(p) }

func TestDomainSendKitten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kitten")
	if err := os.WriteFile(path, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(static_kitten_env_var, path)
	run := func(output string) (sent, rest string, err error) {
		f := &fake_container{Reader: strings.NewReader(output)}
		err = answer_bootstrap_script(f, ssh.DomainFiles{})
		data, rerr := io.ReadAll(f.Reader)
		if rerr != nil {
			t.Fatal(rerr)
		}
		return f.String(), string(data), err
	}
	// what follows is for the mux
	sent, rest, err := run("Welcome\n" + container_send_kitten + "static:Linux:x86_64\n" + container_run_bridge + "\n" + mux_greeting)
	if err != nil || rest != mux_greeting || sent != "3 "+id_of_static_kitten()+"\nabc" {
		t.Errorf("Sent: %#v leaving: %#v with error: %v", sent, rest, err)
	}
	for _, x := range []string{"static:SunOS:x86_64", "static:Linux:vax", "other:Linux:x86_64"} {
		// not an error if there is a kitten in the container
		if sent, _, err = run(container_send_kitten + x + "\n" + container_run_bridge + "\n"); err != nil || sent != "0 none\n" {
			t.Errorf("Sent: %#v with error: %v", sent, err)
		}
		if _, _, err = run(container_send_kitten + x + "\n"); err == nil || errors.Is(err, io.EOF) {
			t.Errorf("Unhelpful error: %v", err)
		}
	}
	if _, _, err = run("x"); !errors.Is(err, io.EOF) {
		t.Errorf("Unexpected error: %v", err)
	}
	if _, _, err = run(strings.Repeat("x\n", max_before_greeting)); err == nil || !strings.Contains(err.Error(), "too much output") {
		t.Errorf("Unexpected error: %v", err)
	}
}
