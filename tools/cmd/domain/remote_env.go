// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty"
	"github.com/kovidgoyal/kitty/kittens/ssh"
	"github.com/kovidgoyal/kitty/tools/tui/shell_integration"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

// The directory in which the bridge that started the daemon was run
const domain_cwd_env_var = "KITTY_DOMAIN_CWD"

// What is specific to the connection that started the daemon, or for its use only
var not_inherited_from_daemon = append([]string{
	"SSH_TTY", "SSH_CONNECTION", "SSH_CLIENT", "KITTY_PUBLIC_KEY", "KITTY_SHELL_INTEGRATION", "KITTY_DOMAIN", "KITTY_DOMAIN_WINDOW", "KITTY_DOMAIN_PID",
	domain_cwd_env_var, ssh.DomainClientVersionEnvVar,
	ssh.DomainLoginShellEnvVar, "PWD", "OLDPWD", "SHLVL", "_",
}, kitty_env_vars...)

// Users that services run as have a shell that only prints out an error
func is_usable_shell(path string) bool {
	switch filepath.Base(path) {
	case "nologin", "false":
		return false
	}
	return path != ""
}

// The first of the shells that can be used. In containers, for example, those of
// Toolbx, the shell of the user can be one that is not installed in them, in
// which case bash is preferred to sh, as toolbox enter does.
func choose_shell(bash string, candidates ...string) string {
	is_missing := false
	for _, x := range candidates {
		if !is_usable_shell(x) {
			continue
		}
		if _, err := os.Stat(x); errors.Is(err, os.ErrNotExist) {
			is_missing = true
			continue
		}
		return x
	}
	if is_missing {
		if _, err := os.Stat(bash); err == nil {
			return bash
		}
	}
	return "/bin/sh"
}

func login_shell(env map[string]string) string {
	ans, err := utils.LoginShellForCurrentUser()
	if err != nil {
		ans = ""
	}
	return choose_shell("/bin/bash", ans, env["SHELL"])
}

var env_var_reference = regexp.MustCompile(`\$(?:\{[A-Za-z_][A-Za-z0-9_]*\}|[A-Za-z_][A-Za-z0-9_]*)`)

// Only $NAME and ${NAME}, as with the env and cwd settings of the ssh kitten
func expand_env_vars(value string, env map[string]string) string {
	return env_var_reference.ReplaceAllStringFunc(value, func(x string) string {
		return env[strings.Trim(x, "${}")]
	})
}

// The directory for the default_cwd of a client, empty if it cannot be used
func default_cwd(spec, home string, env map[string]string) string {
	ans := expand_env_vars(spec, env)
	switch {
	case ans == "":
		return ""
	case ans == "~" || strings.HasPrefix(ans, "~/"):
		ans = utils.Expanduser(ans)
	case !filepath.IsAbs(ans):
		ans = filepath.Join(home, ans)
	}
	if st, err := os.Stat(ans); err != nil || !st.IsDir() {
		return ""
	}
	return ans
}

// Fill in what the client, being on another computer, does not know, see RemoteArgs
func (args *NewWindowArgs) use_environment_of_daemon() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	env := make(map[string]string)
	for _, x := range os.Environ() {
		if k, v, _ := strings.Cut(x, "="); !slices.Contains(not_inherited_from_daemon, k) {
			env[k] = v
		}
	}
	r := args.Remote
	args.Remote = nil // so that it is not done again when the program is run again
	set_for_domain := make(map[string]bool, len(r.DomainEnv))
	for _, x := range r.DomainEnv {
		set_for_domain[x.Name] = true
		switch {
		case x.Delete:
			delete(env, x.Name)
		case x.Literal:
			env[x.Name] = x.Value
		default:
			env[x.Name] = expand_env_vars(x.Value, env)
		}
	}
	for _, x := range args.Env {
		k, v, found := strings.Cut(x, "=")
		// the client always sends these, they are not from the user
		if (k == "TERM" || k == "COLORTERM") && set_for_domain[k] {
			continue
		}
		if found {
			env[k] = v
		} else {
			delete(env, k)
		}
	}
	home := utils.Expanduser("~")
	if args.Cwd == "" {
		args.Cwd = default_cwd(r.DefaultCwd, home, env)
	}
	switch {
	case args.Cwd == "":
		args.Cwd = os.Getenv(domain_cwd_env_var)
		if st, err := os.Stat(args.Cwd); err != nil || !st.IsDir() {
			args.Cwd = home
		}
	case args.Cwd == "~" || strings.HasPrefix(args.Cwd, "~/"):
		args.Cwd = utils.Expanduser(args.Cwd)
	case !filepath.IsAbs(args.Cwd):
		args.Cwd = filepath.Join(home, args.Cwd)
	}
	env["PWD"] = args.Cwd
	args.Env = make([]string, 0, len(env))
	for k, v := range env {
		args.Env = append(args.Env, k+"="+v)
	}
	slices.Sort(args.Env)

	shell := login_shell(env)
	if x := expand_env_vars(r.LoginShell, env); x != "" {
		shell = x
	}
	shell_cmd := shlex.Quote(shell)
	// a login shell, as with ssh, since the environment of the daemon is not that of one. In containers
	// the environment is that of the image and login shells often replace the PATH in it.
	if os.Getenv(ssh.DomainLoginShellEnvVar) != "no" {
		shell_cmd += " -l"
	}
	run_shell := []string{exe, "run-shell", "--shell=" + shell_cmd, "--shell-integration=" + r.ShellIntegration}
	switch {
	// a client that attached to a shell knows only its path
	case len(args.Argv) == 0 || slices.Equal(args.Argv, []string{shell}):
		args.UnmodifiedArgv = []string{shell}
		args.Argv = append(run_shell, r.StartupCommand...)
	case r.Hold:
		args.UnmodifiedArgv = args.Argv
		args.Argv = append(append(run_shell, "--env=KITTY_HOLD=1"), args.Argv...)
	default:
		args.UnmodifiedArgv = args.Argv
	}
	return nil
}

// Make the agent of the latest connection available at a path that stays the
// same, so that programs run by earlier connections can use it
func use_stable_agent_path(address Address) error {
	agent := os.Getenv("SSH_AUTH_SOCK")
	if agent == "" {
		return nil
	}
	dir, err := sockets_dir()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, address.hash()+".agent")
	if agent == path {
		return nil
	}
	if err = utils.AtomicCreateSymlink(agent, path); err != nil {
		return err
	}
	return os.Setenv("SSH_AUTH_SOCK", path)
}

// Programs other than shells, which do this for themselves, also need the
// terminfo database. With ssh it is installed when connecting.
func ensure_terminfo() error {
	if shell_integration.PathToTerminfoDb(kitty.DefaultTermName) != "" {
		return nil
	}
	dir, err := shell_integration.EnsureTerminfoFiles()
	if err != nil {
		return err
	}
	// an empty entry means the default directories
	return os.Setenv("TERMINFO_DIRS", dir+string(os.PathListSeparator)+os.Getenv("TERMINFO_DIRS"))
}
