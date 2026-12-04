// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"

	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

// Exit codes, the same as used by xdg-open
const (
	exit_missing_file = 2
	exit_no_app       = 3
	exit_launch_error = 4
)

// open_error is an error with the exit code to use for it
type open_error struct {
	err       error
	exit_code int
}

func (e *open_error) Error() string {
	if e.err == nil {
		// used to exit with the exit status of an opened program
		return fmt.Sprintf("exit code: %d", e.exit_code)
	}
	return e.err.Error()
}
func (e *open_error) Unwrap() error { return e.err }

// launch_func runs a command in the background, in the specified working
// directory, with extra environment variables of the form key=value
type launch_func func(argv []string, cwd string, env []string) error

// ask_func asks the user to choose an application for the targets,
// returning nil if the user cancels
type ask_func func(targets []Target) (*Result, error)

// detached_command creates a command that runs in a new session, with its
// standard input and output connected to /dev/null
func detached_command(argv []string, cwd string, env []string) *exec.Cmd {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	if len(env) > 0 {
		// later values override earlier ones for duplicate keys
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// nil means /dev/null for os/exec
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	return cmd
}

// launch_detached runs the command in a new session, with its standard
// input and output connected to /dev/null, without waiting for it.
func launch_detached(argv []string, cwd string, env []string) error {
	cmd := detached_command(argv, cwd, env)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

const (
	// kitty.main consumes this before setting up the child environment.
	terminal_status_env      = "KITTY_CHOOSE_APP_STATUS_FILE"
	terminal_program_command = "__choose_app_terminal_program__"
)

type terminal_program_result struct {
	ExitCode int    `json:"exit_code"`
	Error    string `json:"error,omitempty"`
}

func TerminalProgramEntryPoint(root *cli.Command) {
	root.AddSubCommand(&cli.Command{
		Name:            terminal_program_command,
		Hidden:          true,
		OnlyArgsAllowed: true,
		Run: func(_ *cli.Command, args []string) (int, error) {
			if len(args) < 3 {
				return 1, fmt.Errorf("expected a status file, executable, and command line")
			}
			return run_terminal_program(args[0], args[1], args[2:])
		},
	})
}

func run_terminal_program(status_file, executable string, argv []string) (int, error) {
	// The program shares the terminal's foreground process group. Let it
	// receive terminal signals normally while this process waits for its status.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM)
	defer signal.Stop(signals)
	cmd := exec.Command(executable, argv[1:]...)
	cmd.Args[0] = argv[0]
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	var result terminal_program_result
	if err := cmd.Run(); err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			result.ExitCode = exit_status_of(ee.ProcessState)
		} else {
			result.ExitCode, result.Error = exit_launch_error, err.Error()
		}
	}
	// If choose-app was interrupted, it has removed the status file.
	f, err := os.OpenFile(status_file, os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return result.ExitCode, nil
	}
	if err != nil {
		return 1, err
	}
	if err = errors.Join(json.NewEncoder(f).Encode(result), f.Close()); err != nil {
		return 1, err
	}
	return result.ExitCode, nil
}

type started_program struct {
	cmd         *exec.Cmd
	status_file string
}

func (p started_program) wait() (int, error) {
	err := p.cmd.Wait()
	if err != nil {
		if _, exited := errors.AsType[*exec.ExitError](err); !exited {
			return 0, fmt.Errorf("failed to wait for %s to exit with error: %w", join_cmdline(p.cmd.Args), err)
		}
	}
	if p.status_file == "" {
		return exit_status_of(p.cmd.ProcessState), nil
	}
	var result terminal_program_result
	raw, read_err := os.ReadFile(p.status_file)
	if read_err != nil || json.Unmarshal(raw, &result) != nil {
		return 0, &open_error{fmt.Errorf("the terminal %q exited without reporting the program's exit status, use a terminal that waits for the program or use --wait-exit-code=xdg-open", p.cmd.Args[0]), exit_launch_error}
	}
	if result.Error != "" {
		return 0, &open_error{fmt.Errorf("failed to run the program in the terminal: %s", result.Error), exit_launch_error}
	}
	return result.ExitCode, nil
}

