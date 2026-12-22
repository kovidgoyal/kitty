// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/go-parallel"
	"github.com/kovidgoyal/go-shm/v3"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

const (
	// The program is made to wait when this many bytes of its output have not
	// been read by the client, in addition to those in the buffer of the socket
	max_pending_output = 256 * 1024
	// How long to wait for the exit status of a program that closed its terminal
	exit_status_timeout = time.Second
	// How long output is read for after the program exits, with close_on_child_death
	drain_output_for = 50 * time.Millisecond
	unknown_status   = -1
)

// The socket of the client that a window is attached to
type attachment struct {
	client *client
	out    *output
	// nil if the client can read the files of programs
	inliner *image_inliner
}

// A program running in a pty with a Screen that parses all its output, so that
// a client that attaches later can be given the state of the screen.
type window struct {
	uid     string
	d       *daemon
	session *session // guarded by the mutex of the daemon
	args    NewWindowArgs
	cmd     *exec.Cmd
	master  *os.File
	// Closed when exit_status is set
	child_exited chan struct{}
	exit_status  int
	// Replies to queries, for the program
	replies chan []byte
	// The program was given input that has since been freed, so it cannot be run again
	had_stdin bool
	// Closed when the window has ended
	done chan struct{}
	// The settings of the terminal before the program was run
	initial_termios unix.Termios
	// Held while writing to the program
	input_mutex sync.Mutex

	// Guards the fields below. When also locking the mutex of the daemon, that has to be locked first.
	mu     sync.Mutex
	screen *vt.Screen
	host   *screen_host
	parser *vt.Parser
	size   WindowSize
	// Set when parsing panicked, the state of the screen is then unknown so it is not used again
	broken bool
	// nil when no client is attached
	attached *attachment
	// Set when a client asked for the window to be closed
	killed bool
	// The last information about processes that was sent to the attached client
	sent_process_info      *process_info_event
	process_info_scheduled bool
	process_info_settled   bool
	last_process_info_at   time.Time
	// Set when the program has ended, the window is then kept to show its final state
	ended bool
}

// The replies of the screen to queries go to the program only while no client
// is attached, otherwise the client answers them
type reply_writer struct{ w *window }

func (r reply_writer) Write(p []byte) (int, error) {
	if r.w.attached == nil {
		select {
		case r.w.replies <- bytes.Clone(p):
		default:
			// The program does not read its input. Dropping the replies is
			// better than blocking, which would prevent clients from attaching.
		}
	}
	return len(p), nil
}

// These refer to the kitty that ran the program, which it can outlive
var kitty_env_vars = []string{"KITTY_PID", "KITTY_WINDOW_ID", listen_on_env_var}

const listen_on_env_var = "KITTY_LISTEN_ON"

// Also clears the scrollback
const reset_screen = "\x1bc\x1b[3J"

func (d *daemon) new_window(uid string, args *NewWindowArgs, conn *net.UnixConn, c *client) (w *window, err error) {
	if len(args.Argv) == 0 {
		return nil, protocol_error(err_bad_request, "No program to run was specified")
	}
	if args.Size.Columns == 0 || args.Size.Lines == 0 {
		return nil, protocol_error(err_bad_request, "The size of the window was not specified")
	}
	w = &window{
		uid: uid, d: d, args: *args, had_stdin: args.Stdin != nil, child_exited: make(chan struct{}), done: make(chan struct{}),
		replies: make(chan []byte, 256), exit_status: unknown_status, size: args.Size,
	}
	if w.screen, err = vt.NewScreen(uint(args.Size.Columns), uint(args.Size.Lines), args.Scrollback); err != nil {
		return nil, err
	}
	w.host = &screen_host{Screen: w.screen, da1: "?62;c"}
	w.host.set_terminal(&args.Terminal)
	w.set_cell_size()
	w.screen.Output = reply_writer{w}
	// The client also reads the files and shared memory objects used to
	// transmit images and removes them, after the screen has read them, see parse_first()
	p := &w.screen.ImageFilePolicy
	p.LogError = func(msg string) { d.log("Window %s: %s", w.uid, msg) }
	p.DeleteTempFile = func(path string) {
		if w.removes_image_files() && vt.IsPathInTempDir(path) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				p.LogError(err.Error())
			}
		}
	}
	p.UnlinkSharedMemory = func(name string) {
		if w.removes_image_files() {
			if err := shm.ShmUnlink(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				p.LogError(err.Error())
			}
		}
	}
	w.parser = vt.NewParser(w.host)
	w.parser.KeepUnfinished = true
	if err = w.start_program(); err != nil {
		w.screen.Close()
		return nil, err
	}
	w.attached = w.new_attachment(c, conn)
	return w, nil
}

