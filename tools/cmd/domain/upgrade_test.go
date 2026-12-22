// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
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
	busy, bconn := c.run(fmt.Sprintf(`stty raw -echo </dev/tty; echo ready; until [ -e "%s" ]; do sleep 0.01; done; echo a$(wc -c)b; echo c$(head -c %d </dev/tty | wc -c)d; read x </dev/tty`, marker, amount), func(a *NewWindowArgs) {
		a.Stdin = make([]byte, amount)
		a.Session = "busy"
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
	exec_with_fds = func(exe string, argv []string, f []int) error {
		fds = f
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
	if len(fds) != 6 { // socket, lock, two ptys, a pipe and the state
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
		a.Terminal = TerminalInfo{DA1: "?1c", Colors: map[string]*uint32{"1": &red, "2": &red, "cursor": nil}}
		a.UnmodifiedArgv = []string{"orig"}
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
	ended, econn := c.run("echo final; read x; exit 7")
	read_until(t, econn, "final")
	if err := c.Request("detach", WindowArgs{ended}, nil); err != nil {
		t.Fatal(err)
	}
	d.find_window(ended).write_input([]byte("\n"))
	eventually(t, "the program to end", d.find_window(ended).has_ended)
	if err := c.Request("set-layout", SetLayoutArgs{Session: "s", Layout: Layout{Id: "1", Uids: []string{running, ended}, Layout: "x"}}, nil); err != nil {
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
	if err = restored.restore(state); err != nil {
		t.Fatal(err)
	}
	s := restored.sessions["s"]
	if !reflect.DeepEqual(s.layouts, x.sessions["s"].layouts) || len(s.windows) != 2 {
		t.Errorf("Unexpected session: %+v", s)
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
		if x, y := a.screen.WriteState(), b.screen.WriteState(); x != y {
			t.Errorf("The screen changed from: %#v to: %#v", x, y)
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
		a.mu.Unlock()
	}
	if w := d.find_window(running); w.host.title != "two" || string(w.parser.Unfinished()) != "\x1b[4" || *w.host.terminal.Colors["2"] != blue || *w.host.terminal.Colors["1"] != red {
		t.Errorf("Unexpected window: %+v", w.host)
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
