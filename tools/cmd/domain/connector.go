// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	net_url "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/kittens/ssh"
	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

// How long the command, such as ssh, has to exit after its STDIN is closed
const connector_exit_timeout = 2 * time.Second

type stdio_stream struct {
	io.ReadCloser
	w io.WriteCloser
}

func (s *stdio_stream) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *stdio_stream) Close() error                { return errors.Join(s.w.Close(), s.ReadCloser.Close()) }

// The end of the error output of the command that runs the bridge, which is the reason for a failure to connect
type error_tail struct {
	mu   sync.Mutex
	data []byte
	// Also gets the output, if not nil
	forward func([]byte)
}

func (e *error_tail) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.data = append(e.data, p...)
	e.data = e.data[max(0, len(e.data)-4096):]
	if e.forward != nil {
		e.forward(p)
	}
	return len(p), nil
}

func (e *error_tail) message() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var lines []string
	for line := range strings.SplitSeq(string(e.data), "\n") {
		// podman outputs these every time on some systems
		if line = strings.TrimSpace(line); line != "" && !strings.Contains(line, " level=warning ") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines[max(0, len(lines)-5):], "\n")
}

// How to run the bridge
type bridge_command struct {
	cmd *exec.Cmd
	// Sent to its STDIN
	input string
	// If not nil, called after that, to do what is needed before the bridge runs
	converse func(io.ReadWriter) error
}

func files_for(address Address, names []string, report func(error)) (ans ssh.DomainFiles) {
	ans.Enabled, ans.OnError = true, report
	s, bad_lines, err := ssh.LoadDomainSettings(address.String(), names)
	if err != nil {
		report(fmt.Errorf("Failed to read domains.conf with error: %w", err))
		return
	}
	for _, x := range bad_lines {
		report(fmt.Errorf("Ignoring bad config line: %s:%d with error: %s", x.Src_file, x.Line_number, x.Err))
	}
	var errs []error
	ans.Extra, errs = s.CopyInstructions()
	for _, err := range errs {
		report(err)
	}
	return
}

func report_bad_lines(bad_lines []config.ConfigLine) {
	for _, x := range bad_lines {
		fmt.Fprintf(os.Stderr, "Ignoring bad config line: %s:%d with error: %s\n", x.Src_file, x.Line_number, x.Err)
	}
}

func new_bridge_command(address Address, use_askpass bool, files ssh.DomainFiles) (ans *bridge_command, err error) {
	if address.Scheme == "ssh" {
		ans, err = ssh_command(address, use_askpass, files)
	} else {
		ans, err = container_bridge_command(address, files)
	}
	if err == nil {
		// STDERR can be kept open by processes that the command runs in the background
		ans.cmd.WaitDelay = connector_exit_timeout
	}
	return
}

func ssh_command(address Address, use_askpass bool, files ssh.DomainFiles) (*bridge_command, error) {
	options, err := shlex.Split(address.Options)
	if err != nil {
		return nil, err
	}
	c, err := ssh.CommandForDomain(address.Host, address.User, address.Port, options, address.Name, use_askpass, files)
	if err != nil {
		return nil, err
	}
	return &bridge_command{cmd: exec.Command(c.Argv[0], c.Argv[1:]...), input: c.Input}, nil
}

// The host and the options to run a command on the computer of a domain that
// uses ssh, connecting as the domain does
func SSHOptionsFor(spec string) (host string, ans []string, err error) {
	address, err := ParseAddress(spec)
	if err != nil {
		return "", nil, err
	}
	if address.Scheme != "ssh" {
		return "", nil, fmt.Errorf("The domain %s does not use ssh", address)
	}
	options, err := shlex.Split(address.Options)
	if err != nil {
		return "", nil, err
	}
	ssh_args, _, _, _, err := ssh.ParseSSHArgs(append(options, "--", address.Host), "--kitten")
	if err != nil {
		return "", nil, err
	}
	// Forwardings belong to the connection of the domain, which already has them
	ans = []string{"-o", "RemoteCommand=none", "-o", "ClearAllForwardings=yes"}
	for i := 0; i < len(ssh_args); i++ {
		// -S overrides any ControlPath, and a shared connection of the user must not be closed
		if ssh_args[i] == "-S" {
			i++
			continue
		}
		// -M overrides ControlMaster, making the commands that check and close the connection useless
		if ssh_args[i] != "-M" {
			ans = append(ans, ssh_args[i])
		}
	}
	// The contents of files must not be changed by a terminal
	ans = append(ans, "-T")
	if address.User != "" {
		ans = append(ans, "-l", address.User)
	}
	if address.Port != "" {
		ans = append(ans, "-p", address.Port)
	}
	return address.Host, ans, nil
}