func (w *window) new_attachment(c *client, conn *net.UnixConn) *attachment {
	ans := &attachment{client: c, out: new_output(conn)}
	if c.inline_images {
		ans.inliner = w.new_inliner()
	}
	return ans
}

func (w *window) new_inliner() *image_inliner {
	return &image_inliner{read: w.screen.ImageFilePolicy.ReadImageData}
}

// Whether there is no client that does it after reading the files
func (w *window) removes_image_files() bool { return w.attached == nil || w.attached.inliner != nil }

func (w *window) start_program() (err error) {
	args := &w.args
	use_relay := false
	env := slices.DeleteFunc(slices.Clone(args.Env), func(x string) bool {
		k, v, _ := strings.Cut(x, "=")
		use_relay = use_relay || (k == listen_on_env_var && v != "")
		return slices.Contains(kitty_env_vars, k)
	})
	env = append(env, "KITTY_DOMAIN="+w.d.address.String(), "KITTY_DOMAIN_WINDOW="+w.uid, fmt.Sprintf("KITTY_DOMAIN_PID=%d", os.Getpid()))
	if use_relay {
		if address := w.d.relay_address(args.Session); address != "" {
			env = append(env, listen_on_env_var+"="+address)
		}
	}
	exe, err := look_path(args.Argv[0], env, args.Cwd)
	if err != nil {
		return err
	}
	master_fd, slave, err := tty.OpenPty()
	if err != nil {
		return err
	}
	defer func() { _ = slave.Close() }()
	if err = unix.SetNonblock(master_fd, true); err == nil {
		err = set_pty_size(master_fd, args.Size)
	}
	// Being non-blocking it uses the poller, so that closing it interrupts reads and writes
	w.master = os.NewFile(uintptr(master_fd), "pty-master")
	if err == nil {
		err = w.save_termios()
	}
	if err == nil {
		w.cmd = exec.Command(exe, args.Argv[1:]...)
		w.cmd.Args[0] = args.Argv[0]
		w.cmd.Env, w.cmd.Dir = env, args.Cwd
		w.cmd.Stdin, w.cmd.Stdout, w.cmd.Stderr = slave, slave, slave
		// the terminal is the STDOUT of the program, as its STDIN can be something else
		w.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
		if args.Stdin == nil {
			err = w.cmd.Start()
		} else {
			err = w.start_with_stdin(args.Stdin)
			args.Stdin = nil // free memory
		}
	}
	if err != nil {
		_ = w.master.Close()
	}
	return err
}

// Not using exec.Cmd to write the data, as waiting for the program to exit would
// then also wait for the data to be read, by any process that has the pipe
func (w *window) start_with_stdin(data []byte) error {
	r, wr, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	w.cmd.Stdin = r
	if err = w.cmd.Start(); err != nil {
		_ = wr.Close()
		return err
	}
	go func() {
		// fails when the program does not read all of it
		_, _ = wr.Write(data)
		_ = wr.Close()
	}()
	return nil
}

func set_pty_size(fd int, s WindowSize) error {
	return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: s.Lines, Col: s.Columns, Xpixel: s.Width, Ypixel: s.Height})
}

