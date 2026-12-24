// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// Carries the control connection of a client and the sockets of all its windows
// over a single stream, such as the STDIN and STDOUT of ssh. At one end is the
// client and at the other the daemon, both use the same UNIX sockets as when
// they are connected directly and do not know of the stream.
//
// Both ends first send a greeting, the end with the daemon does so first. It is followed by frames:
//
//	kind of frame (1 byte), channel (4 bytes), size of payload (4 bytes), payload
//
// Integers are big endian. Channel zero is the control connection. The others
// are the sockets of windows. When the client sends the file descriptor of a
// socket, a frame that opens a channel is sent before the data the file
// descriptor arrived with. The other end creates a socket and sends its file
// descriptor along with the next data on the control connection, so neither
// end has to understand the messages.
//
// Each channel can have only a limited amount of data that the other end has
// not yet written to its socket, so that a window whose output is not being
// read, or which outputs a lot, does not delay the others.

type frame_kind byte

const (
	frame_data frame_kind = iota + 1
	// The client has a new window, there is no payload
	frame_open
	// Sent once by each end, when the socket of the channel is closed. There is no payload.
	frame_close
	// The payload is the number of bytes that were written to the socket, as a 32 bit integer
	frame_credit
	// These use channel zero and have no payload
	frame_ping
	frame_pong
)

const (
	// This must never change, as the two ends can be from different versions of kitty and the end
	// with the daemon sends it before knowing anything about the other. Changes to what
	// follows it have to be negotiated, see ssh.DomainClientVersionEnvVar.
	mux_greeting = "kitty-domain-mux:1\n"
	// What the login scripts of a remote computer can output before the greeting
	max_before_greeting = 1024 * 1024
	frame_header_size   = 9
	max_frame_payload   = 16 * 1024
	// The most data in transit for a channel. Larger values are faster when the
	// latency is high, but with more output in transit interrupting a program takes longer to be seen.
	channel_window = 256 * 1024
	// How long to wait for the client to read the last output, once the stream is gone
	mux_flush_timeout = 2 * time.Second
)

type keepalive_settings struct {
	// How often to check
	interval time.Duration
	// Send a ping when nothing was received for this long
	ping_after time.Duration
	// The other end is gone when nothing was received for this long
	dead_after time.Duration
	// How long to wait for an answer after this computer wakes up from sleep
	dead_after_wakeup time.Duration
	// The time of day, which unlike the monotonic clock always advances during sleep
	wall_clock func() time.Time
}

var default_keepalive = keepalive_settings{
	interval: 3 * time.Second, ping_after: 15 * time.Second, dead_after: 45 * time.Second, dead_after_wakeup: 10 * time.Second, wall_clock: time.Now,
}

var err_peer_is_silent = errors.New("The connection was lost, nothing was received from the other end")

type mux_channel struct {
	id   uint32
	m    *mux
	conn *net.UnixConn
	// Of windows, the control connection uses mux.control_out
	out *output

	mu sync.Mutex
	// Signalled when any of the fields below change
	changed *sync.Cond
	// How much can be sent
	credit int
	closed bool

	// What was written to the socket, but not yet reported
	written atomic.Int64
	// How much the other end is still allowed to send, used only when receiving
	allowed atomic.Int64
	// Receives a value when the frame that was sent is written
	frame_written chan struct{}
}

type outgoing_frame struct {
	// Includes the header
	data    []byte
	written chan struct{}
}

type mux struct {
	stream    io.ReadWriteCloser
	reader    *bufio.Reader
	is_client bool
	keepalive keepalive_settings

	control        *mux_channel
	control_reader *fd_reader
	control_out    *control_output
	// Unbuffered, senders are served in the order they arrive, so that all channels are treated equally
	frames chan outgoing_frame

	// Used only by the client, to wait for the input of all windows to be sent
	window_senders sync.WaitGroup

	mu       sync.Mutex
	channels map[uint32]*mux_channel
	last_id  uint32
	// What must not wait for the data of channels
	credits    map[uint32]uint32
	ping, pong bool
	err        error
	is_done    bool

	urgent chan struct{}
	done   chan struct{}
	// Since start
	last_received atomic.Int64
	start         time.Time
	// The time by which something must be received, since start, zero if there is none
	deadline atomic.Int64
}

