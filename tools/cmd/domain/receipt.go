// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/binary"
)

// A socket that is sent with SCM_RIGHTS and that only exists in the message
// carrying it, as the sender closed its copy, can be emptied by macOS when
// other UNIX sockets are closed at the same time. The receiver then reads EOF
// from it, even though its peer is open. So the sender keeps its copy until the
// receiver is known to have its own, which is when the request the socket was
// sent with was answered, as the daemon answers every request, in order.

// The JSON of events starts with this, that of the answers to requests with their id
var event_prefix = []byte(`{"event"`)

// Counts the messages in a stream of messages encoded by encode_message()
type message_counter struct {
	header     [4]byte
	have       int // bytes of the header that were seen
	in_payload bool
	remaining  uint32 // bytes of the payload still to come
	prefix     []byte // the start of the payload
	// messages whose first byte was seen
	started uint64
	// complete messages that are not events
	answers uint64
}

func (c *message_counter) feed(data []byte) {
	for len(data) > 0 {
		if !c.in_payload {
			if c.have == 0 {
				c.started++
			}
			n := copy(c.header[c.have:], data)
			c.have += n
			data = data[n:]
			if c.have < len(c.header) {
				return
			}
			c.have, c.prefix = 0, c.prefix[:0]
			c.remaining = binary.BigEndian.Uint32(c.header[:])
			c.in_payload = true
		}
		n := min(len(data), int(c.remaining))
		if need := len(event_prefix) - len(c.prefix); need > 0 {
			c.prefix = append(c.prefix, data[:min(n, need)]...)
		}
		c.remaining -= uint32(n)
		data = data[n:]
		if c.remaining == 0 {
			c.in_payload = false
			if !bytes.HasPrefix(c.prefix, event_prefix) {
				c.answers++
			}
		}
	}
}

// File descriptors that were sent, which are closed once the requests up to
// and including the one with the given number were answered
type sent_fds struct {
	fds   []int
	until uint64
}
