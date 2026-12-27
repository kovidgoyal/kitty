// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package ssh

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"github.com/google/go-cmp/cmp"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty"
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
	c, err := CommandForDomain("host.test", "me", "23", []string{"-o", "A=b", "-4"}, "a b", false, DomainFiles{})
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
		if _, err := CommandForDomain("h", "", "", bad, "", false, DomainFiles{}); err == nil {
			t.Errorf("The options %q did not cause an error", bad)
		}
	}
	set_conf("hostname delegated\ndelegate ssh\n")
	if _, err := CommandForDomain("delegated", "", "", nil, "", false, DomainFiles{}); err == nil {
		t.Error("Using a delegated host did not cause an error")
	}

	// run what ssh would run on the other computer
	const old_kitten = "#!/bin/sh\necho Unknown command: domain >&2; exit 1\n"
	const new_kitten = "#!/bin/sh\n[ \"$1\" = \"--version\" ] && exit 0\n[ \"$3\" = \"--help\" ] && exit 0\necho \"$1:$2:$3:[$MY_VAR]$(test \"$PWD\" = / && echo cwd)\"; exec cat\n"
	const updatable_kitten = "#!/bin/sh\n[ \"$*\" = \"update-self --fetch-version nightly\" ] || exit 1\ncp \"$HOME/new-kitten\" \"$0.new\" && mv \"$0.new\" \"$0\"\n"
	// nothing is actually downloaded
	const curl = "#!/bin/sh\ncase \"$2\" in\n*/releases/download/nightly/kitten-*.xz) exit 1;;\n*/releases/download/nightly/kitten-*) cat \"$HOME/new-kitten\";;\n*) exit 1;;\nesac\n"
	run_in := func(home, interpreter, in_path, installed, nightly string) (string, string, error) {
		t.Helper()
		set_conf("interpreter " + interpreter + "\nlogin_shell sh\nenv MY_VAR=x y\ncwd /\nshell_integration no-title\nremote_kitty no\n")
		c, err := CommandForDomain("host.test", "", "", nil, "a b", false, DomainFiles{})
		if err != nil {
			t.Fatal(err)
		}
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
	run := func(interpreter, in_path, installed, nightly string) (string, string, error) {
		t.Helper()
		return run_in(t.TempDir(), interpreter, in_path, installed, nightly)
	}
	// env and cwd from ssh.conf are not for the daemon, see WithSSHConf()
	expected = "domain:bridge:local:a%20b:[]\n\x00for the\ndaemon"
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
	// kittens of various versions, that support domains
	versioned := func(label, version string) string {
		return "#!/bin/sh\n[ \"$1\" = \"--version\" ] && { echo kitten " + version + " created by X; exit 0; }\n" +
			"[ \"$3\" = \"--help\" ] && exit 0\nif [ \"$1\" = \"update-self\" ]; then echo x >> \"$HOME/updates\"; " +
			"[ -f \"$HOME/new-kitten\" ] || exit 1; cp \"$HOME/new-kitten\" \"$0.new\" && mv \"$0.new\" \"$0\"; exit; fi\necho " + label + "\nexec cat\n"
	}
	current, newer := versioned("current", kitty.VersionString), versioned("newer", "999.0.0")
	for name, x := range map[string]struct{ in_path, installed, nightly, expected string }{
		"installed is older":          {"", versioned("old", "0.1.0"), current, "current"},
		"update fails":                {"", versioned("old", "0.1.0"), "", "old"},
		"installed is newer":          {"", newer, current, "newer"},
		"older in PATH":               {versioned("path", "0.1.0"), current, "", "current"},
		"older in PATH, older update": {versioned("path", "0.2.0"), versioned("old", "0.1.0"), "", "path"},
		"newer in PATH":               {newer, current, "", "newer"},
		"only in PATH and older":      {versioned("path", "0.1.0"), "", current, "path"},
	} {
		out, errs, err := run("sh", x.in_path, x.installed, x.nightly)
		if err != nil || !strings.HasPrefix(out, x.expected+"\n") {
			t.Fatalf("Unexpected output when: %s: %#v with error: %v and STDERR: %s", name, out, err, errs)
		}
	}
	// a failed update is not tried again for a while
	installed := versioned("old", "0.1.0")
	home := t.TempDir()
	for range 2 {
		if out, errs, err := run_in(home, "sh", "", installed, ""); err != nil || !strings.HasPrefix(out, "old\n") {
			t.Fatalf("Unexpected output: %#v with error: %v and STDERR: %s", out, err, errs)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(home, "updates")); err != nil || string(raw) != "x\n" {
		t.Fatalf("Unexpected update attempts: %#v with error: %v", string(raw), err)
	}

	if out, errs, err := run("sh", old_kitten, "", old_kitten); err == nil || !strings.Contains(errs, "no kitten that supports domains") {
		t.Fatalf("Unexpected output with an old kitten: %#v and STDERR: %s", out, errs)
	}
}

func TestDomainSettings(t *testing.T) {
	conf := t.TempDir()
	t.Setenv("KITTY_CONFIG_DIRECTORY", conf)
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(conf, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// absolute paths, as the location of the config directory is cached
	red := write("red.conf", "background #ff0000\nfont_size 12\n")
	blue := write("blue.conf", "background #0000ff\n")
	path := write("domains.conf", "color_scheme "+red+"\ndomain ssh://*@prod.* other\ncopy a\n"+
		"domain work\ncopy b\ncolor_scheme "+red+"\ncolor_scheme_dark "+blue+"\nnope x\n")
	load := func(address string, names ...string) *DomainSettings {
		t.Helper()
		ans, bad_lines, err := LoadDomainSettings(address, names, path)
		if err != nil || len(bad_lines) != 1 {
			t.Fatal(bad_lines, err)
		}
		return ans
	}
	for address, expected := range map[string]string{"ssh://me@prod.example.com/x": "a", "ssh://me@prod.x -o A=b": "a", "ssh://prod.x": ""} {
		if actual := strings.Join(load(address).Copy, " "); actual != expected {
			t.Errorf("Unexpected files for %s: %#v", address, actual)
		}
	}
	if s := load("local:x"); s.ColorScheme != red || len(s.Copy) != 0 {
		t.Errorf("Unexpected settings without a matching block: %#v", s)
	}
	// the last block that matches, on its own
	s := load("ssh://me@prod.x", "work")
	colors, err := s.Colors()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(s.Copy, " ") != "b" || colors["dark"]["background"] == colors["light"]["background"] || colors["light"]["background"] != colors["no_preference"]["background"] {
		t.Errorf("Unexpected settings: %#v %v", s, colors)
	}
	if colors, err = load("x", "other").Colors(); err != nil || len(colors) != 0 {
		t.Errorf("Unexpected colors: %v %v", colors, err)
	}
}

func TestDomainProgramSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "domains.conf")
	conf := "shell_integration inherited\ndomain work\nshell_integration no-cursor\nlogin_shell zsh\ncwd ~/x\n" +
		"env A=$HOME\nenv B\nenv C=_kitty_copy_env_var_\nenv D=_kitty_copy_env_var_\n"
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	load := func(names ...string) DomainProgramSettings {
		t.Helper()
		s, bad_lines, err := LoadDomainSettings("ssh://h", names, path)
		if err != nil || len(bad_lines) != 0 {
			t.Fatal(bad_lines, err)
		}
		return s.ProgramSettings(func(key string) (string, bool) { return "$local", key == "C" })
	}
	if diff := cmp.Diff(DomainProgramSettings{}, load()); diff != "" {
		t.Errorf("Unexpected settings:\n%s", diff)
	}
	expected := DomainProgramSettings{ShellIntegration: "no-cursor", LoginShell: "zsh", Cwd: "~/x", Env: []DomainEnvVar{
		{Name: "A", Value: "$HOME"}, {Name: "B", Delete: true}, {Name: "C", Value: "$local", Literal: true},
	}}
	if diff := cmp.Diff(expected, load("work")); diff != "" {
		t.Errorf("Unexpected settings:\n%s", diff)
	}
}