// waiting_launchers returns launchers that start programs the same way as
// launch_detached, and wait for all of them to exit when wait is called. If
// use_exit_status is true, the exit status of the programs is used as the
// exit status, see wait_for_processes.
func waiting_launchers(use_exit_status bool) launchers {
	var started []started_program
	start := func(argv []string, cwd string, env []string, status_file string) error {
		cmd := detached_command(argv, cwd, env)
		if err := cmd.Start(); err != nil {
			return err
		}
		started = append(started, started_program{cmd, status_file})
		return nil
	}
	run := func(argv []string, cwd string, env []string) error {
		return start(argv, cwd, env, "")
	}
	wait := func() (int, error) {
		defer func() {
			for _, p := range started {
				if p.status_file != "" {
					_ = os.Remove(p.status_file)
				}
			}
		}()
		return wait_for_processes(started, syscall.SIGINT, syscall.SIGTERM)
	}
	ans := launchers{run: run, activate: dbus_activate, wait: wait, use_exit_status: use_exit_status}
	if use_exit_status {
		ans.run_in_terminal = func(settings *Settings, argv []string, cwd string, env []string) (err error) {
			f, err := os.CreateTemp("", "kitty-choose-app-status-")
			if err != nil {
				return err
			}
			status_file := utils.Abspath(f.Name())
			defer func() {
				if err != nil {
					_ = os.Remove(status_file)
				}
			}()
			if err = f.Close(); err != nil {
				return err
			}
			builtin := settings.uses_default_terminal()
			if builtin {
				env = append(env, terminal_status_env+"="+status_file)
			} else {
				exe, err := os.Executable()
				if err != nil {
					return err
				}
				argv = append([]string{exe, terminal_program_command, status_file, argv[0]}, argv...)
			}
			cmd, err := settings.terminal_command(argv)
			if err != nil {
				return err
			}
			if builtin && runtime.GOOS == "darwin" {
				cmd = slices.Insert(cmd, 1, "-o", "macos_quit_when_last_window_closed=yes")
			}
			return start(cmd, cwd, env, status_file)
		}
	}
	return ans
}

// wait_for_processes waits for all the started commands to exit, returning
// early if one of the specified signals is received. The children are left
// running in that case. Returns the first non-zero exit status of the
// children, in the order they were started, with 128 + the signal number,
// as in the shell, for children killed by a signal. A non-zero exit status
// is not an error, only failures to wait for the children are returned.
func wait_for_processes(cmds []started_program, sigs ...os.Signal) (exit_status int, err error) {
	if len(cmds) == 0 {
		return 0, nil
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, sigs...)
	defer signal.Stop(signals)
	type result struct {
		exit_status int
		err         error
	}
	done := make(chan result, 1)
	go func() {
		var errs []error
		status := 0
		for _, p := range cmds {
			rc, err := p.wait()
			if err != nil {
				errs = append(errs, err)
			} else if status == 0 {
				status = rc
			}
		}
		done <- result{status, errors.Join(errs...)}
	}()
	select {
	case r := <-done:
		return r.exit_status, r.err
	case sig := <-signals:
		return 0, fmt.Errorf("interrupted by a signal (%s) while waiting for the opened programs to exit", sig)
	}
}