// The executable for name, using the PATH and working directory of the program
// rather than those of the daemon
func look_path(name string, env []string, cwd string) (string, error) {
	absolute := func(x string) string {
		if filepath.IsAbs(x) {
			return x
		}
		return filepath.Join(cwd, x)
	}
	if strings.Contains(name, "/") {
		return absolute(name), nil
	}
	path := "/usr/local/bin:/usr/bin:/bin"
	for _, x := range env {
		if p, found := strings.CutPrefix(x, "PATH="); found {
			path = p
		}
	}
	for _, dir := range filepath.SplitList(path) {
		p := absolute(filepath.Join(dir, name))
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && unix.Access(p, unix.X_OK) == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("The program %#v was not found in the PATH", name)
}

// Start reading the output of the program and the input from the client
func (w *window) start() {
	go func() {
		defer close(w.child_exited)
		_ = w.cmd.Wait()
		if ws, ok := w.cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			w.exit_status = 128 + int(ws.Signal())
		} else {
			w.exit_status = w.cmd.ProcessState.ExitCode()
		}
		if w.args.CloseOnChildDeath {
			_ = w.master.SetReadDeadline(time.Now().Add(drain_output_for))
		}
	}()
	go w.write_replies()
	// nothing else uses the window yet
	go w.read_input(w.attached)
	go w.read_output()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.processes_changed() // in case it outputs nothing
}

func (w *window) read_output() {
	buf := make([]byte, 64*1024)
	for {
		n, err := w.master.Read(buf)
		if n > 0 {
			if a := w.handle_output(buf[:n]); a != nil {
				a.out.wait(max_pending_output)
			}
		}
		// EIO when all the processes using the pty have closed it
		if err != nil && !errors.Is(err, unix.EINTR) && !errors.Is(err, unix.EAGAIN) {
			break
		}
	}
	// As when a terminal closes the pty
	w.hangup()
	_ = w.master.Close()
	close(w.done)
	select {
	case <-w.child_exited:
	case <-time.After(exit_status_timeout):
	}
	w.d.window_ended(w)
}

func (w *window) current_exit_status() int {
	select {
	case <-w.child_exited:
		return w.exit_status
	default:
		return unknown_status
	}
}

func (w *window) hangup() {
	select {
	case <-w.child_exited:
		// the pid can have been re-used
	default:
		_ = unix.Kill(-w.cmd.Process.Pid, unix.SIGHUP)
	}
}

// Whether the screen must parse the output before the client gets it. The
// client removes the files and shared memory of images after reading them.
func (w *window) parse_first(data []byte) bool {
	return !w.parser.InGroundState() || bytes.Contains(data, []byte("\x1b_"))
}

// Returns the attachment the output was sent to, if any
func (w *window) handle_output(data []byte) (a *attachment) {
	w.mu.Lock()
	defer w.mu.Unlock()
	a = w.attached
	if a != nil && a.inliner != nil {
		// before parsing, which removes the files
		a.out.write(a.inliner.process(data))
		w.processes_changed()
		w.parse(data)
		return
	}
	parse_first := !w.broken && w.parse_first(data)
	if parse_first {
		w.parse(data)
	}
	if a != nil {
		a.out.write(data)
		w.processes_changed()
	}
	if !parse_first {
		w.parse(data)
	}
	return
}

func (w *window) parse(data []byte) {
	if !w.broken {
		w.use_screen(func() { w.parser.Parse(data) })
	}
}

// Run f, which uses the screen. The output of one program must not be able to
// end all the others by causing a panic.
func (w *window) use_screen(f func()) {
	defer func() {
		if r := recover(); r != nil {
			w.broken = true
			w.d.log("Panic while using the screen of the window %s: %s", w.uid, parallel.Format_stacktrace_on_panic(r, 1))
		}
	}()
	f()
}

func (w *window) write_input(data []byte) {
	w.input_mutex.Lock()
	defer w.input_mutex.Unlock()
	_, _ = w.master.Write(data)
}

func (w *window) write_replies() {
	for {
		select {
		case data := <-w.replies:
			w.write_input(data)
		case <-w.done:
			return
		}
	}
}

// Send what the client writes to the program until the client is detached
func (w *window) read_input(a *attachment) {
	buf := make([]byte, 64*1024)
	for {
		n, err := a.out.conn.Read(buf)
		if n > 0 {
			w.write_input(buf[:n])
		}
		if err != nil || n == 0 {
			break
		}
	}
	w.d.input_ended(w, a)
}

