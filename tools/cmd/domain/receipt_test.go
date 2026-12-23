// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestMessageCounter(t *testing.T) {
	var stream []byte
	for _, m := range []any{
		request{Id: 1, Cmd: "hello"}, message{Event: event_exited}, message{Id: 1}, message{Id: 2, Error: &ProtocolError{Code: err_failed}},
	} {
		data, err := encode_message(m)
		if err != nil {
			t.Fatal(err)
		}
		stream = append(stream, data...)
	}
	stream = append(stream, 0, 0) // the start of the next one
	// in pieces of every size, so that the header and payload are split everywhere
	for size := 1; size <= len(stream); size++ {
		var c message_counter
		for s := stream; len(s) > 0; s = s[min(size, len(s)):] {
			c.feed(s[:min(size, len(s))])
		}
		if c.started != 5 || c.answers != 3 {
			t.Fatalf("Pieces of %d bytes: %d messages were started and %d answers complete", size, c.started, c.answers)
		}
	}
}

func is_open(fd int) bool {
	_, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	return err == nil
}

// The answer to a request can be processed before the writer is done with the
// socket that was sent with it
//
//kitty:race
func TestSentFdsAnsweredEarly(t *testing.T) {
	ours, daemon := unix_pair(t)
	o := new_control_output(ours, func(int) {}, true)
	defer o.close()
	_, theirs := socket_pair(t)
	answer, _ := encode_message(message{Id: 1})
	o.received(answer)
	req, _ := encode_message(request{Id: 1, Cmd: "attach"})
	o.add_fd(theirs)
	o.write(req)
	if _, err := io.ReadFull(&fd_reader{conn: daemon}, make([]byte, len(req))); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the socket to be closed", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.requests.started == 1 && len(o.sent) == 0
	})
}

// The bridge keeps the sockets it sends to the daemon until it has received them
func TestSentFdsAreKeptUntilAnswered(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	ours, err := socket_from_fd(fds[0])
	if err != nil {
		t.Fatal(err)
	}
	daemon := os.NewFile(uintptr(fds[1]), "daemon")
	defer daemon.Close()
	o := new_control_output(ours, func(int) {}, true)
	window, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(window[0])
	sent := window[1]
	first, _ := encode_message(request{Id: 1, Cmd: "hello"})
	second, _ := encode_message(request{Id: 2, Cmd: "attach"})
	o.write(first)
	o.add_fd(sent)
	o.write(second)
	// the daemon receives both requests
	c, err := net.FileConn(daemon)
	if err != nil {
		t.Fatal(err)
	}
	r := &fd_reader{conn: c.(*net.UnixConn)}
	defer r.close_fds()
	_ = r.conn.SetReadDeadline(time.Now().Add(test_timeout))
	got := make([]byte, len(first)+len(second))
	for n := 0; n < len(got); {
		m, err := r.Read(got[n:])
		if err != nil {
			t.Fatal(err)
		}
		n += m
	}
	if !bytes.Equal(got, append(append([]byte{}, first...), second...)) || !r.has_fds() {
		t.Fatal("The requests or the socket were not received")
	}
	is_kept := func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return len(o.sent) > 0
	}
	// it can be received before the writer is done with it
	eventually(t, "the socket to be kept", is_kept)
	if !is_open(sent) {
		t.Fatal("The socket was not kept after it was sent")
	}
	// its number could have been re-used, so check that it is still connected to the
	// other end. Inode numbers of sockets are not used as they fail on macOS.
	if _, err = unix.Write(sent, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err = unix.SetNonblock(window[0], true); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2)
	if n, err := unix.Read(window[0], buf); err != nil || string(buf[:n]) != "x" {
		t.Fatalf("The kept file descriptor is not the socket that was sent: %v", err)
	}
	event, _ := encode_message(message{Event: event_exited})
	answer, _ := encode_message(message{Id: 1})
	o.received(event)
	o.received(answer)
	if !is_kept() {
		t.Fatal("The socket was closed before its request was answered")
	}
	answer, _ = encode_message(message{Id: 2})
	o.received(answer[:3])
	if !is_kept() {
		t.Fatal("The socket was closed before the answer to its request was complete")
	}
	o.received(answer[3:])
	if is_kept() {
		t.Fatal("The socket was kept after its request was answered")
	}
	o.close()
}
