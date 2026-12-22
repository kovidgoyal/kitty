// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package ssh

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var _ = fmt.Print

func TestSSHCommandForDomain(t *testing.T) {
	conf := t.TempDir()
	t.Setenv("KITTY_CONFIG_DIRECTORY", conf)
	set_conf := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(conf, "ssh.conf"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	set_conf("")
	c, err := CommandForDomain("host.test", "me", "23", []string{"-o", "A=b", "-4"}, "a b", false)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(c.Argv, "--")
	// for ssh the first value of an option is the one that is used
	expected := "-o RemoteCommand=none -o A=b -4 -o ControlPath=none -o ConnectTimeout=20 -o ServerAliveInterval=15 -o ServerAliveCountMax=3 -T -l me -p 23"
	if q := strings.Join(c.Argv[1:i], " "); q != expected || c.Argv[i+1] != "host.test" {
		t.Errorf("Unexpected ssh command: %s", c.Argv)
	}
	for _, bad := range [][]string{{"-V"}, {"--nope"}, {"other.host"}} {
		if _, err := CommandForDomain("h", "", "", bad, "", false); err == nil {
			t.Errorf("The options %q did not cause an error", bad)
		}
	}
	set_conf("hostname delegated\ndelegate ssh\n")
	if _, err := CommandForDomain("delegated", "", "", nil, "", false); err == nil {
		t.Error("Using a delegated host did not cause an error")
	}

	// run what ssh would run on the other computer
	const old_kitten = "#!/bin/sh\necho Unknown command: domain >&2; exit 1\n"
	const new_kitten = "#!/bin/sh\n[ \"$1\" = \"--version\" ] && exit 0\n[ \"$3\" = \"--help\" ] && exit 0\necho \"$1:$2:$3:$" + DomainShellEnvVar + ":$MY_VAR\"; exec cat\n"
	const updatable_kitten = "#!/bin/sh\n[ \"$*\" = \"update-self --fetch-version nightly\" ] || exit 1\ncp \"$HOME/new-kitten\" \"$0.new\" && mv \"$0.new\" \"$0\"\n"
	// nothing is actually downloaded
	const curl = "#!/bin/sh\ncase \"$2\" in\n*/releases/download/nightly/kitten-*.xz) exit 1;;\n*/releases/download/nightly/kitten-*) cat \"$HOME/new-kitten\";;\n*) exit 1;;\nesac\n"
	run := func(interpreter, in_path, installed, nightly string) (string, string, error) {
		t.Helper()
		set_conf("interpreter " + interpreter + "\nlogin_shell sh\nenv MY_VAR=x y\nremote_kitty no\n")
		c, err := CommandForDomain("host.test", "", "", nil, "a b", false)
		if err != nil {
			t.Fatal(err)
		}
		home := t.TempDir()
		for path, text := range map[string]string{
			"bin/kitten": in_path, "bin/curl": curl, "new-kitten": nightly, ".local/share/kitty-ssh-kitten/kitty/install-tool/kitten": installed,
		} {
			path = filepath.Join(home, path)
			if text == "" {
				continue
			}
			if err = os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
				err = os.WriteFile(path, []byte(text), 0o700)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		remote := c.Argv[slices.Index(c.Argv, "--")+2:]
		cmd := exec.Command("sh", "-c", strings.Join(remote, " "))
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + filepath.Join(home, "bin") + ":/usr/local/bin:/usr/bin:/bin", "TERM=xterm-kitty", "SHELL=/bin/sh"}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		stderr := strings.Builder{}
		cmd.Stderr = &stderr
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(stdin, c.Input); err != nil {
			t.Fatal(err)
		}
		// the rest is sent only after the bridge has started, as there it is not known how much of STDIN was read
		out := bufio.NewReader(stdout)
		greeting, err := out.ReadString('\n')
		if err == nil {
			_, err = io.WriteString(stdin, "\x00for the\ndaemon")
		}
		_ = stdin.Close()
		rest, _ := io.ReadAll(out)
		if werr := cmd.Wait(); werr != nil {
			err = werr
		}
		return greeting + string(rest), stderr.String(), err
	}
	expected = "domain:bridge:local:a%20b:sh:x y\n\x00for the\ndaemon"
	for _, interpreter := range []string{"sh", "python3"} {
		if _, err := exec.LookPath(interpreter); err != nil {
			continue
		}
		out, errs, err := run(interpreter, new_kitten, "", "")
		if err != nil || out != expected {
			t.Fatalf("Unexpected output with %s: %#v with error: %v and STDERR: %s", interpreter, out, err, errs)
		}
	}
	for name, x := range map[string][2]string{
		"none": {}, "old in PATH": {old_kitten, ""}, "old installed": {"", updatable_kitten}, "both old": {old_kitten, updatable_kitten}, "installed": {old_kitten, new_kitten},
	} {
		if out, errs, err := run("sh", x[0], x[1], new_kitten); err != nil || out != expected {
			t.Fatalf("Unexpected output when the kitten on the other computer is: %s: %#v with error: %v and STDERR: %s", name, out, err, errs)
		}
	}
	if out, errs, err := run("sh", old_kitten, "", old_kitten); err == nil || !strings.Contains(errs, "no kitten that supports domains") {
		t.Fatalf("Unexpected output with an old kitten: %#v and STDERR: %s", out, errs)
	}
}
