// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// Whether the clients of test daemons connect via a pair of muxes
var connect_through_mux bool

func unix_pair(t *testing.T) (a, b *net.UnixConn) {
	t.Helper()
	a, fd := socket_pair(t)
	b, err := socket_from_fd(fd)
	if err != nil {
		t.Fatal(err)
	}
	return
}

// Returns a connection to the daemon at the other end of conn
func through_mux(t *testing.T, conn *net.UnixConn) *net.UnixConn {
	t.Helper()
	ours, control := unix_pair(t)
	a, b := net.Pipe()
	results := make(chan error, 2)
	go func() { results <- run_mux(control, a, true, default_keepalive, func() {}) }()
	go func() { results <- run_mux(conn, b, false, default_keepalive, func() {}) }()
	t.Cleanup(func() {
		_ = ours.Close()
		for range 2 {
			expect_mux_result(t, results, "")
		}
	})
	return ours
}

func expect_mux_result(t *testing.T, result chan error, want string) {
	t.Helper()
	select {
	case err := <-result:
		if want == "" {
			if err != nil {
				t.Errorf("The mux failed with error: %s", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Expected the error %#v got: %v", want, err)
		}
	case <-time.After(test_timeout):
		t.Error("The mux did not end")
	}
}

// Clients cannot tell that they are not connected directly
//
//kitty:race
func TestDomainThroughMux(t *testing.T) {
	connect_through_mux = true
	defer func() { connect_through_mux = false }()
	for name, f := range map[string]func(*testing.T){
		"attach": TestDomainAttach, "exit": TestDomainExitWhileDetached, "run_again": TestDomainRunAgain,
		"queries": TestDomainQueries, "control": TestDomainControl, "resize": TestDomainResize,
		"slow_client": TestDomainSlowClient, "output": TestDomainOutputIsUnchanged, "stdin": TestDomainStdinAndCwd,
		"layouts": TestDomainLayouts, "read_only": TestDomainReadOnly, "ended_read_only": TestDomainReadOnlyWithoutController, "slow_viewer": TestDomainSlowViewer,
	} {
		t.Run(name, f)
	}
}

// Both ends of a pair of muxes, with the test being both the client and the daemon
type mux_pair struct {
	t              *testing.T
	client, daemon *net.UnixConn
	daemon_reader  *fd_reader
	results        chan error
	last_id        uint64
}

func new_mux_pair(t *testing.T, k keepalive_settings) *mux_pair {
	t.Helper()
	ans := &mux_pair{t: t, results: make(chan error, 2)}
	var client_control, daemon_control *net.UnixConn
	ans.client, client_control = unix_pair(t)
	ans.daemon, daemon_control = unix_pair(t)
	ans.daemon_reader = &fd_reader{conn: ans.daemon}
	a, b := net.Pipe()
	go func() { ans.results <- run_mux(client_control, a, true, k, func() {}) }()
	go func() { ans.results <- run_mux(daemon_control, b, false, k, func() {}) }()
	return ans
}

// Send a window from the client to the daemon
func (m *mux_pair) open() (client, daemon *net.UnixConn) {
	m.t.Helper()
	client, theirs := socket_pair(m.t)
	defer func() { _ = unix.Close(theirs) }()
	m.last_id++
	req, err := encode_message(request{Id: m.last_id, Cmd: "attach"})
	if err != nil {
		m.t.Fatal(err)
	}
	if _, _, err := m.client.WriteMsgUnix(req, unix.UnixRights(theirs), nil); err != nil {
		m.t.Fatal(err)
	}
	buf := make([]byte, len(req))
	if _, err := io.ReadFull(m.daemon_reader, buf); err != nil || !bytes.Equal(buf, req) {
		m.t.Fatalf("Unexpected data: %#v with error: %v", string(buf), err)
	}
	daemon, err = m.daemon_reader.take_socket()
	if err != nil {
		m.t.Fatal(err)
	}
	// the bridge keeps the socket it sent until the request is answered
	resp, err := encode_message(message{Id: m.last_id})
	if err != nil {
		m.t.Fatal(err)
	}
	write(m.t, m.daemon, string(resp))
	buf = make([]byte, len(resp))
	if _, err := io.ReadFull(m.client, buf); err != nil || !bytes.Equal(buf, resp) {
		m.t.Fatalf("Unexpected response: %#v with error: %v", string(buf), err)
	}
	_ = daemon.SetDeadline(time.Now().Add(test_timeout))
	m.t.Cleanup(func() { _ = daemon.Close() })
	return
}

func (m *mux_pair) close() {
	m.t.Helper()
	_ = m.client.Close()
	expect_mux_result(m.t, m.results, "")
	expect_mux_result(m.t, m.results, "")
}

func expect_eof(t *testing.T, conn io.Reader) {
	t.Helper()
	// Linux reports a reset instead if the other end closed the socket without
	// reading everything that was sent to it
	if data, err := io.ReadAll(conn); (err != nil && !errors.Is(err, unix.ECONNRESET)) || len(data) > 0 {
		t.Fatalf("Expected the end of the data got: %d bytes with error: %v", len(data), err)
	}
}

// A window whose data is not read does not delay the others, and only a
// limited amount of its data is kept
//
//kitty:race
func TestDomainMuxFlood(t *testing.T) {
	m := new_mux_pair(t, default_keepalive)
	flooded, flood := m.open()
	client, daemon := m.open()
	const total = 8 * 1024 * 1024
	data := make([]byte, total)
	for i := range total / 4 {
		binary.BigEndian.PutUint32(data[4*i:], uint32(i))
	}
	var written atomic.Int64
	go func() {
		for rest := data; len(rest) > 0; {
			n, err := flood.Write(rest[:min(len(rest), 4096)])
			if err != nil {
				return
			}
			written.Add(int64(n))
			rest = rest[n:]
		}
		_ = flood.Close()
	}()
	eventually(t, "the window to have sent all it can", func() bool { return written.Load() >= channel_window })
	for i := range 200 {
		msg := fmt.Sprintf("message %d.", i)
		write(t, client, msg)
		read_until(t, daemon, msg)
		write(t, daemon, msg)
		read_until(t, client, msg)
	}
	if n := written.Load(); n >= total/2 {
		t.Fatalf("Too much data was accepted: %d", n)
	}
	got, err := io.ReadAll(flooded)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("The data was changed, got %d bytes", len(got))
	}
	m.close()
}

func num_open_fds(t *testing.T) int {
	dir := "/dev/fd"
	if runtime.GOOS == "linux" {
		// /dev/fd is a symlink that not all build environments create
		dir = "/proc/self/fd"
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

//kitty:race
func TestDomainMuxClose(t *testing.T) {
	fds, goroutines := num_open_fds(t), runtime.NumGoroutine()
	m := new_mux_pair(t, default_keepalive)
	for i := range 20 {
		client, daemon := m.open()
		if i%2 == 0 {
			client, daemon = daemon, client
		}
		write(t, client, "the end")
		_ = client.Close()
		if got := read_until(t, daemon, "the end"); got != "the end" {
			t.Fatalf("Unexpected data: %#v", got)
		}
		expect_eof(t, daemon)
		_ = daemon.Close()
	}
	// what was sent just before the connection ends is received
	client, daemon := m.open()
	write(t, m.client, "bye")
	_ = m.client.Close()
	if got, err := io.ReadAll(m.daemon_reader); err != nil || string(got) != "bye" {
		t.Fatalf("Unexpected data: %#v with error: %v", string(got), err)
	}
	expect_eof(t, client)
	expect_eof(t, daemon)
	m.close()
	for _, c := range []*net.UnixConn{client, daemon, m.daemon} {
		_ = c.Close()
	}
	eventually(t, "all file descriptors to be closed", func() bool { return num_open_fds(t) <= fds })
	eventually(t, "all goroutines to end", func() bool { return runtime.NumGoroutine() <= goroutines })
}

// One mux, with the test being its other end
type raw_mux struct {
	t      *testing.T
	stream net.Conn
	result chan error
}

func new_raw_mux(t *testing.T, is_client bool, k keepalive_settings) *raw_mux {
	t.Helper()
	_, control := unix_pair(t)
	ours, theirs := net.Pipe()
	_ = ours.SetDeadline(time.Now().Add(test_timeout))
	ans := &raw_mux{t: t, stream: ours, result: make(chan error, 1)}
	go func() { ans.result <- run_mux(control, theirs, is_client, k, func() {}) }()
	t.Cleanup(func() { _ = ours.Close() })
	return ans
}

func (m *raw_mux) greet() {
	m.t.Helper()
	write(m.t, m.stream, mux_greeting)
	m.expect_greeting()
}

func (m *raw_mux) expect_greeting() {
	m.t.Helper()
	buf := make([]byte, len(mux_greeting))
	if _, err := io.ReadFull(m.stream, buf); err != nil || string(buf) != mux_greeting {
		m.t.Fatalf("Unexpected greeting: %#v with error: %v", string(buf), err)
	}
}

func (m *raw_mux) expect_ping() {
	m.t.Helper()
	buf := make([]byte, frame_header_size)
	if _, err := io.ReadFull(m.stream, buf); err != nil || frame_kind(buf[0]) != frame_ping {
		m.t.Fatalf("Expected a ping got: %v with error: %v", buf, err)
	}
}

func raw_frame(kind frame_kind, channel uint32, payload string) string {
	h := make([]byte, frame_header_size)
	put_header(h, kind, channel, len(payload))
	return string(h) + payload
}

//kitty:race
func TestDomainMuxProtocol(t *testing.T) {
	too_large := make([]byte, frame_header_size)
	put_header(too_large, frame_data, 0, max_frame_payload+1)
	chunk := raw_frame(frame_data, 1, strings.Repeat("x", max_frame_payload))
	for name, x := range map[string]struct {
		is_client  bool
		data, want string
	}{
		"size":           {true, string(too_large), "too large"},
		"kind":           {true, raw_frame(77, 0, ""), "unknown kind"},
		"open_by_daemon": {true, raw_frame(frame_open, 1, ""), "cannot be opened"},
		"open_control":   {false, raw_frame(frame_open, 0, ""), "cannot be opened"},
		"open_twice":     {false, strings.Repeat(raw_frame(frame_open, 1, ""), 2), "cannot be opened"},
		"close_control":  {true, raw_frame(frame_close, 0, ""), "close the control"},
		"credit":         {true, raw_frame(frame_credit, 0, "x"), "invalid credit"},
		// the socket of the window is never read
		"too_much": {false, raw_frame(frame_open, 1, "") + strings.Repeat(chunk, 8*channel_window/max_frame_payload), "more data than allowed"},
		// not errors
		"closed_channel": {true, raw_frame(frame_data, 9, "x") + raw_frame(frame_close, 9, "") + raw_frame(frame_credit, 9, "1234"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := new_raw_mux(t, x.is_client, default_keepalive)
			if x.is_client {
				m.greet()
			} else {
				m.expect_greeting()
				write(t, m.stream, mux_greeting)
			}
			go func() { _, _ = io.Copy(io.Discard, m.stream) }()
			// fails when the mux closes the stream before reading everything
			_, _ = io.WriteString(m.stream, x.data)
			if x.want == "" {
				_ = m.stream.Close()
			}
			expect_mux_result(t, m.result, x.want)
		})
	}

	// the output of login scripts is ignored
	m := new_raw_mux(t, true, default_keepalive)
	write(t, m.stream, "Welcome\nkitty-domain\nkitkitty-domain-mux:9\nk")
	m.greet()
	_ = m.stream.Close()
	expect_mux_result(t, m.result, "")
	// but not without limit
	m = new_raw_mux(t, true, default_keepalive)
	_, _ = m.stream.Write(bytes.Repeat([]byte{'k'}, max_before_greeting+64*1024))
	expect_mux_result(t, m.result, "too much other output")
	m = new_raw_mux(t, true, default_keepalive)
	write(t, m.stream, "command not found")
	_ = m.stream.Close()
	expect_mux_result(t, m.result, "closed before the greeting")
}

//kitty:race
func TestDomainMuxKeepalive(t *testing.T) {
	k := default_keepalive
	k.interval, k.ping_after, k.dead_after = 2*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	// a peer that no longer answers, whether or not it is still reading
	for _, reads := range []bool{true, false} {
		m := new_raw_mux(t, true, k)
		m.greet()
		if reads {
			m.expect_ping()
			go func() { _, _ = io.Copy(io.Discard, m.stream) }()
		}
		expect_mux_result(t, m.result, err_peer_is_silent.Error())
	}
	// or that never answered the daemon
	m := new_raw_mux(t, false, k)
	m.expect_greeting()
	expect_mux_result(t, m.result, err_peer_is_silent.Error())

	// one that is merely idle. A busy computer can stall for longer than
	// dead_after, which has to be detected the same way as sleep, so as with the
	// default settings the gap that counts as sleep must be shorter than dead_after.
	k.dead_after, k.dead_after_wakeup = 250*time.Millisecond, 250*time.Millisecond
	pair := new_mux_pair(t, k)
	time.Sleep(3 * k.dead_after / 2)
	client, daemon := pair.open()
	write(t, client, "alive")
	read_until(t, daemon, "alive")
	pair.close()

	// waking up from sleep checks the connection at once
	var slept, checks atomic.Int64
	k = default_keepalive
	k.interval, k.dead_after_wakeup = 2*time.Millisecond, 150*time.Millisecond
	k.wall_clock = func() time.Time {
		checks.Add(1)
		return time.Now().Add(time.Duration(slept.Load()))
	}
	m = new_raw_mux(t, true, k)
	m.greet()
	eventually(t, "the first check", func() bool { return checks.Load() > 1 })
	slept.Add(int64(time.Hour))
	m.expect_ping()
	write(t, m.stream, raw_frame(frame_pong, 0, ""))
	select {
	case err := <-m.result:
		t.Fatalf("The connection was dropped after it was found to be alive: %v", err)
	case <-time.After(k.dead_after_wakeup + 50*time.Millisecond):
	}
	slept.Add(int64(time.Hour))
	m.expect_ping()
	expect_mux_result(t, m.result, err_peer_is_silent.Error())
}