// exit_status_of returns the exit status of an exited process, using 128 +
// the signal number for processes killed by a signal, as in the shell
func exit_status_of(ps *os.ProcessState) int {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// terminal_command returns the command line used to run argv in a terminal
func (s *Settings) terminal_command(argv []string) ([]string, error) {
	if s.uses_default_terminal() {
		return append([]string{utils.KittyExe(), "--"}, argv...), nil
	}
	prefix, err := shlex.Split(s.Terminal)
	if err != nil {
		return nil, fmt.Errorf("the terminal setting %#v is invalid: %w", s.Terminal, err)
	}
	if len(prefix) == 0 {
		return nil, fmt.Errorf("the terminal setting is empty")
	}
	return append(prefix, argv...), nil
}

func (s *Settings) uses_default_terminal() bool {
	return s.Terminal == "" || s.Terminal == "kitty"
}

// launchers are the ways of starting applications
type launchers struct {
	run             launch_func
	run_in_terminal func(*Settings, []string, string, []string) error
	activate        activate_func
	// If not nil, programs are not started via D-Bus, when possible, and
	// this is called to wait for the programs started by run to exit. It
	// returns the exit status of the programs, see wait_for_processes.
	wait func() (int, error)
	// If true, the exit status returned by wait is used as the exit status,
	// and applications whose exit status is not available cannot be opened.
	use_exit_status bool
}

// exit_status_unavailable returns the error for opening an application whose
// exit status cannot be known, when the exit status of programs is used
func exit_status_unavailable(e *DesktopEntry, reason string) error {
	return fmt.Errorf("cannot use the exit status of %q because %s, use --wait-exit-code=xdg-open instead", e.Name, reason)
}

var default_launchers = launchers{run: launch_detached, activate: dbus_activate}

// launch opens the targets with the chosen application. The activation
// token, if any, is used for the first command, as tokens can be used only
// once. Applications that support it are started via D-Bus, falling back to
// running their Exec line, if any, if that fails. When waiting for programs
// to exit, the Exec line is used instead of D-Bus, if present.
func launch(settings *Settings, db *AppDatabase, choice Choice, targets []Target, activation_token string, l launchers) error {
	e, err := choice.Entry(db)
	if err != nil {
		return err
	}
	waiting := l.wait != nil
	if e.DBusActivatable && (!waiting || e.Exec == "") {
		if bus_name, ok := e.dbus_name(); ok {
			if waiting {
				if l.use_exit_status {
					return exit_status_unavailable(e, "it has no Exec line and can only be started via D-Bus")
				}
				fmt.Fprintf(os.Stderr, "Warning: %s can only be started via D-Bus, so cannot wait for it to exit\n", e.ID)
			}
			token := activation_token
			if token == "" {
				// the token we were started with, the same as when running Exec
				token = os.Getenv("XDG_ACTIVATION_TOKEN")
			}
			uris := utils.Map(Target.as_url, targets)
			aerr := l.activate(bus_name, uris, token)
			if aerr == nil {
				return nil
			}
			if e.Exec == "" {
				return aerr
			}
			fmt.Fprintf(os.Stderr, "Warning: %s, running it with its Exec line instead\n", aerr)
		}
	}
	cmds, err := e.Commands(targets...)
	if err != nil {
		return err
	}
	if waiting && e.bundle_path != "" {
		if l.use_exit_status {
			return exit_status_unavailable(e, "it is a macOS application and /usr/bin/open cannot report its exit status")
		}
		// make open wait for the application to exit
		for i, cmd := range cmds {
			cmds[i] = slices.Insert(cmd, 1, "-W")
		}
	}
	cwd := e.WorkingDir
	if cwd == "" {
		if cwd, err = os.Getwd(); err != nil {
			cwd = utils.Expanduser("~")
		}
	}
	var errs []error
	for i, cmd := range cmds {
		var env []string
		if i == 0 && activation_token != "" {
			env = append(env, "XDG_ACTIVATION_TOKEN="+activation_token)
		}
		if e.Terminal && l.run_in_terminal != nil {
			err = l.run_in_terminal(settings, cmd, cwd, env)
		} else {
			if e.Terminal {
				if cmd, err = settings.terminal_command(cmd); err != nil {
					return err
				}
			}
			err = l.run(cmd, cwd, env)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to run %s with error: %w", join_cmdline(cmd), err))
		}
	}
	return errors.Join(errs...)
}

type target_group struct {
	choice  Choice
	targets []Target
}

// group_targets groups targets by key, preserving the order in which keys
// are first seen
func group_targets[K comparable](targets []Target, key func(Target) K) (keys []K, groups map[K][]Target) {
	groups = map[K][]Target{}
	for _, t := range targets {
		k := key(t)
		if _, found := groups[k]; !found {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], t)
	}
	return
}

