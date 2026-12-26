// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/tools/crypto"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Remote control of kitty by the programs in windows. A program can outlive the
// kitty that ran it, and kitty can be on another computer. So programs are given
// a socket of the daemon in KITTY_LISTEN_ON, a different one for every window. The
// daemon sends the commands it receives on it to the client that is
// attached to the window at the time, along with the uid of the window. That
// client decides if they are allowed. The daemon does not look at what is in
// them, except for whether there has to be a response when they cannot be sent.
//
// Similarly, KITTY_PUBLIC_KEY is that of the group, so that it works for as long as
// the program runs. The private key is given only to clients that
// control windows, as they are the ones that have to decrypt things.

const (
	public_key_env_var = "KITTY_PUBLIC_KEY"

	rc_command_prefix = "\x1bP@kitty-cmd"
	rc_command_suffix = "\x1b\\"
	// The same as for the socket kitty listens on
	max_rc_command_size = 64 * 1024
	// The size of the commands a client has not handled yet, for a single
	// connection and for all of them. Programs that send more have to wait, so that they
	// cannot delay other messages to the client for long or use up memory.
	max_unhandled_rc_size            = 256 * 1024
	max_unhandled_rc_size_for_client = 1024 * 1024
	// A program has to read the responses before it can send more commands
	max_unread_rc_responses    = 1024 * 1024
	max_rc_connections         = 128 // for each window
	rc_error_no_kitty          = "No kitty is currently connected to the window this program is running in"
	rc_error_kitty_disappeared = "The connection to kitty was lost, the command may or may not have been run"
)

// A variable so that tests can change it
var check_for_rc_hangup_every = time.Second

// The keys for encrypting what programs send to kitty
type rc_key_pair struct {
	private []byte
	// As in KITTY_PUBLIC_KEY
	public string
}

func new_rc_key_pair() (*rc_key_pair, error) {
	private, _, err := crypto.KeyPair(rc_encryption_protocol)
	if err != nil {
		return nil, err
	}
	return rc_key_pair_from(private)
}

const rc_encryption_protocol = "1"

func rc_key_pair_from(private []byte) (*rc_key_pair, error) {
	public, err := crypto.PublicKeyFor(private, rc_encryption_protocol)
	if err != nil {
		return nil, err
	}
	encoded, err := crypto.EncodePublicKey(public, rc_encryption_protocol)
	if err != nil {
		return nil, err
	}
	return &rc_key_pair{private, encoded}, nil
}

// What a client that now controls the group needs. The mutex must be held.
func (s *group) remote_control_info() *RemoteControlInfo {
	if s.rc_keys == nil {
		return nil
	}
	return &RemoteControlInfo{PrivateKey: s.rc_keys.private, ControlledSince: s.controlled_since.UnixNano()}
}

// The socket of a window {{{

type rc_socket struct {
	path string
	// Called with the connections to it
	serve func(*net.UnixConn)

	mu     sync.Mutex
	socket *net.UnixListener
	info   fs.FileInfo
	closed chan struct{}
}

// In lower case, as filesystems can ignore the case of names
func name_from_hash(x string, length int) string {
	h := sha256.Sum256([]byte(x))
	return strings.ToLower(base32.StdEncoding.EncodeToString(h[:]))[:length]
}

// The names are as long as those of the sockets of domains, so that there is
// no path that is too long for them but not for those
func (a Address) rc_sockets_prefix() string { return name_from_hash(a.hash(), 7) + "-" }

func rc_socket_path(address Address, uid string) (string, error) {
	dir, err := sockets_dir()
	if err != nil {
		return "", err
	}
	ans := filepath.Join(dir, address.rc_sockets_prefix()+name_from_hash(uid, 8))
	return ans, check_socket_path(ans)
}

// Remove those of a previous daemon for this domain that crashed. Must be called only when
// it is certain that there is no other daemon.
func remove_abandoned_rc_sockets(address Address) {
	if dir, err := sockets_dir(); err == nil {
		if paths, err := filepath.Glob(filepath.Join(dir, address.rc_sockets_prefix()+"*")); err == nil {
			for _, path := range paths {
				_ = remove_socket(path)
			}
		}
	}
}