// Forward between control and stream until either is closed. Takes ownership of
// stream and, once there is a connection, of control. The error is nil when control was closed, or the other end closed the stream.
// on_greeted is called once there is a connection, before anything is written to control.
func run_mux(control *net.UnixConn, stream io.ReadWriteCloser, is_client bool, keepalive keepalive_settings, on_greeted func()) error {
	m := &mux{
		stream: stream, reader: bufio.NewReaderSize(stream, 4*max_frame_payload), is_client: is_client, keepalive: keepalive,
		frames: make(chan outgoing_frame), channels: make(map[uint32]*mux_channel), credits: make(map[uint32]uint32),
		urgent: make(chan struct{}, 1), done: make(chan struct{}), start: time.Now(),
		control_reader: &fd_reader{conn: control},
	}
	defer m.control_reader.close_fds()
	defer func() { _ = stream.Close() }()
	greeted := make(chan error, 1)
	go func() { greeted <- m.greet() }()
	var timeout <-chan time.Time
	if !is_client { // the client answers at once, but has to wait for the user to log in
		timeout = time.After(keepalive.dead_after)
	}
	select {
	case err := <-greeted:
		if err != nil {
			return err
		}
	case <-timeout:
		return err_peer_is_silent
	}
	defer func() { _ = control.Close() }()
	on_greeted()
	m.control = m.new_channel(0, control)
	// only the bridge sends file descriptors, to the daemon
	m.control_out = new_control_output(control, m.control.on_written, !is_client)
	m.received()
	go m.read_frames()
	go m.write_frames()
	go m.keep_alive()
	go m.control.send_all(m.control_reader)
	<-m.done
	// unblocks reading and writing
	_ = stream.Close()
	m.close_channels()
	return m.err
}

func (m *mux) finish(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.is_done {
		m.is_done, m.err = true, err
		close(m.done)
	}
}

// The end with the daemon sends its greeting first, as until then the other end can be talking to a login shell
func (m *mux) greet() error {
	send := func() error {
		_, err := io.WriteString(m.stream, mux_greeting)
		return err
	}
	if !m.is_client {
		if err := send(); err != nil {
			return err
		}
	}
	matched := 0
	for n := 0; matched < len(mux_greeting); n++ {
		if n > max_before_greeting {
			return errors.New("There was too much other output before the greeting of the other end")
		}
		ch, err := m.reader.ReadByte()
		if err != nil {
			return fmt.Errorf("The connection was closed before the greeting of the other end: %w", err)
		}
		if ch == mux_greeting[matched] {
			matched++
		} else if ch == mux_greeting[0] { // it occurs only at the start followed by an i
			matched = 1
		} else {
			matched = 0
		}
	}
	if m.is_client {
		return send()
	}
	return nil
}

