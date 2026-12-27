// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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
		"toolbox://c --log-level debug":      {"toolbox", "--log-level", "debug", "run", "--container", "c", "sh"},
		"k8s://p -n x -c y":                  {"kubectl", "exec", "-n", "x", "-c", "y", "-i", "p", "--", "sh"},
		"incus://c --project x":              {"incus", "--project", "x", "exec", "c", "-T", "--", "sh"},
		"lxd://bob@s:c":                      {"lxc", "exec", "s:c", "-T", "--", "su", "-s", "/bin/sh", "bob"},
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
		err = answer_bootstrap_script(f, Address{}, ssh.DomainFiles{})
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

// A kitten that cannot run itself again, as when run by a loader, is not used
func TestDomainUsableKitten(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "kitten")
	if err = os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	if err = check_kitten(link); err != nil {
		t.Error(err)
	}
	// what runs is not the file that was asked for
	other := filepath.Join(t.TempDir(), "kitten")
	if err = os.WriteFile(other, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = check_kitten(other); err == nil {
		t.Error("A kitten run by something else was accepted")
	}

	// the script uses the first one that passes the check
	fake := func(name string, check_result int) string {
		path := filepath.Join(t.TempDir(), "kitten")
		code := fmt.Sprintf("#!/bin/sh\n[ \"$3\" = --check-kitten ] && { [ \"$4\" = \"$0\" ] && exit %d; exit 1; }\necho %s\n", check_result, name)
		if err := os.WriteFile(path, []byte(code), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	script := strings.Replace(container_bootstrap_script, "\nkitty_domain_main\n", "\n", 1)
	script += "for k in \"$@\"; do run_bridge \"$k\"; done\n"
	output, err := exec.Command("sh", "-c", script, "sh", fake("wrapped", 1), fake("direct", 0)).Output()
	if expected := container_run_bridge + "\ndirect\n"; err != nil || string(output) != expected {
		t.Errorf("Unexpected output: %q %v", output, err)
	}
}

// On macOS even an empty write to a pipe fails with EPIPE once the other end is
// closed, which the script can do as soon as it has all it asked for
type no_empty_writes struct{ io.ReadWriter }

func (s no_empty_writes) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, syscall.EPIPE
	}
	return s.ReadWriter.Write(p)
}

