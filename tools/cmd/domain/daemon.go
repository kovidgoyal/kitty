// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kovidgoyal/go-parallel"

	"github.com/kovidgoyal/kitty"
)

var _ = fmt.Print

// Variables so that tests can change them
var (
	// How long the daemon waits for its first client. Until it has had a window,
	// this is also how long it waits after a client disconnects, as that can
	// be the process that started it, with kitty yet to connect.
	first_client_timeout = 10 * time.Second
	// How long the daemon keeps running with no clients and windows, once it has had windows
	idle_timeout = 5 * time.Second
	// How long windows whose programs have ended are kept, when there is nothing else
	keep_ended_windows_for = 7 * 24 * time.Hour
	// A client that does not read messages of this many bytes is dropped
	max_pending_messages = max_message_size
)

// Runs programs in windows for clients, which can go away and come back
type daemon struct {
	address Address
	logger  *log.Logger
	// Uses of files that did not finish
	stuck stuck_calls
	// See compress_images.go
	compressor image_compressor
	// Closed when there are no more clients and windows
	idle chan struct{}

	mu      sync.Mutex
	clients map[*client]bool
	groups  map[string]*group
	is_idle bool
	// Whether there has ever been a window
	had_windows bool
	// Runs when there have been no clients and windows for a while
	idle_timer *time.Timer
	// Runs when there have only been windows whose programs have ended for a while
	forget_timer *time.Timer
	// The programs that have not been reaped yet by pid, including those of windows that are gone
	children map[int]*window
	listener *listener
	// Those the daemon handles, other than SIGCHLD
	signals chan os.Signal
	// How many times it was replaced by another version of itself
	upgrades int
	refused  refused_connections
	// See remote_control.go
	rc_connections        map[uint64]*rc_connection
	last_rc_connection_id uint64
	rc_changed            *sync.Cond // uses mu
}

// Some windows that are controlled by one client at a time
type group struct {
	name    string
	windows []*window
	// The only client that can be attached to the windows, if any
	controller *client
	// When it started to control the group
	controlled_since time.Time
	layouts          []Layout
	// See remote_control.go, nil if there was an error creating them
	rc_keys *rc_key_pair
}

func (d *daemon) new_group(name string) *group {
	ans := &group{name: name}
	var err error
	if ans.rc_keys, err = new_rc_key_pair(); err != nil {
		d.log("Programs will not be able to encrypt what they send to kitty: %s", err)
	}
	return ans
}

// A control connection
type client struct {
	d      *daemon
	conn   *net.UnixConn
	reader *fd_reader
	out    *output
	// Set by the hello command
	pid int
	id  string
	// Whether the client cannot read files on this computer
	inline_images bool
	// Whether the hello command was used
	greeted bool
	// See HelloArgs
	acknowledges_exits bool
	// The windows it attached to while handling the current request
	unannounced []*window
	// Of the remote control commands that were sent to it
	unhandled_rc_size int
}

func new_daemon(address Address, logger *log.Logger) *daemon {
	ans := &daemon{compressor: new_image_compressor(), address: address, logger: logger, idle: make(chan struct{}), clients: map[*client]bool{}, groups: map[string]*group{}, rc_connections: map[uint64]*rc_connection{}, children: map[int]*window{}, signals: make(chan os.Signal, 4)}
	ans.rc_changed = sync.NewCond(&ans.mu)
	ans.idle_timer = time.AfterFunc(first_client_timeout, ans.exit_if_idle)
	return ans
}

func (d *daemon) log(format string, args ...any) {
	if d.logger != nil {
		d.logger.Printf(format, args...)
	}
}

// Other users can connect to abstract sockets and must not be able to fill up the disk
type refused_connections struct {
	mu          sync.Mutex
	last_logged time.Time
}

func (d *daemon) log_refused_connection(err error) {
	r := &d.refused
	r.mu.Lock()
	defer r.mu.Unlock()
	if now := time.Now(); now.Sub(r.last_logged) > time.Minute {
		r.last_logged = now
		d.log("Refused a connection: %s", err)
	}
}

// The methods from here on until client_gone() must be called with the mutex held

func (d *daemon) all_windows(yield func(*window) bool) {
	for _, s := range d.groups {
		for _, w := range s.windows {
			if !yield(w) {
				return
			}
		}
	}
}

