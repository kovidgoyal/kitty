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
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/go-parallel"
	"github.com/kovidgoyal/go-shm/v3"
	"github.com/kovidgoyal/kitty/tools/simdstring"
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
	// The client knows that it is attached, guarded by the mutex of the daemon
	is_announced bool
	out          *output
	inliner      *image_inliner
	// Set if the client cannot read the files of programs
	needs_image_data bool
	// See TerminalInfo.Protocols. Those of this client, which for a viewer can
	// differ from those of the client that controls the window.
	protocols []string
	// Set for clients that attached with AttachArgs.ReadOnly
	is_viewer bool
	// The size of the last state sent to a viewer
	state_size int
	// Set when a viewer does not read the output fast enough. It is sent nothing
	// until it has read everything, and then the current state.
	is_behind bool
	// Whether the last thing sent before that was the start of an escape code
	in_escape_code bool
	// The data of images that is yet to be sent, nil if there is none
	deferred *vt.DeferredImageData
	// While there is, the output that is not sent yet, the start of an escape
	// code or character, and how much was sent since the last piece of data
	held                    []byte
	output_since_image_data int
}

// A program running in a pty with a Screen that parses all its output, so that
// a client that attaches later can be given the state of the screen.
type window struct {
	uid   string
	d     *daemon
	group *group // guarded by the mutex of the daemon
	// The client that was told that the program ended, until it acknowledges
	// that. Guarded by the mutex of the daemon.
	awaiting_acknowledgement *client
	args                     NewWindowArgs
	pid                      int
	master                   *os.File
	// Guarded by the mutex of the daemon, nil if there is none
	rc_socket *rc_socket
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
	// What is left of the data the program reads instead of its terminal, if any
	stdin *stdin_writer
	// Set while the daemon is being replaced, see pause_io()
	is_paused atomic.Bool
	// The goroutines that end when paused
	io sync.WaitGroup
	// Sending on it ends the goroutine that writes replies
	stop_replies chan struct{}
	// Held while writing to the program
	input_mutex sync.Mutex
	// Reads of images that did not finish
	stuck stuck_calls
	// Used only by the goroutine that reads the output
	image_files_in_output image_file_finder
	// The input the program has not accepted yet, guarded by input_mutex
	unwritten []byte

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
	// The clients that only see the output. The program never waits for them.
	viewers []*attachment
	// The files of the images in the output being processed
	image_files []*image_file
	// Set when a client asked for the window to be closed
	killed bool
	// The client that was attached at that time, if it is not the one that asked
	tell_when_killed *client
	// When to stop reading output after the program exited, see CloseOnChildDeath
	drain_until time.Time
	// The last information about processes that was sent to the attached client
	sent_process_info      *process_info_event
	process_info_scheduled bool
	process_info_settled   bool
	last_process_info_at   time.Time
	// Set when the program has ended, the window is then kept to show its final state
	ended bool
	// Set when the window is removed from the daemon
	removed bool
	// Failures to load images that were logged
	num_image_errors int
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
var kitty_env_vars = []string{"KITTY_PID", "KITTY_WINDOW_ID", listen_on_env_var, public_key_env_var}

const max_logged_image_errors = 20

const listen_on_env_var = "KITTY_LISTEN_ON"

// Also clears the scrollback
const reset_screen = "\x1bc\x1b[3J"

// Tells kitty that all of the state of the screen has arrived, including the
// data of its images, which can have output of the program in between
const state_end = "\x1bP@kitty-domain|state-end\x1b\\"

func (d *daemon) new_window(uid string, s *group, args *NewWindowArgs, conn *net.UnixConn, c *client) (w *window, err error) {
	if len(args.Argv) == 0 {
		return nil, protocol_error(err_bad_request, "No program to run was specified")
	}
	if args.Size.Columns == 0 || args.Size.Lines == 0 {
		return nil, protocol_error(err_bad_request, "The size of the window was not specified")
	}
	if w, err = d.new_window_with_screen(uid, args, &args.Terminal, args.Size); err != nil {
		return nil, err
	}
	w.group, w.had_stdin = s, args.Stdin != nil
	if err = w.start_program(); err != nil {
		w.screen.Close()
		return nil, err
	}
	w.attached = w.new_attachment(c, conn, &args.Terminal, args.ImageCommandToken)
	return w, nil
}

// A window with a new screen and no program
func (d *daemon) new_window_with_screen(uid string, args *NewWindowArgs, terminal *TerminalInfo, size WindowSize) (w *window, err error) {
	w = &window{
		uid: uid, d: d, args: *args, child_exited: make(chan struct{}), done: make(chan struct{}),
		replies: make(chan []byte, 256), stop_replies: make(chan struct{}), exit_status: unknown_status, size: size,
	}
	if w.screen, err = vt.NewScreen(uint(size.Columns), uint(size.Lines), args.Scrollback); err != nil {
		return nil, err
	}
	w.screen.SetScrollbackPagerHistorySize(args.PagerHistorySize)
	w.stuck.parent = &d.stuck
	w.host = &screen_host{Screen: w.screen, terminal: TerminalInfo{DA1: "?62;c"}}
	w.host.set_terminal(terminal)
	w.set_cell_size()
	w.screen.Output = reply_writer{w}
	// The client also reads the files and shared memory objects used to
	// transmit images and removes them, after the screen has read them, see handle_output()
	p := &w.screen.ImageFilePolicy
	p.LogError = func(msg string) {
		// programs must not be able to fill up the disk
		if w.num_image_errors++; w.num_image_errors < max_logged_image_errors {
			d.log("Window %s: %s", w.uid, msg)
		} else if w.num_image_errors == max_logged_image_errors {
			d.log("Window %s: %s. Further such errors are not logged.", w.uid, msg)
		}
	}
	p.ReadData = w.image_data_for_screen
	p.DeleteTempFile = func(path string) {
		if w.removes_image_files() {
			if err := vt.DeleteTempImageFile(path); err != nil {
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
	return w, nil
}

func (w *window) new_attachment(c *client, conn *net.UnixConn, t *TerminalInfo, token string) *attachment {
	return &attachment{client: c, out: new_output(conn), inliner: w.new_inliner(c.inline_images, token), needs_image_data: c.inline_images, protocols: t.Protocols}
}

// Viewers always get the data of images, as the files are removed by the
// client that controls the window, or when there is none, by the daemon.
func (w *window) new_viewer(c *client, conn *net.UnixConn, t *TerminalInfo, token string) *attachment {
	return &attachment{client: c, out: new_output(conn), inliner: w.new_inliner(true, token), needs_image_data: true, is_viewer: true, protocols: t.Protocols}
}

func (w *window) new_inliner(needs_image_data bool, token string) *image_inliner {
	if needs_image_data {
		return &image_inliner{token: token, read: w.image_data_for_client}
	}
	// The client must not try to read a file that is on a drive that does not
	// respond, as all its windows would have to wait for that
	return &image_inliner{token: token, keep: func(transmission_type byte, name string) bool {
		return !slices.ContainsFunc(w.image_files, func(f *image_file) bool {
			return f.is_stuck && f.transmission_type == transmission_type && f.name == name
		})
	}}
}

// Whether there is no client that does it after reading the files
func (w *window) removes_image_files() bool { return w.attached == nil || w.attached.needs_image_data }

func (w *window) start_program() (err error) {
	args := &w.args
	env := slices.DeleteFunc(slices.Clone(args.Env), func(x string) bool {
		k, _, _ := strings.Cut(x, "=")
		return slices.Contains(kitty_env_vars, k)
	})
	env = append(env, "KITTY_DOMAIN="+w.d.address.String(), "KITTY_DOMAIN_WINDOW="+w.uid, fmt.Sprintf("KITTY_DOMAIN_PID=%d", os.Getpid()))
	if keys := w.group.rc_keys; keys != nil {
		env = append(env, public_key_env_var+"="+keys.public)
	}
	if address := w.create_rc_socket(); address != "" {
		env = append(env, listen_on_env_var+"="+address)
		defer func() {
			if err != nil {
				w.close_rc_socket()
			}
		}()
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
		cmd := exec.Command(exe, args.Argv[1:]...)
		cmd.Args[0] = args.Argv[0]
		cmd.Env, cmd.Dir = env, args.Cwd
		cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
		// the terminal is the STDOUT of the program, as its STDIN can be something else
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
		if args.Stdin == nil {
			err = cmd.Start()
		} else {
			err = w.start_with_stdin(cmd, args.Stdin)
			args.Stdin = nil // free memory
		}
		if err == nil {
			w.pid = cmd.Process.Pid
			w.d.children[w.pid] = w
			_ = cmd.Process.Release() // see reap_children()
		}
	}
	if err != nil {
		_ = w.master.Close()
	}
	return err
}

// Not using exec.Cmd to write the data, as it has to be possible to stop doing that and continue later
func (w *window) start_with_stdin(cmd *exec.Cmd, data []byte) error {
	r, wr, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	cmd.Stdin = r
	if err = cmd.Start(); err != nil {
		_ = wr.Close()
		return err
	}
	w.stdin = &stdin_writer{pipe: wr, data: data}
	return nil
}

// Writes the input a program was given to a pipe
type stdin_writer struct {
	pipe *os.File // nil when done
	data []byte
}

func (s *stdin_writer) run(is_paused *atomic.Bool) {
	if s.pipe == nil {
		return
	}
	n, err := s.pipe.Write(s.data)
	if errors.Is(err, os.ErrDeadlineExceeded) && is_paused.Load() {
		s.data = s.data[n:]
		return
	}
	// other errors are when the program does not read all of it
	_ = s.pipe.Close()
	s.pipe, s.data = nil, nil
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
	// nothing else uses the window yet
	go w.read_input(w.attached)
	if w.stdin != nil {
		w.io.Go(func() { w.stdin.run(&w.is_paused) })
	}
	w.start_io()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.processes_changed() // in case it outputs nothing
}

func (w *window) start_io() {
	w.io.Go(w.write_replies)
	w.io.Add(1)
	go w.read_output()
}

// Stop using the pty, without losing any input or output. Returns once nothing
// uses it. No client must be attached. If the program is just ending, the
// mutex of the daemon, which must be held, prevents that from being noticed until after resume_io().
func (w *window) pause_io() {
	w.is_paused.Store(true)
	now := time.Now()
	_ = w.master.SetDeadline(now) // fails if the window has ended
	if w.stdin != nil && w.stdin.pipe != nil {
		_ = w.stdin.pipe.SetWriteDeadline(now)
	}
	select {
	case w.stop_replies <- struct{}{}:
	case <-w.done:
	}
	w.io.Wait()
	w.input_mutex.Lock()
	defer w.input_mutex.Unlock()
	for {
		select {
		case data := <-w.replies:
			w.unwritten = append(w.unwritten, data...)
		default:
			return
		}
	}
}

func (w *window) is_done() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// Also used to start using the pty after replacing the daemon
func (w *window) resume_io() {
	w.is_paused.Store(false)
	if w.stdin != nil && w.stdin.pipe != nil {
		_ = w.stdin.pipe.SetWriteDeadline(time.Time{})
		w.io.Go(func() { w.stdin.run(&w.is_paused) })
	}
	if w.is_done() {
		return
	}
	_ = w.master.SetWriteDeadline(time.Time{})
	w.set_read_deadline()
	w.input_mutex.Lock() // so that it is written before any new input
	go func() {
		defer w.input_mutex.Unlock()
		w.write_unwritten()
	}()
	w.start_io()
}

// How long to read output for
func (w *window) set_read_deadline() {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := time.Time{}
	if w.killed {
		t = time.Now()
	} else if w.args.CloseOnChildDeath && w.has_exited() {
		t = time.Now().Add(drain_output_for)
		w.drain_until = t
	}
	_ = w.master.SetReadDeadline(t)
}

func (w *window) has_exited() bool {
	select {
	case <-w.child_exited:
		return true
	default:
		return false
	}
}

// Get the exit status of the program if it has exited. The mutex of the daemon must be held.
func (w *window) reap() bool {
	var ws unix.WaitStatus
	pid, err := unix.Wait4(w.pid, &ws, unix.WNOHANG, nil)
	if errors.Is(err, unix.EINTR) {
		return w.reap()
	}
	if err == nil && pid != w.pid {
		return false
	}
	switch {
	case err != nil: // not our child
	case ws.Signaled():
		w.exit_status = 128 + int(ws.Signal())
	default:
		w.exit_status = ws.ExitStatus()
	}
	close(w.child_exited)
	return true
}

func (w *window) read_output() {
	buf := make([]byte, 64*1024)
	for {
		n, err := w.master.Read(buf)
		if n > 0 {
			w.process_output(buf[:n])
		}
		if w.is_paused.Load() && errors.Is(err, os.ErrDeadlineExceeded) {
			w.io.Done()
			return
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
	w.io.Done()
	w.wait_for_exit_status()
	w.d.window_ended(w)
}

// Wait for the exit status of a program that closed its terminal. SIGCHLD is
// not relied upon, as on macOS CI the status was not collected in time with it.
func (w *window) wait_for_exit_status() {
	timeout := time.After(exit_status_timeout)
	for delay := time.Millisecond; ; delay = min(2*delay, 50*time.Millisecond) {
		select {
		case <-w.child_exited:
			return
		case <-timeout:
			return
		case <-time.After(delay):
			w.d.reap_children()
		}
	}
}

func (w *window) process_output(data []byte) {
	for len(data) > 0 {
		size := size_with_single_image(data)
		start := time.Now()
		image_files := w.read_image_files(data[:size])
		if a := w.handle_output(data[:size], image_files); a != nil {
			a.out.wait(max_pending_output)
		}
		w.extend_read_deadline(time.Since(start))
		data = data[size:]
	}
}

// The time spent waiting for a client or a file does not count as time for reading the last output
func (w *window) extend_read_deadline(waited time.Duration) {
	if waited < time.Millisecond || !w.args.CloseOnChildDeath || !w.has_exited() {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.killed && !w.is_paused.Load() {
		w.drain_until = w.drain_until.Add(waited)
		_ = w.master.SetReadDeadline(w.drain_until)
	}
}

func (w *window) current_exit_status() int {
	if w.has_exited() {
		return w.exit_status
	}
	return unknown_status
}

func (w *window) hangup() {
	// otherwise the pid can have been re-used
	if !w.has_exited() {
		_ = unix.Kill(-w.pid, unix.SIGHUP)
	}
}

// Whether no graphics command can start or continue in data, so that the
// clients can get it, unchanged, before the screen parses it
func (w *window) has_no_graphics_commands(data []byte) bool {
	// IndexByte is much faster, for output without escape codes
	return w.parser.InGroundState() && (bytes.IndexByte(data, 0x1b) < 0 ||
		data[len(data)-1] != 0x1b && simdstring.IndexBytePair(data, 0x1b, '_') < 0)
}

// Returns the attachment the output was sent to, if any
func (w *window) handle_output(data []byte, image_files []*image_file) (a *attachment) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.image_files = image_files
	defer func() { w.image_files = nil }()
	for _, f := range image_files {
		w.log_image_errors(f)
	}
	a = w.attached
	recipients := make([]*attachment, 0, 1+len(w.viewers))
	for _, v := range w.viewers {
		if !v.is_behind {
			recipients = append(recipients, v)
		}
	}
	if a != nil {
		recipients = append(recipients, a)
	}
	if len(w.viewers) > 0 {
		defer w.check_if_viewers_are_behind()
	}
	var unsent []unsent_output
	// The client removes the files and shared memory of images after reading
	// them, so it must get a command after the screen has read them
	unchanged := w.broken || w.has_no_graphics_commands(data) &&
		!slices.ContainsFunc(recipients, func(x *attachment) bool { return len(x.inliner.pending) > 0 })
	if unchanged {
		for _, x := range recipients {
			unsent = w.send_output(x, x.inliner.rewrite(data).finish(nil), unsent)
		}
		w.parse(data)
	} else {
		rewrites := make([]*output_rewrite, len(recipients))
		for i, x := range recipients {
			rewrites[i] = x.inliner.rewrite(data)
		}
		// data of files for a client is read before the screen takes it
		w.parser.Observer = func(event vt.ParserEvent, start, end int, command []byte) {
			for _, r := range rewrites {
				r.observe(event, start, end, command)
			}
		}
		w.parse(data)
		w.parser.Observer = nil
		var p *vt.Parser
		if !w.broken {
			p = w.parser
		}
		for i, x := range recipients {
			unsent = w.send_output(x, rewrites[i].finish(p), unsent)
		}
	}
	if a != nil || len(w.viewers) > 0 {
		w.processes_changed()
	}
	var accessed []vt.ImageAccess
	if !w.broken {
		accessed = w.screen.TakeImageAccesses()
	}
	for _, x := range unsent {
		w.send_between_image_data(x.a, x.data, accessed)
	}
	return
}

// Must be called with the mutex held, after parsing what was sent to the viewers
func (w *window) check_if_viewers_are_behind() {
	for _, v := range w.viewers {
		if !v.is_behind && v.out.num_pending() > v.state_size+max_pending_output {
			v.is_behind = true
			// nothing partial is sent while there is data of images to send
			v.in_escape_code = v.deferred == nil && !w.broken && !w.parser.InGroundState() && len(v.inliner.pending) == 0
			v.deferred, v.held = nil, nil
			go w.catch_up(v)
		}
	}
}

// Skip the output a viewer did not get by sending it the current state
func (w *window) catch_up(v *attachment) {
	v.out.wait_until_written()
	w.mu.Lock()
	defer w.mu.Unlock()
	if slices.Contains(w.viewers, v) {
		v.is_behind = false
		if v.in_escape_code {
			v.out.write([]byte(string_terminator)) // the state has all of it
		}
		w.send_state_to_viewer(v)
	}
}

// Must be called with the mutex held
func (w *window) send_state_to_viewer(v *attachment) {
	v.inliner = w.new_inliner(true, v.inliner.token) // the state has what is pending in the old one
	v.state_size = w.send_state(v, true)
}

// Send the state of the screen, followed by the data of its images as the socket
// accepts it. Must be called with the mutex held. Returns the size of the state,
// without that data.
func (w *window) send_state(a *attachment, reset bool) int {
	state := w.state(a, reset)
	a.out.write(state)
	if a.deferred != nil {
		go w.feed_image_data(a, a.deferred)
	}
	return len(state)
}

func (w *window) parse(data []byte) {
	if !w.broken {
		w.use_screen(func() { w.parser.Parse(data) })
		if !w.broken && (w.screen.HasImagesToCompress() || w.screen.HasFrameChangesToCompute()) {
			w.d.compress_images_soon()
		}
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
	w.unwritten = append(w.unwritten, data...)
	w.write_unwritten()
}

// Must be called with input_mutex held
func (w *window) write_unwritten() {
	if w.is_paused.Load() || len(w.unwritten) == 0 {
		return
	}
	n, err := w.master.Write(w.unwritten)
	if errors.Is(err, os.ErrDeadlineExceeded) && w.is_paused.Load() {
		w.unwritten = w.unwritten[n:]
	} else {
		w.unwritten = w.unwritten[:0]
	}
}

func (w *window) write_replies() {
	for {
		select {
		case data := <-w.replies:
			w.write_input(data)
		case <-w.stop_replies:
			return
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
		if n > 0 && !a.is_viewer {
			w.write_input(buf[:n])
		}
		if err != nil || n == 0 {
			break
		}
	}
	w.d.input_ended(w, a)
	a.out.close()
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
	if grid_changed {
		// they attach again, which makes their screens have the new size before getting its state
		w.detach_viewers()
	}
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
// screen. The data of large images is left in a.deferred. Must be called with
// the mutex held.
func (w *window) state(a *attachment, reset bool) []byte {
	var b bytes.Buffer
	if reset {
		b.WriteString(reset_screen)
	}
	screen_state := ""
	var deferred *vt.DeferredImageData
	a.deferred, a.held, a.output_since_image_data = nil, nil, 0
	if !w.broken {
		var titles bytes.Buffer
		w.host.write_titles(&titles)
		w.use_screen(func() {
			screen_state, deferred = w.screen.WriteStateDeferringImages(a.inliner.token, titles.Bytes())
			w.screen.TakeImageAccesses() // the state has what those commands did
		})
	}
	if w.broken {
		b.WriteString("[The contents of this window could not be restored because of an error, see the log of the daemon]\r\n")
		b.WriteString(state_end)
		return b.Bytes()
	}
	b.WriteString(screen_state)
	// the start of a character or escape code whose end is yet to come
	unfinished := a.inliner.hold(w.parser)
	if deferred.IsEmpty() {
		b.WriteString(state_end)
		b.Write(unfinished)
	} else {
		a.deferred, a.held = deferred, bytes.Clone(unfinished)
	}
	return b.Bytes()
}

// Must be called with the mutex held and a client attached
func (w *window) send_state_again() {
	if w.attached.deferred == nil && !w.broken && !w.parser.InGroundState() {
		// end the escape code whose start was already sent, state() has all of it
		w.attached.out.write([]byte(string_terminator))
	}
	w.attached.inliner = w.new_inliner(w.attached.needs_image_data, w.attached.inliner.token) // state() has what is pending in the old one
	w.send_state(w.attached, true)
}

// Must be called with the mutex held. Returns the size of the state that was sent.
func (w *window) attach(a *attachment, args *AttachArgs) int {
	w.host.set_terminal(&args.Terminal)
	w.resize(args.Size)
	size := w.send_state(a, args.Reset)
	if w.ended {
		w.send_all_image_data(a)
		a.out.finish()
		return size
	}
	w.attached = a
	w.sent_process_info = nil
	w.processes_changed()
	go w.read_input(a)
	return size
}

// Must be called with the mutex held. Returns the size of the state that was sent.
func (w *window) attach_viewer(v *attachment) int {
	w.send_state_to_viewer(v)
	if w.ended {
		w.send_all_image_data(v)
		v.out.finish()
		return v.state_size
	}
	w.viewers = append(w.viewers, v)
	w.sent_process_info = nil
	w.processes_changed()
	go w.read_input(v)
	return v.state_size
}

// Must be called with the mutex held
func (w *window) detach_viewers() {
	for _, v := range w.viewers {
		v.out.close()
	}
	w.viewers = nil
}

// Must be called with the mutex held. Returns false if the client was not viewing the window.
func (w *window) detach_viewer(is_match func(*attachment) bool) bool {
	i := slices.IndexFunc(w.viewers, is_match)
	if i < 0 {
		return false
	}
	w.viewers[i].out.close()
	w.viewers = slices.Delete(w.viewers, i, i+1)
	return true
}

// Must be called with the mutex held
func (w *window) detach() {
	if a := w.attached; a != nil {
		w.attached = nil
		a.out.close()
	}
}

// As above, for a client that is gone. Its connections are closed in no
// particular order, so the last input can still be there.
// Must be called with the mutex held.
func (w *window) detach_after_input() {
	if a := w.attached; a != nil {
		w.attached = nil
		a.out.close_after_reading()
	}
}

// Close the window, ending its program. The reader of the output then notices.
func (w *window) kill(by *client) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.killed = true
	if w.attached != nil {
		if w.attached.client != by {
			w.tell_when_killed = w.attached.client
		}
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
		Uid: w.uid, Argv: w.args.Argv, UnmodifiedArgv: w.args.UnmodifiedArgv, Cwd: w.args.Cwd, Pid: w.pid, Title: w.host.title, Attached: w.attached != nil, Viewers: len(w.viewers), Size: w.size,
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
