// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

func set_for_test[T any](t *testing.T, x *T, val T) {
	orig := *x
	*x = val
	t.Cleanup(func() { *x = orig })
}

func TestDomainFindImageFiles(t *testing.T) {
	file := image_command("a=T,t=f,f=100,O=3,S=5", "/some/file")
	raw := image_command("a=T,t=s,s=2,v=3", "name")
	data := "text" + file + image_command("a=T,f=100", "data") + raw
	const want = "[f /some/file 3 5 400000000][s name 0 0 24]"
	for size := 1; size <= len(data); size++ {
		var f image_file_finder
		got := ""
		for pos := 0; pos < len(data); pos += size {
			for _, x := range f.find([]byte(data[pos:min(pos+size, len(data))])) {
				got += fmt.Sprintf("[%c %s %d %d %d]", x.transmission_type, x.name, x.offset, x.size, x.max_to_read)
			}
		}
		if got != want {
			t.Fatalf("With reads of size %d: %s != %s", size, got, want)
		}
	}
}

// The output is unchanged for a client that can read the files, except when their drive does not respond
func TestDomainKeepImageFiles(t *testing.T) {
	const keys = "i=1,a=T,t=f,f=100"
	stuck, ok := image_command(keys, "/stuck"), image_command(keys, "/ok")
	w := window{image_files: []*image_file{{transmission_type: 'f', name: "/stuck", is_stuck: true}, {transmission_type: 'f', name: "/ok"}}}
	data, want := "a"+ok+"b"+stuck+"c"+ok+ok+"\x1b", "a"+ok+"b"+file_command("i=1,a=T,t=f,f=100,m=0", "")+"c"+ok+ok
	for size := 1; size <= len(data); size++ {
		inliner, parser, got := w.new_inliner(false, test_token), new_test_parser(), ""
		for pos := 0; pos < len(data); pos += size {
			got += string(feed(inliner, parser, []byte(data[pos:min(pos+size, len(data))])))
		}
		if got = without_handles(got); got != want || string(inliner.pending) != "\x1b" {
			t.Fatalf("With reads of size %d: %#v != %#v", size, got, want)
		}
	}
}

const hung_image = "/hung/image"

// Make some files behave as if they were on a drive that does not respond. started gets a value for every read
func with_hung_drive(t *testing.T, timeout time.Duration) (d *test_daemon, started chan bool, release func()) {
	started = make(chan bool, 16)
	released := make(chan bool)
	release = sync.OnceFunc(func() { close(released) })
	orig := read_image_data
	set_for_test(t, &read_image_data, func(policy *vt.ImageFilePolicy, f *image_file) ([]byte, bool, bool, bool) {
		if f.name == hung_image {
			started <- true
			<-released
		}
		return orig(policy, f)
	})
	set_for_test(t, &use_program_file, func(args *NewWindowArgs) {
		if args.Cwd == "/hung" {
			<-released
		}
		check_program_files(args)
	})
	set_for_test(t, &image_file_timeout, timeout)
	set_for_test(t, &short_image_file_timeout, 20*time.Millisecond)
	set_for_test(t, &program_file_timeout, 20*time.Millisecond)

	d = run_daemon(t)
	t.Cleanup(func() {
		release()
		// the abandoned calls use the variables that are about to be restored
		eventually(t, "the abandoned calls to return", func() bool { return d.daemon.stuck.num.Load() == 0 })
	})
	return
}

func print_image(path string) string {
	return `printf '\033_Gi=1,t=f,f=24,s=1,v=1;` + strings.TrimSuffix(strings.SplitN(image_command("", path), ";", 2)[1], "\x1b\\") + `\033\\'`
}

