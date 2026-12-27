// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/crypto"
)

var _ = fmt.Print

func rc_frame(x string) string { return rc_command_prefix + x + rc_command_suffix }

func rc_dial(t *testing.T, path string) *net.UnixConn {
	t.Helper()
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	extend_deadline(c)
	return c
}

// Run a program that does nothing, returning its socket and public key
func (c *test_client) run_with_rc() (uid, path, public_key string) {
	c.t.Helper()
	uid, conn := c.run(`echo "<$KITTY_LISTEN_ON|$KITTY_WINDOW_ID|$KITTY_PUBLIC_KEY>"; exec sleep 100`, func(n *NewWindowArgs) {
		n.Env, n.Size.Columns = append(n.Env, "KITTY_LISTEN_ON=unix:/not/used", "KITTY_WINDOW_ID=3", "KITTY_PUBLIC_KEY=1:not-used"), 1000
	})
	out := read_until(c.t, conn, "\n")
	parts := strings.SplitN(strings.TrimSuffix(strings.TrimRight(strings.TrimPrefix(out, "<"), "\r\n"), ">"), "|", 3)
	if len(parts) != 3 || !strings.HasPrefix(parts[0], "unix:/") || parts[1] != "" {
		c.t.Fatalf("Unexpected environment: %#v", out)
	}
	return uid, strings.TrimPrefix(parts[0], "unix:"), parts[2]
}

func (c *test_client) next_rc_event() (ans remote_control_event) {
	c.t.Helper()
	e := c.next_event()
	data, found := strings.CutPrefix(e, event_remote_control+"{")
	if !found {
		c.t.Fatalf("Unexpected event: %s", e)
	}
	if err := json.Unmarshal([]byte("{"+data), &ans); err != nil {
		c.t.Fatal(err)
	}
	return
}

func (c *test_client) rc_respond(args RemoteControlResponseArgs) {
	c.t.Helper()
	if err := c.Request("remote-control-response", args, nil); err != nil {
		c.t.Fatal(err)
	}
}

func (c *test_client) expect_event(want string) {
	c.t.Helper()
	if e := c.next_event(); e != want {
		c.t.Fatalf("Unexpected event: %s instead of: %s", e, want)
	}
}