func (m *mux) new_channel(id uint32, conn *net.UnixConn) *mux_channel {
	c := &mux_channel{id: id, m: m, conn: conn, credit: channel_window, frame_written: make(chan struct{}, 1)}
	c.changed = sync.NewCond(&c.mu)
	c.allowed.Store(channel_window)
	if id != 0 {
		c.out = new_output(conn)
		c.out.on_written = c.on_written
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.channels == nil { // close_channels() was already called
		c.closed = true
		if c.out != nil {
			c.out.close()
		}
	} else {
		m.channels[id] = c
	}
	return c
}

// Wait for the sockets to be read, then close them
func (m *mux) close_channels() {
	m.mu.Lock()
	channels := m.channels
	m.channels = nil
	m.mu.Unlock()
	for _, c := range channels {
		c.close()
		if c.out != nil {
			c.out.finish()
		}
	}
	if m.is_client {
		m.control_out.finish()
	}
	timeout := time.AfterFunc(mux_flush_timeout, func() {
		m.control_out.close()
		for _, c := range channels {
			if c.out != nil {
				c.out.close()
			}
		}
	})
	defer timeout.Stop()
	for _, c := range channels {
		if c.out != nil {
			c.out.wait_for_close()
		}
	}
	// The daemon must get the last input before it finds out that the client is gone
	m.control_out.finish()
	m.control_out.wait_for_close()
}

// Sending {{{

func put_header(data []byte, kind frame_kind, channel uint32, size int) {
	data[0] = byte(kind)
	binary.BigEndian.PutUint32(data[1:], channel)
	binary.BigEndian.PutUint32(data[5:], uint32(size))
}

// Send the frame in data, which has space for its header, returning once it has
// been written. Returns false if there is no longer a connection.
func (c *mux_channel) send(kind frame_kind, id uint32, data []byte) bool {
	put_header(data, kind, id, len(data)-frame_header_size)
	select {
	case c.m.frames <- outgoing_frame{data, c.frame_written}:
	case <-c.m.done:
		return false
	}
	select {
	case <-c.frame_written:
		return true
	case <-c.m.done:
		return false
	}
}

func (m *mux) write_frames() {
	for {
		var f outgoing_frame
		select {
		case <-m.done:
			return
		case <-m.urgent:
		case f = <-m.frames:
		}
		if data := m.urgent_frames(); len(data) > 0 {
			if _, err := m.stream.Write(data); err != nil {
				m.finish(as_mux_error(err))
				return
			}
		}
		if f.data != nil {
			if _, err := m.stream.Write(f.data); err != nil {
				m.finish(as_mux_error(err))
				return
			}
			f.written <- struct{}{}
		}
	}
}

func (m *mux) urgent_frames() (ans []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	add := func(kind frame_kind, id uint32, payload ...byte) {
		var h [frame_header_size]byte
		put_header(h[:], kind, id, len(payload))
		ans = append(append(ans, h[:]...), payload...)
	}
	if m.pong {
		add(frame_pong, 0)
	}
	if m.ping {
		add(frame_ping, 0)
	}
	m.ping, m.pong = false, false
	for id, amount := range m.credits {
		add(frame_credit, id, binary.BigEndian.AppendUint32(nil, amount)...)
	}
	clear(m.credits)
	return
}

func (m *mux) send_urgently(f func()) {
	m.mu.Lock()
	f()
	m.mu.Unlock()
	select {
	case m.urgent <- struct{}{}:
	default: // already being woken up
	}
}

// Called when n bytes were written to the socket. Must not block.
func (c *mux_channel) on_written(n int) {
	if c.written.Add(int64(n)) >= channel_window/4 {
		if amount := c.written.Swap(0); amount > 0 {
			c.allowed.Add(amount)
			c.m.send_urgently(func() { c.m.credits[c.id] += uint32(amount) })
		}
	}
}

// Wait until something can be sent, returns zero if the channel is closed
func (c *mux_channel) wait_for_credit() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.credit <= 0 && !c.closed {
		c.changed.Wait()
	}
	if c.closed {
		return 0
	}
	return c.credit
}

func (c *mux_channel) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.changed.Broadcast()
}

// Send everything that is read from the socket
func (c *mux_channel) send_all(r io.Reader) {
	buf := make([]byte, frame_header_size+max_frame_payload)
	for {
		available := c.wait_for_credit()
		if available == 0 {
			break
		}
		n, err := r.Read(buf[frame_header_size:min(len(buf), frame_header_size+available)])
		if c.id == 0 {
			if !c.open_windows() {
				return
			}
			if n > 0 {
				c.m.control_out.received(buf[frame_header_size : frame_header_size+n])
			}
		}
		if n > 0 {
			c.mu.Lock()
			c.credit -= n
			c.mu.Unlock()
			if !c.send(frame_data, c.id, buf[:frame_header_size+n]) {
				return
			}
		}
		if err != nil || n == 0 {
			break
		}
	}
	if c.id == 0 {
		c.m.send_last_input()
		c.m.finish(nil)
		return
	}
	c.out.finish() // closes the socket at this end
	c.send(frame_close, c.id, buf[:frame_header_size])
	c.m.forget(c)
}

// The client is gone. Send what it wrote to its windows before that.
func (m *mux) send_last_input() {
	if !m.is_client {
		return
	}
	m.mu.Lock()
	for _, c := range m.channels {
		if c.out != nil { // the client does not have to close them
			_ = c.conn.SetReadDeadline(time.Now().Add(read_last_input_for))
		}
	}
	m.mu.Unlock()
	sent := make(chan struct{})
	go func() {
		m.window_senders.Wait()
		close(sent)
	}()
	select {
	case <-sent:
	case <-m.done:
	case <-time.After(mux_flush_timeout):
	}
}

// Open channels for the file descriptors received on the control connection
func (c *mux_channel) open_windows() bool {
	r := c.m.control_reader
	for r.has_fds() {
		conn, err := r.take_socket()
		if err != nil {
			c.m.finish(err)
			return false
		}
		if !c.m.is_client {
			_ = conn.Close() // the daemon does not send any
			continue
		}
		c.m.mu.Lock()
		c.m.last_id++
		id := c.m.last_id
		c.m.mu.Unlock()
		w := c.m.new_channel(id, conn)
		if !c.send(frame_open, id, make([]byte, frame_header_size)) {
			w.out.close()
			return false
		}
		c.m.window_senders.Go(func() { w.send_all(conn) })
	}
	return true
}

