// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// A daemon can keep running for a long time, during which kitty is updated. It
// is replaced by the daemon of the new version using exec(), so it keeps its
// pid, programs, ptys and sockets. The state of the screens is given to
// the new daemon as escape codes, like when attaching to a window.
//
// Once exec() is done there is no way back, so before that the new kitten is
// run with --check-restore to verify that it can use the state.

// The state can be read by a daemon that is newer or, when asked for by the
// user, older than the one that wrote it. To keep that working when changing it:
//
//   - Fields can be added. Daemons that do not know a field ignore it. When it is
//     absent, its zero value must mean what older daemons do. For file descriptors
//     that is a problem as zero is valid, so use a pointer.
//   - If programs would be harmed by a daemon that ignores a field, add a name for that
//     to daemon_state.Requires, but only when the field is actually used, and
//     to supported_state_requirements. Daemons that do not know the name refuse to
//     use the state, the old daemon then continues to run.
//   - The type and meaning of a field must never change, add a new one instead.
//   - File descriptors must be passed using the inherit() function in state(), so that
//     daemons that do not know what they are for close them.
//   - The arguments used to run the new daemon cannot change, put everything in the state.
//
// The format is increased only if there is no way to follow these rules. New daemons
// must then still read the older formats, see oldest_daemon_state_format.
const (
	daemon_state_format        = 2
	oldest_daemon_state_format = 2
)

// That of the private commands in the state of screens, see WriteState()
const restore_image_command_token = "restore"

var supported_state_requirements = []string{}

const (
	// How long the check can take, in addition to time that depends on the size of the state
	upgrade_check_timeout = 5 * time.Second
	upgrade_check_speed   = 10 * 1024 * 1024 // bytes per second
	// How long to wait for clients to read the messages already sent to them
	upgrade_flush_timeout = time.Second
	// How long clients wait for the new daemon
	upgrade_connect_timeout = 10 * time.Second
)

var own_version = [3]int{kitty.Version.Major, kitty.Version.Minor, kitty.Version.Patch}

// All the file descriptors are inherited
type daemon_state struct {
	Format int `json:"format"`
	// What a daemon must support to be able to use the state, see daemon_state_format
	Requires []string `json:"requires,omitempty"`
	// All the file descriptors, including those of fields a daemon does not know
	Fds      []int  `json:"fds"`
	Address  string `json:"address"`
	Upgrades int    `json:"upgrades"`
	SocketFd int    `json:"socket_fd"`
	// Whether the socket has not been removed by something else
	SocketExists bool `json:"socket_exists"`
	// -1 when there is none
	LockFd       int           `json:"lock_fd"`
	IsRegistered bool          `json:"is_registered"`
	Groups       []group_state `json:"groups"`
	// The pids of programs that are ending, whose windows are gone
	Orphans []int `json:"orphans"`
}

