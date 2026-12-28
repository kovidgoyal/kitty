// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var _ = fmt.Print

// The end of a program is not lost when the client is gone without the daemon knowing it yet
//
//kitty:race
func TestDomainUnacknowledgedExit(t *testing.T) {
	d := run_daemon(t)
	acknowledges := func(h *HelloArgs) { h.AcknowledgesExits = true }
	c, other := d.connect(acknowledges), d.connect()
	want := func(uid string) string { return fmt.Sprintf(`exited{"uid":"%s","exit_status":7}`, uid) }
	run := func() string {
		t.Helper()
		uid, conn := c.run(`read x; echo last words; exit 7`)
		write(t, conn, "\r")
		if e := c.next_event(); e != want(uid) {
			t.Fatalf("Unexpected event: %s", e)
		}
		return uid
	}
	uid := run()
	if err := other.Request("acknowledge-exit", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	if s := other.list(); len(s) != 1 || s[0].ControlledBy != 0 || s[0].Windows[0].ExitStatus == nil {
		t.Fatalf("The window was not kept: %+v", s)
	}
	for range 2 {
		if err := c.Request("acknowledge-exit", WindowArgs{uid}, nil); err != nil {
			t.Fatal(err)
		}
		if s := other.list(); len(s) != 0 {
			t.Fatalf("The window was not removed: %+v", s)
		}
	}
	uid = run()
	_ = c.Close()
	conn, r := other.attach(uid)
	if data, err := io.ReadAll(conn); err != nil || r.ExitStatus == nil || *r.ExitStatus != 7 || !strings.Contains(string(data), "last words") {
		t.Fatalf("Unexpected final state: %#v error: %v result: %+v", string(data), err, r)
	}
}

func TestDomainKillUnlessControlledElsewhere(t *testing.T) {
	d := run_daemon(t)
	a, b := d.connect(), d.connect()
	uid, conn := a.run("exec sleep 100")
	args := KillArgs{uid, true}
	expect_code(t, b.Request("kill", args, nil), err_controlled_elsewhere)
	_ = conn.Close()
	eventually(t, "control to be released", func() bool { return b.list()[0].ControlledBy == 0 })
	if err := b.Request("kill", args, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the window to be removed", func() bool { return len(b.list()) == 0 })
}

// The last input arrives, whatever the order in which connections are closed
//
//kitty:race
func TestDomainLastInput(t *testing.T) {
	m := new_mux_pair(t, default_keepalive)
	big := strings.Repeat("x", 128*1024)
	conns := []io.Reader{}
	for i := range 20 {
		client, daemon := m.open()
		conns = append(conns, daemon)
		write(t, client, big)
		write(t, client, "the end")
		if i%2 == 0 {
			_ = client.Close()
		}
	}
	_ = m.client.Close()
	for _, c := range conns {
		if data, err := io.ReadAll(c); err != nil || string(data) != big+"the end" {
			t.Fatalf("Only %d bytes were received with error: %v", len(data), err)
		}
	}
	m.close()

	d := run_daemon(t)
	dir := t.TempDir()
	for i := range 10 {
		c := d.connect()
		path := filepath.Join(dir, fmt.Sprint(i))
		_, conn := c.run("read x; echo $x > " + path)
		write(t, conn, "typed\r")
		_ = c.Close() // conn is still open
		eventually(t, "the last input", func() bool {
			data, _ := os.ReadFile(path)
			return string(data) == "typed\n"
		})
		expect_no_error_reading(t, conn)
	}
}

func expect_no_error_reading(t *testing.T, conn io.Reader) {
	t.Helper()
	if _, err := io.ReadAll(conn); err != nil {
		t.Fatal(err)
	}
}

func TestDomainProcessInfoSize(t *testing.T) {
	small := ProcessInfo{Pid: 1, Cmdline: []string{"small"}, Cwd: "/"}
	long := ProcessInfo{Pid: 2, Cmdline: []string{"long", strings.Repeat("x", max_cmdline_size)}, Cwd: "/"}
	medium := ProcessInfo{Pid: 3, Cmdline: []string{"medium", strings.Repeat("x", max_cmdline_size/2)}, Cwd: "/"}
	r := new_process_reader()
	r.describe = func(pid int) (ans ProcessInfo) {
		switch pid {
		case 1:
			ans = small
		case 2:
			ans = long
		default:
			ans = medium
		}
		ans.Pid = pid
		return
	}
	pids := make([]int, 100)
	for i := range pids {
		pids[i] = 100 + i
	}
	p := process_info_event{Root: r.read(1), Foreground: r.read_newest([]int{3, 2, 1}), Background: r.read_newest(pids)}
	f := p.Foreground
	if len(p.Root.Cmdline) != 1 || len(f) != 3 || len(f[0].Cmdline) != 2 || f[1].Cmdline != nil || f[1].Cwd != "/" || len(f[2].Cmdline) != 1 {
		t.Fatal("The wrong command lines were removed")
	}
	if n := len(p.Background); p.Background[n-1].Pid != 199 || len(p.Background[n-1].Cmdline) != 2 {
		t.Fatal("The newest process was not kept")
	}
	if data, err := json.Marshal(p); err != nil || len(data) > max_process_info_size+4096 {
		t.Fatalf("The size is: %d error: %v", len(data), err)
	}
	// what is not kept is limited as well
	r = new_process_reader()
	num_read := 0
	r.describe = func(pid int) ProcessInfo { num_read++; return long }
	r.read_newest(make([]int, 1000))
	if num_read > 16*max_process_info_size/max_cmdline_size {
		t.Fatalf("Too many processes were read: %d", num_read)
	}
}

func TestDomainSingleImage(t *testing.T) {
	file, other := image_command("a=T,t=f,f=100", "/some/file"), image_command("a=T,f=100", "data")
	for data, want := range map[string]int{
		"text": 4, "": 0, other + other: 2 * len(other),
		file + file + "text": len(file), "text" + other + file + file: 4 + len(other),
		file[:len(file)-1]: len(file) - 1, "\x1b_Gt=f": 6,
	} {
		if got := size_with_single_image([]byte(data)); got != want {
			t.Errorf("Unexpected size for %#v: %d != %d", data, got, want)
		}
	}
	// a client that does not read, so nothing more is read from the program
	path := filepath.Join(t.TempDir(), "large")
	noise := make([]byte, 4*1024*1024)
	for i, x := uint32(0), uint32(1); i < uint32(len(noise)); i++ {
		x = x*1664525 + 1013904223
		noise[i] = byte(x >> 24)
	}
	if err := os.WriteFile(path, noise, 0o600); err != nil {
		t.Fatal(err)
	}
	commands := filepath.Join(t.TempDir(), "commands")
	if err := os.WriteFile(commands, []byte(strings.Repeat(image_command("a=t,t=f,f=32,s=1024,v=1024,q=2", path), 50)), 0o600); err != nil {
		t.Fatal(err)
	}
	d := run_daemon(t)
	c := d.connect(func(h *HelloArgs) { h.InlineImages = true })
	uid, _ := c.run("cat " + commands + "; read x")
	w := d.find_window(uid)
	out := w.attached.out
	eventually(t, "the first image to be sent", func() bool {
		out.mu.Lock()
		defer out.mu.Unlock()
		return out.writing // in addition to this, one more can be pending
	})
	time.Sleep(20 * time.Millisecond)
	if n := out.num_pending(); n > 2*len(noise) {
		t.Fatalf("Too much data is pending: %d", n)
	}
}

func TestDomainUnrelatedLockFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Cargo.lock")
	for _, text := range []string{"version = 3\n", `{"packages": {}}`} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if l, err := listen(Address{Scheme: "unix", Path: filepath.Join(dir, "Cargo")}); err == nil {
			l.close()
			t.Fatal("An unrelated lock file was used")
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != text {
			t.Fatalf("The unrelated file was changed: %#v error: %v", string(data), err)
		}
	}
}

func TestDomainConnectorErrors(t *testing.T) {
	ours, control := unix_pair(t)
	prompt, theirs := unix_pair(t)
	k := &kitty_connector{control: control, prompt: new_output(theirs), is_interactive: true}
	defer k.prompt.close()
	flood := []byte(strings.Repeat("flood\n", 1000))
	for range 1000 {
		k.on_errors(flood)
	}
	k.on_errors([]byte("reason\n"))
	if n := k.prompt.num_pending(); n > 0 || len(k.early_errors) > max_early_errors {
		t.Fatalf("Too much is kept before there is a prompt: %d and %d", n, len(k.early_errors))
	}
	k.on_terminal_output([]byte("Password: "))
	if got := read_until(t, prompt, "Password: "); !strings.HasSuffix(got, "\r\nreason\r\nPassword: ") {
		t.Fatalf("Unexpected prompt: %#v", got)
	}
	for range 1000 {
		k.on_errors(flood)
	}
	if n := k.prompt.num_pending(); n > 2*max_pending_prompt {
		t.Fatalf("Too much is pending: %d", n)
	}
	_ = ours.Close()
	for msg, want := range map[string]bool{"me@host: Permission denied (publickey).": true, "Connection refused": false} {
		if is_login_failure(msg) != want {
			t.Errorf("Wrong result for: %s", msg)
		}
	}
}

// The exit status is collected even if no SIGCHLD is received
func TestDomainExitStatusWithoutSignal(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 3")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	d := new_daemon(Address{}, nil)
	defer d.idle_timer.Stop()
	w := &window{d: d, pid: cmd.Process.Pid, child_exited: make(chan struct{}), exit_status: unknown_status}
	d.children[w.pid] = w
	_ = cmd.Process.Release()
	w.wait_for_exit_status()
	if s := w.current_exit_status(); s != 3 {
		t.Fatalf("Unexpected exit status: %d", s)
	}
}
