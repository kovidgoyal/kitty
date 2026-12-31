// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/kovidgoyal/kitty/tools/vt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/go-shm/v3"
)

var _ = fmt.Print

// The longest any single operation can take. Large, as the tests are also run
// emulated on loaded machines and it only matters when something is broken.
const test_timeout = time.Minute

// The deadline of a connection is absolute, so it has to be moved forward before
// every operation, otherwise it limits the duration of the whole test
func extend_deadline(conn any) {
	if c, ok := conn.(interface{ SetDeadline(time.Time) error }); ok {
		_ = c.SetDeadline(time.Now().Add(test_timeout))
	}
}

func init() {
	idle_timeout = 10 * time.Millisecond
	check_for_rc_hangup_every = 5 * time.Millisecond
	process_info_delay = 5 * time.Millisecond
	process_info_interval = 10 * time.Millisecond
}

func TestMain(m *testing.M) {
	// The sockets for remote control are in the cache directory, whose path can
	// be too long for a socket, for example, when HOME is a temporary directory on macOS
	dir := ""
	if os.Getenv("KITTY_CACHE_DIRECTORY") == "" {
		if d, err := os.MkdirTemp("", "kdc"); err == nil {
			dir = d
			_ = os.Setenv("KITTY_CACHE_DIRECTORY", dir)
		}
	}
	code := m.Run()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

type test_daemon struct {
	t       *testing.T
	address Address
	served  chan error
	daemon  *daemon
}

func (d *test_daemon) find_window(uid string) *window {
	d.daemon.mu.Lock()
	defer d.daemon.mu.Unlock()
	w, _ := d.daemon.find_window(uid)
	return w
}

// Run a daemon in this process, which must exit when the test is done with it
func run_daemon(t *testing.T) *test_daemon {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("ptys are not supported")
	}
	// not t.TempDir(), its path can be too long for a socket
	dir, err := os.MkdirTemp("", "kd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	d := &test_daemon{t: t, address: Address{Scheme: "unix", Path: filepath.Join(dir, "s")}, served: make(chan error, 1)}
	started := make(chan bool)
	go func() {
		d.served <- serve(d.address, nil, func(x *daemon) {
			d.daemon = x
			// so that tests that create no windows do not wait for first_client_timeout
			x.mu.Lock()
			x.had_windows = true
			x.mu.Unlock()
			close(started)
		})
	}()
	select {
	case <-started:
	case err := <-d.served:
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if c, err := Connect(d.address); err == nil {
			var l ListResult
			_ = c.Request("list", nil, &l)
			for _, s := range l.Groups {
				for _, w := range s.Windows {
					_ = c.Request("kill", WindowArgs{w.Uid}, nil)
				}
			}
			_ = c.Close()
		}
		d.expect_exit()
	})
	return d
}

func (d *test_daemon) expect_exit() {
	d.t.Helper()
	select {
	case err := <-d.served:
		if err != nil {
			d.t.Error(err)
		}
		d.served <- nil
	case <-time.After(test_timeout):
		d.t.Error("The daemon did not exit")
	}
}

type test_client struct {
	*Client
	t      *testing.T
	events []string
	// The last process-info event
	processes process_info_event
}

func (d *test_daemon) connect(modify ...func(*HelloArgs)) *test_client {
	d.t.Helper()
	hello := HelloArgs{Version: protocol_version, Pid: os.Getpid()}
	for _, f := range modify {
		f(&hello)
	}
	conn, err := dial(d.address)
	if err != nil {
		d.t.Fatal(err)
	}
	if connect_through_mux {
		conn = through_mux(d.t, conn)
	}
	extend_deadline(conn)
	c, err := client_for(conn, hello)
	if err != nil {
		d.t.Fatal(err)
	}
	ans := &test_client{Client: c, t: d.t}
	c.on_event = func(name string, data json.RawMessage) {
		if name == event_process_info {
			ans.processes = process_info_event{}
			if err := json.Unmarshal(data, &ans.processes); err != nil {
				d.t.Error(err)
			}
		} else {
			ans.events = append(ans.events, name+string(data))
		}
	}
	d.t.Cleanup(func() { _ = c.Close() })
	return ans
}

func (c *test_client) Request(cmd string, args, result any, fds ...int) error {
	extend_deadline(c.conn)
	return c.Client.Request(cmd, args, result, fds...)
}

func (c *test_client) read() (message, error) {
	extend_deadline(c.conn)
	return c.Client.read()
}

func (c *test_client) next_event() string {
	c.t.Helper()
	for len(c.events) == 0 {
		if _, err := c.read(); err != nil {
			c.t.Fatalf("Failed to get an event with error: %s", err)
		}
	}
	ans := c.events[0]
	c.events = c.events[1:]
	return ans
}

func socket_pair(t *testing.T) (ours *net.UnixConn, theirs int) {
	t.Helper()
	// the programs run by the daemon in this process must not inherit them
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	if ours, err = socket_from_fd(fds[0]); err != nil {
		t.Fatal(err)
	}
	extend_deadline(ours)
	t.Cleanup(func() { _ = ours.Close() })
	return ours, fds[1]
}

var test_size = WindowSize{Columns: 40, Lines: 5, Width: 400, Height: 100}

func (c *test_client) request_with_socket(cmd string, args, result any) (*net.UnixConn, error) {
	c.t.Helper()
	ours, theirs := socket_pair(c.t)
	defer func() { _ = unix.Close(theirs) }()
	return ours, c.Request(cmd, args, result, theirs)
}

func (c *test_client) run(script string, modify ...func(*NewWindowArgs)) (string, *net.UnixConn) {
	c.t.Helper()
	args := NewWindowArgs{Group: "s", Argv: []string{"sh", "-c", script}, Env: os.Environ(), Cwd: "/", Size: test_size, Scrollback: 100, ImageCommandToken: test_token,
		Terminal: TerminalInfo{HardenGraphicsProtocol: new(false)}}
	for _, f := range modify {
		f(&args)
	}
	var r NewWindowResult
	conn, err := c.request_with_socket("new-window", args, &r)
	if err != nil {
		c.t.Fatal(err)
	}
	return r.Uid, conn
}

func (c *test_client) attach(uid string, modify ...func(*AttachArgs)) (*net.UnixConn, AttachResult) {
	c.t.Helper()
	args := AttachArgs{Uid: uid, Size: test_size, ImageCommandToken: test_token, Terminal: TerminalInfo{HardenGraphicsProtocol: new(false)}}
	for _, f := range modify {
		f(&args)
	}
	var r AttachResult
	conn, err := c.request_with_socket("attach", args, &r)
	if err != nil {
		c.t.Fatal(err)
	}
	return conn, r
}

func (c *test_client) list() []GroupInfo {
	c.t.Helper()
	var r ListResult
	if err := c.Request("list", nil, &r); err != nil {
		c.t.Fatal(err)
	}
	return r.Groups
}