// }}}

// Receiving {{{

func as_mux_error(err error) error {
	for _, q := range []error{unix.EPIPE, unix.ECONNRESET, io.ErrClosedPipe, os.ErrClosed, net.ErrClosed} {
		if errors.Is(err, q) {
			return nil
		}
	}
	if is_eof(err) {
		return nil
	}
	return err
}

func (m *mux) received() {
	m.last_received.Store(int64(time.Since(m.start)))
	m.deadline.Store(0)
}

func (m *mux) read_frames() {
	var header [frame_header_size]byte
	buf := make([]byte, max_frame_payload)
	for {
		if _, err := io.ReadFull(m.reader, header[:]); err != nil {
			m.finish(as_mux_error(err))
			return
		}
		kind, id, size := frame_kind(header[0]), binary.BigEndian.Uint32(header[1:]), binary.BigEndian.Uint32(header[5:])
		if size > max_frame_payload {
			m.finish(fmt.Errorf("Received a frame that is too large: %d bytes", size))
			return
		}
		payload := buf[:size]
		if _, err := io.ReadFull(m.reader, payload); err != nil {
			m.finish(as_mux_error(err))
			return
		}
		m.received()
		if err := m.handle_frame(kind, id, payload); err != nil {
			m.finish(err)
			return
		}
	}
}

func (m *mux) channel(id uint32) *mux_channel {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.channels[id]
}

// Both ends of the channel are closed after this, or will be
func (m *mux) forget(c *mux_channel) {
	c.close()
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.channels, c.id)
	delete(m.credits, c.id)
}

// Must not block
func (m *mux) handle_frame(kind frame_kind, id uint32, payload []byte) error {
	switch kind {
	case frame_ping:
		m.send_urgently(func() { m.pong = true })
	case frame_pong:
	case frame_open:
		if m.is_client || id == 0 || m.channel(id) != nil {
			return fmt.Errorf("Received a request to open a channel that cannot be opened: %d", id)
		}
		ours, theirs, err := window_socket_pair()
		if err != nil {
			return err
		}
		m.control_out.add_fd(theirs)
		c := m.new_channel(id, ours)
		go c.send_all(ours)
	case frame_data:
		c := m.channel(id)
		if c == nil {
			return nil // the socket was closed here, which the other end does not know yet
		}
		if c.allowed.Add(-int64(len(payload))) < 0 {
			return fmt.Errorf("Received more data than allowed for the channel: %d", id)
		}
		if id == 0 {
			m.control_out.write(payload)
		} else {
			c.out.write(payload)
		}
	case frame_credit:
		if len(payload) != 4 {
			return errors.New("Received an invalid credit frame")
		}
		if c := m.channel(id); c != nil {
			c.mu.Lock()
			c.credit += int(binary.BigEndian.Uint32(payload))
			c.changed.Broadcast()
			c.mu.Unlock()
		}
	case frame_close:
		if id == 0 {
			return errors.New("Received a request to close the control channel")
		}
		if c := m.channel(id); c != nil {
			// send_all() then ends and closes the channel at this end
			c.close()
			c.out.finish()
		}
	default:
		return fmt.Errorf("Received an unknown kind of frame: %d", kind)
	}
	return nil
}

func window_socket_pair() (ours *net.UnixConn, theirs int, err error) {
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, -1, fmt.Errorf("Failed to create a socket for a window: %w", err)
	}
	if ours, err = socket_from_fd(fds[0]); err != nil {
		_ = unix.Close(fds[1])
		return nil, -1, err
	}
	return ours, fds[1], nil
}

// }}}

// Neither end can rely on being told that the other is gone, for example, when the network changes
func (m *mux) keep_alive() {
	k := &m.keepalive
	t := time.NewTicker(k.interval)
	defer t.Stop()
	// Round(0) removes the monotonic time
	last_check, last_ping := k.wall_clock().Round(0), time.Duration(0)
	for {
		select {
		case <-m.done:
			return
		case <-t.C:
		}
		now, since_start := k.wall_clock().Round(0), time.Since(m.start)
		silence := since_start - time.Duration(m.last_received.Load())
		slept := now.Sub(last_check) > 2*k.interval+k.dead_after_wakeup/2
		last_check = now
		if deadline := time.Duration(m.deadline.Load()); slept {
			// The connection might no longer exist, but there was no time to receive anything
			m.deadline.Store(int64(since_start + k.dead_after_wakeup))
		} else if deadline > 0 && since_start > deadline || deadline == 0 && silence > k.dead_after {
			m.finish(err_peer_is_silent)
			return
		}
		if slept || silence > k.ping_after && since_start-last_ping > k.ping_after {
			last_ping = since_start
			m.send_urgently(func() { m.ping = true })
		}
	}
}