func (d *daemon) check_idle() {
	if d.is_idle || len(d.clients) > 0 {
		return
	}
	for w := range d.all_windows {
		if !w.has_ended() {
			return
		}
	}
	if len(d.groups) == 0 {
		timeout := first_client_timeout
		if d.had_windows {
			timeout = idle_timeout
		}
		d.idle_timer.Reset(timeout)
	} else if d.forget_timer == nil {
		d.forget_timer = time.AfterFunc(keep_ended_windows_for, d.forget_ended_windows)
	}
}

func (d *daemon) find_window(uid string) (*window, error) {
	for w := range d.all_windows {
		if w.uid == uid {
			return w, nil
		}
	}
	return nil, protocol_error(err_no_such_window, "There is no window with the uid: %#v", uid)
}

func (d *daemon) remove_window(w *window) {
	s := w.group
	s.windows = slices.DeleteFunc(s.windows, func(x *window) bool { return x == w })
	s.forget_layouts_of([]string{w.uid})
	if len(s.windows) == 0 {
		delete(d.groups, s.name)
	}
	w.close_rc_socket()
	d.release_control(s)
	w.mu.Lock()
	w.removed = true
	w.detach()
	w.detach_viewers()
	w.screen.Close()
	w.mu.Unlock()
	d.check_idle()
}

func (s *group) forget_layouts_of(uids []string) {
	for i := range s.layouts {
		l := &s.layouts[i]
		l.Uids = slices.DeleteFunc(l.Uids, func(uid string) bool { return slices.Contains(uids, uid) })
	}
	s.layouts = slices.DeleteFunc(s.layouts, func(l Layout) bool { return len(l.Uids) == 0 })
}

// Make c the client that controls the group
func (d *daemon) take_control(s *group, c *client, by_force bool) error {
	if s.controller == c {
		return nil
	}
	if old := s.controller; old != nil {
		if !by_force {
			return protocol_error(err_controlled_elsewhere, "The group %#v is controlled by the process with pid: %d", s.name, old.pid)
		}
		d.client_lost_remote_control(old, s)
		old.send_event(event_control_lost, control_lost_event{s.name})
		for _, w := range s.windows {
			w.mu.Lock()
			w.detach()
			w.mu.Unlock()
		}
	}
	s.set_controller(c)
	return nil
}

func (s *group) set_controller(c *client) {
	s.controller, s.controlled_since = c, time.Now()
}

// Nobody controls a group when none of its windows are attached
func (d *daemon) release_control(s *group) {
	for _, w := range s.windows {
		if w.is_attached() {
			return
		}
	}
	s.controller = nil
}

func (d *daemon) close_rc_sockets() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for w := range d.all_windows {
		w.close_rc_socket()
	}
}

func (d *daemon) client_gone(c *client) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.clients, c)
	d.release_control_of_client(c)
	d.client_lost_remote_control(c, nil)
	d.check_idle()
}

// Must be called with the mutex held
func (d *daemon) release_control_of_client(c *client) {
	for w := range d.all_windows {
		w.mu.Lock()
		w.detach_viewer(func(v *attachment) bool { return v.client == c })
		w.mu.Unlock()
	}
	for _, s := range d.groups {
		if s.controller == c {
			for _, w := range s.windows {
				w.mu.Lock()
				w.detach_after_input()
				w.mu.Unlock()
			}
			s.controller = nil
		}
	}
}

func (d *daemon) exit_if_idle() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.is_idle && len(d.clients) == 0 && len(d.groups) == 0 {
		d.is_idle = true
		close(d.idle)
	}
}

func (d *daemon) forget_ended_windows() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.forget_timer = nil
	if len(d.clients) > 0 {
		return
	}
	var ended []*window
	for w := range d.all_windows {
		if !w.has_ended() {
			return
		}
		ended = append(ended, w)
	}
	for _, w := range ended {
		d.remove_window(w)
	}
}

// The client closed the socket of the window, or it was closed by detaching
func (d *daemon) input_ended(w *window, a *attachment) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w.mu.Lock()
	w.detach_viewer(func(v *attachment) bool { return v == a })
	is_current := w.attached == a
	if is_current {
		w.detach()
	}
	w.mu.Unlock()
	if is_current {
		d.release_control(w.group)
	}
}