// Wait until cond is true
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(test_timeout); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Timed out waiting for: %s", what)
		}
	}
}

// Wait until the output of the program is waiting for a client that does not
// read it. This is quick, so on failure report why it did not happen.
func wait_until_blocked(t *testing.T, d *test_daemon, uid string) {
	t.Helper()
	w := d.find_window(uid)
	defer func() {
		if !t.Failed() {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		t.Logf("ended: %v killed: %v exited: %v exit status: %d", w.ended, w.killed, w.has_exited(), w.current_exit_status())
		if a := w.attached; a == nil {
			t.Log("No client is attached")
		} else {
			a.out.mu.Lock()
			defer a.out.mu.Unlock()
			t.Logf("pending: %d writing: %v closed: %v", len(a.out.pending), a.out.writing, a.out.closed)
		}
		// shows what the reader of the output of the program is waiting for
		buf := make([]byte, 1024*1024)
		t.Logf("%s", buf[:runtime.Stack(buf, true)])
	}()
	eventually(t, "the program to be blocked", func() bool { return w.pending() > max_pending_output })
}

func read_until(t *testing.T, conn io.Reader, want string) string {
	t.Helper()
	var got []byte
	buf := make([]byte, 64*1024)
	extend_deadline(conn)
	for {
		n, err := conn.Read(buf)
		start := max(0, len(got)-len(want))
		got = append(got, buf[:n]...)
		if bytes.Contains(got[start:], []byte(want)) {
			return string(got)
		}
		if err != nil {
			t.Fatalf("Did not get %#v, got: %#v with error: %s", want, string(got[max(0, len(got)-512):]), err)
		}
	}
}

func write(t *testing.T, conn io.Writer, data string) {
	t.Helper()
	extend_deadline(conn)
	if _, err := io.WriteString(conn, data); err != nil {
		t.Fatal(err)
	}
}

func expect_code(t *testing.T, err error, code error_code) {
	t.Helper()
	if pe, ok := errors.AsType[*ProtocolError](err); !ok || pe.Code != code {
		t.Fatalf("Expected the error %s got: %v", code, err)
	}
}

//kitty:race
func TestDomainAttach(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	uid, conn := c.run(`printf '\033[31mhello\033[m\n'; read x; echo "got:$x"; read x; exit 3`)
	read_until(t, conn, "hello")
	// kitty dies
	_ = conn.Close()
	_ = c.Close()

	c = d.connect()
	s := c.list()
	if len(s) != 1 || s[0].Name != "s" || len(s[0].Windows) != 1 || s[0].Windows[0].Uid != uid {
		t.Fatalf("Unexpected groups: %+v", s)
	}
	eventually(t, "control to be released", func() bool { return c.list()[0].ControlledBy == 0 })
	conn, _ = c.attach(uid)
	if state := read_until(t, conn, "hello"); !strings.Contains(state, "\x1b[31mhello") {
		t.Fatalf("The color was not restored: %#v", state)
	}
	write(t, conn, "typed\r")
	read_until(t, conn, "got:typed")
	if s = c.list(); s[0].ControlledBy != os.Getpid() || !s[0].Windows[0].Attached {
		t.Fatalf("Unexpected groups: %+v", s)
	}
	write(t, conn, "\r")
	if e := c.next_event(); e != fmt.Sprintf(`exited{"uid":"%s","exit_status":3}`, uid) {
		t.Fatalf("Unexpected event: %s", e)
	}
	// the socket is closed after all output has been sent
	if _, err := io.ReadAll(conn); err != nil {
		t.Fatal(err)
	}
	if s = c.list(); len(s) != 0 {
		t.Fatalf("Unexpected groups: %+v", s)
	}
	// no windows and clients are left
	_ = c.Close()
	d.expect_exit()
}

func TestDomainPagerHistory(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	uid, conn := c.run(`i=0; while [ $i -lt 50 ]; do i=$((i+1)); echo "line $i."; done; read x`, func(a *NewWindowArgs) {
		a.Scrollback, a.PagerHistorySize = 1, 4096
	})
	read_until(t, conn, "line 50.")
	if err := c.Request("detach", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	// the first line is in neither the screen nor the scrollback
	conn, _ = c.attach(uid)
	if state := read_until(t, conn, "line 50."); !strings.Contains(state, "line 1.") {
		t.Fatalf("The pager history was not restored: %#v", state)
	}
}

//kitty:race
func TestDomainExitWhileDetached(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	marker := filepath.Join(t.TempDir(), "marker")
	uid, conn := c.run(`until [ -e "$MARKER" ]; do sleep 0.01; done; echo last words; exit 7`, func(a *NewWindowArgs) {
		a.Env = append(a.Env, "MARKER="+marker)
	})
	_ = conn.Close()
	// the window is kept only if the program ends after the daemon knows that it is detached
	eventually(t, "detaching", func() bool { return !d.find_window(uid).is_attached() })
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the program to end", func() bool {
		s := c.list()
		return len(s) == 1 && s[0].Windows[0].ExitStatus != nil
	})
	for range 2 {
		conn, r := c.attach(uid)
		if r.ExitStatus == nil || *r.ExitStatus != 7 {
			t.Fatalf("Unexpected result: %+v", r)
		}
		if data, err := io.ReadAll(conn); err != nil || !strings.Contains(string(data), "last words") {
			t.Fatalf("Unexpected final state: %#v error: %v", string(data), err)
		}
	}
	if err := c.Request("kill", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	if s := c.list(); len(s) != 0 {
		t.Fatalf("Unexpected groups: %+v", s)
	}
	err := c.Request("kill", WindowArgs{uid}, nil)
	expect_code(t, err, err_no_such_window)

	// only the client that ended the program does not have to be told
	other := d.connect()
	own, _ := c.run("exec sleep 100")
	others, _ := c.run("exec sleep 100")
	if err := c.Request("kill", WindowArgs{own}, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the window to be removed", func() bool { return len(c.list()[0].Windows) == 1 })
	if err := other.Request("kill", WindowArgs{others}, nil); err != nil {
		t.Fatal(err)
	}
	if e := c.next_event(); !strings.HasPrefix(e, event_exited) || !strings.Contains(e, others) {
		t.Fatalf("Unexpected event: %s", e)
	}
}

//kitty:race
func TestDomainStateAfterResize(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	uid, conn := c.run(`stty -echo; printf 'one\033]2;ti'; read x; printf 'tle\a'; read x`)
	read_until(t, conn, "ti")
	size := test_size
	size.Lines--
	resize := func(send_state bool) {
		t.Helper()
		if err := c.Request("resize", ResizeArgs{uid, size, send_state}, nil); err != nil {
			t.Fatal(err)
		}
	}
	resize(false)
	size.Lines--
	resize(true)
	got := read_until(t, conn, "\x1b]2;ti")
	if !strings.HasPrefix(got, "\x1b\\"+reset_screen) || strings.Count(got, "one") != 1 || strings.Count(got, "\n") != int(size.Lines)-1 {
		t.Fatalf("Unexpected state: %#v", got)
	}
	// the end of the state is marked, before the unfinished escape code
	if !strings.HasSuffix(got, state_end+"\x1b]2;ti") {
		t.Fatalf("The end of the state is not marked: %#v", got)
	}
	write(t, conn, "\n")
	read_until(t, conn, "tle\a")
}

// The data of images is sent after the rest of the state, with the output of the
// program in between
//
//kitty:race
func TestDomainOutputBetweenImageData(t *testing.T) {
	const width, height = 800, 600
	pixels := make([]byte, width*height*4)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range pixels {
		pixels[i] = byte(r.Uint32())
	}
	payload := base64.StdEncoding.EncodeToString(pixels)
	var command strings.Builder
	keys := fmt.Sprintf("a=t,i=1,f=32,s=%d,v=%d,q=2,", width, height)
	for rest := payload; rest != ""; keys = "" {
		chunk := rest[:min(len(rest), 4096)]
		rest = rest[len(chunk):]
		more := 0
		if rest != "" {
			more = 1
		}
		fmt.Fprintf(&command, "\x1b_G%sm=%d;%s\x1b\\", keys, more, chunk)
	}
	path := filepath.Join(t.TempDir(), "image")
	if err := os.WriteFile(path, []byte(command.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IMAGE", path)
	d := run_daemon(t)
	c := d.connect()
	uid, conn := c.run(`stty -echo; cat "$IMAGE"; printf '\033]2;ti'; read x; printf 'tle\alive-output'; read x; printf '\033]2;la'; read x`)
	read_until(t, conn, "\x1b]2;ti")
	attach := func() *net.UnixConn {
		t.Helper()
		_ = conn.Close()
		eventually(t, "detaching", func() bool { return !d.find_window(uid).is_attached() })
		conn, _ = c.attach(uid)
		return conn
	}
	check_image := func(got string) {
		t.Helper()
		s, err := vt.NewScreen(uint(test_size.Columns), uint(test_size.Lines), 10)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		p := vt.NewParser(s)
		p.ImageCommandToken = test_token
		p.Parse([]byte(got))
		if !strings.Contains(s.WriteState(test_token), payload[:4096]) {
			t.Fatal("The client did not get the image")
		}
	}

	// nothing is read while the program outputs more
	attach()
	write(t, conn, "\n")
	w := d.find_window(uid)
	eventually(t, "the output to be sent", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.attached != nil && w.attached.output_since_image_data > 0
	})
	got := read_until(t, conn, state_end)
	// the escape code that was not complete is not interrupted
	if live := strings.Index(got, "\x1b]2;title\alive-output"); live < 0 || live > strings.Index(got, state_end) {
		t.Fatal("The output of the program did not arrive before the data of the image")
	}
	check_image(got)

	// the escape code that is not complete comes after all the data
	write(t, conn, "\n")
	read_until(t, conn, "\x1b]2;la")
	attach()
	got = read_until(t, conn, state_end+"\x1b]2;la")
	check_image(got)

	// all the data is sent when the program ends
	attach()
	write(t, conn, "\n")
	eventually(t, "the program to end", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.ended
	})
	check_image(read_until(t, conn, state_end))
}

//kitty:race
func TestDomainRunAgain(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	marker := filepath.Join(t.TempDir(), "marker")
	run_again := func(c *test_client, uid string) (*net.UnixConn, AttachResult, error) {
		var r AttachResult
		conn, err := c.request_with_socket("run-again", AttachArgs{Uid: uid, Size: test_size, Reset: true, ImageCommandToken: test_token}, &r)
		return conn, r, err
	}
	const wait_for_marker = `; until [ -e "$MARKER" ]; do sleep 0.01; done; `
	t.Setenv("MARKER", marker)
	detach := func(uid string, conn *net.UnixConn) {
		t.Helper()
		_ = conn.Close()
		eventually(t, "detaching", func() bool {
			w := d.find_window(uid)
			return w != nil && !w.is_attached()
		})
	}
	// the window is kept only if the program ends after the daemon knows that it is detached
	end_detached := func(uid string, conn *net.UnixConn) {
		t.Helper()
		detach(uid, conn)
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the program to end", func() bool {
			for _, s := range c.list() {
				for _, w := range s.Windows {
					if w.Uid == uid {
						return w.ExitStatus != nil
					}
				}
			}
			return false
		})
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}
	other_uid, _ := c.run("exec sleep 100")
	uid, conn := c.run(`echo "run $TEST_VAR $KITTY_DOMAIN_WINDOW"`+wait_for_marker+`exit 3`, func(a *NewWindowArgs) {
		a.Env = append(a.Env, "TEST_VAR=first")
		a.UnmodifiedArgv = []string{"original"}
	})
	expected := "run first " + uid
	read_until(t, conn, expected)
	if err := c.Request("set-layout", SetLayoutArgs{Group: "s", Layout: Layout{Id: "1", Uids: []string{uid}, Layout: "x"}}, nil); err != nil {
		t.Fatal(err)
	}
	_, _, err := run_again(c, uid)
	expect_code(t, err, err_bad_request) // still running
	end_detached(uid, conn)
	conn, r := c.attach(uid)
	if !r.CanRunAgain || r.ExitStatus == nil {
		t.Fatalf("Unexpected result: %+v", r)
	}
	_ = conn.Close()
	other := d.connect()
	_, _, err = run_again(other, uid)
	expect_code(t, err, err_controlled_elsewhere)
	conn, r, err = run_again(c, uid)
	if err != nil || r.Pid == 0 || r.ExitStatus != nil {
		t.Fatalf("Unexpected result: %+v error: %v", r, err)
	}
	if got := read_until(t, conn, expected); !strings.HasPrefix(got, reset_screen) {
		t.Fatalf("The screen was not reset: %#v", got)
	}
	// it replaces the old window
	w := c.list()[0].Windows
	if len(w) != 2 || w[0].Uid != other_uid || w[1].Uid != uid || w[1].ExitStatus != nil || w[1].Pid != r.Pid || !slices.Equal(w[1].UnmodifiedArgv, []string{"original"}) {
		t.Fatalf("Unexpected windows: %+v", w)
	}
	var l GetLayoutsResult
	if err := c.Request("get-layouts", GetLayoutsArgs{"s"}, &l); err != nil || len(l.Layouts) != 1 || l.Layouts[0].Uids[0] != uid {
		t.Fatalf("Unexpected layouts: %+v error: %v", l, err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// it ended while attached
	eventually(t, "the window to be removed", func() bool { return len(c.list()[0].Windows) == 1 })
	_, _, err = run_again(c, uid)
	expect_code(t, err, err_no_such_window)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	// input is not available a second time
	uid, conn = c.run("read x; read y </dev/tty"+wait_for_marker+"exit 2", func(a *NewWindowArgs) { a.Stdin = []byte("input\n") })
	write(t, conn, "\n")
	end_detached(uid, conn)
	if _, r = c.attach(uid); r.CanRunAgain || r.ExitStatus == nil {
		t.Fatalf("Unexpected result: %+v", r)
	}
	_, _, err = run_again(c, uid)
	expect_code(t, err, err_bad_request)

	// failing to run it leaves the ended window as it is
	cwd := t.TempDir()
	uid, conn = c.run("echo ready; read x"+wait_for_marker+"exit 4", func(a *NewWindowArgs) { a.Cwd = cwd })
	read_until(t, conn, "ready")
	write(t, conn, "\n")
	end_detached(uid, conn)
	if err := os.Remove(cwd); err != nil {
		t.Fatal(err)
	}
	_, _, err = run_again(c, uid)
	expect_code(t, err, err_failed)
	conn, r = c.attach(uid)
	if data, err := io.ReadAll(conn); err != nil || *r.ExitStatus != 4 || !strings.Contains(string(data), "ready") {
		t.Fatalf("Unexpected final state: %#v error: %v result: %+v", string(data), err, r)
	}
}

// Attaching in the middle of an escape code
//
//kitty:race
func TestDomainAttachMidEscapeCode(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	uid, conn := c.run(`stty -echo; printf 'one\033[3'; read x; printf '1mtwo'; read x`)
	read_until(t, conn, "one\x1b[3")
	conn, _ = c.attach(uid)
	if state := read_until(t, conn, "\x1b[3"); !strings.HasSuffix(state, "\x1b[3") || !strings.Contains(state, "one") {
		t.Fatalf("Unexpected state: %#v", state)
	}
	write(t, conn, "\r")
	if got := read_until(t, conn, "two"); !strings.HasSuffix(got, "1mtwo") {
		t.Fatalf("Unexpected output: %#v", got)
	}
}

// Queries are answered by the client when there is one, otherwise by the daemon as the client would have
//
//kitty:race
func TestDomainQueries(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	red := uint32(0xff0102)
	term := TerminalInfo{DA1: "?62;52;c", ColorScheme: "?997;1n", Colors: map[string]*uint32{"background": &red, "7": &red},
		Capabilities: map[string]string{"Tc": "", "colors": "256"}}
	// 5463=Tc 636f6c6f7273=colors 78=x
	script := `stty raw -echo; echo ready; q() { printf "$1"; dd bs=1 count=$2 2>/dev/null | tr '\033' E; printf ":$3\r\n"; }; ` +
		`q '\033[c' 1 attached; dd bs=1 count=1 2>/dev/null; echo got; while ! [ -e "$FLAG" ]; do sleep 0.01; done; ` +
		`q '\033P@kitty-cmd{"no_response":true}\033\\\033P@kitty-cmd{"cmd":"ls"}\033\\' ` + strconv.Itoa(len(rc_error_response(rc_error_no_kitty))) + ` rc; q '\033[c' 10 da1; q '\033[?996n' 9 scheme; q '\033]11;?\033\\' 25 bg; q '\033]4;7;?\033\\' 26 table; ` +
		`q '\033P+q5463;636f6c6f7273;78\033\\' 46 caps; q '\033P@kitty-edit2|hello\033\\' 29 edit; q '\033P@kitty-domain-connect|hello\033\\' 38 connect; printf '\033]2;finished\033\\'; read x`
	flag := filepath.Join(t.TempDir(), "flag")
	uid, conn := c.run(script, func(a *NewWindowArgs) {
		a.Terminal, a.Env, a.Size = term, append(a.Env, "FLAG="+flag), WindowSize{Columns: 100, Lines: 20}
	})
	read_until(t, conn, "\x1b[c")
	write(t, conn, "R")
	read_until(t, conn, "R:attached")
	write(t, conn, "x")
	read_until(t, conn, "got")
	if err := c.Request("detach", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// not by attaching, as then the client would have to answer
	eventually(t, "the program to get the replies", func() bool { return c.list()[0].Windows[0].Title == "finished" })
	conn, _ = c.attach(uid, func(a *AttachArgs) { a.Size = WindowSize{} })
	state := read_until(t, conn, ":connect")
	for _, want := range []string{
		`EP@kitty-cmd{"ok":false,"error":"No kitty`, "E\\:rc", "E[?62;52;c:da1", "E[?997;1n:scheme", "E]11;rgb:ffff/0101/0202E\\:bg", "E]4;7;rgb:ffff/0101/0202E\\:table",
		"EP1+r5463E\\EP1+r636f6c6f7273=323536E\\EP0+r78E\\:caps", "EP@kitty-edit2|UNAVAILABLE;E\\:edit",
		"EP@kitty-domain-connect|UNAVAILABLE;E\\:connect",
	} {
		if !strings.Contains(state, want) {
			t.Errorf("Did not find %#v in: %#v", want, state)
		}
	}
}

// The protocols of every client are known, as they can be of different versions
//
//kitty:race
func TestDomainClientProtocols(t *testing.T) {
	d := run_daemon(t)
	a, b := d.connect(), d.connect()
	uid, _ := a.run("read x", func(a *NewWindowArgs) { a.Terminal.Protocols = []string{"a"} })
	check := func(terminal, controller, viewer []string) {
		t.Helper()
		w := d.find_window(uid)
		w.mu.Lock()
		defer w.mu.Unlock()
		var v []string
		if len(w.viewers) > 0 {
			v = w.viewers[0].protocols
		}
		if !slices.Equal(w.host.terminal.Protocols, terminal) || !slices.Equal(w.attached.protocols, controller) || !slices.Equal(v, viewer) {
			t.Errorf("Unexpected protocols: %v %v %v", w.host.terminal.Protocols, w.attached.protocols, v)
		}
	}
	check([]string{"a"}, []string{"a"}, nil)
	b.attach(uid, func(a *AttachArgs) { a.ReadOnly, a.Terminal.Protocols = true, []string{"b"} })
	check([]string{"a"}, []string{"a"}, []string{"b"})
	// a client that does not send any supports none
	b.attach(uid, func(a *AttachArgs) { a.TakeControl = true })
	check(nil, nil, nil)
}

//kitty:race
func TestDomainControl(t *testing.T) {
	d := run_daemon(t)
	a, b := d.connect(), d.connect()
	uid1, conn1 := a.run("echo one; read x")
	uid2, conn2 := a.run("echo two; read x")
	other, oconn := a.run("echo three; read x", func(a *NewWindowArgs) { a.Group = "other" })
	read_until(t, conn1, "one")
	read_until(t, conn2, "two")
	_, err := b.request_with_socket("attach", AttachArgs{Uid: uid1, Size: test_size}, nil)
	expect_code(t, err, err_controlled_elsewhere)
	_, err = b.request_with_socket("new-window", NewWindowArgs{Group: "s", Argv: []string{"true"}, Size: test_size}, nil)
	expect_code(t, err, err_controlled_elsewhere)
	expect_code(t, b.Request("resize", ResizeArgs{Uid: uid1, Size: test_size}, nil), err_controlled_elsewhere)

	// control is of the whole group, and only that group
	conn3, _ := b.attach(uid1, func(a *AttachArgs) { a.TakeControl = true })
	read_until(t, conn3, "one")
	if e := a.next_event(); e != `control-lost{"group":"s"}` {
		t.Fatalf("Unexpected event: %s", e)
	}
	for _, conn := range []*net.UnixConn{conn1, conn2} {
		if _, err := io.ReadAll(conn); err != nil {
			t.Fatal(err)
		}
	}
	read_until(t, oconn, "three")
	conn4, _ := b.attach(uid2)
	read_until(t, conn4, "two")
	expect_code(t, a.Request("resize", ResizeArgs{Uid: uid1, Size: test_size}, nil), err_controlled_elsewhere)
	if err := a.Request("resize", ResizeArgs{Uid: other, Size: test_size}, nil); err != nil {
		t.Fatal(err)
	}

	// control ends when the last window is detached
	_ = conn3.Close()
	_ = conn4.Close()
	eventually(t, "control to be released", func() bool { return a.list()[1].ControlledBy == 0 })
	conn1, _ = a.attach(uid1)
	read_until(t, conn1, "one")
}

//kitty:race
func TestDomainClientReplacesItself(t *testing.T) {
	d := run_daemon(t)
	set_id := func(id string) func(*HelloArgs) { return func(h *HelloArgs) { h.ClientId = id } }
	a, other := d.connect(set_id("a")), d.connect(set_id("b"))
	uid, conn := a.run("echo one; read x")
	read_until(t, conn, "one")
	if !a.list()[0].IsOurs || other.list()[0].IsOurs {
		t.Fatal("Whose group it is was reported incorrectly")
	}
	// the daemon does not know that the first connection is gone
	a2 := d.connect(set_id("a"))
	if s := a2.list()[0]; s.ControlledBy != 0 || s.IsOurs {
		t.Fatalf("The group is still controlled: %#v", s)
	}
	conn2, r := a2.attach(uid)
	read_until(t, conn2, "one")
	if r.StateSize < len("one") {
		t.Fatalf("Unexpected size of the state: %d", r.StateSize)
	}
	if _, err := io.ReadAll(conn); err != nil {
		t.Fatal(err)
	}
	// events queued before the connection was closed can still arrive first
	for {
		if _, err := a.read(); err != nil {
			break
		}
	}
	_, err := other.request_with_socket("attach", AttachArgs{Uid: uid, Size: test_size}, nil)
	expect_code(t, err, err_controlled_elsewhere)
}

//kitty:race
func TestDomainResize(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	uid, conn := c.run(`stty size; trap 'stty size; exit 0' WINCH; echo ready; while :; do sleep 0.01; done`)
	if got := read_until(t, conn, "ready"); !strings.Contains(got, "5 40") {
		t.Fatalf("Incorrect initial size: %#v", got)
	}
	_ = conn.Close()
	eventually(t, "the window to be detached", func() bool { return !c.list()[0].Windows[0].Attached })
	conn, _ = c.attach(uid, func(a *AttachArgs) { a.Size = WindowSize{Columns: 33, Lines: 11} })
	read_until(t, conn, "11 33")
}

//kitty:race
func TestDomainProcessInfo(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	uid, conn := c.run(`set -m; cd /usr; sleep 101 & sleep 102; echo status=$?; kill $!; cd /; exec sleep 103`)
	wait_for := func(what string, cond func(p *process_info_event) bool) {
		t.Helper()
		eventually(t, what, func() bool {
			// Processes are only looked up again after output, once two lookups
			// agree. The programs here output nothing and can take longer than
			// that to start, so keep asking.
			w := d.find_window(uid)
			w.mu.Lock()
			w.schedule_process_info()
			w.mu.Unlock()
			c.list() // reads the events
			return cond(&c.processes)
		})
	}
	is_sleep := func(p []ProcessInfo, arg string) bool {
		// under emulation, such as with qemu-user, the cmdline starts with that of the emulator
		return len(p) > 0 && strings.HasSuffix(" "+strings.Join(p[len(p)-1].Cmdline, " "), " sleep "+arg)
	}
	wait_for("the background and foreground processes", func(p *process_info_event) bool {
		return p.Uid == uid && is_sleep(p.Foreground, "102") && is_sleep(p.Background, "101") && p.Foreground[0].Cwd == "/usr" && p.Root.Cwd == "/usr"
	})
	// signals go to the foreground process only
	expect_code(t, c.Request("signal", SignalArgs{uid, []string{"SIGNONE"}}, nil), err_bad_request)
	if err := c.Request("signal", SignalArgs{uid, []string{"SIGTERM"}}, nil); err != nil {
		t.Fatal(err)
	}
	read_until(t, conn, "status=143")
	wait_for("the next program", func(p *process_info_event) bool { return is_sleep(p.Foreground, "103") && p.Root.Cwd == "/" })
	// all of it is sent again on attaching
	_ = conn.Close()
	eventually(t, "the window to be detached", func() bool { return !c.list()[0].Windows[0].Attached })
	c.processes = process_info_event{}
	c.attach(uid)
	wait_for("the information after attaching", func(p *process_info_event) bool { return is_sleep(p.Foreground, "103") })
}

//kitty:race
func TestDomainSignalKey(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	uid, conn := c.run(`trap 'echo interrupted; got=1' INT; echo ready; while [ -z "$got" ]; do sleep 0.01; done; stty raw -echo; echo raw; head -c 1 | od -An -tx1; stty -a | grep -o '.icanon'; read y; stty -a | grep -o '.icanon' ; echo end; read z`)
	read_until(t, conn, "ready")
	key := func() {
		t.Helper()
		if err := c.Request("signal-key", SignalKeyArgs{uid, 3}, nil); err != nil {
			t.Fatal(err)
		}
	}
	// output that arrives together is read together, so wait only for the last part of it
	expect := func(last, before string) {
		t.Helper()
		if got := read_until(t, conn, last); !strings.Contains(got, before) {
			t.Fatalf("%#v not in: %#v", before, got)
		}
	}
	key()
	expect("raw", "interrupted")
	key() // is not a signal in raw mode
	expect("-icanon", "03")
	if err := c.Request("reset-termios", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	write(t, conn, "\n")
	if got := read_until(t, conn, "end"); !strings.Contains(got, " icanon") {
		t.Fatalf("The terminal was not reset: %#v", got)
	}
}

// A client that does not read makes the program wait, but does not prevent
// anything else, including other clients attaching
//
//kitty:race
func TestDomainSlowClient(t *testing.T) {
	d := run_daemon(t)
	slow, c := d.connect(), d.connect()
	uid, sconn := slow.run(`yes 1234567890123456789012345678901 | head -n 100000; echo finished; read x`)
	// it is blocked when the amount of output does not change
	wait_until_blocked(t, d, uid)
	conn, _ := c.attach(uid, func(a *AttachArgs) { a.TakeControl = true })
	read_until(t, conn, "finished")
	runtime.KeepAlive(sconn)
	// killing a window that is blocked
	uid, sconn = slow.run(`exec yes`, func(a *NewWindowArgs) { a.Group = "2" })
	wait_until_blocked(t, d, uid)
	if err := c.Request("kill", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the window to be killed", func() bool { return len(c.list()) == 1 })
	runtime.KeepAlive(sconn)
}

// Waiting for pending data to be taken for writing ends even when the write
// then blocks, otherwise the program could wait with nothing pending
//
//kitty:race
func TestDomainOutputWaitWakesUp(t *testing.T) {
	conn, peer := unix_pair(t)
	defer func() { _ = peer.Close() }()
	o := &output{conn: conn, pending: make([]byte, 4*1024*1024)} // more than the socket accepts
	o.changed = sync.NewCond(&o.mu)
	defer o.close()
	done := make(chan struct{})
	go func() {
		o.wait(0)
		close(done)
	}()
	time.Sleep(10 * time.Millisecond) // for the waiter to start waiting
	go o.write_pending()
	select {
	case <-done:
	case <-time.After(test_timeout):
		t.Fatal("Still waiting after the data was taken for writing")
	}
}

// A lot of output arrives complete and in order
//
//kitty:race
func TestDomainOutputIsUnchanged(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	_, conn := c.run(`stty raw; i=0; seq 1 200000`)
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	for i := 1; i <= 200000; i++ {
		fmt.Fprintf(&want, "%d\n", i)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("The output was changed, got %d bytes, expected %d", len(got), want.Len())
	}
}

func TestDomainPrograms(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "prog"), []byte("#!/bin/sh\necho ran:$0:$PWD:$KITTY_DOMAIN:$KITTY_PID:\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// the PATH, directory and environment are those of the client
	uid, conn := c.run("", func(a *NewWindowArgs) {
		a.Argv, a.Cwd, a.Size.Columns = []string{"prog"}, dir, 1000
		a.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "KITTY_PID=1"}
	})
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		read_until(t, conn, "ran:"+filepath.Join(dir, "prog")+":"+real+":"+d.address.String()+"::")
	}
	if e := c.next_event(); !strings.Contains(e, uid) || !strings.Contains(e, `"exit_status":0`) {
		t.Fatalf("Unexpected event: %s", e)
	}
	_, err := c.request_with_socket("new-window", NewWindowArgs{Argv: []string{"no-such-program"}, Size: test_size, Cwd: "/"}, nil)
	expect_code(t, err, err_failed)
	// died from a signal
	c.run("kill -TERM $$")
	if e := c.next_event(); !strings.Contains(e, `"exit_status":143`) {
		t.Fatalf("Unexpected event: %s", e)
	}
	// programs run in the background keep the window open, unless
	// close_on_child_death is set. Not on macOS, where the terminal is revoked
	// when the program that leads its session ends.
	if runtime.GOOS != "darwin" {
		_, conn = c.run("trap '' HUP; (sleep 0.1; echo background) & echo foreground")
		read_until(t, conn, "background")
		c.next_event()
	}
	_, conn = c.run("trap '' HUP; (exec sleep 5) & echo foreground", func(a *NewWindowArgs) { a.CloseOnChildDeath = true })
	start := time.Now()
	read_until(t, conn, "foreground")
	c.next_event()
	if time.Since(start) > 4*time.Second {
		t.Fatal("close_on_child_death did not close the window")
	}
}

// Programs can be given input and run in the directory of a process in another window
func TestDomainStdinAndCwd(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	big := strings.Repeat("x", 256*1024)
	_, conn := c.run(`wc -c; test -t 0 || echo not tty; read x </dev/tty; echo got=$x`, func(a *NewWindowArgs) { a.Stdin = []byte(big) })
	if out := read_until(t, conn, "not tty"); !strings.Contains(out, fmt.Sprint(len(big))) {
		t.Fatalf("The program did not get all of its input: %#v", out)
	}
	write(t, conn, "typed\n")
	read_until(t, conn, "got=typed")
	c.next_event()
	// the data is not read
	uid, _ := c.run("exit 7", func(a *NewWindowArgs) { a.Stdin = []byte(big) })
	if e := c.next_event(); !strings.Contains(e, uid) || !strings.Contains(e, `"exit_status":7`) {
		t.Fatalf("Unexpected event: %s", e)
	}

	uid, conn = c.run(`cd /usr; (cd /; echo ready; exec sleep 100)`)
	read_until(t, conn, "ready")
	eventually(t, "sleep to run", func() bool { return d.find_window(uid).cwd_of_process("current") == "/" })
	for _, x := range []struct{ uid, process, want string }{
		{uid, "root", "/usr"}, {uid, "current", "/"}, {uid, "oldest", "/usr"}, {"none", "root", "/dev"},
	} {
		_, conn = c.run(`echo "cwd=$(pwd -P)=$PWD="`, func(a *NewWindowArgs) {
			a.Cwd, a.Env, a.CwdFrom = "/dev", append(a.Env, "PWD=/dev"), &CwdFrom{x.uid, x.process}
		})
		read_until(t, conn, "cwd="+x.want+"="+x.want+"=")
		c.next_event()
	}
}

// The client reads the files used to transmit images after the screen, the screen must not remove them
func TestDomainImageFiles(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	m, err := shm.CreateTemp("kitty-domain-test-", 48)
	if err != nil {
		t.Skipf("cannot create shared memory: %s", err)
	}
	name := m.Name()
	_ = m.Close()
	defer func() { _ = shm.ShmUnlink(name) }()
	exists := func() bool {
		m, err := shm.Open(name, 0)
		if err == nil {
			_ = m.Close()
		}
		return err == nil
	}
	flag := filepath.Join(t.TempDir(), "flag")
	send := `printf '\033_Ga=T,f=24,s=4,v=4,q=2,t=s;%s\033\\' ` + `$(printf %s "$NAME" | base64 | tr -d '\n')`
	uid, conn := c.run(send+`; echo one; while ! [ -e "$FLAG" ]; do sleep 0.01; done; `+send+`; echo two; read x`,
		func(a *NewWindowArgs) { a.Env = append(a.Env, "NAME="+name, "FLAG="+flag) })
	read_until(t, conn, "one")
	// answered after the output was parsed
	c.list()
	if !exists() {
		t.Fatal("The shared memory was removed while a client is attached")
	}
	if err = c.Request("detach", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the shared memory to be removed", func() bool { return !exists() })
	conn, _ = c.attach(uid)
	if state := read_until(t, conn, "two"); !strings.Contains(state, "\x1b_G") {
		t.Fatalf("The image is not in the state: %#v", state)
	}
}

func TestDomainProtocol(t *testing.T) {
	d := run_daemon(t)
	// keeps the daemon running
	c := d.connect()
	raw := func(messages ...any) (ans []message) {
		conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: d.address.Path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(test_timeout))
		for _, m := range messages {
			data, ok := m.([]byte)
			if !ok {
				if data, err = encode_message(m); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = conn.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		_ = conn.CloseWrite()
		for {
			var m message
			if err := read_message(conn, &m); err != nil {
				return
			}
			ans = append(ans, m)
		}
	}
	hello := request{1, "hello", json.RawMessage(fmt.Sprintf(`{"version":%d,"from_the_future":1}`, protocol_version))}
	expect := func(got []message, codes ...error_code) {
		t.Helper()
		if len(got) != len(codes) {
			t.Fatalf("Expected %d responses, got: %+v", len(codes), got)
		}
		for i, m := range got {
			if code := codes[i]; (code == "") != (m.Error == nil) || (m.Error != nil && m.Error.Code != code) {
				t.Fatalf("Expected the error %#v, got: %+v", code, m)
			}
		}
	}
	expect(raw(request{Id: 1, Cmd: "list"}), err_bad_request)
	expect(raw(request{1, "hello", json.RawMessage(`{"version":1000}`)}), err_bad_version)
	// the connection is still usable after a request that fails
	expect(raw(hello, request{Id: 2, Cmd: "future"}, request{Id: 3, Cmd: "attach", Args: json.RawMessage(`{}`)}, request{Id: 4, Cmd: "list"}),
		"", err_unknown_command, err_bad_request, "")
	// too large
	expect(raw(hello, []byte{0xff, 0xff, 0xff, 0xff}), "")
	expect(raw(hello, []byte("\x00\x00\x00\x01{")), "")
	// something other than a socket for the window
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = r.Close(), w.Close() }()
	expect_code(t, c.Request("attach", AttachArgs{Uid: "x"}, nil, int(w.Fd())), err_bad_request)
	// the sockets of failed requests are closed
	conn, err := c.request_with_socket("attach", AttachArgs{Uid: "x"}, nil)
	expect_code(t, err, err_no_such_window)
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("The socket was not closed: %d %v", n, err)
	}
}

func TestDomainAddress(t *testing.T) {
	// must match test_domain_address
	home := t.TempDir()
	t.Setenv("HOME", home)
	for spec, want := range map[string]string{
		"": "local:", "local:": "local:", "local:a b": "local:a b", "unix:/a/../b": "unix:/b", "unix://a": "unix:/a", "unix:~/x": "unix:" + home + "/x",
		"ssh://h": "ssh://h", "ssh://h/": "ssh://h", "ssh://u@h:022/a%20b": "ssh://u@h:22/a%20b", "ssh://a%40b;fingerprint=x@h/w/": "ssh://a%40b@h/w",
		"ssh://u:p@h": "ssh://u%3Ap@h", "ssh://u@d@h": "ssh://u%40d@h", "ssh://[::1]:22/x": "ssh://[::1]:22/x",
		`ssh://h/~é   -J "a b"  `: `ssh://h/~%C3%A9 -J "a b"`,
		"podman://c":              "podman://c", "docker://u%3ag@a.b-c_1/a%20b/  --context x ": "docker://u%3Ag@a.b-c_1/a%20b --context x",
		"distrobox://c/x --root": "distrobox://c/x --root", "toolbox://c/x -v": "toolbox://c/x -v", "k8s://web-0/x -n y": "k8s://web-0/x -n y", "incus://u@s:c/x -q": "incus://u@s:c/x -q", "lxd://c": "lxd://c", `exec:a%20b  sudo x "a b" `: `exec:a%20b sudo x "a b"`, "exec: x": "exec: x",
	} {
		if a, err := ParseAddress(spec); err != nil || a.String() != want {
			t.Errorf("%#v was parsed as %v with error: %v", spec, a, err)
		}
	}
	for _, spec := range []string{
		"local", "x:y", "unix:", "unix:rel", "unix:/a\x00b", "unix:/\xff", "local:a\nb", "local:\xff", "unix:/" + strings.Repeat("a", 200), "local:" + strings.Repeat("a", 200),
		"tcp://h:1", "ssh:h", "ssh://", "ssh:///x", "ssh://@h", "ssh://u@", "ssh://-h", "ssh://h:", "ssh://h:0", "ssh://h:65536", "ssh://h:x", "ssh://::1",
		"ssh://[::1", "ssh://[::1]x", "ssh://h/%zz", "ssh://h/%0a", "ssh://h/%ff", `ssh://h -J "a`,
		"podman:c", "podman://", "podman://-c", "podman://c:1", "podman://@c", "podman://c d\x01", "docker://a@b@", "distrobox://u@c", "toolbox://u@c", "k8s://u@p", "incus://-u@c", "incus://a:b:c", "lxd://s:", "podman://s:c", `docker://c "a`,
		"exec:", "exec:x", `exec:x ""`, `exec:x "a`, "exec:%zz x", "exec:%0a x",
	} {
		if a, err := ParseAddress(spec); err == nil {
			t.Errorf("%#v was not refused: %v", spec, a)
		}
	}
	if a, err := ParseAddress("unix:@x"); (err == nil) != (runtime.GOOS == "linux") || (err == nil && a.String() != "unix:@x") {
		t.Errorf("Abstract socket parsed as %v with error: %v", a, err)
	}
	a, b := Address{Scheme: "local"}, Address{Scheme: "local", Name: "b"}
	if a.hash() == b.hash() || a.hash() != a.hash() {
		t.Error("The hashes of addresses are incorrect")
	}
}

// Containers can share the directory with the sockets with the computer they run on
func TestDomainContainerId(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	missing := filepath.Join(a, "missing")
	if q := container_id_for(a, []string{missing}); q != "" {
		t.Errorf("Not in a container but the id is: %s", q)
	}
	markers := []string{missing, b}
	if x, y := container_id_for(a, markers), container_id_for(b, markers); x == "" || x == y || x != container_id_for(a, markers) {
		t.Errorf("The ids of containers are incorrect: %#v %#v", x, y)
	}
	address := Address{Scheme: "local"}
	orig := container_id
	defer func() { container_id = orig }()
	container_id = func() string { return "" }
	outside := address.hash()
	container_id = func() string { return "x" }
	if outside == address.hash() {
		t.Error("The domain in a container is the same as the one outside it")
	}
}

func test_address(t *testing.T) Address {
	t.Helper()
	dir, err := os.MkdirTemp("", "kd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return Address{Scheme: "unix", Path: filepath.Join(dir, "s")}
}

func TestDomainListen(t *testing.T) {
	a := test_address(t)
	expect_files := func(want ...string) {
		t.Helper()
		entries, err := os.ReadDir(filepath.Dir(a.Path))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if fmt.Sprint(names) != fmt.Sprint(want) {
			t.Fatalf("Unexpected files: %v", names)
		}
	}
	l, err := listen(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = listen(a); err != err_already_running {
		t.Fatalf("Unexpected error: %v", err)
	}
	if st, err := os.Stat(a.Path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("Unexpected permissions: %v %v", st.Mode(), err)
	}
	accepts := func() {
		t.Helper()
		conn, err := net.Dial("unix", a.Path)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		if conn, err = l.accept(); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
	}
	accepts()
	// restored after something removes the files
	for _, paths := range [][]string{{a.Path}, {a.Path + ".lock"}, {a.Path, a.Path + ".lock"}} {
		for _, p := range paths {
			if err = os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
		l.restore_socket()
		expect_files("s", "s.lock")
		accepts()
		if _, err = listen(a); err != err_already_running {
			t.Fatalf("Unexpected error: %v", err)
		}
	}
	// but not when another daemon has taken over the path
	_ = os.Remove(a.Path)
	_ = os.Remove(a.Path + ".lock")
	l2, err := listen(a)
	if err != nil {
		t.Fatal(err)
	}
	l.restore_socket()
	l.close()
	l = l2
	accepts()
	l.close()
	expect_files()
	if _, err = l.accept(); err == nil {
		t.Fatal("accept() works after close()")
	}
	// a socket left behind by a crash is replaced
	s, err := net.ListenUnix("unix", &net.UnixAddr{Name: a.Path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	s.SetUnlinkOnClose(false)
	_ = s.Close()
	expect_files("s")
	if l, err = listen(a); err != nil {
		t.Fatal(err)
	}
	accepts()
	l.close()
	// but nothing else is
	if err = os.WriteFile(a.Path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = listen(a); err == nil {
		t.Fatal("A file was replaced")
	}
	expect_files("s")
}

func TestDomainAbstractSocket(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Only Linux has abstract sockets")
	}
	a := Address{Scheme: "unix", Path: fmt.Sprintf("@kitty-domain-test-%d", os.Getpid())}
	l, err := listen(a)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if _, err = listen(a); err != err_already_running {
		t.Fatalf("Unexpected error: %v", err)
	}
}

// Windows whose programs have ended do not keep the daemon running forever
func TestDomainForgetsEndedWindows(t *testing.T) {
	orig := keep_ended_windows_for
	keep_ended_windows_for = 10 * time.Millisecond
	t.Cleanup(func() { keep_ended_windows_for = orig })
	d := run_daemon(t)
	c := d.connect()
	_, conn := c.run("sleep 0.05; exit 1")
	_ = conn.Close()
	_ = c.Close()
	d.expect_exit()
}

// The daemon does not exit as soon as the process that started it disconnects
func TestDomainIdleTimeout(t *testing.T) {
	orig, orig_first := idle_timeout, first_client_timeout
	idle_timeout, first_client_timeout = time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { idle_timeout, first_client_timeout = orig, orig_first })
	d := run_daemon(t)
	d.daemon.mu.Lock()
	d.daemon.had_windows = false
	d.daemon.mu.Unlock()
	_ = d.connect().Close()
	// much longer than idle_timeout
	time.Sleep(20 * time.Millisecond)
	_ = d.connect().Close()
	d.expect_exit()
}

//kitty:race
func TestDomainLayouts(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	a, _ := c.run("read x")
	b, conn := c.run("read x; read x")
	set := func(c *test_client, id, layout string, uids ...string) error {
		return c.Request("set-layout", SetLayoutArgs{Group: "s", Layout: Layout{Id: id, Uids: uids, Layout: layout}}, nil)
	}
	expect := func(c *test_client, expected ...Layout) {
		t.Helper()
		var r GetLayoutsResult
		if err := c.Request("get-layouts", GetLayoutsArgs{"s"}, &r); err != nil {
			t.Fatal(err)
		}
		if !slices.EqualFunc(r.Layouts, expected, func(a, b Layout) bool {
			return a.Id == b.Id && a.Layout == b.Layout && slices.Equal(a.Uids, b.Uids)
		}) {
			t.Fatalf("Unexpected layouts: %+v", r.Layouts)
		}
	}
	must_set := func(c *test_client, id, layout string, uids ...string) {
		t.Helper()
		if err := set(c, id, layout, uids...); err != nil {
			t.Fatal(err)
		}
	}
	expect(c)
	must_set(c, "1", "first", a, b, "unknown")
	expect(c, Layout{"1", []string{a, b}, "first"})
	must_set(c, "1", "second", a, b)
	expect(c, Layout{"1", []string{a, b}, "second"})
	// a window is in only one layout
	must_set(c, "2", "other", b)
	expect(c, Layout{"1", []string{a}, "second"}, Layout{"2", []string{b}, "other"})
	must_set(c, "3", "moved", b)
	expect(c, Layout{"1", []string{a}, "second"}, Layout{"3", []string{b}, "moved"})
	must_set(c, "4", "nothing", "unknown")
	expect(c, Layout{"1", []string{a}, "second"}, Layout{"3", []string{b}, "moved"})
	expect_code(t, set(c, "", "x", a), err_bad_request)
	expect_code(t, set(c, "5", strings.Repeat("x", max_layout_size+1), a), err_bad_request)
	if err := c.Request("set-layout", SetLayoutArgs{Group: "none", Layout: Layout{Id: "1"}}, nil); err != nil {
		t.Fatal(err)
	}

	// only the client that controls the group can change them
	other := d.connect()
	expect_code(t, set(other, "1", "third", a), err_controlled_elsewhere)
	if err := c.Request("kill", WindowArgs{a}, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the window to be removed", func() bool { return len(c.list()[0].Windows) == 1 })
	expect(c, Layout{"3", []string{b}, "moved"})
	// they are kept after detaching, also when the last one is sent after that
	_ = conn.Close()
	eventually(t, "control to be released", func() bool { return c.list()[0].ControlledBy == 0 })
	must_set(c, "3", "final", b)
	_ = c.Close()
	expect(other, Layout{"3", []string{b}, "final"})
}
