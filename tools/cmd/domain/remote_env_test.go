// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kovidgoyal/kitty/kittens/ssh"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

func TestDomainRemoteEnvironment(t *testing.T) {
	cwd := t.TempDir()
	home := utils.Expanduser("~")
	t.Setenv(domain_cwd_env_var, cwd)
	t.Setenv("SSH_CONNECTION", "x")
	t.Setenv("KEPT", "1")
	t.Setenv("REMOVED", "1")
	t.Setenv("CHANGED", "1")
	shell_path := login_shell(map[string]string{"SHELL": os.Getenv("SHELL")})
	run := func(args NewWindowArgs) NewWindowArgs {
		t.Helper()
		args.Env = []string{"CHANGED=2", "REMOVED", "NEW=a=b"}
		if args.Remote == nil {
			args.Remote = &RemoteArgs{ShellIntegration: "no-cursor"}
		}
		if err := args.use_environment_of_daemon(); err != nil {
			t.Fatal(err)
		}
		if args.Remote != nil {
			t.Fatal("The arguments would be used again when running the program again")
		}
		return args
	}
	a := run(NewWindowArgs{Argv: []string{"ls", "-l"}})
	for _, x := range []string{"KEPT=1", "CHANGED=2", "NEW=a=b", "PWD=" + cwd} {
		if !slices.Contains(a.Env, x) {
			t.Errorf("%s not in the environment", x)
		}
	}
	for _, x := range []string{"REMOVED=1", "REMOVED", "CHANGED=1", "SSH_CONNECTION=x", domain_cwd_env_var + "=" + cwd} {
		if slices.Contains(a.Env, x) {
			t.Errorf("%s in the environment", x)
		}
	}
	if !slices.Equal(a.Argv, []string{"ls", "-l"}) || a.Cwd != cwd {
		t.Errorf("Unexpected command: %q in %s", a.Argv, a.Cwd)
	}
	for q, expected := range map[string]string{"~": home, "~/x": filepath.Join(home, "x"), "x": filepath.Join(home, "x"), "/x": "/x"} {
		if a = run(NewWindowArgs{Argv: []string{"ls"}, Cwd: q}); a.Cwd != expected {
			t.Errorf("The directory %s became %s", q, a.Cwd)
		}
	}
	t.Setenv(domain_cwd_env_var, filepath.Join(cwd, "missing"))
	if a = run(NewWindowArgs{Argv: []string{"ls"}}); a.Cwd != home {
		t.Errorf("The directory is %s", a.Cwd)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shell := []string{exe, "run-shell", "--shell=" + shlex.Quote(shell_path) + " -l", "--shell-integration=no-cursor"}
	for _, x := range []struct {
		args     NewWindowArgs
		expected []string
	}{
		{NewWindowArgs{}, shell},
		{NewWindowArgs{Argv: []string{shell_path}}, shell},
		{NewWindowArgs{Remote: &RemoteArgs{ShellIntegration: "no-cursor", StartupCommand: []string{"a", "b"}}}, append(slices.Clone(shell), "a", "b")},
		{NewWindowArgs{Argv: []string{"ls"}, Remote: &RemoteArgs{ShellIntegration: "no-cursor", Hold: true}}, append(slices.Clone(shell), "--env=KITTY_HOLD=1", "ls")},
	} {
		if a = run(x.args); !slices.Equal(a.Argv, x.expected) {
			t.Errorf("Unexpected command: %q instead of %q", a.Argv, x.expected)
		}
	}
	t.Setenv(ssh.DomainLoginShellEnvVar, "no")
	if a = run(NewWindowArgs{}); a.Argv[2] != "--shell="+shlex.Quote(shell_path) {
		t.Errorf("A login shell was used: %q", a.Argv)
	}
	for path, expected := range map[string]bool{"/bin/sh": true, "": false, "/usr/sbin/nologin": false, "/bin/false": false} {
		if is_usable_shell(path) != expected {
			t.Errorf("Incorrect use of the shell: %#v", path)
		}
	}
}

func TestDomainAgentPath(t *testing.T) {
	address := Address{Scheme: "local", Name: fmt.Sprintf("agent-test-%d", os.Getpid())}
	dir, err := sockets_dir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, address.hash()+".agent")
	t.Cleanup(func() { _ = os.Remove(path) })
	// the second is a later connection and the third one is from a program in the domain
	for _, x := range [][2]string{{"/first", "/first"}, {"/second", "/second"}, {path, "/second"}} {
		t.Setenv("SSH_AUTH_SOCK", x[0])
		if err := use_stable_agent_path(address); err != nil {
			t.Fatal(err)
		}
		if q := os.Getenv("SSH_AUTH_SOCK"); q != path {
			t.Fatalf("The path of the agent is: %s", q)
		}
		if q, err := os.Readlink(path); err != nil || q != x[1] {
			t.Fatalf("The agent is: %s with error: %v", q, err)
		}
	}
}