type rc_socket_state struct {
	Fd     int    `json:"fd"`
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

type group_state struct {
	Name    string         `json:"name"`
	Layouts []Layout       `json:"layouts"`
	Windows []window_state `json:"windows"`
	// The key for KITTY_PUBLIC_KEY, which programs continue to use
	RemoteControlKey []byte `json:"remote_control_key,omitempty"`
}

type window_state struct {
	Uid string `json:"uid"`
	Pid int    `json:"pid"`
	// Not set while the program has not been reaped
	ExitStatus *int          `json:"exit_status"`
	Args       NewWindowArgs `json:"args"`
	HadStdin   bool          `json:"had_stdin"`
	// The present values, those in Args are from when the program was started
	Terminal TerminalInfo `json:"terminal"`
	Size     WindowSize   `json:"size"`
	// -1 if the window has ended
	MasterFd int          `json:"master_fd"`
	Termios  unix.Termios `json:"termios"`
	// Input that has not been written to the program yet
	Unwritten []byte `json:"unwritten"`
	// The same for its STDIN, when that is not the terminal. The fd is -1 if there is none
	StdinFd int    `json:"stdin_fd"`
	Stdin   []byte `json:"stdin"`
	// Escape codes for the state of the screen
	Screen []byte `json:"screen"`
	Broken bool   `json:"broken"`
	// A client asked for the window to be closed
	Killed bool `json:"killed"`
	// The socket for remote control, if there is one
	RemoteControl *rc_socket_state `json:"remote_control,omitempty"`
}

func create_unlinked_state_file() (*os.File, error) {
	dir, err := sockets_dir()
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, "upgrade-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// The file descriptor of x, which remains usable, unlike when using Fd()
func fd_of(x syscall.Conn) (ans int, err error) {
	rc, err := x.SyscallConn()
	if err == nil {
		if cerr := rc.Control(func(fd uintptr) { ans = int(fd) }); cerr != nil {
			err = cerr
		}
	}
	return
}

// Replacing the daemon {{{

func (c *client) upgrade(args *UpgradeArgs) (any, error) {
	if !filepath.IsAbs(args.Exe) {
		return nil, protocol_error(err_bad_request, "The path to the kitten to use is not absolute: %#v", args.Exe)
	}
	d := c.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if args.OnlyIfConvenient && (len(d.clients) > 1 || slices.Compare(args.KittyVersion[:], own_version[:]) <= 0) {
		return nil, protocol_error(err_not_convenient, "The domain is being used or its version is not older")
	}
	if d.is_idle {
		return nil, protocol_error(err_failed, "The daemon is exiting")
	}
	err := d.replace(args.Exe)
	d.log("Failed to replace the daemon with that of %s with error: %s", args.Exe, err)
	return nil, fmt.Errorf("Failed to replace the daemon with that of %s with error: %w", args.Exe, err)
}

// Returns only if it fails. Must be called with the mutex held.
func (d *daemon) replace(exe string) error {
	rc_connections := slices.Collect(maps.Values(d.rc_connections))
	defer d.pause()()
	if d.stuck.num.Load() > 0 {
		// running another executable waits for all threads
		return errors.New("A file is being used that is on a drive that does not respond")
	}
	state, fds, err := d.state()
	if err != nil {
		return err
	}
	f, err := create_state_file()
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w := bufio.NewWriterSize(f, 1024*1024)
	if err = json.NewEncoder(w).Encode(state); err == nil {
		err = w.Flush()
	}
	if err != nil {
		return err
	}
	if err = check_restore(exe, d.address, f); err != nil {
		return err
	}
	state_fd, err := fd_of(f)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(upgrade_flush_timeout)
	for c := range d.clients {
		c.out.finish()
	}
	outputs := []*output{}
	for c := range d.clients {
		outputs = append(outputs, c.out)
	}
	for _, c := range rc_connections {
		outputs = append(outputs, c.out) // finished by pause()
	}
	for _, o := range outputs {
		for !o.is_closed() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	// A signal received before the new daemon handles it would otherwise end it
	signal.Ignore(unix.SIGHUP)
	argv := []string{exe, "domain", "serve", "--restore-from=" + strconv.Itoa(state_fd), "--", d.address.String()}
	err = exec_with_fds(exe, argv, append(fds, state_fd))
	signal.Notify(d.signals, unix.SIGHUP)
	return err
}

// A variable so that tests can change it
var exec_with_fds = func(exe string, argv []string, fds []int) error {
	// no programs are run while the file descriptors can be inherited
	syscall.ForkLock.Lock()
	defer syscall.ForkLock.Unlock()
	defer func() {
		for _, fd := range fds {
			unix.CloseOnExec(fd)
		}
	}()
	for _, fd := range fds {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
			return os.NewSyscallError("fcntl", err)
		}
	}
	return os.NewSyscallError("exec", syscall.Exec(exe, argv, os.Environ()))
}

func check_restore(exe string, address Address, f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	timeout := upgrade_check_timeout + time.Duration(float64(st.Size())/upgrade_check_speed*float64(time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "domain", "serve", "--check-restore", "--restore-from=3", "--", address.String())
	cmd.ExtraFiles = []*os.File{f}
	cmd.WaitDelay = time.Second
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return errors.New("Timed out checking that it can be used")
	}
	if err != nil {
		if msg := strings.TrimSpace(string(output)); msg != "" {
			return errors.New(msg)
		}
	}
	return err
}

// Stop using all the file descriptors that will be inherited, detaching from
// all windows. Returns a function to continue as before.
func (d *daemon) pause() (resume func()) {
	windows := slices.Collect(d.all_windows)
	for _, w := range windows {
		w.mu.Lock()
		w.detach()
		w.detach_viewers()
		w.mu.Unlock()
	}
	for _, s := range d.groups {
		s.controller = nil
	}
	for _, c := range d.rc_connections {
		c.lose_client(rc_error_kitty_disappeared)
	}
	for _, w := range windows {
		w.pause_io()
	}
	// these keep trying to accept connections until the deadline is removed
	sockets := []*net.UnixListener{}
	unlocks := []func(){d.listener.mu.Unlock}
	d.listener.mu.Lock()
	if d.listener.socket != nil {
		sockets = append(sockets, d.listener.socket)
	}
	for _, w := range windows {
		if r := w.rc_socket; r != nil {
			r.mu.Lock()
			unlocks = append(unlocks, r.mu.Unlock)
			sockets = append(sockets, r.socket)
		}
	}
	for _, s := range sockets {
		_ = s.SetDeadline(time.Now())
	}
	return func() {
		for _, s := range sockets {
			_ = s.SetDeadline(time.Time{})
		}
		for _, f := range unlocks {
			f()
		}
		for _, w := range windows {
			w.resume_io()
		}
	}
}

// Must be called while paused
func (d *daemon) state() (ans *daemon_state, fds []int, err error) {
	inherit := func(x syscall.Conn) int {
		fd, ferr := fd_of(x)
		if ferr != nil {
			err = errors.Join(err, ferr)
			return -1
		}
		fds = append(fds, fd)
		return fd
	}
	l := d.listener
	ans = &daemon_state{
		Format: daemon_state_format, Address: d.address.String(), Upgrades: d.upgrades + 1, LockFd: -1, IsRegistered: l.registration_path != "",
		SocketFd: inherit(l.socket), SocketExists: !l.address.is_abstract() && same_file(l.path, l.socket_info),
	}
	if l.lock != nil {
		ans.LockFd = inherit(l.lock)
	}
	saved := map[int]bool{}
	for _, s := range d.groups {
		ss := group_state{Name: s.name, Layouts: s.layouts}
		if s.rc_keys != nil {
			ss.RemoteControlKey = s.rc_keys.private
		}
		for _, w := range s.windows {
			w.mu.Lock()
			if !w.killed || !w.is_done() {
				ss.Windows = append(ss.Windows, w.save(inherit))
				saved[w.pid] = true
			}
			w.mu.Unlock()
		}
		if len(ss.Windows) > 0 {
			ans.Groups = append(ans.Groups, ss)
		}
	}
	for pid := range d.children {
		if !saved[pid] {
			ans.Orphans = append(ans.Orphans, pid)
		}
	}
	ans.Fds = fds
	return
}

// Must be called with the mutex held
func (w *window) save(inherit func(syscall.Conn) int) window_state {
	ans := window_state{
		Uid: w.uid, Pid: w.pid, Args: w.args, HadStdin: w.had_stdin, Terminal: w.host.terminal, Size: w.size, MasterFd: -1,
		Termios: w.initial_termios, StdinFd: -1, Killed: w.killed,
	}
	if w.has_exited() {
		s := w.exit_status
		ans.ExitStatus = &s
	}
	if !w.is_done() {
		ans.MasterFd = inherit(w.master)
		w.input_mutex.Lock()
		ans.Unwritten = slices.Clone(w.unwritten)
		w.input_mutex.Unlock()
	}
	if r := w.rc_socket; r != nil {
		ans.RemoteControl = &rc_socket_state{Fd: inherit(r.socket), Path: r.path, Exists: same_file(r.path, r.info)}
	}
	if w.stdin != nil && w.stdin.pipe != nil {
		ans.StdinFd, ans.Stdin = inherit(w.stdin.pipe), w.stdin.data
	}
	if !w.broken {
		w.use_screen(func() {
			var b bytes.Buffer
			b.WriteString(w.screen.WriteState(restore_image_command_token))
			w.host.write_titles(&b)
			b.Write(w.parser.Unfinished())
			ans.Screen = b.Bytes()
		})
	}
	ans.Broken = w.broken
	return ans
}

// }}}

// The new daemon {{{

func read_daemon_state(address Address, f *os.File) (*daemon_state, error) {
	var ans daemon_state
	// the offset of the file is shared with the process that wrote it
	err := json.NewDecoder(io.NewSectionReader(f, 0, math.MaxInt64)).Decode(&ans)
	// checked first, as it is the likely reason for an error, which does not prevent other fields from being read
	if ans.Format != 0 && (ans.Format < oldest_daemon_state_format || ans.Format > daemon_state_format) {
		return nil, fmt.Errorf("The state of the daemon has the format %d which is not supported by this version of kitty", ans.Format)
	}
	for _, x := range ans.Requires {
		if !slices.Contains(supported_state_requirements, x) {
			return nil, fmt.Errorf("The daemon uses a feature that is not supported by this version of kitty: %s", x)
		}
	}
	if err != nil {
		return nil, err
	}
	if ans.Format == 0 {
		return nil, errors.New("The state of the daemon has no format")
	}
	if ans.Address != address.String() {
		return nil, fmt.Errorf("The state is that of the daemon for the domain: %s", ans.Address)
	}
	return &ans, nil
}

// Everything except for what needs the inherited file descriptors
func (d *daemon) restore(state *daemon_state) error {
	d.upgrades = state.Upgrades
	for _, ss := range state.Groups {
		s := d.new_group(ss.Name)
		if len(ss.RemoteControlKey) > 0 {
			keys, err := rc_key_pair_from(ss.RemoteControlKey)
			if err != nil {
				return err
			}
			s.rc_keys = keys
		}
		uids := map[string]bool{}
		for i := range ss.Windows {
			w, err := d.restore_window(&ss.Windows[i])
			if err != nil {
				return fmt.Errorf("Failed to restore the window %s with error: %w", ss.Windows[i].Uid, err)
			}
			w.group = s
			s.windows = append(s.windows, w)
			uids[w.uid] = true
		}
		for _, l := range ss.Layouts {
			l.Uids = slices.DeleteFunc(l.Uids, func(uid string) bool { return !uids[uid] })
			if len(l.Uids) > 0 {
				s.layouts = append(s.layouts, l)
			}
		}
		if len(s.windows) > 0 {
			d.groups[s.name] = s
			d.had_windows = true
		}
	}
	for _, pid := range state.Orphans {
		d.children[pid] = &window{d: d, pid: pid, child_exited: make(chan struct{})}
	}
	return nil
}

func (d *daemon) restore_window(s *window_state) (*window, error) {
	w, err := d.new_window_with_screen(s.Uid, &s.Args, &s.Terminal, s.Size)
	if err != nil {
		return nil, err
	}
	w.pid, w.had_stdin, w.initial_termios, w.unwritten, w.broken, w.killed = s.Pid, s.HadStdin, s.Termios, s.Unwritten, s.Broken, s.Killed
	// nothing replies to what is restored
	output := w.screen.Output
	w.screen.Output = io.Discard
	// only here, where all of it is from the daemon being replaced, apart from
	// an unfinished escape code, which is not parsed until it ends
	w.parser.ImageCommandToken = restore_image_command_token
	w.parse(s.Screen)
	w.parser.ImageCommandToken = ""
	w.screen.Output = output
	if w.broken && !s.Broken {
		return nil, errors.New("The state of its screen could not be used")
	}
	if s.ExitStatus == nil {
		d.children[w.pid] = w
	} else {
		w.exit_status = *s.ExitStatus
		close(w.child_exited)
	}
	if s.MasterFd < 0 {
		w.ended = true
		close(w.done)
	}
	return w, nil
}

func file_from_fd(fd int, name string) (*os.File, error) {
	// this also checks that it is open
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
		return nil, fmt.Errorf("The inherited file descriptor for the %s is not usable: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}

func listener_from_fd(fd int, name string) (*net.UnixListener, error) {
	f, err := file_from_fd(fd, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	l, err := net.FileListener(f)
	if err != nil {
		return nil, err
	}
	ans, ok := l.(*net.UnixListener)
	if !ok {
		_ = l.Close()
		return nil, fmt.Errorf("The inherited file descriptor for the %s is not a UNIX socket", name)
	}
	ans.SetUnlinkOnClose(false)
	return ans, nil
}

// Close the file descriptors that only the daemon that wrote the state knows the
// use of, as otherwise all programs run from now on would inherit them
func (state *daemon_state) close_unknown_fds() {
	known := map[int]bool{state.SocketFd: true, state.LockFd: true}
	for _, s := range state.Groups {
		for _, w := range s.Windows {
			known[w.MasterFd], known[w.StdinFd] = true, true
			if w.RemoteControl != nil {
				known[w.RemoteControl.Fd] = true
			}
		}
	}
	for _, fd := range state.Fds {
		if fd > 2 && !known[fd] {
			_ = unix.Close(fd)
		}
	}
}

// Start using the inherited file descriptors
func (d *daemon) adopt(state *daemon_state) (err error) {
	state.close_unknown_fds()
	// nothing must inherit them, so do this for all of them before any program can be run
	files := map[int]*os.File{}
	for _, s := range state.Groups {
		for _, w := range s.Windows {
			for name, fd := range map[string]int{"pty-master": w.MasterFd, "stdin": w.StdinFd} {
				if fd > -1 {
					if files[fd], err = file_from_fd(fd, name); err != nil {
						return err
					}
				}
			}
		}
	}
	if d.listener, err = restore_listener(d.address, state); err != nil {
		return err
	}
	for _, s := range state.Groups {
		for _, ws := range s.Windows {
			w, err := d.find_window(ws.Uid)
			if err != nil {
				return err
			}
			w.master = files[ws.MasterFd] // nil if it has ended
			if r := ws.RemoteControl; r != nil {
				if err = w.adopt_rc_socket(r); err != nil {
					// not worth ending all the programs for
					d.log("Remote control over a socket is no longer available: %s", err)
				}
			}
			if ws.StdinFd > -1 {
				w.stdin = &stdin_writer{pipe: files[ws.StdinFd], data: ws.Stdin}
			}
			w.resume_io()
		}
	}
	d.check_idle()
	return nil
}

func restore_listener(address Address, state *daemon_state) (l *listener, err error) {
	l = &listener{address: address, stop_checking: make(chan struct{})}
	if l.path, err = address.socket_path(); err != nil {
		return nil, err
	}
	if l.socket, err = listener_from_fd(state.SocketFd, "socket"); err != nil {
		return nil, err
	}
	if state.LockFd > -1 {
		if l.lock, err = file_from_fd(state.LockFd, "lock"); err == nil {
			l.lock_file_info, err = l.lock.Stat()
		}
		if err != nil {
			return nil, err
		}
	}
	if state.SocketExists {
		// if this fails something has just removed it, it is then created again
		if st, err := os.Lstat(l.path); err == nil {
			l.socket_info = st
		}
	}
	if state.IsRegistered {
		l.register()
	}
	if !address.is_abstract() {
		go l.keep_socket()
	}
	return l, nil
}

// Run the new daemon, or only check that it could be
func run_restored(address Address, fd int, only_check bool) error {
	f, err := file_from_fd(fd, "state")
	if err != nil {
		return err
	}
	logger := log.New(os.Stderr, "", log.LstdFlags)
	d := new_daemon(address, logger)
	state, err := read_daemon_state(address, f)
	_ = f.Close()
	if err == nil {
		d.mu.Lock()
		if err = d.restore(state); err == nil && !only_check {
			err = d.adopt(state)
		}
		d.mu.Unlock()
	}
	if only_check {
		return err
	}
	if err != nil {
		d.log("Failed to replace the previous daemon with error: %s", err)
		return err
	}
	state = nil // free memory
	return d.run(func(*daemon) {
		d.log("Replaced the previous daemon, the version of kitty is now: %s", kitty.VersionString)
	})
}

// }}}

// Clients {{{

func upgrade_args(only_if_convenient bool) (ans UpgradeArgs, err error) {
	exe, err := os.Executable()
	return UpgradeArgs{Exe: exe, KittyVersion: own_version, OnlyIfConvenient: only_if_convenient}, err
}

// Connect to the daemon, first replacing it if it is older and not being used
func connect_and_upgrade(address Address) (*Client, error) {
	c, err := Connect(address)
	if err != nil {
		if pe, ok := errors.AsType[*ProtocolError](err); !ok || pe.Code != err_bad_version {
			return c, err
		}
	} else if slices.Compare(c.Daemon.KittyVersion[:], own_version[:]) >= 0 {
		return c, nil
	}
	// the old daemon continues to work if this fails, and has logged why
	_ = upgrade_daemon(address, c, true)
	return Connect(address)
}

// Returns once the new daemon is running. c is closed, it is nil when the
// daemon uses another version of the protocol.
func upgrade_daemon(address Address, c *Client, only_if_convenient bool) error {
	before := -1
	if c == nil {
		conn, err := dial(address)
		if err != nil {
			return err
		}
		c = &Client{conn: conn}
	} else {
		before = c.Daemon.Upgrades
	}
	defer func() { _ = c.Close() }()
	args, err := upgrade_args(only_if_convenient)
	if err != nil {
		return err
	}
	err = c.Request("upgrade", args, nil)
	if err == nil {
		return errors.New("The daemon did not do anything") // there is a response only for errors
	}
	if _, ok := errors.AsType[*ProtocolError](err); ok {
		return err
	}
	for deadline := time.Now().Add(upgrade_connect_timeout); ; time.Sleep(10 * time.Millisecond) {
		c, err := Connect(address)
		if err == nil {
			after := c.Daemon.Upgrades
			_ = c.Close()
			if after > before {
				return nil
			}
			return errors.New("The daemon was not replaced")
		}
		if !is_not_running(err) || time.Now().After(deadline) {
			return fmt.Errorf("The new daemon is not running: %w", err)
		}
	}
}

func run_upgrade(args []string) (rc int, err error) {
	var addresses []Address
	if len(args) == 0 {
		if addresses, err = registered_domains(); err != nil {
			return 1, err
		}
	}
	for _, x := range args {
		a, err := resolve_address(x)
		if err != nil {
			return 1, err
		}
		if a.is_remote() {
			return 1, fmt.Errorf("The domain %s is on another computer or in a container, run this command there with the address: local:%s", a, a.Name)
		}
		addresses = append(addresses, a)
	}
	slices.SortFunc(addresses, func(a, b Address) int { return strings.Compare(a.String(), b.String()) })
	var errs []error
	for _, a := range slices.Compact(addresses) {
		c, err := Connect(a)
		if pe, ok := errors.AsType[*ProtocolError](err); ok && pe.Code == err_bad_version {
			err = nil
		}
		if err == nil {
			err = upgrade_daemon(a, c, false)
		}
		if err == nil {
			fmt.Printf("%s now uses kitty %s\n", a, kitty.VersionString)
		} else if len(args) > 0 || !is_not_running(err) {
			errs = append(errs, fmt.Errorf("Failed to upgrade the domain %s with error: %w", a, err))
		}
	}
	return utils.IfElse(len(errs) == 0, 0, 1), errors.Join(errs...)
}

// }}}