func TestDomainSettingsWithSSHConf(t *testing.T) {
	conf := t.TempDir()
	t.Setenv("KITTY_CONFIG_DIRECTORY", conf)
	text := "shell_integration no-title\nlogin_shell fish\ncwd /ssh\nenv A=ssh\nhostname other\nlogin_shell nope\n"
	if err := os.WriteFile(filepath.Join(conf, "ssh.conf"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	merged := func(s DomainSettings, options ...string) DomainProgramSettings {
		t.Helper()
		ans, bad_lines, err := s.WithSSHConf("host.test", "", options)
		if err != nil || len(bad_lines) != 0 {
			t.Fatal(bad_lines, err)
		}
		return ans.ProgramSettings(os.LookupEnv)
	}
	expected := DomainProgramSettings{ShellIntegration: "no-title", LoginShell: "fish", Cwd: "/ssh", Env: []DomainEnvVar{{Name: "A", Value: "ssh"}}}
	if diff := cmp.Diff(expected, merged(DomainSettings{ShellIntegration: "inherited"})); diff != "" {
		t.Errorf("Unexpected settings from ssh.conf:\n%s", diff)
	}
	env, err := ParseEnvInstruction("A=domain")
	if err != nil {
		t.Fatal(err)
	}
	expected = DomainProgramSettings{ShellIntegration: "no-cursor", LoginShell: "zsh", Cwd: "/domain", Env: append(expected.Env, DomainEnvVar{Name: "A", Value: "domain"})}
	s := DomainSettings{ShellIntegration: "no-cursor", LoginShell: "zsh", Cwd: "/domain", Env: env}
	if diff := cmp.Diff(expected, merged(s)); diff != "" {
		t.Errorf("domains.conf does not take precedence:\n%s", diff)
	}
	if actual := merged(DomainSettings{}, "--kitten", "login_shell=dash").LoginShell; actual != "dash" {
		t.Errorf("The ssh options were not used: %s", actual)
	}
}

func TestDomainCopy(t *testing.T) {
	conf, home := t.TempDir(), t.TempDir()
	t.Setenv("KITTY_CONFIG_DIRECTORY", conf)
	source := filepath.Join(home, "source")
	for path, text := range map[string]string{source: "hello", filepath.Join(conf, "ssh.conf"): "remote_kitty no\ncopy --dest from-ssh-conf " + source + "\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	extra, errs := (&DomainSettings{Copy: []string{"--dest sub/extra " + source, "/does/not/exist"}}).CopyInstructions()
	if len(errs) != 1 || len(extra) != 1 {
		t.Fatal(extra, errs)
	}
	for _, copy_files := range []bool{true, false} {
		c, err := CommandForDomain("h.test", "", "", nil, "x", false, DomainFiles{Enabled: copy_files, Extra: extra})
		if err != nil {
			t.Fatal(err)
		}
		remote := t.TempDir()
		if err = os.WriteFile(filepath.Join(remote, "kitten"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", strings.Join(c.Argv[slices.Index(c.Argv, "--")+2:], " "))
		cmd.Env = []string{"HOME=" + remote, "PATH=" + remote + ":/usr/bin:/bin", "SHELL=/bin/sh"}
		cmd.Stdin = strings.NewReader(c.Input)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(string(output), err)
		}
		for _, name := range []string{"from-ssh-conf", "sub/extra"} {
			if data, err := os.ReadFile(filepath.Join(remote, name)); (string(data) == "hello") != copy_files {
				t.Errorf("Unexpected %s when copy_files is %v: %#v %v", name, copy_files, string(data), err)
			}
		}
	}
	// what cannot be copied does not prevent copying the rest
	dir := filepath.Join(home, "dir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"a-secret": 0, "b": 0o600} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "c-private"), 0); err != nil {
		t.Fatal(err)
	}
	files, errs := (&DomainSettings{Copy: []string{"--dest d " + dir, "--dest ../up " + source, "--dest ok " + source}}).CopyInstructions()
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	var problems []string
	data, err := CopyArchive(files, func(err error) { problems = append(problems, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tr := tar.NewReader(gr); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	expected_problems := 3
	if os.Geteuid() == 0 {
		expected_problems = 1 // root can read everything
	}
	if len(problems) != expected_problems || !slices.Contains(names, "home/d/b") || !slices.Contains(names, "home/ok") || slices.Contains(names, "home/../up") {
		t.Errorf("Unexpected files: %v with problems: %v", names, problems)
	}

	// nothing is written into what is shared with this computer
	for _, x := range []struct {
		dest, container_home string
		shared               []string
		is_skipped           bool
	}{
		{".bashrc", "/home/u", []string{"/home/u"}, true},
		{"/etc/x", "/home/u", []string{"/home/u"}, false},
		{"/home", "/home/u", []string{"/home/u"}, true},     // a parent of the shared directory
		{".bashrc", "/boxes/x", []string{"/home/u"}, false}, // a home of its own
		{"/home/u/.bashrc", "/boxes/x", []string{"/home/u"}, true},
		{".bashrc", "/home/u/boxes/x", []string{"/home/u", "/tmp"}, false}, // inside the shared one
		{".", "/home/u/boxes/x", []string{"/home/u"}, false},
		{"/home/u/y", "/home/u/boxes/x", []string{"/home/u"}, true},
		{"/tmp/y", "/home/u/boxes/x", []string{"/home/u", "/tmp"}, true},
		{".bashrc", "/tmp/h", []string{"/tmp/h", "/tmp"}, true},
		{".bashrc", "/home", []string{"/home/u"}, false},
		{"u/.bashrc", "/home", []string{"/home/u"}, true},
		{".bashrc", "/root", nil, false},
	} {
		arcname := "home/" + x.dest
		if filepath.IsAbs(x.dest) {
			arcname = "root" + x.dest
		}
		ci := &CopyInstruction{local_path: source, arcname: path.Clean(arcname)}
		ok, skipped := FilesNotShared([]*CopyInstruction{ci}, x.container_home, x.shared)
		if (len(skipped) == 1) != x.is_skipped || len(ok)+len(skipped) != 1 {
			t.Errorf("Unexpected result for: %#v skipped: %v", x, skipped)
		}
	}
}