// Change the cell size of the screen to that of the client, which rescales the
// placements of images as a change of font size does
func (w *window) set_cell_size() {
	s := w.size
	if s.Columns == 0 || s.Lines == 0 || s.Width == 0 || s.Height == 0 {
		return
	}
	width, height := uint(s.Width/s.Columns), uint(s.Height/s.Lines)
	if width > 0 && height > 0 && (width != w.screen.CellWidth || height != w.screen.CellHeight) {
		w.screen.SetCellSize(width, height)
	}
}

// Must be called with the mutex held
func (w *window) resize(size WindowSize) {
	if size.Columns == 0 || size.Lines == 0 || size == w.size {
		return
	}
	grid_changed := size.Columns != w.size.Columns || size.Lines != w.size.Lines
	w.size = size
	if !w.broken {
		w.use_screen(w.set_cell_size)
		// As in kitty, where the screen is not resized when only the cell size
		// changes, since that resets the margins among other things
		if grid_changed && !w.broken {
			w.use_screen(func() {
				if err := w.screen.Resize(uint(size.Lines), uint(size.Columns)); err != nil {
					w.d.log("Failed to resize the screen of the window %s: %s", w.uid, err)
				}
			})
		}
	}
	_ = w.with_pty(func(fd int) error { return set_pty_size(fd, size) })
}

// What a client that attaches has to parse to have the same state as the
// screen. Must be called with the mutex held.
func (w *window) state(a *attachment, reset bool) []byte {
	var b bytes.Buffer
	if reset {
		b.WriteString(reset_screen)
	}
	screen_state := ""
	if !w.broken {
		w.use_screen(func() { screen_state = w.screen.WriteState() })
	}
	if w.broken {
		b.WriteString("[The contents of this window could not be restored because of an error, see the log of the daemon]\r\n")
		return b.Bytes()
	}
	b.WriteString(screen_state)
	w.host.write_titles(&b)
	// the start of a character or escape code whose end is yet to come
	b.Write(a.inliner.process(w.parser.Unfinished()))
	return b.Bytes()
}

// Must be called with the mutex held and a client attached
func (w *window) send_state_again() {
	if !w.broken && !w.parser.InGroundState() {
		// end the escape code whose start was already sent, state() has all of it
		w.attached.out.write([]byte("\x1b\\"))
	}
	if w.attached.inliner != nil {
		w.attached.inliner = w.new_inliner() // state() has what is pending in the old one
	}
	w.attached.out.write(w.state(w.attached, true))
}

// Must be called with the mutex held. Returns the size of the state that was sent.
func (w *window) attach(a *attachment, args *AttachArgs) int {
	w.host.set_terminal(&args.Terminal)
	w.resize(args.Size)
	state := w.state(a, args.Reset)
	a.out.write(state)
	if w.ended {
		a.out.finish()
		return len(state)
	}
	w.attached = a
	w.sent_process_info = nil
	w.processes_changed()
	go w.read_input(a)
	return len(state)
}

// Must be called with the mutex held
func (w *window) detach() {
	if a := w.attached; a != nil {
		w.attached = nil
		a.out.close()
	}
}

// Close the window, ending its program. The reader of the output then notices.
func (w *window) kill() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.killed = true
	if w.attached != nil {
		// the reader can be waiting for the client
		w.attached.out.close()
	}
	w.hangup()
	_ = w.master.SetReadDeadline(time.Now())
}

func (w *window) info() (ans WindowInfo) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ans = WindowInfo{
		Uid: w.uid, Argv: w.args.Argv, UnmodifiedArgv: w.args.UnmodifiedArgv, Cwd: w.args.Cwd, Pid: w.cmd.Process.Pid, Title: w.host.title, Attached: w.attached != nil, Size: w.size,
	}
	if w.ended {
		s := w.current_exit_status()
		ans.ExitStatus = &s
	}
	return
}

// The number of bytes of output waiting for the client
func (w *window) pending() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.attached == nil {
		return 0
	}
	return w.attached.out.num_pending()
}