// A drive that does not respond must not affect anything other than the program using it
//
//kitty:race
func TestDomainHungDrive(t *testing.T) {
	d, started, _ := with_hung_drive(t, time.Hour)
	a, b := d.connect(), d.connect()
	uid, conn := a.run("echo ready; " + print_image(hung_image) + "; echo after; read x; exec sleep 100")
	read_until(t, conn, "ready")
	<-started
	// everything else works, including this window
	_, other := b.run("read x; echo got $x", func(a *NewWindowArgs) { a.Group = "other" })
	write(t, other, "input\n")
	read_until(t, other, "got input")
	b.list()
	args := NewWindowArgs{Group: "other", Argv: []string{"sh"}, Env: os.Environ(), Cwd: "/hung", Size: test_size}
	_, err := b.request_with_socket("new-window", args, nil)
	expect_code(t, err, err_failed)
	if !strings.Contains(err.Error(), "does not respond") {
		t.Fatal(err)
	}
	_ = conn.Close()
	conn, _ = a.attach(uid)
	read_until(t, conn, "ready")
	// closing it does not wait
	if err := a.Request("kill", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	// not counting groups, as the other window goes away when its program exits
	eventually(t, "the window to be removed", func() bool {
		return !slices.ContainsFunc(a.list(), func(g GroupInfo) bool {
			return slices.ContainsFunc(g.Windows, func(w WindowInfo) bool { return w.Uid == uid })
		})
	})
	// a thread that cannot be interrupted prevents running another executable
	if err := b.Request("upgrade", UpgradeArgs{Exe: "/bin/false", KittyVersion: own_version}, nil); err == nil || !strings.Contains(err.Error(), "does not respond") {
		t.Fatalf("Unexpected error: %v", err)
	}
}

// Only a single read is waited for
//
//kitty:race
func TestDomainHungDriveTimeout(t *testing.T) {
	d, started, release := with_hung_drive(t, 20*time.Millisecond)
	image := print_image(hung_image)
	uid, conn := d.connect().run("echo ready; " + strings.Repeat(image+"; ", 5) + "echo after; read x; echo got $x; " + image + "; exec sleep 100")
	if output := without_handles(read_until(t, conn, "after")); strings.Count(output, file_command("i=1,t=f,f=24,s=1,v=1,m=0", "")) != 5 || strings.Count(output, "\x1b_G") != 0 {
		t.Fatalf("The client was told to read the files: %#v", output)
	}
	<-started
	if len(started) != 0 {
		t.Fatal("More than one read was tried")
	}
	w := d.find_window(uid)
	release()
	eventually(t, "the reads to finish", func() bool { return d.daemon.stuck.num.Load() == 0 && w.stuck.num.Load() == 0 })
	write(t, conn, "more\n")
	read_until(t, conn, "got more")
	<-started // it is tried again
}

func TestDomainLogFile(t *testing.T) {
	a := test_address(t)
	path, err := a.log_path()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	create := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(before_close func()) (removed bool) {
		t.Helper()
		l, err := listen(a)
		if err != nil {
			t.Fatal(err)
		}
		before_close()
		l.close()
		_, err = os.Stat(path)
		return os.IsNotExist(err)
	}
	create("")
	if !run(func() {}) {
		t.Fatal("The empty log was not removed")
	}
	create("error")
	if run(func() {}) {
		t.Fatal("A log with errors was removed")
	}
	create("")
	if run(func() {
		// another daemon has taken over
		if err := os.Remove(filepath.Join(filepath.Dir(a.Path), filepath.Base(a.Path)+lock_suffix)); err != nil {
			t.Fatal(err)
		}
	}) {
		t.Fatal("The log of another daemon was removed")
	}
}

// What was read for a command that wanted more of the file is only a part of it for one that wants less
func TestImageDataForScreenIsPartial(t *testing.T) {
	for _, x := range []struct {
		max_to_read uint64
		partial     bool
	}{{4, true}, {6, false}, {100, false}} {
		w := &window{image_files: []*image_file{{transmission_type: 'f', name: "x", max_to_read: 100, data: []byte("abcdef"), ok: true}}}
		data, _, ok, partial := w.image_data_for_screen('f', "x", 0, 0, x.max_to_read)
		if want := "abcdef"[:min(6, x.max_to_read)]; string(data) != want || !ok || partial != x.partial {
			t.Errorf("max_to_read: %d got: %q %v %v", x.max_to_read, data, ok, partial)
		}
	}
}