//kitty:race
func TestDomainRemoteControl(t *testing.T) {
	d := run_daemon(t)
	a := d.connect()
	uid, path, public_key := a.run_with_rc()
	if st, err := os.Lstat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("Unexpected socket: %v %v", st, err)
	}

	// several commands at once, in parts, on a connection that is then half closed
	p := rc_dial(t, path)
	one, two := `{"cmd":"one \u00e9"}`, `{"cmd":"two é"}`
	msg := rc_frame(one) + rc_frame(two)
	write(t, p, msg[:20])
	write(t, p, msg[20:])
	_ = p.CloseWrite()
	e := a.next_rc_event()
	if e.Uid != uid || e.Command != one {
		t.Fatalf("Unexpected event: %+v", e)
	}
	if q := a.next_rc_event(); q.Command != two || q.Connection != e.Connection {
		t.Fatalf("Unexpected event: %+v", q)
	}
	a.rc_respond(RemoteControlResponseArgs{Connection: e.Connection, Handled: true, Pending: true})
	a.rc_respond(RemoteControlResponseArgs{Connection: e.Connection, Handled: true, Data: "2"})
	expect_code(t, a.Request("remote-control-response", RemoteControlResponseArgs{Connection: e.Connection, Handled: true}, nil), err_bad_request)
	// only the client the command was sent to can respond
	b := d.connect()
	b.rc_respond(RemoteControlResponseArgs{Connection: e.Connection, Data: "b"})
	a.rc_respond(RemoteControlResponseArgs{Connection: e.Connection, Data: "1"})
	if got, err := io.ReadAll(p); err != nil || string(got) != "21" {
		t.Fatalf("Unexpected response: %#v %v", string(got), err)
	}
	a.expect_event(fmt.Sprintf(`remote-control-closed{"connection":%d}`, e.Connection))

	// a viewer does not get the key or any commands
	_, r := b.attach(uid, func(x *AttachArgs) { x.ReadOnly = true })
	if r.RemoteControl != nil {
		t.Fatal("A viewer was given the key")
	}
	p = rc_dial(t, path)
	write(t, p, rc_frame(one))
	e = a.next_rc_event()
	// losing control answers commands, as they cannot be answered any more
	idle := rc_dial(t, path)
	write(t, idle, rc_frame(`{"no_response":true}`))
	a.next_rc_event()
	_, r = b.attach(uid, func(x *AttachArgs) { x.TakeControl = true })
	if got, err := io.ReadAll(p); err != nil || !strings.Contains(string(got), rc_error_kitty_disappeared) || !strings.HasPrefix(string(got), rc_command_prefix+`{"ok":false`) {
		t.Fatalf("Unexpected response: %#v %v", string(got), err)
	}
	if got, err := io.ReadAll(idle); err != nil || len(got) > 0 {
		t.Fatalf("Unexpected response: %#v %v", string(got), err)
	}
	a.rc_respond(RemoteControlResponseArgs{Connection: e.Connection, Handled: true, Data: "a"})
	if r.RemoteControl == nil || time.Since(time.Unix(0, r.RemoteControl.ControlledSince)).Abs() > test_timeout {
		t.Fatalf("Unexpected information: %+v", r.RemoteControl)
	}
	raw, err := crypto.PublicKeyFor(r.RemoteControl.PrivateKey, "1")
	if err != nil {
		t.Fatal(err)
	}
	if q, err := crypto.EncodePublicKey(raw, "1"); err != nil || q != public_key {
		t.Fatalf("The key given to the client is not that of the program: %s != %s %v", q, public_key, err)
	}
	p = rc_dial(t, path)
	write(t, p, rc_frame(two))
	e = b.next_rc_event()
	b.rc_respond(RemoteControlResponseArgs{Connection: e.Connection, Handled: true, Data: "from b"})
	read_until(t, p, "from b")

	// without kitty the connection can still be used
	_ = b.Close()
	eventually(t, "control to be released", func() bool { return a.list()[0].ControlledBy == 0 })
	if got, err := io.ReadAll(p); err != nil || len(got) > 0 {
		t.Fatalf("Unexpected response: %#v %v", string(got), err)
	}
	p = rc_dial(t, path)
	write(t, p, rc_frame(`{"no_response":true}`)+rc_frame(one))
	if got := read_until(t, p, rc_command_suffix); strings.Count(got, rc_error_no_kitty) != 1 {
		t.Fatalf("Unexpected response: %#v", got)
	}
	a.attach(uid)
	a.events = nil
	write(t, p, rc_frame(one))
	a.next_rc_event()

	// what is not a command
	p = rc_dial(t, path)
	write(t, p, "GET / HTTP/1.1")
	if got, err := io.ReadAll(p); (err != nil && !is_connection_reset(err)) || len(got) > 0 {
		t.Fatalf("Unexpected response: %#v %v", string(got), err)
	}

	// the socket is created again if it is removed and is removed along with the window
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	d.find_window(uid).rc_socket.restore_socket()
	p = rc_dial(t, path)
	write(t, p, rc_frame(one))
	// a command that the daemon has not read yet gets no response
	a.next_rc_event()
	if err := a.Request("kill", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(p); err != nil || !strings.Contains(string(got), rc_error_no_kitty) {
		t.Fatalf("Unexpected response: %#v %v", string(got), err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("The socket was not removed: %v", err)
	}
}

func is_connection_reset(err error) bool { return strings.Contains(err.Error(), "reset") }

// Commands are sent only once the client knows about the window
//
//kitty:race
func TestDomainRemoteControlOrder(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	ours, theirs := socket_pair(t)
	defer func() { _ = ours.Close() }()
	go func() {
		for d.daemon != nil {
			d.daemon.mu.Lock()
			for w := range d.daemon.all_windows {
				path := w.rc_socket.path
				d.daemon.mu.Unlock()
				if p, err := net.Dial("unix", path); err == nil {
					defer func() { _ = p.Close() }()
					_, _ = io.WriteString(p, rc_frame("{}"))
				}
				return
			}
			d.daemon.mu.Unlock()
		}
	}()
	args := NewWindowArgs{Group: "s", Argv: []string{"sleep", "100"}, Env: os.Environ(), Cwd: "/", Size: test_size}
	var r NewWindowResult
	if err := c.Request("new-window", args, &r, theirs); err != nil {
		t.Fatal(err)
	}
	if len(c.events) > 0 {
		t.Fatalf("Unexpected events: %v", c.events)
	}
	if e := c.next_rc_event(); e.Uid != r.Uid {
		t.Fatalf("Unexpected event: %+v", e)
	}
}

// A program that sends commands faster than they are handled has to wait
//
//kitty:race
func TestDomainRemoteControlLimits(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	uid, path, _ := c.run_with_rc()
	const num = 40
	command := rc_frame(`{"x":"` + strings.Repeat("a", 32*1024) + `"}`)
	p := rc_dial(t, path)
	go func() {
		for range num {
			if _, err := io.WriteString(p, command); err != nil {
				return
			}
		}
	}()
	unhandled := func() int {
		d.daemon.mu.Lock()
		defer d.daemon.mu.Unlock()
		for x := range d.daemon.clients {
			if x.unhandled_rc_size > max_unhandled_rc_size {
				t.Errorf("Too much was sent to the client: %d", x.unhandled_rc_size)
			}
			return x.unhandled_rc_size
		}
		return 0
	}
	eventually(t, "the limit to be reached", func() bool { return unhandled() > max_unhandled_rc_size-len(command) })
	for range num {
		c.rc_respond(RemoteControlResponseArgs{Connection: c.next_rc_event().Connection, Handled: true})
	}
	if q := unhandled(); q != 0 {
		t.Fatalf("Unhandled: %d", q)
	}
	p = rc_dial(t, path)
	go func() { _, _ = io.WriteString(p, rc_command_prefix+strings.Repeat("a", 2*max_rc_command_size)) }()
	read_until(t, p, "too large")

	// the number of connections is limited
	eventually(t, "the previous connections to end", func() bool {
		d.daemon.mu.Lock()
		defer d.daemon.mu.Unlock()
		return len(d.daemon.rc_connections) == 1
	})
	for range max_rc_connections - 1 {
		rc_dial(t, path)
	}
	eventually(t, "all connections", func() bool {
		d.daemon.mu.Lock()
		defer d.daemon.mu.Unlock()
		return len(d.daemon.rc_connections) == max_rc_connections
	})
	p = rc_dial(t, path)
	if got, err := io.ReadAll(p); err != nil || len(got) > 0 {
		t.Fatalf("Unexpected response: %#v %v", string(got), err)
	}
	// another window is not affected
	_, other, _ := c.run_with_rc()
	c.events = nil
	write(t, rc_dial(t, other), rc_frame("{}"))
	if e := c.next_rc_event(); e.Uid == uid {
		t.Fatalf("Unexpected event: %+v", e)
	}
}

// The client is told when a program that waits for a response goes away
//
//kitty:race
func TestDomainRemoteControlHangup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("This is not noticed")
	}
	d := run_daemon(t)
	c := d.connect()
	_, path, _ := c.run_with_rc()
	p := rc_dial(t, path)
	write(t, p, rc_frame("{}"))
	e := c.next_rc_event()
	c.rc_respond(RemoteControlResponseArgs{Connection: e.Connection, Handled: true, Pending: true})
	_ = p.Close()
	c.expect_event(fmt.Sprintf(`remote-control-closed{"connection":%d}`, e.Connection))
}

func TestDomainAbandonedRemoteControlSockets(t *testing.T) {
	a, b := Address{Scheme: "local", Name: "rc-test-a"}, Address{Scheme: "local", Name: "rc-test-b"}
	paths := []string{}
	for _, x := range []Address{a, b} {
		path, err := rc_socket_path(x, "uid")
		if err != nil {
			t.Fatal(err)
		}
		s, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		s.SetUnlinkOnClose(false)
		_ = s.Close()
		t.Cleanup(func() { _ = os.Remove(path) })
		paths = append(paths, path)
	}
	remove_abandoned_rc_sockets(a)
	got, err := filepath.Glob(filepath.Join(filepath.Dir(paths[0]), "???????-????????"))
	if err != nil || slices.Contains(got, paths[0]) || !slices.Contains(got, paths[1]) {
		t.Fatalf("Unexpected sockets: %v %v", got, err)
	}
}