// The pty of the window was closed
func (d *daemon) window_ended(w *window) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w.mu.Lock()
	w.ended = true
	a, killed := w.attached, w.killed
	if a != nil {
		w.attached = nil
		if !killed {
			a.client.send_event(event_exited, exited_event{w.uid, w.current_exit_status()})
		}
		w.send_all_image_data(a)
		a.out.finish()
	}
	if c := w.tell_when_killed; c != nil {
		// It is usually not attached any more, as killing closes its socket
		c.send_event(event_exited, exited_event{w.uid, w.current_exit_status()})
		w.tell_when_killed = nil
	}
	for _, v := range w.viewers {
		// Otherwise the window is kept and they can attach to it again
		if a != nil || killed {
			v.client.send_event(event_exited, exited_event{w.uid, w.current_exit_status()})
		}
		w.send_all_image_data(v)
		v.out.finish()
	}
	w.viewers = nil
	w.mu.Unlock()
	w.close_rc_socket()
	if a != nil && !killed && a.client.acknowledges_exits {
		// The connection to the client can be gone without that having been
		// noticed yet, in which case the window is kept
		w.awaiting_acknowledgement = a.client
		d.release_control(w.group)
	} else if a != nil || killed {
		d.remove_window(w)
	} else {
		// keep it for a client to show how the program ended
		d.check_idle()
	}
}

func (w *window) has_ended() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ended
}

func (w *window) is_attached() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.attached != nil
}

// Get the exit statuses of the programs that have exited. This is not done by
// waiting for each of them, as then an exit status could be lost when the daemon is replaced.
func (d *daemon) reap_children() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for pid, w := range d.children {
		if w.reap() {
			delete(d.children, pid)
			if w.args.CloseOnChildDeath {
				w.set_read_deadline()
			}
		}
	}
}

// End all the programs, as when a terminal is killed
func (d *daemon) hangup_all() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for w := range d.all_windows {
		w.hangup()
	}
}

// Returns false if the daemon is exiting
func (d *daemon) add_client(conn *net.UnixConn) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.is_idle {
		return false
	}
	if d.forget_timer != nil {
		d.forget_timer.Stop()
		d.forget_timer = nil
	}
	c := &client{d: d, conn: conn, reader: &fd_reader{conn: conn}, out: new_output(conn)}
	d.clients[c] = true
	go c.serve()
	return true
}

func (c *client) send(m message) {
	data, err := encode_message(m)
	if err != nil {
		c.d.log("Failed to encode a message with error: %s", err)
		c.out.close()
		return
	}
	c.send_encoded(data)
}

func (c *client) send_encoded(data []byte) {
	c.out.write(data)
	if c.out.num_pending() > max_pending_messages {
		c.d.log("The client with pid %d does not read its messages, disconnecting it", c.pid)
		c.out.close()
	}
}

func (c *client) send_event(name string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		c.d.log("Failed to encode the event: %s with error: %s", name, err)
		return
	}
	c.send(message{Event: name, Result: raw})
}

func (c *client) serve() {
	defer func() {
		c.out.finish()
		c.reader.close_fds()
		c.d.client_gone(c)
	}()
	for {
		var r request
		if err := read_message(c.reader, &r); err != nil {
			return
		}
		result, err := c.handle(&r)
		m := message{Id: r.Id}
		if err == nil && result != nil {
			m.Result, err = json.Marshal(result)
		}
		if err != nil {
			if pe, ok := errors.AsType[*ProtocolError](err); ok {
				m.Error = pe
			} else {
				m.Error = protocol_error(err_failed, "%s", err)
			}
		}
		c.send(m)
		c.announce_attachments()
		if !c.greeted {
			return
		}
	}
}