// Writes to a control connection without blocking the caller, sending file
// descriptors along with the data that follows them
type control_output struct {
	conn       *net.UnixConn
	on_written func(int)

	mu      sync.Mutex
	changed *sync.Cond
	pending []control_data
	// Not yet followed by any data
	fds               []int
	finishing, closed bool
	// For the end that sends file descriptors to the daemon, see sent_fds
	keeps_sent_fds    bool
	requests, answers message_counter
	sent              []sent_fds
}

type control_data struct {
	data []byte
	fds  []int
}

func new_control_output(conn *net.UnixConn, on_written func(int), keeps_sent_fds bool) *control_output {
	ans := &control_output{conn: conn, on_written: on_written, keeps_sent_fds: keeps_sent_fds}
	ans.changed = sync.NewCond(&ans.mu)
	go ans.write_pending()
	return ans
}

func (o *control_output) add_fd(fd int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.finishing {
		_ = unix.Close(fd)
	} else {
		o.fds = append(o.fds, fd)
	}
}

// The data can be re-used after this returns
func (o *control_output) write(data []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.finishing || len(data) == 0 {
		return
	}
	o.pending = append(o.pending, control_data{append([]byte(nil), data...), o.fds})
	o.fds = nil
	o.changed.Broadcast()
}

func (o *control_output) write_now(d control_data) error {
	n := 0
	if len(d.fds) > 0 {
		var err error
		if n, _, err = o.conn.WriteMsgUnix(d.data[:1], unix.UnixRights(d.fds...), nil); err != nil {
			return err
		}
	}
	_, err := o.conn.Write(d.data[n:])
	return err
}

func (d *control_data) close_fds() {
	for _, fd := range d.fds {
		_ = unix.Close(fd)
	}
}

func (o *control_output) write_pending() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for {
		for len(o.pending) == 0 && !o.finishing && !o.closed {
			o.changed.Wait()
		}
		if o.closed || len(o.pending) == 0 {
			break
		}
		d := o.pending[0]
		o.pending = o.pending[1:]
		o.mu.Unlock()
		err := o.write_now(d)
		if err == nil {
			o.on_written(len(d.data))
		}
		o.mu.Lock()
		if err != nil {
			d.close_fds()
			break
		}
		if o.keeps_sent_fds {
			o.requests.feed(d.data)
			if len(d.fds) > 0 {
				// The file descriptors were sent with the first byte of their request, which
				// is at most the last one that was started
				o.sent = append(o.sent, sent_fds{d.fds, o.requests.started})
				d.fds = nil
				// the answer can have been received while the lock was not held
				o.close_answered_fds()
			}
		}
		d.close_fds()
	}
	o.close_locked()
}

// Data that was received from the daemon, the answers in which tell which
// file descriptors that were sent to it it has received
func (o *control_output) received(data []byte) {
	if !o.keeps_sent_fds {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.answers.feed(data)
	o.close_answered_fds()
}

// Must be called with the lock held
func (o *control_output) close_answered_fds() {
	for len(o.sent) > 0 && o.sent[0].until <= o.answers.answers {
		for _, fd := range o.sent[0].fds {
			_ = unix.Close(fd)
		}
		o.sent = o.sent[1:]
	}
}

func (o *control_output) close_locked() {
	for _, d := range append(o.pending, control_data{fds: o.fds}) {
		d.close_fds()
	}
	for _, s := range o.sent {
		for _, fd := range s.fds {
			_ = unix.Close(fd)
		}
	}
	o.pending, o.fds, o.sent = nil, nil, nil
	if !o.closed {
		o.closed = true
		_ = o.conn.Close()
	}
	o.changed.Broadcast()
}

func (o *control_output) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.close_locked()
}

// Close the socket once everything that is pending is written
func (o *control_output) finish() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.finishing = true
	o.changed.Broadcast()
}

func (o *control_output) wait_for_close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for !o.closed {
		o.changed.Wait()
	}
}