type connector struct {
	address     Address
	use_askpass bool
	// Whether to start the container the domain is in, if needed
	may_start bool
	files     ssh.DomainFiles
	// Called with commands before they are run
	setup func(*exec.Cmd)
	// Called after the command that runs the bridge has started
	on_started func(*exec.Cmd)
	// Called once there is a connection
	on_greeted func()
	// Gets the error output, if not nil
	on_errors func([]byte)
}

// Connect control to the daemon. Returns when the connection ends. If there never was
// one, control is still open and the error is for the user.
func (c *connector) run(control *net.UnixConn) error {
	was_greeted := false
	connect := func() error {
		b, err := new_bridge_command(c.address, c.use_askpass, c.files)
		if err != nil {
			return err
		}
		return c.run_bridge_command(control, b, func() {
			was_greeted = true
			c.on_greeted()
		})
	}
	if c.address.Scheme == "distrobox" { // it creates containers that do not exist
		if _, err := c.address.ensure_container(c.may_start, c.setup); err != nil {
			return err
		}
		return connect()
	}
	err := connect()
	if err == nil || was_greeted || !c.address.is_container() {
		return err
	}
	// Checked only now, as that takes time and usually the container is running
	if was_running, serr := c.address.ensure_container(c.may_start, c.setup); serr != nil {
		return serr
	} else if was_running {
		return err
	}
	return connect()
}

func (c *connector) run_bridge_command(control *net.UnixConn, b *bridge_command, on_greeted func()) error {
	cmd, errs := b.cmd, &error_tail{forward: c.on_errors}
	cmd.Stderr = errs
	c.setup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	c.on_started(cmd)
	was_greeted := false
	stream := &stdio_stream{stdout, stdin}
	// Until its greeting the bridge is not running and nothing else is written to it
	if b.converse == nil {
		go func() { _, _ = io.WriteString(stdin, b.input) }() // fails when the command exits
	} else {
		_, _ = io.WriteString(stdin, b.input)
		err = b.converse(stream)
	}
	if err == nil {
		err = run_mux(control, stream, true, default_keepalive, func() {
			was_greeted = true
			on_greeted()
		})
	} else {
		_ = stdin.Close()
	}
	timeout := time.AfterFunc(connector_exit_timeout, func() { _ = cmd.Process.Kill() })
	defer timeout.Stop()
	werr := cmd.Wait()
	if was_greeted {
		return err // the command reports an error when the connection is lost, which is not of interest
	}
	msg := errs.message()
	if is_eof(err) && msg == "" && werr != nil {
		return fmt.Errorf("%s failed: %w", filepath.Base(cmd.Path), werr)
	}
	if msg == "" || !is_eof(err) {
		msg = strings.TrimSpace(err.Error() + "\n" + msg)
	}
	return errors.New(msg)
}

// Connect to a domain on another computer or in a container, for kittens run in a terminal, which is used to ask for passwords
func dial_remote(address Address) (*net.UnixConn, error) {
	ours, theirs, err := window_socket_pair()
	if err != nil {
		return nil, err
	}
	control, err := socket_from_fd(theirs)
	if err != nil {
		_ = ours.Close()
		return nil, err
	}
	greeted, ended := make(chan struct{}), make(chan error, 1)
	c := &connector{address: address, setup: func(*exec.Cmd) {}, on_started: func(*exec.Cmd) {}, on_greeted: func() { close(greeted) }}
	was_output := atomic.Bool{}
	if address.Scheme == "ssh" { // the output of the others is in the error
		c.on_errors = func(p []byte) {
			was_output.Store(true)
			_, _ = os.Stderr.Write(p)
		}
	}
	go func() {
		err := c.run(control)
		_ = control.Close()
		ended <- err
	}()
	select {
	case <-greeted:
		return ours, nil
	case err = <-ended:
		_ = ours.Close()
		if was_output.Load() {
			err = errors.New("ssh failed to connect") // the user has already seen why
		}
		return nil, err
	}
}

// Sent to kitty by the connector, before anything from the daemon
const (
	// The command, such as ssh, wants to ask the user something, its terminal is available on the prompt socket
	event_prompt = "prompt"
	// The data is a connect_failed_event
	event_connect_failed = "connect-failed"
	// The data is a copy_problems_event
	event_copy_problems = "copy-problems"
)

type copy_problems_event struct {
	Messages []string `json:"messages"`
}

type connect_failed_event struct {
	Message string `json:"message"`
	// Trying again without the user is pointless
	NeedsUser bool `json:"needs_user"`
}