func (c *client) handle(r *request) (result any, err error) {
	defer func() {
		if p := recover(); p != nil {
			c.d.log("Panic while handling the command: %s: %s", r.Cmd, parallel.Format_stacktrace_on_panic(p, 1))
			result, err = nil, protocol_error(err_failed, "The daemon had an internal error handling the command: %s, see its log", r.Cmd)
		}
	}()
	// A client that uses another version of the protocol can still replace the daemon
	if !c.greeted && r.Cmd != "hello" && r.Cmd != "upgrade" {
		return nil, protocol_error(err_bad_request, "The first command must be hello, not: %s", r.Cmd)
	}
	switch r.Cmd {
	case "hello":
		return with_args(r, c.hello)
	case "upgrade":
		return with_args(r, c.upgrade)
	case "list":
		return c.d.list(c), nil
	case "new-window":
		return with_args(r, c.new_window)
	case "attach":
		return with_args(r, c.attach)
	case "run-again":
		return with_args(r, c.run_again)
	case "detach":
		return with_args(r, c.detach)
	case "acknowledge-exit":
		return with_args(r, c.acknowledge_exit)
	case "kill":
		return with_args(r, c.kill)
	case "resize":
		return with_args(r, c.resize)
	case "set-terminal":
		return with_args(r, c.set_terminal)
	case "set-layout":
		return with_args(r, c.set_layout)
	case "get-layouts":
		return with_args(r, c.get_layouts)
	case "remote-control-response":
		return with_args(r, c.remote_control_response)
	case "reset-termios":
		return with_args(r, func(args *WindowArgs) (any, error) {
			return c.with_attached_window(args.Uid, func(w *window) error {
				// Sent when the user resets the terminal, which is also what
				// allows the unverified media of the graphics protocol again
				w.screen.AllowUnverifiedImageMedia()
				return w.reset_termios()
			})
		})
	case "signal-key":
		return with_args(r, func(args *SignalKeyArgs) (any, error) {
			return c.with_attached_window(args.Uid, func(w *window) error { return w.signal_key(args.Key) })
		})
	case "signal":
		return with_args(r, func(args *SignalArgs) (any, error) {
			return c.with_attached_window(args.Uid, func(w *window) error { return w.signal_foreground_process(args.Signals) })
		})
	}
	return nil, protocol_error(err_unknown_command, "Unknown command: %s", r.Cmd)
}

func with_args[A any](r *request, f func(*A) (any, error)) (any, error) {
	var args A
	if err := json.Unmarshal(r.Args, &args); err != nil {
		return nil, protocol_error(err_bad_request, "Invalid arguments for the command: %s with error: %s", r.Cmd, err)
	}
	return f(&args)
}

func (c *client) hello(args *HelloArgs) (any, error) {
	if args.Version != protocol_version {
		// only the daemon knows which of the two is older
		fix := "Update kitty on the computer you are connecting from"
		if args.Version > protocol_version {
			fix = "Update kitty or kitten on the computer the domain is on, then run there: kitten domain upgrade"
		}
		return nil, protocol_error(err_bad_version, "The daemon, from kitty %s, uses version %d of the protocol, not %d. %s", kitty.VersionString, protocol_version, args.Version, fix)
	}
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if args.ClientId != "" {
		for old := range c.d.clients {
			if old != c && old.id == args.ClientId {
				old.out.close()
				c.d.release_control_of_client(old)
			}
		}
	}
	c.pid, c.id, c.inline_images, c.greeted = args.Pid, args.ClientId, args.InlineImages, true
	c.acknowledges_exits = args.AcknowledgesExits
	return HelloResult{Version: protocol_version, Features: features, Address: c.d.address.String(), Pid: os.Getpid(), KittyVersion: own_version, Upgrades: c.d.upgrades}, nil
}

func (d *daemon) list(c *client) (ans ListResult) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ans.Groups = make([]GroupInfo, 0, len(d.groups))
	for _, s := range d.groups {
		si := GroupInfo{Name: s.name, Windows: make([]WindowInfo, 0, len(s.windows))}
		if s.controller != nil {
			si.ControlledBy = s.controller.pid
			si.IsOurs = c.id != "" && s.controller.id == c.id
		}
		for _, w := range s.windows {
			si.Windows = append(si.Windows, w.info())
		}
		ans.Groups = append(ans.Groups, si)
	}
	slices.SortFunc(ans.Groups, func(a, b GroupInfo) int { return strings.Compare(a.Name, b.Name) })
	return
}

func (d *daemon) use_cwd_of_process(args *NewWindowArgs) {
	if args.CwdFrom == nil {
		return
	}
	d.mu.Lock()
	w, err := d.find_window(args.CwdFrom.Uid)
	d.mu.Unlock()
	if err != nil {
		return // Cwd is the last directory the client knows of
	}
	cwd := w.cwd_of_process(args.CwdFrom.Process)
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return
	}
	if args.Cwd != cwd {
		if i := slices.Index(args.Env, "PWD="+args.Cwd); i > -1 {
			args.Env[i] = "PWD=" + cwd
		}
		args.Cwd = cwd
	}
}