// Uses an existing socket if there is one
func new_rc_socket(path string, socket *net.UnixListener, exists bool, serve func(*net.UnixConn)) (ans *rc_socket, err error) {
	ans = &rc_socket{path: path, serve: serve, closed: make(chan struct{})}
	if socket == nil {
		if err = ans.listen(); err != nil {
			return nil, err
		}
	} else {
		ans.socket = socket
		if exists {
			if st, serr := os.Lstat(path); serr == nil {
				ans.info = st
			}
		}
		go ans.accept(socket)
	}
	if !ans.is_abstract() {
		go ans.keep_socket()
	}
	return ans, nil
}

// These have no permissions, so both ends check the user the other one is run by
func (r *rc_socket) is_abstract() bool { return strings.HasPrefix(r.path, "@") }

func (r *rc_socket) address() string { return "unix:" + r.path }

// Must be called with the mutex held, except when creating it
func (r *rc_socket) listen() error {
	if !r.is_abstract() {
		if err := remove_socket(r.path); err != nil {
			return err
		}
	}
	s, err := net.ListenUnix("unix", &net.UnixAddr{Name: r.path, Net: "unix"})
	if err != nil {
		return err
	}
	s.SetUnlinkOnClose(false)
	if !r.is_abstract() {
		if err = os.Chmod(r.path, 0o600); err == nil {
			r.info, err = os.Lstat(r.path)
		}
	}
	if err != nil {
		_ = s.Close()
		return err
	}
	r.socket = s
	go r.accept(s)
	return nil
}

// As for the socket of the domain, see listener.keep_socket()
func (r *rc_socket) keep_socket() {
	t := time.NewTicker(check_socket_every)
	defer t.Stop()
	for {
		select {
		case <-r.closed:
			return
		case <-t.C:
			r.restore_socket()
		}
	}
}

func (r *rc_socket) restore_socket() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.is_closed() || r.is_abstract() || same_file(r.path, r.info) {
		return
	}
	if _, err := sockets_dir(); err == nil {
		old := r.socket
		if err = r.listen(); err == nil {
			_ = old.Close()
		}
	}
}

func (r *rc_socket) is_closed() bool {
	select {
	case <-r.closed:
		return true
	default:
		return false
	}
}

func (r *rc_socket) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.is_closed() {
		return
	}
	close(r.closed)
	_ = r.socket.Close()
	if same_file(r.path, r.info) {
		_ = os.Remove(r.path)
	}
}

