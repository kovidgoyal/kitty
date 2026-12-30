// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

func read_only(a *AttachArgs) { a.ReadOnly = true }

//kitty:race
func TestDomainReadOnly(t *testing.T) {
	d := run_daemon(t)
	a, b := d.connect(), d.connect()
	uid, conn := a.run(`stty -echo; echo one; while read x; do echo "got:$x"; done; exit 3`)
	read_until(t, conn, "one")

	// sees the output, has no effect on the window
	viewer, r := b.attach(uid, read_only, func(a *AttachArgs) { a.Size = WindowSize{Columns: 7, Lines: 3} })
	if r.Size == nil || *r.Size != test_size || r.StateSize == 0 {
		t.Fatalf("Unexpected result: %#v", r)
	}
	read_until(t, viewer, "one")
	write(t, viewer, "bad\n")
	write(t, conn, "good\n")
	if q := read_until(t, viewer, "got:good"); strings.Contains(q, "bad") {
		t.Fatalf("The input of a viewer was used: %#v", q)
	}
	read_until(t, conn, "got:good")
	expect_code(t, b.Request("resize", ResizeArgs{Uid: uid, Size: test_size}, nil), err_controlled_elsewhere)
	if s := a.list()[0]; s.ControlledBy == 0 || !s.Windows[0].Attached || s.Windows[0].Viewers != 1 {
		t.Fatalf("Unexpected group: %#v", s)
	}
	eventually(t, "the processes to be sent to the viewer", func() bool {
		_ = b.list()
		return b.processes.Uid == uid
	})

	// has to attach again when the size changes
	new_size := WindowSize{Columns: 20, Lines: 4}
	if err := a.Request("resize", ResizeArgs{Uid: uid, Size: new_size}, nil); err != nil {
		t.Fatal(err)
	}
	expect_closed_soon(t, viewer)
	viewer, r = b.attach(uid, read_only)
	if *r.Size != new_size {
		t.Fatalf("Unexpected size: %#v", r.Size)
	}
	read_until(t, viewer, "got:good")

	// attaching again replaces the previous attachment
	viewer2, _ := b.attach(uid, read_only)
	expect_closed_soon(t, viewer)
	read_until(t, viewer2, "got:good")
	if err := b.Request("detach", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	expect_closed_soon(t, viewer2)
	expect_code(t, b.Request("detach", WindowArgs{uid}, nil), err_controlled_elsewhere)

	// changing places
	viewer, _ = b.attach(uid, read_only)
	read_until(t, viewer, "got:good")
	conn2, _ := b.attach(uid, func(a *AttachArgs) { a.TakeControl, a.Size = true, new_size })
	expect_closed_soon(t, viewer)
	expect_closed_soon(t, conn)
	if e := a.next_event(); e != `control-lost{"group":"s"}` {
		t.Fatalf("Unexpected event: %s", e)
	}
	viewer, _ = a.attach(uid, read_only)
	write(t, conn2, "two\n")
	read_until(t, conn2, "got:two")
	read_until(t, viewer, "got:two")

	// without a controller the viewer remains
	_ = conn2.Close()
	eventually(t, "control to be released", func() bool { return a.list()[0].ControlledBy == 0 })
	conn2, _ = b.attach(uid, func(a *AttachArgs) { a.Size = new_size })
	write(t, conn2, "three\n")
	read_until(t, viewer, "got:three")
	write(t, conn2, "\x04")
	want := fmt.Sprintf(`exited{"uid":"%s","exit_status":3}`, uid)
	for _, c := range []*test_client{a, b} {
		if e := c.next_event(); e != want {
			t.Fatalf("Unexpected event: %s", e)
		}
	}
	expect_closed_soon(t, viewer)
}

//kitty:race
func TestDomainReadOnlyWithoutController(t *testing.T) {
	d := run_daemon(t)
	a, b := d.connect(), d.connect()
	uid, conn := a.run(`stty -echo; printf '\033[6n'; echo ready; read x; echo done; exit 4`)
	read_until(t, conn, "ready")
	viewer, _ := b.attach(uid, read_only)
	read_until(t, viewer, "ready")
	_ = conn.Close()
	eventually(t, "control to be released", func() bool { return a.list()[0].ControlledBy == 0 })
	d.find_window(uid).write_input([]byte("\n"))
	read_until(t, viewer, "done")
	expect_closed_soon(t, viewer)
	// kept for a client to show how it ended, which is also possible without control
	eventually(t, "the program to end", func() bool { return a.list()[0].Windows[0].ExitStatus != nil })
	viewer, r := b.attach(uid, read_only)
	if r.ExitStatus == nil || *r.ExitStatus != 4 || !r.CanRunAgain {
		t.Fatalf("Unexpected result: %#v", r)
	}
	read_until(t, viewer, "done")
	expect_closed_soon(t, viewer)
	if len(b.events) > 0 {
		t.Fatalf("Unexpected events: %v", b.events)
	}
}

// A viewer that does not read must not delay the program, and gets the final state once it reads
//
//kitty:race
func TestDomainSlowViewer(t *testing.T) {
	d := run_daemon(t)
	a, b := d.connect(), d.connect()
	uid, conn := a.run(`stty -echo; echo ready; read x; i=0; while [ $i -lt 60 ]; do printf '%065536d\n' $i; i=$((i+1)); done; printf 'fin\033]2;unfinished'; read x`)
	read_until(t, conn, "ready")
	viewer, _ := b.attach(uid, read_only)
	write(t, conn, "\n")
	read_until(t, conn, "unfinished")
	out := read_until(t, viewer, "unfinished")
	if n := strings.Count(out, "\x1bc"); n != 2 {
		t.Fatalf("The state was sent %d times", n)
	}
	if max_size := 60 * 65536; len(out) >= max_size {
		t.Fatalf("The viewer was sent all %d bytes", len(out))
	}
	write(t, conn, "\n")
	expect_closed_soon(t, viewer)
}

// Files are gone by the time a viewer could read them
//
//kitty:race
func TestDomainReadOnlyImages(t *testing.T) {
	d := run_daemon(t)
	a, b := d.connect(), d.connect()
	path := filepath.Join(filepath.Dir(d.address.Path), "tty-graphics-protocol-x")
	if err := os.WriteFile(path, []byte("abcabcabcabc"), 0o600); err != nil {
		t.Fatal(err)
	}
	encode := base64.StdEncoding.EncodeToString
	uid, conn := a.run(fmt.Sprintf(`stty -echo; echo ready; read x; printf '\033_Ga=T,f=24,s=2,v=2,t=f;%s\033\\end'; read x`, encode([]byte(path))))
	read_until(t, conn, "ready")
	viewer, _ := b.attach(uid, read_only)
	read_until(t, viewer, "ready")
	write(t, conn, "\n")
	if q := read_until(t, conn, "end"); !strings.Contains(q, encode([]byte(path))) {
		t.Fatalf("The controller did not get the name of the file: %#v", q)
	}
	if q := read_until(t, viewer, "end"); !strings.Contains(q, encode([]byte("abcabcabcabc"))) || strings.Contains(q, graphics_command_start) {
		t.Fatalf("The viewer did not get the image: %#v", q)
	}
}

// Unlike expect_eof() this allows data that was not yet read, such as the rest
// of a line whose start was waited for
func expect_closed_soon(t *testing.T, conn io.Reader) {
	t.Helper()
	extend_deadline(conn)
	// Linux reports a reset if the other end did not read everything sent to it
	if _, err := io.Copy(io.Discard, conn); err != nil && !errors.Is(err, unix.ECONNRESET) {
		t.Fatalf("Not closed: %s", err)
	}
}

//kitty:race
func TestDomainViewersAreDetached(t *testing.T) {
	d := run_daemon(t)
	a, b := d.connect(), d.connect(func(h *HelloArgs) { h.ClientId = "b" })
	uid, conn := a.run("echo one; read x")
	read_until(t, conn, "one")
	viewer, _ := b.attach(uid, read_only)
	// a new connection of the same client
	_ = d.connect(func(h *HelloArgs) { h.ClientId = "b" })
	expect_closed_soon(t, viewer)
	c := d.connect()
	viewer, _ = c.attach(uid, read_only)
	// as is done before an upgrade
	d.daemon.mu.Lock()
	resume := d.daemon.pause()
	resume()
	d.daemon.mu.Unlock()
	expect_closed_soon(t, viewer)
	if n := a.list()[0].Windows[0].Viewers; n != 0 {
		t.Fatalf("There are still %d viewers", n)
	}
	// killing the program
	viewer, _ = c.attach(uid, read_only)
	if err := a.Request("kill", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	expect_closed_soon(t, viewer)
	if e := c.next_event(); !strings.HasPrefix(e, "exited{") {
		t.Fatalf("Unexpected event: %s", e)
	}
}