// open_targets opens the targets with the applications configured or
// remembered for them, asking the user to choose for the rest, once per
// MIME type. If always_ask is true, the user is asked for all targets.
// If waiting for the launched programs, the wait starts after all programs
// have been launched, so that they all run concurrently. Returns an
// open_error for failures, or with a nil error and the exit status returned
// by the wait, if not zero and there are no failures.
func open_targets(r *Resolver, targets []Target, always_ask bool, ask ask_func, l launchers) error {
	var missing []string
	for _, t := range targets {
		if t.Path != "" {
			if _, err := os.Stat(t.Path); err != nil {
				missing = append(missing, t.Path)
			}
		}
	}
	if len(missing) > 0 {
		return &open_error{fmt.Errorf("the following files do not exist: %s", missing), exit_missing_file}
	}
	var groups []target_group
	var unresolved []Target
	for _, t := range targets {
		if !always_ask {
			res, found, warnings := r.Resolve(t)
			for _, w := range warnings {
				fmt.Fprintln(os.Stderr, "Warning:", w)
			}
			if found {
				idx := -1
				for i, g := range groups {
					if g.choice.Equal(res.Choice) {
						idx = i
						break
					}
				}
				if idx < 0 {
					groups = append(groups, target_group{choice: res.Choice})
					idx = len(groups) - 1
				}
				groups[idx].targets = append(groups[idx].targets, t)
				continue
			}
		}
		unresolved = append(unresolved, t)
	}
	var errs []error
	exit_code := 0
	fail := func(err error, code int) {
		errs = append(errs, err)
		exit_code = max(exit_code, code)
	}
	for _, g := range groups {
		// launched with the token from the environment, if any, the same as xdg-open
		if err := launch(r.Settings, r.DB, g.choice, g.targets, "", l); err != nil {
			fail(err, exit_launch_error)
		}
	}
	mimes, by_mime := group_targets(unresolved, MimeTypeForTarget)
	for _, m := range mimes {
		result, err := ask(by_mime[m])
		if err != nil {
			fail(fmt.Errorf("failed to ask for an application to open %s with error: %w", m, err), exit_no_app)
			continue
		}
		if result == nil {
			fail(fmt.Errorf("no application chosen to open: %s", m), exit_no_app)
			continue
		}
		if err := launch(r.Settings, r.DB, result.Choice, by_mime[m], result.ActivationToken, l); err != nil {
			fail(err, exit_launch_error)
		}
	}
	exit_status := 0
	if l.wait != nil {
		var err error
		if exit_status, err = l.wait(); err != nil {
			code := 1
			if oe, ok := errors.AsType[*open_error](err); ok {
				code = oe.exit_code
			}
			fail(err, code)
		}
		exit_status = utils.IfElse(l.use_exit_status, exit_status, 0)
	}
	if len(errs) > 0 {
		return &open_error{errors.Join(errs...), exit_code}
	}
	if exit_status != 0 {
		return &open_error{nil, exit_status}
	}
	return nil
}

// can_ask_in_terminal returns true if the chooser can be run in the
// terminal this process is connected to
func can_ask_in_terminal() bool {
	return tty.IsTerminal(os.Stdin.Fd()) && tty.IsTerminal(os.Stdout.Fd()) && os.Getenv("TERM") != "dumb"
}

// ask_in_panel runs the chooser in a kitty overlay panel and returns its result
func ask_in_panel(opts *Options, settings *Settings, targets []Target, extra_args []string) (*Result, error) {
	tdir, err := os.MkdirTemp("", "kitty-choose-app-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tdir)
	output_path := filepath.Join(tdir, "output.json")
	exe, err := os.Executable()
	if err != nil {
		exe = utils.Which("kitten")
		if exe == "" {
			return nil, fmt.Errorf("could not find the kitten executable: %w", err)
		}
	}
	size_args, err := tui.CenteredPanelArgs(settings.Panel_size)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Warning: ignoring panel_size:", err)
	}
	args := []string{"+kitten", "panel", "--layer=overlay", "--focus-policy=exclusive", "--grab-keyboard"}
	args = append(args, size_args...)
	args = append(args,
		"-o", "background_opacity=0.85", exe, "choose-app", "--action=print", "--ask-in=terminal", "--output-format=json", "--write-output-to", output_path,
		"--title", utils.IfElse(opts.Title != "", opts.Title, "Open with"),
	)
	for _, x := range opts.Config {
		args = append(args, "--config", x)
	}
	for _, x := range opts.Override {
		args = append(args, "--override", x)
	}
	args = append(args, extra_args...)
	args = append(args, "--")
	for _, t := range targets {
		args = append(args, t.as_path())
	}
	cmd := exec.Command(utils.KittyExe(), args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err = cmd.Run(); err != nil {
		return nil, fmt.Errorf("running the chooser in a kitty panel failed with error: %w. Note that this requires the compositor to support panels, see https://sw.kovidgoyal.net/kitty/kittens/panel/#compatibility-with-various-platforms", err)
	}
	raw, err := os.ReadFile(output_path)
	if err != nil {
		return nil, fmt.Errorf("the chooser in the kitty panel did not produce any output: %w", err)
	}
	var output struct {
		Choice          *Choice `json:"choice"`
		Remember        bool    `json:"remember"`
		Interrupted     bool    `json:"interrupted"`
		Error           string  `json:"error"`
		ActivationToken string  `json:"activation_token"`
	}
	if err = json.Unmarshal(raw, &output); err != nil {
		return nil, fmt.Errorf("the chooser in the kitty panel produced invalid output: %w", err)
	}
	switch {
	case output.Error != "":
		return nil, errors.New(output.Error)
	case output.Interrupted || output.Choice == nil:
		return nil, nil
	}
	return &Result{Choice: *output.Choice, Remember: output.Remember, ActivationToken: output.ActivationToken}, nil
}