// Run by kitty to connect to a domain on another computer or in a container. The
// commands it runs, such as ssh, get a terminal of their own, for their prompts. When there are any, kitty is told to show a window for it.
type kitty_connector struct {
	control        *net.UnixConn
	prompt         *output
	is_interactive bool
	// The names of the domain in kitty.conf
	domain_names []string
	// What could not be copied, only used by the goroutine that runs the connector
	problems []string

	mu sync.Mutex
	// What runs the bridge, nil until it is started
	cmd *exec.Cmd
	// Nothing can be sent on control after this, it is used by the mux
	is_connected bool
	is_prompting bool
	needs_user   string
	// The end of the errors that were output before any prompt
	early_errors []byte
}

const (
	max_early_errors = 4096
	// kitty reads the prompts immediately, so there is more only if the other end is misbehaving
	max_pending_prompt = 1024 * 1024
)

// Must be called with the mutex held
func (k *kitty_connector) write_prompt(data []byte) {
	if k.prompt.num_pending() < max_pending_prompt {
		k.prompt.write(data)
	}
}

// These are shown only if there are prompts, which they can be about
func (k *kitty_connector) on_errors(data []byte) {
	data = bytes.ReplaceAll(data, []byte{'\n'}, []byte("\r\n"))
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.is_connected {
		return
	}
	if k.is_prompting {
		k.write_prompt(data)
		return
	}
	k.early_errors = append(k.early_errors, data...)
	k.early_errors = k.early_errors[max(0, len(k.early_errors)-max_early_errors):]
}

// Whether ssh failed as it could not log in, so trying again without the user
// is pointless and can cause the account to be locked
func is_login_failure(message string) bool {
	for _, q := range []string{"Permission denied", "Too many authentication failures", "Host key verification failed"} {
		if strings.Contains(message, q) {
			return true
		}
	}
	return false
}

func (k *kitty_connector) send_event(name string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	msg, err := encode_message(message{Event: name, Result: raw})
	if err != nil {
		return err
	}
	_, err = k.control.Write(msg)
	return err
}

// Give up, as the user is needed or does not want to connect
func (k *kitty_connector) stop(reason string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.is_connected && k.needs_user == "" {
		k.needs_user = reason
		if k.cmd != nil {
			_ = k.cmd.Process.Kill()
		}
	}
}

func (k *kitty_connector) on_terminal_output(data []byte) {
	if !k.is_interactive {
		k.stop("You need to log in")
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.is_connected {
		return
	}
	if !k.is_prompting {
		k.is_prompting = true
		if err := k.send_event(event_prompt, struct{}{}); err != nil {
			return // kitty is gone
		}
		k.write_prompt(k.early_errors)
		k.early_errors = nil
	}
	k.write_prompt(data)
}

func (k *kitty_connector) started(cmd *exec.Cmd) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.cmd = cmd
	if k.needs_user != "" { // stop() was already called
		_ = cmd.Process.Kill()
	}
}

func (k *kitty_connector) report_problem(err error) {
	if msg := err.Error(); !slices.Contains(k.problems, msg) { // connecting can be tried twice
		k.problems = append(k.problems, msg)
	}
}

// Must be called with the mutex held
func (k *kitty_connector) send_problems() {
	if len(k.problems) > 0 {
		// failing means kitty is gone, which is noticed elsewhere
		_ = k.send_event(event_copy_problems, copy_problems_event{k.problems})
	}
}

// Called before the mux sends anything on control
func (k *kitty_connector) connected() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.send_problems()
	k.is_connected = true
	k.prompt.finish()
}

