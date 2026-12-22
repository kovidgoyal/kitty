// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// How long the command has to exit after its STDIN is closed
const connector_exit_timeout = 2 * time.Second

type stdio_stream struct {
	io.ReadCloser
	w io.WriteCloser
}

func (s *stdio_stream) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *stdio_stream) Close() error                { return errors.Join(s.w.Close(), s.ReadCloser.Close()) }

// Connect the client, whose control connection this process has inherited, to
// the bridge run by the command
func run_connector(control_fd int, command []string) error {
	unix.CloseOnExec(control_fd)
	control, err := socket_from_fd(control_fd)
	if err != nil {
		return err
	}
	defer func() { _ = control.Close() }()
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stderr = os.Stderr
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
	err = run_mux(control, &stdio_stream{stdout, stdin}, true, default_keepalive)
	timeout := time.AfterFunc(connector_exit_timeout, func() { _ = cmd.Process.Kill() })
	defer timeout.Stop()
	if werr := cmd.Wait(); err == nil {
		err = werr
	}
	return err
}

// Connect the connector at the other end of STDIN and STDOUT to the daemon of the domain, which is started if needed
func run_bridge(address Address) error {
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
	return run_mux(control, &stdio_stream{os.Stdin, os.Stdout}, false, default_keepalive)
}

func dial(address Address) (*net.UnixConn, error) {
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
	ControlFd int
}

func run_connector_command(args []string, opts *connector_options) (int, error) {
	if opts.ControlFd < 3 || len(args) == 0 {
		return 1, errors.New("The file descriptor of the control connection and a command to run must be specified")
	}
	if err := run_connector(opts.ControlFd, args); err != nil {
		return 1, err
	}
	return 0, nil
}

func run_bridge_command(args []string) (int, error) {
	if len(args) > 1 {
		return 1, errors.New("Only a single address can be specified")
	}
	address, err := resolve_address(strings.Join(args, ""))
	if err == nil {
		err = run_bridge(address)
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}
