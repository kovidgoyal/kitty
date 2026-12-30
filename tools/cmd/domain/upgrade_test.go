// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

func write_script(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kitten")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+text+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// Everything continues to work when the daemon cannot be replaced. Actually
// replacing it is tested by test_domain_upgrade, as it cannot be done to this process.
//
//kitty:race
func TestDomainUpgradeFailure(t *testing.T) {
	d := run_daemon(t)
	c, other := d.connect(), d.connect()
	attached, conn := c.run("echo ready; while read x; do echo got $x; done")
	read_until(t, conn, "ready")
	// more input than the terminal and the pipe have space for
	marker := filepath.Join(t.TempDir(), "marker")
	const amount = 1024 * 1024
	busy, bconn := c.run(fmt.Sprintf(`stty raw -echo </dev/tty; echo ready; until [ -e "%s" ]; do sleep 0.01; done; echo a$(wc -c | tr -d ' ')b; echo c$(head -c %d </dev/tty | wc -c | tr -d ' ')d; read x </dev/tty`, marker, amount), func(a *NewWindowArgs) {
		a.Stdin = make([]byte, amount)
		a.Group = "busy"
	})
	read_until(t, bconn, "ready")
	written := make(chan error, 1)
	go func() {
		_, err := bconn.Write(make([]byte, amount))
		written <- err
	}()
	w := d.find_window(busy)
	eventually(t, "the input to be blocked", func() bool {
		if w.input_mutex.TryLock() {
			w.input_mutex.Unlock()
			return false
		}
		return true
	})

	upgrade := func(exe string, only_if_convenient bool, version [3]int) error {
		return other.Request("upgrade", UpgradeArgs{Exe: exe, KittyVersion: version, OnlyIfConvenient: only_if_convenient}, nil)
	}
	newer := own_version
	newer[2]++
	expect_code(t, upgrade("kitten", false, newer), err_bad_request)
	expect_code(t, upgrade("/kitten", true, newer), err_not_convenient) // there are two clients
	if a := d.find_window(attached); !a.is_attached() {
		t.Fatal("The window was detached for no reason")
	}
	bad := write_script(t, "echo it is broken >&2; exit 1")
	if err := upgrade(bad, false, newer); err == nil || !strings.Contains(err.Error(), "it is broken") {
		t.Fatalf("Unexpected error: %v", err)
	}
	args := filepath.Join(t.TempDir(), "args")
	// exec() fails after the check succeeds
	orig := exec_with_fds
	defer func() { exec_with_fds = orig }()
	var fds []int
	rc_client := d.connect()
	_, rc_path, _ := rc_client.run_with_rc()
	program := rc_dial(t, rc_path)
	write(t, program, rc_frame("{}"))
	rc_client.next_rc_event()
	exec_with_fds = func(exe string, argv []string, f []int) error {
		fds = f
		if got, err := io.ReadAll(program); err != nil || !strings.Contains(string(got), rc_error_kitty_disappeared) {
			t.Errorf("The program was not told that there is no response: %#v %v", string(got), err)
		}
		return errors.New("no exec")
	}
	good := write_script(t, fmt.Sprintf(`echo "$@" > '%s'`, args))
	if err := upgrade(good, false, newer); err != nil && !is_eof(err) {
		if pe, ok := errors.AsType[*ProtocolError](err); ok {
			t.Fatal(pe) // clients are disconnected by then
		}
	}
	eventually(t, "the check", func() bool { _, err := os.Stat(args); return err == nil })
	if raw, err := os.ReadFile(args); err != nil || strings.TrimSpace(string(raw)) != "domain serve --check-restore --restore-from=3 -- "+d.address.String() {
		t.Fatalf("The check was run with: %s and error: %v", raw, err)
	}

	c = d.connect()
	if len(fds) != 10 { // socket, lock, three ptys, three remote control sockets, a pipe and the state
		t.Fatalf("Unexpected file descriptors: %v", fds)
	}
	conn, _ = c.attach(attached)
	read_until(t, conn, "ready")
	write(t, conn, "again\n")
	read_until(t, conn, "got again")
	// Nothing was lost, except for what had not been read from the client when it was detached
	<-written
	bconn, _ = c.attach(busy)
	go func() { _, _ = bconn.Write(make([]byte, amount)) }()
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	read_until(t, bconn, fmt.Sprintf("a%db", amount))
	read_until(t, bconn, fmt.Sprintf("c%dd", amount))
}

//kitty:race
func TestDomainRestore(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	red, blue := uint32(0xff0000), uint32(0xff)
	args := func(a *NewWindowArgs) {
		a.Terminal = TerminalInfo{DA1: "?1c", Colors: map[string]*uint32{"1": &red, "2": &red, "cursor": nil}, Protocols: []string{"x"},
			HardenGraphicsProtocol: new(false)}
		a.UnmodifiedArgv = []string{"orig"}
		// so that lines are moved into the pager history
		a.Scrollback, a.PagerHistorySize = 10, 4096
	}
	// ends in the middle of an escape code
	running, conn := c.run(`i=0; while [ $i -lt 20 ]; do i=$((i+1)); echo "line $i"; done; printf '\033]2;one\a\033[22t\033]2;two\a\033[31mred\033[4'; read x`, args)
	read_until(t, conn, "\x1b[4")
	if err := c.Request("set-terminal", SetTerminalArgs{running, TerminalInfo{ColorScheme: "?997;1n", Colors: map[string]*uint32{"2": &blue}}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Request("resize", ResizeArgs{Uid: running, Size: WindowSize{Columns: 30, Lines: 7}}, nil); err != nil {
		t.Fatal(err)
	}
	// The unfinished upload of a frame to the screen that is not in use can
	// only be restored with private commands
	ended, econn := c.run(`printf '\033_Ga=t,f=24,s=1,v=1,i=1,q=2;AAAA\033\\\033_Ga=f,i=1,f=24,s=1,v=1,m=1,q=2;AA\033\\\033[?1049h'; echo final; read x; exit 7`, args)
	read_until(t, econn, "final")
	if err := c.Request("detach", WindowArgs{ended}, nil); err != nil {
		t.Fatal(err)
	}
	d.find_window(ended).write_input([]byte("\n"))
	eventually(t, "the program to end", d.find_window(ended).has_ended)
	if err := c.Request("set-layout", SetLayoutArgs{Group: "s", Layout: Layout{Id: "1", Uids: []string{running, ended}, Layout: "x"}}, nil); err != nil {
		t.Fatal(err)
	}

	x := d.daemon
	x.mu.Lock()
	resume := x.pause()
	state, _, err := x.state()
	resume()
	x.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	f, err := create_state_file()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err = json.NewEncoder(f).Encode(state); err != nil {
		t.Fatal(err)
	}
	if _, err = read_daemon_state(Address{Scheme: "local"}, f); err == nil {
		t.Error("The state of another domain was used")
	}
	// it can be read more than once
	if state, err = read_daemon_state(d.address, f); err != nil {
		t.Fatal(err)
	}
	restored := new_daemon(d.address, nil)
	// the screens are used here without locking them
	restored.compressor.delay = time.Hour
	if err = restored.restore(state); err != nil {
		t.Fatal(err)
	}
	s := restored.groups["s"]
	// the daemon is still running, and removes its windows when the test ends
	x.mu.Lock()
	same_layouts := reflect.DeepEqual(s.layouts, x.groups["s"].layouts)
	public_key := x.groups["s"].rc_keys.public
	x.mu.Unlock()
	if !same_layouts || len(s.windows) != 2 {
		t.Errorf("Unexpected group: %+v", s)
	}
	if q := slices.Collect(maps.Keys(restored.children)); len(q) != 1 || q[0] != d.find_window(running).pid {
		t.Errorf("Unexpected children: %v", q)
	}
	for _, uid := range []string{running, ended} {
		a, b := d.find_window(uid), (*window)(nil)
		if b, err = restored.find_window(uid); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		// the running program was given new terminal info, without any protocols
		if q := utils.IfElse(uid == ended, []string{"x"}, nil); !slices.Equal(b.host.terminal.Protocols, q) {
			t.Errorf("Unexpected protocols: %v", b.host.terminal.Protocols)
		}
		// nor whether to block unverified images, which means that they are blocked
		if q := b.screen.ImageFilePolicy.RequireVerified; q != (uid == running) {
			t.Errorf("Unexpected blocking of unverified images: %v", q)
		}
		if (uid == running) != (a.rc_socket != nil) {
			t.Errorf("Unexpected socket for remote control: %v", a.rc_socket)
		}
		x, y := a.screen.WriteState(test_token), b.screen.WriteState(test_token)
		// the handles are random
		if x, y = without_handles(x), without_handles(y); x != y {
			t.Errorf("The screen changed from: %#v to: %#v", x, y)
		}
		if uid == ended && !strings.Contains(x, private_command_start+test_token+"|c|") {
			t.Errorf("There is no private command in the state: %#v", x)
		}
		// only the line endings differ for a screen that was resized
		text := func(w *window) string {
			return strings.ReplaceAll(string(w.screen.ScrollbackPagerHistory(false)), "\r", "")
		}
		if x, y := text(a), text(b); x != y || (uid == running && x == "") {
			t.Errorf("The pager history changed from: %#v to: %#v", x, y)
		}
		if x, y := string(a.parser.Unfinished()), string(b.parser.Unfinished()); x != y {
			t.Errorf("The unfinished escape code changed from: %#v to: %#v", x, y)
		}
		if a.host.title != b.host.title || !slices.Equal(a.host.title_stack, b.host.title_stack) || !reflect.DeepEqual(a.host.terminal, b.host.terminal) {
			t.Errorf("The terminal changed from: %+v to: %+v", a.host, b.host)
		}
		if a.size != b.size || a.pid != b.pid || a.ended != b.ended || a.initial_termios != b.initial_termios ||
			a.current_exit_status() != b.current_exit_status() || !reflect.DeepEqual(a.args, b.args) {
			t.Errorf("The window changed from: %+v to: %+v", a.args, b.args)
		}
		// after restoring, the output of programs cannot use private commands.
		// CAN ends the unfinished escape code.
		b.parse([]byte("\x18" + private_command_start + restore_image_command_token + "|b0000000000000000|s=1,v=1,i=7,f=24" + string_terminator))
		if strings.Contains(b.screen.WriteState(test_token), "i=7") {
			t.Error("The token used for restoring is still accepted")
		}
		a.mu.Unlock()
	}
	if w := d.find_window(running); w.host.title != "two" || string(w.parser.Unfinished()) != "\x1b[4" || *w.host.terminal.Colors["2"] != blue || *w.host.terminal.Colors["1"] != red {
		t.Errorf("Unexpected window: %+v", w.host)
	}
	if s.rc_keys.public != public_key || state.Groups[0].Windows[0].RemoteControl == nil || !state.Groups[0].Windows[0].RemoteControl.Exists {
		t.Errorf("Remote control was not restored: %+v", state.Groups[0].Windows[0].RemoteControl)
	}
	if len(state.Fds) != 4 { // socket, lock, pty and the socket for remote control
		t.Errorf("Unexpected file descriptors: %v", state.Fds)
	}
	state.Format++
	if err = f.Truncate(0); err == nil {
		if _, err = f.Seek(0, 0); err == nil {
			err = json.NewEncoder(f).Encode(state)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = read_daemon_state(d.address, f); err == nil {
		t.Error("A state with an unknown format was used")
	}
}

// States written by other versions of kitty. The first one must never be changed, as daemons that write it can be running.
func TestDomainStateCompatibility(t *testing.T) {
	read := func(text string) (*daemon_state, error) {
		t.Helper()
		f, err := os.Create(filepath.Join(t.TempDir(), "state"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err = f.WriteString(text); err != nil {
			t.Fatal(err)
		}
		return read_daemon_state(Address{Scheme: "local", Name: "x"}, f)
	}
	const oldest = `{"format":2,"fds":[7,8,9],"address":"local:x","upgrades":1,"socket_fd":7,"socket_exists":true,"lock_fd":8,"is_registered":false,` +
		`"relays":null,"groups":[{"name":"default","layouts":[{"id":"1","uids":["A"],"layout":"{}"}],"windows":[{"uid":"A","pid":12345,"exit_status":null,` +
		`"args":{"group":"default","argv":["sh"],"env":["A=B"],"cwd":"/","size":{"lines":5,"columns":40,"width":400,"height":100},"scrollback":100,` +
		`"close_on_child_death":false,"terminal":{"da1":"?62;c"},"take_control":false},"had_stdin":false,"terminal":{"da1":"?62;c","colors":{"1":255}},` +
		`"size":{"lines":5,"columns":40,"width":400,"height":100},"master_fd":9,"termios":{},"unwritten":"eA==","stdin_fd":-1,"stdin":null,` +
		`"screen":"aGVsbG8=","broken":false,"killed":false}]}],"orphans":null}`
	// a newer daemon that has additional features
	newer := strings.NewReplacer(`{"format":2,"fds":[7,8,9]`, `{"future":{"a":[1]},"format":2,"fds":[7,8,9,10]`, `"uid":"A",`, `"uid":"A","future_fd":10,`,
		`"da1":`, `"future":true,"da1":`, `"id":"1"`, `"id":"1","future":1`).Replace(oldest)
	if strings.Count(newer, "future") != 5 {
		t.Fatal(newer)
	}
	for _, text := range []string{oldest, newer} {
		state, err := read(text)
		if err != nil {
			t.Fatal(err)
		}
		d := new_daemon(Address{Scheme: "local", Name: "x"}, nil)
		if err = d.restore(state); err != nil {
			t.Fatal(err)
		}
		w, err := d.find_window("A")
		if err != nil {
			t.Fatal(err)
		}
		if w.pid != 12345 || !strings.Contains(w.screen.WriteState(test_token), "hello") || string(w.unwritten) != "x" || w.group.name != "default" || len(w.group.layouts) != 1 ||
			*w.host.terminal.Colors["1"] != 255 || w.args.Argv[0] != "sh" || w.has_ended() {
			t.Fatalf("Unexpected window: %+v", w)
		}
		w.screen.Close()
	}
	for text, want := range map[string]string{
		`{"format":2,"address":"local:x","requires":["the-future"]}`: "the-future",
		`{"format":999,"address":"local:x","groups":"changed"}`:      "format 999",
		`{"format":1,"address":"local:x"}`:                           "format 1",
		`{"address":"local:x"}`:                                      "no format",
		`{"format":2,"address":"local:x","groups":1}`:                "groups",
	} {
		if _, err := read(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Unexpected error for %s: %v", text, err)
		}
	}

	// unknown file descriptors are not kept
	known, unknown := unix_pair(t)
	fds := []int{}
	for _, x := range []*net.UnixConn{known, unknown} {
		f, err := x.File()
		if err != nil {
			t.Fatal(err)
		}
		fd, err := unix.Dup(int(f.Fd()))
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		fds = append(fds, fd)
	}
	// its number can be used again by something else once it is closed
	var before, after unix.Stat_t
	if err := unix.Fstat(fds[1], &before); err != nil {
		t.Fatal(err)
	}
	state := daemon_state{Fds: fds, SocketFd: fds[0], LockFd: -1}
	state.close_unknown_fds()
	if _, err := unix.FcntlInt(uintptr(fds[0]), unix.F_GETFD, 0); err != nil {
		t.Errorf("A known file descriptor was closed: %v", err)
	}
	if err := unix.Fstat(fds[1], &after); err == nil && after.Ino == before.Ino {
		t.Error("An unknown file descriptor was not closed")
	}
	_ = unix.Close(fds[0])
}

// Input is not lost when clients detach right after sending it
//
//kitty:race
func TestDomainInputBeforeDetaching(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	for range 10 {
		uid, conn := c.run("echo ready; read x; printf '\\033]2;got it\\a'; read x")
		read_until(t, conn, "ready")
		write(t, conn, "\n")
		_ = conn.Close()
		eventually(t, "the input", func() bool {
			w := d.find_window(uid)
			w.mu.Lock()
			defer w.mu.Unlock()
			return w.host.title == "got it"
		})
	}
}

// When a newer client connects the daemon is replaced only if nothing else uses it
//
//kitty:race
func TestDomainUpgradeWhenConvenient(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	if c.Daemon.KittyVersion != own_version || c.Daemon.Upgrades != 0 {
		t.Fatalf("Unexpected daemon: %+v", c.Daemon)
	}
	uid, conn := c.run("echo ready; read x")
	read_until(t, conn, "ready")
	orig := exec_with_fds
	defer func() { exec_with_fds = orig }()
	replaced := make(chan string, 1)
	exec_with_fds = func(exe string, argv []string, fds []int) error {
		replaced <- exe
		return errors.New("no exec")
	}
	good := write_script(t, "exit 0")
	older, newer := own_version, own_version
	older[1]--
	newer[1]++
	for _, version := range [][3]int{older, own_version} {
		expect_code(t, c.Request("upgrade", UpgradeArgs{Exe: good, KittyVersion: version, OnlyIfConvenient: true}, nil), err_not_convenient)
	}
	if !d.find_window(uid).is_attached() {
		t.Fatal("The window was detached for no reason")
	}
	_ = c.Close()
	eventually(t, "the client to be gone", func() bool {
		d.daemon.mu.Lock()
		defer d.daemon.mu.Unlock()
		return len(d.daemon.clients) == 0
	})
	// without the hello command, as when the version of the protocol is different
	raw, err := dial(d.address)
	if err != nil {
		t.Fatal(err)
	}
	q := &Client{conn: raw}
	defer func() { _ = q.Close() }()
	_ = q.Request("upgrade", UpgradeArgs{Exe: good, KittyVersion: newer, OnlyIfConvenient: true}, nil)
	select {
	case exe := <-replaced:
		if exe != good {
			t.Fatalf("Replaced with: %s", exe)
		}
	case <-time.After(test_timeout):
		t.Fatal("The daemon was not replaced")
	}
}
