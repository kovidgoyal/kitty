// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// A client for use by kittens
type Client struct {
	conn    *net.UnixConn
	last_id uint64
	// Called with the events received while waiting for responses
	on_event func(name string, data json.RawMessage)
	Daemon   HelloResult
	// Whether ConnectOrStart() started the daemon
	Started bool
}

// Connect to the daemon of the domain, which must be running
func Connect(address Address) (*Client, error) {
	return connect_with(address, HelloArgs{Version: protocol_version, Pid: os.Getpid()})
}

func connect_with(address Address, hello HelloArgs) (*Client, error) {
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
	ans := &Client{conn: conn}
	if err = ans.Request("hello", hello, &ans.Daemon); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return ans, nil
}

func (c *Client) Close() error { return c.conn.Close() }

// Send a request with the file descriptors and wait for its result, which can be nil if it is not needed
func (c *Client) Request(cmd string, args, result any, fds ...int) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	c.last_id++
	data, err := encode_message(request{c.last_id, cmd, raw})
	if err != nil {
		return err
	}
	if len(fds) > 0 {
		// the file descriptors are sent with the first byte
		if _, _, err = c.conn.WriteMsgUnix(data[:1], unix.UnixRights(fds...), nil); err != nil {
			return err
		}
		data = data[1:]
	}
	if _, err = c.conn.Write(data); err != nil {
		return err
	}
	for {
		m, err := c.read()
		if err != nil {
			return err
		}
		if m.Event == "" && m.Id == c.last_id {
			if m.Error != nil {
				return m.Error
			}
			if result != nil {
				return json.Unmarshal(m.Result, result)
			}
			return nil
		}
	}
}

func (c *Client) read() (m message, err error) {
	if err = read_message(c.conn, &m); err == nil && m.Event != "" && c.on_event != nil {
		c.on_event(m.Event, m.Result)
	}
	return
}

// Whether the error means that there is no daemon, or that it exited just now
func is_not_running(err error) bool {
	for _, q := range []error{unix.ENOENT, unix.ECONNREFUSED, unix.ECONNRESET, unix.EPIPE, os.ErrNotExist} {
		if errors.Is(err, q) {
			return true
		}
	}
	return is_eof(err)
}

// Connect to the daemon of the domain, starting it if it is not running
func ConnectOrStart(address Address) (*Client, error) {
	deadline := time.Now().Add(10 * time.Second)
	started := false
	for {
		c, err := Connect(address)
		if err == nil {
			c.Started = started
		}
		if err == nil || !is_not_running(err) || time.Now().After(deadline) {
			return c, err
		}
		if err = start_daemon(address); errors.Is(err, err_already_running) {
			// it is either starting or exiting
			time.Sleep(10 * time.Millisecond)
		} else if err != nil {
			return nil, err
		} else {
			started = true
		}
	}
}

// The file descriptor on which a daemon run in the background reports that it has started
const ready_fd = 3

// Run the daemon in the background and wait until it is ready
func start_daemon(address Address) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	cmd := exec.Command(exe, "domain", "serve", "--background-child", "--", address.String())
	// STDERR gets the trace of a crash. STDIN and STDOUT are /dev/null.
	log_file, err := open_log(address)
	if err != nil {
		_ = w.Close()
		return err
	}
	defer func() { _ = log_file.Close() }()
	cmd.Stderr = log_file
	cmd.Dir = "/"
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	_ = w.Close()
	if err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	_ = r.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 4096)
	n, err := r.Read(buf)
	switch msg := string(buf[:n]); {
	case msg == ready_message:
		return nil
	case msg == err_already_running.Error():
		return err_already_running
	case msg != "":
		return errors.New(strings.TrimSpace(msg))
	}
	return fmt.Errorf("The daemon for the domain %s failed to start with error: %w", address, err)
}
