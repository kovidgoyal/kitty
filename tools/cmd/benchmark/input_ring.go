// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package benchmark

import (
	"fmt"
	"sync/atomic"
)

var _ = fmt.Print

// A buffer that one goroutine reads the output of the program into while another parses it in place, as the I/O thread
// and main thread of kitty do, so that neither has to wait for the other unless the buffer is full or empty.
type input_ring struct {
	buf []byte
	// The total number of bytes read into and parsed from the buffer, only changed by the goroutine that does that
	num_read, num_parsed atomic.Uint64
	// Set before closed is, by the goroutine reading into the buffer
	err    error
	closed atomic.Bool
	// These have room for one item, so that a wakeup sent just before waiting for it is not lost
	data_available, space_available chan struct{}
}

func new_input_ring(size int) *input_ring {
	return &input_ring{buf: make([]byte, size), data_available: make(chan struct{}, 1), space_available: make(chan struct{}, 1)}
}

func wakeup(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default: // there is already a wakeup that has not been received
	}
}

// Read into the buffer using read until it fails or returns zero, at the end of the data
func (self *input_ring) fill(read func([]byte) (int, error)) {
	defer func() {
		self.closed.Store(true)
		wakeup(self.data_available)
	}()
	size := uint64(len(self.buf))
	for {
		num_read := self.num_read.Load()
		free := size - (num_read - self.num_parsed.Load())
		if free == 0 {
			<-self.space_available
			continue
		}
		pos := num_read % size
		n, err := read(self.buf[pos:min(size, pos+free)])
		if n > 0 {
			self.num_read.Store(num_read + uint64(n))
			wakeup(self.data_available)
		}
		if err != nil || n <= 0 {
			self.err = err
			return
		}
	}
}

// Call parse with all the data that is read, in order, until there is no more. Returns the error reading failed with.
func (self *input_ring) drain(parse func([]byte)) error {
	size := uint64(len(self.buf))
	for {
		// must be checked before looking for data, as the last data is added before it is set
		closed := self.closed.Load()
		num_parsed := self.num_parsed.Load()
		available := self.num_read.Load() - num_parsed
		if available == 0 {
			if closed {
				return self.err
			}
			<-self.data_available
			continue
		}
		pos := num_parsed % size
		data := self.buf[pos:min(size, pos+available)]
		parse(data)
		self.num_parsed.Store(num_parsed + uint64(len(data)))
		wakeup(self.space_available)
	}
}
