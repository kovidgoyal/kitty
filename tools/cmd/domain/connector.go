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
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/kittens/ssh"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

// How long ssh has to exit after its STDIN is closed
const connector_exit_timeout = 2 * time.Second

type stdio_stream struct {
	io.ReadCloser
	w io.WriteCloser
}

func (s *stdio_stream) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *stdio_stream) Close() error                { return errors.Join(s.w.Close(), s.ReadCloser.Close()) }

// The end of the error output of ssh, which is the reason for a failure to connect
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
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines[max(0, len(lines)-5):], "\n")
}

func ssh_command(address Address, use_askpass bool) (cmd *exec.Cmd, input string, err error) {
	options, err := shlex.Split(address.Options)
	if err != nil {
		return nil, "", err
	}
	c, err := ssh.CommandForDomain(address.Host, address.User, address.Port, options, address.Name, use_askpass)
	if err != nil {
		return nil, "", err
	}
	cmd = exec.Command(c.Argv[0], c.Argv[1:]...)
	// STDERR can be kept open by processes that ssh runs in the background
	cmd.WaitDelay = connector_exit_timeout
	return cmd, c.Input, nil
}

// Run ssh and connect control to the bridge it runs. Returns when the
// connection ends. on_greeted is called once there is a connection, if it was
// not, control is still open and the error is for the user.
func run_connector(control *net.UnixConn, cmd *exec.Cmd, input string, errs *error_tail, on_started, on_greeted func()) error {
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
	on_started()
	// The mux writes only after the greeting of the bridge, which runs only once all of this has been read
	go func() { _, _ = io.WriteString(stdin, input) }() // fails when ssh exits
	was_greeted := false
	err = run_mux(control, &stdio_stream{stdout, stdin}, true, default_keepalive, func() {
		was_greeted = true
		on_greeted()
	})
	timeout := time.AfterFunc(connector_exit_timeout, func() { _ = cmd.Process.Kill() })
	defer timeout.Stop()
	werr := cmd.Wait()
	if was_greeted {
		return err // ssh reports an error when the connection is lost, which is not of interest
	}
	msg := errs.message()
	if msg == "" {
		msg = err.Error()
		if werr != nil {
			msg = fmt.Sprintf("ssh failed: %s", werr)
		}
	}
	return errors.New(msg)
}

// Connect to a domain on another computer, for kittens run in a terminal, which ssh uses to ask for passwords
func dial_over_ssh(address Address) (*net.UnixConn, error) {
	cmd, input, err := ssh_command(address, false)
	if err != nil {
		return nil, err
	}
	ours, theirs, err := window_socket_pair()
	if err != nil {
		return nil, err
	}
	control, err := socket_from_fd(theirs)
	if err != nil {
		_ = ours.Close()
		return nil, err
	}
	errs := &error_tail{forward: func(p []byte) { _, _ = os.Stderr.Write(p) }}
	cmd.Stderr = errs
	greeted, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		err := run_connector(control, cmd, input, errs, func() {}, func() { close(greeted) })
		_ = control.Close()
		ended <- err
	}()
	select {
	case <-greeted:
		return ours, nil
	case err = <-ended:
		_ = ours.Close()
		if errs.message() != "" {
			err = errors.New("ssh failed to connect") // the user has already seen why
		}
		return nil, err
	}
}

// Sent to kitty by the connector, before anything from the daemon
const (
	// ssh wants to ask the user something, its terminal is available on the prompt socket
	event_prompt = "prompt"
	// The data is a connect_failed_event
	event_connect_failed = "connect-failed"
)

type connect_failed_event struct {
	Message string `json:"message"`
	// Trying again without the user is pointless
	NeedsUser bool `json:"needs_user"`
}

// Run by kitty to connect to a domain on another computer. ssh gets a terminal
// of its own, for its prompts. When there are any, kitty is told to show a window for it.
type kitty_connector struct {
	control        *net.UnixConn
	prompt         *output
	cmd            *exec.Cmd
	is_interactive bool

	mu sync.Mutex
	// Nothing can be sent on control after this, it is used by the mux
	is_connected bool
	is_prompting bool
	needs_user   string
	// The end of the errors ssh output before any prompt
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
		_ = k.cmd.Process.Kill()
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

func (k *kitty_connector) connected() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.is_connected = true
	k.prompt.finish()
}

func (k *kitty_connector) run(address Address, prompt *net.UnixConn) error {
	cmd, input, err := ssh_command(address, true)
	if err != nil {
		return err
	}
	k.cmd = cmd
	master_fd, slave, err := tty.OpenPty()
	if err != nil {
		return err
	}
	defer func() { _ = slave.Close() }()
	if err = unix.SetNonblock(master_fd, true); err != nil {
		_ = unix.Close(master_fd)
		return err
	}
	master := os.NewFile(uintptr(master_fd), "ssh-terminal")
	defer func() { _ = master.Close() }()
	if err = set_pty_size(master_fd, WindowSize{Columns: 80, Lines: 24}); err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{slave}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
	errs := &error_tail{forward: k.on_errors}
	cmd.Stderr = errs
	started := make(chan struct{}) // there is no process for stop() before that
	copy_all := func(r io.Reader, f func([]byte)) {
		<-started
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
	return run_connector(k.control, cmd, input, errs, func() { close(started) }, k.connected)
}

func run_connector_for_kitty(address Address, control_fd, prompt_fd int, is_interactive bool) error {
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
	k := &kitty_connector{control: control, prompt: new_output(prompt), is_interactive: is_interactive}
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
	e := connect_failed_event{Message: err.Error(), NeedsUser: k.is_prompting || is_login_failure(err.Error())}
	if k.needs_user != "" {
		e = connect_failed_event{Message: k.needs_user, NeedsUser: true}
	}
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
		return dial_over_ssh(address)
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

type connector_options struct {
	ControlFd, PromptFd int
	Interactive         bool
}

func run_connector_command(args []string, opts *connector_options) (int, error) {
	if opts.ControlFd < 3 || opts.PromptFd < 3 || len(args) != 1 {
		return 1, errors.New("The file descriptors for kitty and an address must be specified")
	}
	address, err := ParseAddress(args[0])
	if err == nil && !address.is_remote() {
		err = fmt.Errorf("The domain %s is not on another computer", address)
	}
	if err == nil {
		err = run_connector_for_kitty(address, opts.ControlFd, opts.PromptFd, opts.Interactive)
	}
	if err != nil {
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