func (k *kitty_connector) run(address Address, prompt *net.UnixConn) error {
	master_fd, slave, err := tty.OpenPty()
	if err != nil {
		return err
	}
	defer func() { _ = slave.Close() }()
	if err = unix.SetNonblock(master_fd, true); err != nil {
		_ = unix.Close(master_fd)
		return err
	}
	master := os.NewFile(uintptr(master_fd), "connector-terminal")
	defer func() { _ = master.Close() }()
	if err = set_pty_size(master_fd, WindowSize{Columns: 80, Lines: 24}); err != nil {
		return err
	}
	copy_all := func(r io.Reader, f func([]byte)) {
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				f(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}
	go copy_all(master, k.on_terminal_output)
	go func() {
		copy_all(prompt, func(p []byte) { _, _ = master.Write(p) })
		k.stop("Cancelled") // the window with the prompts was closed or kitty has quit
	}()
	c := &connector{
		address: address, use_askpass: true, may_start: k.is_interactive, on_started: k.started, on_greeted: k.connected, on_errors: k.on_errors,
		setup: func(cmd *exec.Cmd) {
			cmd.ExtraFiles = []*os.File{slave}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
		},
	}
	if k.is_interactive {
		c.files = files_for(address, k.domain_names, k.report_problem)
	}
	return c.run(k.control)
}

func run_connector_for_kitty(address Address, control_fd, prompt_fd int, is_interactive bool, domain_names []string) error {
	unix.CloseOnExec(control_fd)
	unix.CloseOnExec(prompt_fd)
	control, err := socket_from_fd(control_fd)
	if err != nil {
		return err
	}
	defer func() { _ = control.Close() }()
	prompt, err := socket_from_fd(prompt_fd)
	if err != nil {
		return err
	}
	k := &kitty_connector{control: control, prompt: new_output(prompt), is_interactive: is_interactive, domain_names: domain_names}
	defer k.prompt.close()
	if err = k.run(address, prompt); err == nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.is_connected {
		return nil // kitty connects again, if needed
	}
	// after a prompt, connecting again would only lead to the same prompt
	_, needs_user := errors.AsType[*needs_user_error](err)
	e := connect_failed_event{Message: err.Error(), NeedsUser: needs_user || k.is_prompting || is_login_failure(err.Error())}
	if k.needs_user != "" {
		e = connect_failed_event{Message: k.needs_user, NeedsUser: true}
	}
	k.send_problems()
	if err = k.send_event(event_connect_failed, e); errors.Is(err, unix.EPIPE) {
		return nil // kitty gave up on this attempt
	}
	return err
}

// Connect the connector at the other end of STDIN and STDOUT to the daemon of the domain, which is started if needed
func run_bridge(address Address) error {
	if err := use_stable_agent_path(address); err != nil {
		return err
	}
	if cwd, err := os.Getwd(); err == nil {
		if err = os.Setenv(domain_cwd_env_var, cwd); err != nil {
			return err
		}
	}
	if err := ensure_terminfo(); err != nil {
		return err
	}
	c, err := ConnectOrStart(address)
	if err != nil {
		return err
	}
	// Keeps the daemon running until there is another connection
	defer func() { _ = c.Close() }()
	control, err := dial(address)
	if err != nil {
		return err
	}
	return run_mux(control, &stdio_stream{os.Stdin, os.Stdout}, false, default_keepalive, func() {})
}

func dial(address Address) (*net.UnixConn, error) {
	if address.is_remote() {
		return dial_remote(address)
	}
	path, err := address.socket_path()
	if err != nil {
		return nil, err
	}
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err = check_peer(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

type colors_options struct {
	DomainName []string
}

type connector_options struct {
	ControlFd, PromptFd int
	Interactive         bool
	DomainName          []string
}

func run_connector_command(args []string, opts *connector_options) (int, error) {
	if opts.ControlFd < 3 || opts.PromptFd < 3 || len(args) != 1 {
		return 1, errors.New("The file descriptors for kitty and an address must be specified")
	}
	address, err := ParseAddress(args[0])
	if err == nil && !address.is_remote() {
		err = fmt.Errorf("The domain %s is neither on another computer nor in a container", address)
	}
	if err == nil {
		err = run_connector_for_kitty(address, opts.ControlFd, opts.PromptFd, opts.Interactive, opts.DomainName)
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

// Output the colors of a domain from domains.conf, for kitty
func run_colors_command(args []string, names []string) (int, error) {
	if len(args) != 1 {
		return 1, errors.New("A single address must be specified")
	}
	address, err := ParseAddress(args[0])
	if err != nil {
		return 1, err
	}
	s, bad_lines, err := ssh.LoadDomainSettings(address.String(), names)
	if err != nil {
		return 1, err
	}
	report_bad_lines(bad_lines)
	colors, err := s.Colors()
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(colors)
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

// Output the settings for programs from domains.conf, for kitty. Separate from
// the colors, as loading those can be slow.
func run_settings_command(args []string, names []string) (int, error) {
	if len(args) != 1 {
		return 1, errors.New("A single address must be specified")
	}
	address, err := ParseAddress(args[0])
	if err != nil {
		return 1, err
	}
	s, bad_lines, err := ssh.LoadDomainSettings(address.String(), names)
	if err != nil {
		return 1, err
	}
	report_bad_lines(bad_lines)
	if address.Scheme == "ssh" {
		options, err := shlex.Split(address.Options)
		if err != nil {
			return 1, err
		}
		if s, bad_lines, err = s.WithSSHConf(address.Host, address.User, options); err != nil {
			return 1, err
		}
		report_bad_lines(bad_lines)
	}
	if err = json.NewEncoder(os.Stdout).Encode(s.ProgramSettings(os.LookupEnv)); err != nil {
		return 1, err
	}
	return 0, nil
}

func run_bridge_command(args []string) (int, error) {
	if len(args) > 1 {
		return 1, errors.New("Only a single address can be specified")
	}
	// percent encoded, as it passes through the login shell on this computer
	spec, err := net_url.PathUnescape(strings.Join(args, ""))
	if err != nil {
		return 1, err
	}
	address, err := resolve_address(spec)
	if err == nil {
		err = run_bridge(address)
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}