func (r *rc_socket) accept(s *net.UnixListener) {
	for {
		conn, err := s.AcceptUnix()
		if err == nil {
			go r.serve(conn)
		} else if errors.Is(err, net.ErrClosed) {
			return
		} else {
			// such as too many open files
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// The value of KITTY_LISTEN_ON for the program in the window, empty if there is
// none. Programs can then still use their terminal. Must be called with the mutex of the daemon held.
func (w *window) create_rc_socket() string {
	path, err := rc_socket_path(w.d.address, w.uid)
	if err == nil {
		w.rc_socket, err = new_rc_socket(path, nil, false, w.serve_rc_connection)
	}
	if err != nil && runtime.GOOS == "linux" {
		// Such as because the path is too long. Not always used, as ssh cannot
		// forward abstract sockets and as sandboxes that share the network of
		// this computer can connect to them. The name is random so
		// that other users cannot use it first.
		var aerr error
		if w.rc_socket, aerr = new_rc_socket("@kitty-rc-"+rand.Text(), nil, false, w.serve_rc_connection); aerr == nil {
			err = nil
		} else {
			err = errors.Join(err, aerr)
		}
	}
	if err != nil {
		w.d.log("Remote control over a socket is not available: %s", err)
		return ""
	}
	return w.rc_socket.address()
}

// The path is that in the environment of the programs, so it is used even if new windows use another
func (w *window) adopt_rc_socket(s *rc_socket_state) error {
	socket, err := listener_from_fd(s.Fd, "remote control")
	if err == nil {
		w.rc_socket, err = new_rc_socket(s.Path, socket, s.Exists, w.serve_rc_connection)
	}
	return err
}

// Must be called with the mutex of the daemon held
func (w *window) close_rc_socket() {
	if w.rc_socket != nil {
		w.rc_socket.close()
		w.rc_socket = nil
	}
	for _, c := range w.d.rc_connections {
		if c.w == w {
			c.lose_client(rc_error_no_kitty)
		}
	}
}

// }}}

// A command that was sent to the client, which has not handled it yet
type rc_command struct {
	size           int
	wants_response bool
}

// A connection from a program to the socket of its window. All but the first few
// fields are guarded by the mutex of the daemon. When any of them change, daemon.rc_changed is signalled.
type rc_connection struct {
	id  uint64
	w   *window
	out *output
	// The client the commands are sent to, once there was a command. When it
	// no longer controls the window, the connection is closed.
	client *client
	// The oldest is first, clients handle them in order
	unhandled []rc_command
	// How many of the commands that were handled will have a response later
	num_pending int
	// Nothing more is to be sent
	closed bool
}

func (c *rc_connection) unhandled_size() (ans int) {
	for _, x := range c.unhandled {
		ans += x.size
	}
	return
}

func (c *rc_connection) is_waiting() bool { return len(c.unhandled) > 0 || c.num_pending > 0 }

func rc_error_response(msg string) string {
	response := struct {
		Ok    bool   `json:"ok"`
		Error string `json:"error"`
	}{Error: msg}
	data, err := json.Marshal(response)
	if err != nil {
		data = []byte(`{"ok":false}`)
	}
	return rc_command_prefix + string(data) + rc_command_suffix
}

func (c *rc_connection) send_error(msg string) { c.out.write([]byte(rc_error_response(msg))) }

// Encrypted commands are assumed to need a response, as this cannot be known
func rc_command_wants_response(command []byte) bool {
	var q struct {
		NoResponse bool `json:"no_response"`
	}
	// the client reports it if the command is invalid
	return json.Unmarshal(command, &q) != nil || !q.NoResponse
}

// The client can no longer respond
func (c *rc_connection) lose_client(reason string) {
	if c.closed {
		return
	}
	if c.num_pending > 0 || slices.ContainsFunc(c.unhandled, func(x rc_command) bool { return x.wants_response }) {
		c.send_error(reason)
	}
	c.close()
}

// Close the connection once the program has been sent everything
func (c *rc_connection) close() {
	if c.closed {
		return
	}
	c.closed = true
	if c.client != nil {
		c.client.unhandled_rc_size -= c.unhandled_size()
		c.client.send_event(event_remote_control_closed, remote_control_closed_event{Connection: c.id})
	}
	c.unhandled, c.num_pending = nil, 0
	delete(c.w.d.rc_connections, c.id)
	c.w.d.rc_changed.Broadcast()
	c.out.finish()
}

// Close the connections that use a client that is gone, or does not control the group any more if s is not nil
func (d *daemon) client_lost_remote_control(c *client, s *group) {
	for _, x := range d.rc_connections {
		if x.client == c && (s == nil || x.w.group == s) {
			x.lose_client(rc_error_kitty_disappeared)
		}
	}
	d.rc_changed.Broadcast()
}

func check_rc_peer(conn *net.UnixConn) error {
	uid, err := utils.UidOfPeer(conn)
	// root can do everything the user can
	if err == nil && uid != os.Geteuid() && uid != 0 {
		err = fmt.Errorf("The program is run by another user, with the uid: %d", uid)
	}
	return err
}

func (w *window) serve_rc_connection(conn *net.UnixConn) {
	if err := check_rc_peer(conn); err != nil {
		w.d.log_refused_connection(err)
		_ = conn.Close()
		return
	}
	d := w.d
	c := &rc_connection{w: w}
	d.mu.Lock()
	num := 0
	for _, x := range d.rc_connections {
		if x.w == w {
			num++
		}
	}
	// w.rc_socket is nil if the window has just ended
	if w.rc_socket == nil || num >= max_rc_connections {
		d.mu.Unlock()
		_ = conn.Close()
		return
	}
	d.last_rc_connection_id++
	c.id, c.out = d.last_rc_connection_id, new_output(conn)
	d.rc_connections[c.id] = c
	d.mu.Unlock()

	is_gone := c.read_commands(conn)

	d.mu.Lock()
	defer d.mu.Unlock()
	if !is_gone && c.is_waiting() {
		// The program can still read the responses
		stop := make(chan struct{})
		defer close(stop)
		go c.watch_for_hangup(conn, stop)
		for !c.closed && c.is_waiting() {
			d.rc_changed.Wait()
		}
	}
	c.close()
}

// Returns whether the program is known to be gone
func (c *rc_connection) read_commands(conn *net.UnixConn) (is_gone bool) {
	buf, pending := make([]byte, 8192), []byte{}
	for {
		n, err := conn.Read(buf)
		pending = append(pending, buf[:n]...)
		for len(pending) > 0 {
			if n := min(len(pending), len(rc_command_prefix)); string(pending[:n]) != rc_command_prefix[:n] {
				return true
			}
			end := bytes.Index(pending, []byte(rc_command_suffix))
			if end < 0 && len(pending) >= max_rc_command_size {
				c.w.d.mu.Lock()
				c.send_error("The remote control command is too large")
				c.w.d.mu.Unlock()
				return true
			}
			if end < 0 {
				break
			}
			if !c.send_to_client(pending[len(rc_command_prefix):end]) {
				return true
			}
			pending = pending[end+len(rc_command_suffix):]
		}
		pending = bytes.Clone(pending) // free memory
		if err != nil || n == 0 {
			return errors.Is(err, unix.ECONNRESET)
		}
	}
}

// A program can stop writing while it waits for the response, which cannot be
// distinguished from it closing the connection by reading.
func (c *rc_connection) watch_for_hangup(conn *net.UnixConn, stop chan struct{}) {
	if runtime.GOOS != "linux" {
		return // both look the same
	}
	t := time.NewTicker(check_for_rc_hangup_every)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		is_gone := false
		rc, err := conn.SyscallConn()
		if err == nil {
			err = rc.Control(func(fd uintptr) {
				fds := []unix.PollFd{{Fd: int32(fd)}}
				n, perr := unix.Poll(fds, 0)
				is_gone = perr == nil && n > 0 && fds[0].Revents&(unix.POLLHUP|unix.POLLERR) != 0
			})
		}
		if err != nil || is_gone {
			c.w.d.mu.Lock()
			c.close()
			c.w.d.mu.Unlock()
			return
		}
	}
}

// Returns false if the connection is closed. Waits when too much has been sent already.
func (c *rc_connection) send_to_client(command []byte) bool {
	c.out.wait(max_unread_rc_responses)
	d := c.w.d
	x := rc_command{len(command), rc_command_wants_response(command)}
	// not with the mutex held, as it can be slow
	data, err := json.Marshal(remote_control_event{Connection: c.id, Uid: c.w.uid, Command: string(command)})
	if err == nil {
		data, err = encode_message(message{Event: event_remote_control, Result: data})
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		c.send_error(err.Error())
		return true
	}
	for {
		if c.closed {
			return false
		}
		client, is_ready := c.w.client_for_remote_control()
		if client == nil || (c.client != nil && client != c.client) {
			if x.wants_response {
				c.send_error(rc_error_no_kitty)
			}
			return c.client == nil // the rest of a sequence of commands must not go to another client
		}
		if is_ready {
			total, size := client.unhandled_rc_size, c.unhandled_size()
			if (size == 0 || size+x.size <= max_unhandled_rc_size) && (total == 0 || total+x.size <= max_unhandled_rc_size_for_client) {
				c.client = client
				c.unhandled = append(c.unhandled, x)
				client.unhandled_rc_size += x.size
				client.send_encoded(data)
				return true
			}
		}
		d.rc_changed.Wait()
	}
}

// The client attached to the window, if any, and whether it was told about that already
func (w *window) client_for_remote_control() (*client, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.attached == nil {
		return nil, false
	}
	return w.attached.client, w.attached.is_announced
}

// Called after a response was sent to the client. Until then it does not know
// what to do with commands from the windows it attached to.
func (c *client) announce_attachments() {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	for _, w := range c.unannounced {
		w.mu.Lock()
		if w.attached != nil && w.attached.client == c {
			w.attached.is_announced = true
		}
		w.mu.Unlock()
	}
	c.unannounced = nil
	c.d.rc_changed.Broadcast()
}

func (c *client) remote_control_response(args *RemoteControlResponseArgs) (any, error) {
	d := c.d
	d.mu.Lock()
	defer d.mu.Unlock()
	x := d.rc_connections[args.Connection]
	if x == nil || x.client != c {
		return nil, nil // it was closed since
	}
	if args.Handled {
		if len(x.unhandled) == 0 {
			return nil, protocol_error(err_bad_request, "There are no commands that have not been handled")
		}
		c.unhandled_rc_size -= x.unhandled[0].size
		x.unhandled = x.unhandled[1:]
		if args.Pending {
			x.num_pending++
		}
	} else if x.num_pending > 0 && !args.Pending {
		x.num_pending--
	}
	if args.Data != "" {
		x.out.write([]byte(args.Data))
	}
	d.rc_changed.Broadcast()
	return nil, nil
}