func (c *client) new_window(args *NewWindowArgs) (ans any, err error) {
	// taken even if the request is refused, so that it is not used by the next one
	conn, err := c.reader.take_socket()
	if err != nil {
		return nil, protocol_error(err_bad_request, "%s", err)
	}
	defer func() {
		if err != nil {
			_ = conn.Close()
		}
	}()
	if err = check_name("group", args.Group); err != nil {
		return nil, protocol_error(err_bad_request, "%s", err)
	}
	if err = check_image_command_token(args.ImageCommandToken); err != nil {
		return nil, err
	}
	d := c.d
	if args.Remote != nil {
		if err = args.use_environment_of_daemon(); err != nil {
			return nil, err
		}
	}
	if args, err = d.check_program(args, d.use_cwd_of_process); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.groups[args.Group]
	if s != nil {
		if err = d.take_control(s, c, args.TakeControl); err != nil {
			return nil, err
		}
	}
	is_new := s == nil
	if is_new {
		s = d.new_group(args.Group)
	}
	w, err := d.new_window(rand.Text(), s, args, conn, c)
	if err != nil {
		if !is_new {
			d.release_control(s)
		}
		return nil, err
	}
	if is_new {
		s.set_controller(c)
		d.groups[s.name] = s
		d.had_windows = true
	}
	s.windows = append(s.windows, w)
	w.start()
	c.unannounced = append(c.unannounced, w)
	return NewWindowResult{Uid: w.uid, Pid: w.pid, RemoteControl: s.remote_control_info()}, nil
}

func check_image_command_token(token string) error {
	if !is_valid_image_command_token(token) {
		return protocol_error(err_bad_request, "Invalid image command token")
	}
	return nil
}

func (c *client) attach(args *AttachArgs) (ans any, err error) {
	conn, err := c.reader.take_socket()
	if err != nil {
		return nil, protocol_error(err_bad_request, "%s", err)
	}
	defer func() {
		if err != nil {
			_ = conn.Close()
		}
	}()
	if err = check_image_command_token(args.ImageCommandToken); err != nil {
		return nil, err
	}
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	w, err := c.d.find_window(args.Uid)
	if err != nil {
		return nil, err
	}
	if !args.ReadOnly {
		if err = c.d.take_control(w.group, c, args.TakeControl); err != nil {
			return nil, err
		}
	}
	defer c.d.release_control(w.group)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.detach_viewer(func(v *attachment) bool { return v.client == c })
	r := AttachResult{Pid: w.pid, Env: w.args.Env, RemoteControlRestricted: w.args.RemoteControlRestricted}
	if args.ReadOnly {
		if w.attached != nil && w.attached.client == c {
			w.detach()
		}
		size := w.size
		r.Size, r.StateSize = &size, w.attach_viewer(w.new_viewer(c, conn, &args.Terminal, args.ImageCommandToken))
	} else {
		w.detach()
		r.StateSize = w.attach(w.new_attachment(c, conn, &args.Terminal, args.ImageCommandToken), args)
		r.RemoteControl = w.group.remote_control_info()
		c.unannounced = append(c.unannounced, w)
	}
	if w.ended {
		s := w.current_exit_status()
		r.ExitStatus, r.CanRunAgain = &s, !w.had_stdin
	}
	return r, nil
}

// Run the program of a window that has ended again, exactly as it was run the
// first time. The new window replaces the old one, so that layouts and saved
// sessions, which refer to it by its uid, remain valid.
func (c *client) run_again(args *AttachArgs) (ans any, err error) {
	conn, err := c.reader.take_socket()
	if err != nil {
		return nil, protocol_error(err_bad_request, "%s", err)
	}
	defer func() {
		if err != nil {
			_ = conn.Close()
		}
	}()
	if err = check_image_command_token(args.ImageCommandToken); err != nil {
		return nil, err
	}
	d := c.d
	d.mu.Lock()
	old, err := d.find_window(args.Uid)
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if _, err = d.check_program(&old.args, func(*NewWindowArgs) {}); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	old, err = d.find_window(args.Uid)
	if err != nil {
		return nil, err
	}
	if !old.has_ended() {
		return nil, protocol_error(err_bad_request, "The program is still running")
	}
	if old.had_stdin {
		return nil, protocol_error(err_bad_request, "The program cannot be run again as its input is no longer available")
	}
	s := old.group
	if err = d.take_control(s, c, args.TakeControl); err != nil {
		return nil, err
	}
	defer d.release_control(s)
	new_args := old.args
	new_args.Size, new_args.Terminal, new_args.ImageCommandToken = args.Size, args.Terminal, args.ImageCommandToken
	w, err := d.new_window(old.uid, s, &new_args, conn, c)
	if err != nil {
		return nil, err
	}
	s.windows[slices.Index(s.windows, old)] = w
	old.mu.Lock()
	old.screen.Close()
	old.mu.Unlock()
	if args.Reset {
		w.attached.out.write([]byte(reset_screen))
	}
	w.start()
	c.unannounced = append(c.unannounced, w)
	return AttachResult{Pid: w.pid, Env: w.args.Env, RemoteControl: s.remote_control_info(), RemoteControlRestricted: w.args.RemoteControlRestricted}, nil
}

