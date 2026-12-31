// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"net"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const read_last_input_for = 100 * time.Millisecond

// Writes to a socket without ever blocking the caller. What the socket does not
// accept at once is kept and written by a goroutine.
type output struct {
	conn *net.UnixConn
	mu   sync.Mutex
	// Signalled when any of the fields below change
	changed *sync.Cond
	pending []byte
	// Whether the goroutine is writing, so that nothing can be written directly
	writing bool
	// Close the socket after writing what is pending
	finishing bool
	// Nothing more can be written
	closed         bool
	is_conn_closed bool
	// The socket is still being read from, the reader closes it
	is_read_only bool
	// If not nil, called with the number of bytes the socket accepted. Set before
	// anything is written. Must not block or use the output.
	on_written func(int)
}

func new_output(conn *net.UnixConn) *output {
	ans := &output{conn: conn}
	ans.changed = sync.NewCond(&ans.mu)
	go ans.write_pending()
	return ans
}

// The data can be re-used after this returns
func (o *output) write(data []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.finishing {
		return
	}
	if !o.writing && len(o.pending) == 0 {
		// avoids the latency of waking up the goroutine
		n := o.write_now(data)
		data = data[n:]
		if n > 0 && o.on_written != nil {
			o.on_written(n)
		}
	}
	if len(data) > 0 {
		o.pending = append(o.pending, data...)
		o.changed.Broadcast()
	}
}

// Write as much as the socket accepts without blocking. Errors are left for
// the goroutine to deal with.
func (o *output) write_now(data []byte) (written int) {
	rc, err := o.conn.SyscallConn()
	if err != nil {
		return 0
	}
	_ = rc.Write(func(fd uintptr) bool {
		for written < len(data) {
			n, err := unix.Write(int(fd), data[written:])
			if err == unix.EINTR {
				continue
			}
			if err != nil || n <= 0 {
				break
			}
			written += n
		}
		return true
	})
	return
}

func (o *output) write_pending() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for {
		for len(o.pending) == 0 && !o.finishing && !o.closed {
			o.changed.Wait()
		}
		if o.closed || len(o.pending) == 0 {
			break
		}
		data := o.pending
		o.pending, o.writing = nil, true
		// otherwise wait() sleeps until the write is done, with nothing pending
		o.changed.Broadcast()
		o.mu.Unlock()
		n, err := o.conn.Write(data)
		if n > 0 && o.on_written != nil {
			o.on_written(n)
		}
		o.mu.Lock()
		o.writing = false
		if err != nil && !o.finishing && !o.closed {
			// The other end closed the socket, there can still be data from
			// it to read. The reader closes the socket after that.
			o.closed, o.pending = true, nil
			o.changed.Broadcast()
			return
		}
		if err != nil {
			break
		}
		o.changed.Broadcast()
	}
	if !o.is_read_only {
		o.close_locked()
	}
}

func (o *output) close_locked() {
	o.closed, o.pending = true, nil
	if !o.is_conn_closed {
		o.is_conn_closed = true
		_ = o.conn.Close()
	}
	o.changed.Broadcast()
}

// Close the socket now, dropping what is pending
func (o *output) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.close_locked()
}

// Stop writing and drop what is pending. What the other end has already sent
// can still be read, for a short time, after which the reader must close the socket.
func (o *output) close_after_reading() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.is_conn_closed {
		return
	}
	o.closed, o.pending, o.is_read_only = true, nil, true
	_ = o.conn.CloseWrite() // the other end notices that it is closed
	_ = o.conn.SetReadDeadline(time.Now().Add(read_last_input_for))
	o.changed.Broadcast()
}

// Close the socket once everything that is pending is written
func (o *output) finish() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.finishing = true
	if o.closed {
		o.close_locked()
	}
	o.changed.Broadcast()
}

// Wait until at most limit bytes are pending or the socket is closed
func (o *output) wait(limit int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for len(o.pending) > limit && !o.closed {
		o.changed.Wait()
	}
}

// Wait until the socket accepted everything or is closed
func (o *output) wait_until_written() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for (o.writing || len(o.pending) > 0) && !o.closed {
		o.changed.Wait()
	}
}

func (o *output) wait_for_close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for !o.closed {
		o.changed.Wait()
	}
}

func (o *output) is_closed() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.closed
}

func (o *output) num_pending() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.pending)
}