// The part of the bootstrap script that receives files, with sh, against what answers it
func TestDomainContainerFiles(t *testing.T) {
	local := t.TempDir()
	t.Setenv("HOME", local)
	source := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(source, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	instructions, errs := (&ssh.DomainSettings{Copy: []string{"--dest sub/copied " + source}}).CopyInstructions()
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	script := strings.Replace(container_bootstrap_script, "\nkitty_domain_main\n", "\n", 1)
	script += "dir=$1\nreceive_files\necho " + container_run_bridge + "\n"
	run := func(container_home string) (problems []string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", script, "sh", t.TempDir())
		cmd.Env = []string{"HOME=" + container_home, "PATH=/usr/bin:/bin"}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stream := no_empty_writes{&stdio_stream{stdout, stdin}}
		err = answer_bootstrap_script(stream, Address{}, ssh.DomainFiles{
			Extra: instructions, OnError: func(err error) { problems = append(problems, err.Error()) },
		})
		_ = stdin.Close()
		if werr := cmd.Wait(); err != nil || werr != nil {
			t.Fatal(err, werr)
		}
		if markers, err := filepath.Glob(filepath.Join(local, ".kitty-domain-home-check-*")); err != nil || len(markers) != 0 {
			t.Fatal("The marker was not removed", markers, err)
		}
		return
	}
	copied := func(home string) bool {
		data, err := os.ReadFile(filepath.Join(home, "sub/copied"))
		return err == nil && string(data) == "new"
	}
	if problems := run(local); len(problems) != 1 || copied(local) {
		t.Errorf("Copied into a shared home directory, problems: %v", problems)
	}
	remote := t.TempDir()
	if problems := run(remote); len(problems) != 0 || !copied(remote) {
		t.Errorf("Not copied into a separate home directory, problems: %v", problems)
	}
	// a file where a directory is needed makes installing fail
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "sub"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(broken, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(broken, 0o700) }()
	if problems := run(broken); os.Geteuid() != 0 && (len(problems) != 1 || !strings.Contains(problems[0], "Failed to copy")) {
		t.Errorf("Unexpected problems: %v", problems)
	}

	// each request is answered only once
	for _, x := range []string{container_check_home, container_send_files + "no:/x"} {
		f := &fake_container{Reader: strings.NewReader(x + "\n" + x + "\n")}
		if err := answer_bootstrap_script(f, Address{}, ssh.DomainFiles{}); err == nil || !strings.Contains(err.Error(), "twice") {
			t.Errorf("Unexpected error: %v", err)
		}
	}
	if markers, _ := filepath.Glob(filepath.Join(local, ".kitty-domain-home-check-*")); len(markers) != 0 {
		t.Error("The marker was not removed", markers)
	}
}

// The command of Toolbx starts stopped containers, so their state has to be
// checked before running it, without the options of that command
func TestDomainToolboxState(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := "#!/bin/sh\n[ \"$1\" = inspect ] || exit 1\necho exited\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	a, err := ParseAddress("toolbox://c --verbose")
	if err != nil {
		t.Fatal(err)
	}
	if !a.must_check_first() {
		t.Error("The state is not checked first")
	}
	setup := func(*exec.Cmd) {}
	_, err = a.ensure_container(false, setup)
	if _, needs_user := errors.AsType[*needs_user_error](err); !needs_user {
		t.Errorf("Unexpected error: %v", err)
	}
	if was_running, err := a.ensure_container(true, setup); err != nil || was_running {
		t.Errorf("Unexpected result: %v %v", was_running, err)
	}
}

func TestDomainPodState(t *testing.T) {
	a, err := ParseAddress("k8s://p -c one --container two -cthree --container=four -q -it --stdin=true --pod-running-timeout 5s -qc five -qcsix -tnx -n x --quiet")
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := a.engine_command("get", "pod")
	if expected := []string{"kubectl", "get", "-nx", "-n", "x", "pod"}; err != nil || !slices.Equal(cmd.Args, expected) {
		t.Errorf("Unexpected command: %q %v", cmd.Args, err)
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		script                  string
		needs_user, was_running bool
		error_contains          string
	}{
		{"echo Running", false, true, ""},
		{"echo Succeeded", true, false, "finished"},
		{"echo Failed", true, false, "finished"},
		{"echo Pending", false, false, "Pending"},
		{"echo 'Error from server (NotFound): pods \"p\" not found' >&2; exit 1", true, false, "no pod named p"},
		{"echo cannot connect >&2; exit 1", false, false, "cannot connect"},
	} {
		if err = os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		was_running, err := a.ensure_container(true, func(*exec.Cmd) {})
		_, needs_user := errors.AsType[*needs_user_error](err)
		if was_running != tc.was_running || needs_user != tc.needs_user || (err == nil) != (tc.error_contains == "") || (err != nil && !strings.Contains(err.Error(), tc.error_contains)) {
			t.Errorf("Unexpected result with kubectl doing: %s: %v %v", tc.script, was_running, err)
		}
	}
}

func TestDomainInstanceList(t *testing.T) {
	const output = "web-2,RUNNING\nweb,STOPPED\ndb,RUNNING\nup,READY\nvm,FROZEN\nbad,ERROR\n"
	for spec, expected := range map[string]container_state{
		"incus://web": container_stopped, "incus://db": container_running, "incus://s:web-2": container_running, "lxd://up": container_running, "incus://we": container_missing,
	} {
		a, err := ParseAddress(spec)
		if err != nil {
			t.Fatal(err)
		}
		if state, err := a.parse_instance_list(output); err != nil || state != expected {
			t.Errorf("Unexpected state of %s: %v %v", spec, state, err)
		}
	}
	a := Address{Scheme: "incus", Host: "vm"}
	if _, err := a.parse_instance_list(output); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Errorf("Unexpected error: %v", err)
	}
	// not certain to be stopped
	a.Host = "bad"
	_, err := a.parse_instance_list(output)
	if _, needs_user := errors.AsType[*needs_user_error](err); err == nil || needs_user {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestDomainSharedDirectories(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	for scheme, expected := range map[string][]string{
		"podman":    nil,
		"distrobox": {"/home/me", "/tmp"},
		"toolbox":   {"/home/me", "/tmp", "/var/lib/flatpak"},
	} {
		// even a home directory of its own does not make these separate
		actual := shared_directories(Address{Scheme: scheme}, "/other", false)
		if (expected == nil && len(actual) != 0) || slices.ContainsFunc(expected, func(x string) bool { return !slices.Contains(actual, x) }) {
			t.Errorf("Unexpected shared directories for %s: %q", scheme, actual)
		}
	}
}