// Run f with the window locked if this client is attached to it
func (c *client) with_attached_window(uid string, f func(w *window) error) (any, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	w, err := c.d.find_window(uid)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.attached == nil || w.attached.client != c {
		return nil, protocol_error(err_controlled_elsewhere, "Not attached to the window with the uid: %#v", uid)
	}
	return nil, f(w)
}

func (c *client) resize(args *ResizeArgs) (any, error) {
	return c.with_attached_window(args.Uid, func(w *window) error {
		w.resize(args.Size)
		if args.SendState {
			w.send_state_again()
		}
		return nil
	})
}

func (c *client) set_terminal(args *SetTerminalArgs) (any, error) {
	return c.with_attached_window(args.Uid, func(w *window) error {
		w.host.set_terminal(&args.Terminal)
		return nil
	})
}

func (c *client) detach(args *WindowArgs) (any, error) {
	if c.stop_viewing(args.Uid) {
		return nil, nil
	}
	var s *group
	ans, err := c.with_attached_window(args.Uid, func(w *window) error {
		w.detach()
		s = w.group
		return nil
	})
	if err == nil {
		c.d.mu.Lock()
		defer c.d.mu.Unlock()
		c.d.release_control(s)
	}
	return ans, err
}

func (c *client) stop_viewing(uid string) bool {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	w, err := c.d.find_window(uid)
	if err != nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.detach_viewer(func(v *attachment) bool { return v.client == c })
}

func (c *client) set_layout(args *SetLayoutArgs) (any, error) {
	if args.Id == "" || len(args.Id) > 256 || len(args.Layout.Layout) > max_layout_size {
		return nil, protocol_error(err_bad_request, "The layout has no id or is too large: %d bytes", len(args.Layout.Layout))
	}
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	s := c.d.groups[args.Group]
	if s == nil {
		return nil, nil // its windows have just ended
	}
	// There is no controller when the client has just detached, saving the final layout
	if s.controller != nil && s.controller != c {
		return nil, protocol_error(err_controlled_elsewhere, "The group %#v is controlled by the process with pid: %d", s.name, s.controller.pid)
	}
	l := args.Layout
	l.Uids = nil
	for _, w := range s.windows {
		if slices.Contains(args.Uids, w.uid) {
			l.Uids = append(l.Uids, w.uid)
		}
	}
	s.layouts = slices.DeleteFunc(s.layouts, func(x Layout) bool { return x.Id == l.Id })
	if len(l.Uids) > 0 {
		s.forget_layouts_of(l.Uids)
		s.layouts = append(s.layouts, l)
	}
	return nil, nil
}

func (c *client) get_layouts(args *GetLayoutsArgs) (any, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	ans := GetLayoutsResult{Layouts: []Layout{}}
	if s := c.d.groups[args.Group]; s != nil {
		for _, l := range s.layouts {
			l.Uids = slices.Clone(l.Uids) // used after the mutex is unlocked
			ans.Layouts = append(ans.Layouts, l)
		}
	}
	return ans, nil
}

// The client knows that the program of the window ended, so there is no need to keep the window
func (c *client) acknowledge_exit(args *WindowArgs) (any, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if w, err := c.d.find_window(args.Uid); err == nil && w.awaiting_acknowledgement == c {
		c.d.remove_window(w)
	}
	return nil, nil
}

// Any client can kill any window, all clients are run by the same user
func (c *client) kill(args *KillArgs) (any, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	w, err := c.d.find_window(args.Uid)
	if err != nil {
		return nil, err
	}
	if o := w.group.controller; args.UnlessControlledElsewhere && o != nil && o != c && (c.id == "" || o.id != c.id) {
		return nil, protocol_error(err_controlled_elsewhere, "The window is used by the process with pid: %d", o.pid)
	}
	if w.has_ended() {
		c.d.remove_window(w)
		return nil, nil
	}
	w.kill(c)
	return nil, nil
}