func TestDomainRemoteSettings(t *testing.T) {
	cwd := t.TempDir()
	if err := os.Mkdir(filepath.Join(cwd, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(domain_cwd_env_var, cwd)
	t.Setenv("BASE", cwd)
	t.Setenv("REMOVED", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(cwd_of_client, default_cwd string) NewWindowArgs {
		t.Helper()
		args := NewWindowArgs{Cwd: cwd_of_client, Env: []string{"OVERRIDDEN=launch", "TERM=xterm-kitty", "COLORTERM=truecolor"}, Remote: &RemoteArgs{
			ShellIntegration: "no-cursor", LoginShell: "$BASE/shell", DefaultCwd: default_cwd,
			DomainEnv: []ssh.DomainEnvVar{
				{Name: "EXPANDED", Value: "${BASE}:$(x)"}, {Name: "LITERAL", Value: "$BASE", Literal: true},
				{Name: "REMOVED", Delete: true}, {Name: "OVERRIDDEN", Value: "conf"}, {Name: "TERM", Value: "dumb"},
			}}}
		if err := args.use_environment_of_daemon(); err != nil {
			t.Fatal(err)
		}
		return args
	}
	a := run("", "$BASE/sub")
	for _, x := range []string{"EXPANDED=" + cwd + ":$(x)", "LITERAL=$BASE", "OVERRIDDEN=launch", "TERM=dumb", "COLORTERM=truecolor"} {
		if !slices.Contains(a.Env, x) {
			t.Errorf("%s not in the environment", x)
		}
	}
	if slices.Contains(a.Env, "REMOVED=1") {
		t.Errorf("The variable was not removed")
	}
	expected := []string{exe, "run-shell", "--shell=" + shlex.Quote(cwd+"/shell") + " -l", "--shell-integration=no-cursor"}
	if !slices.Equal(a.Argv, expected) || a.Cwd != filepath.Join(cwd, "sub") {
		t.Errorf("Unexpected command: %q in %s", a.Argv, a.Cwd)
	}
	if a = run("/", "$BASE/sub"); a.Cwd != "/" {
		t.Errorf("The requested directory was not used: %s", a.Cwd)
	}
	if a = run("", "/does/not/exist"); a.Cwd != cwd {
		t.Errorf("Unexpected directory: %s", a.Cwd)
	}
}

func TestDomainChooseShell(t *testing.T) {
	dir := t.TempDir()
	bash, zsh, missing := filepath.Join(dir, "bash"), filepath.Join(dir, "zsh"), filepath.Join(dir, "missing")
	for _, x := range []string{bash, zsh} {
		if err := os.WriteFile(x, nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for expected, candidates := range map[string][]string{
		zsh:       {"/usr/sbin/nologin", zsh},
		bash:      {missing, ""},
		"/bin/sh": {"/bin/false", ""},
	} {
		if actual := choose_shell(bash, candidates...); actual != expected {
			t.Errorf("Unexpected shell for %q: %s", candidates, actual)
		}
	}
}
