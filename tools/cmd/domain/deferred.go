// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"

	"github.com/kovidgoyal/kitty/tools/vt"
)

// Images can be large, so the state that a client gets on attaching has them
// blank, see vt.DeferredImageData. Their data is sent afterwards, as the socket
// accepts it, with the output of the program sent in between, so that the
// window of the client is not frozen while it arrives.

const (
	// How much of the data of images is sent at a time
	image_data_piece = 16 * 1024
	// While there is data of images to send, a piece of it is sent after this
	// much output, so that a lot of output does not hold it back forever
	output_per_image_data_piece = 4 * image_data_piece
)

// Output that is sent to a client once the screen has parsed it
type unsent_output struct {
	a    *attachment
	data []byte
}

// Send the output of the program to the client, now if it has all the data of
// images, otherwise it is added to unsent. Must be called with the mutex held.
func (w *window) send_output(a *attachment, data []byte, unsent []unsent_output) []unsent_output {
	if a.deferred == nil {
		a.out.write(data)
		return unsent
	}
	return append(unsent, unsent_output{a, data})
}

// Send output to a client that is yet to get all the data of images, after the
// screen has parsed it. accessed are the images that commands in it use. Must
// be called with the mutex held.
func (w *window) send_between_image_data(a *attachment, data []byte, accessed []vt.ImageAccess) {
	// nothing partial was sent, so this can be sent before the output
	if d := a.deferred.Use(accessed); d != "" {
		a.out.write([]byte(d))
	}
	if a.deferred.IsEmpty() {
		w.end_image_data(a)
		a.out.write(data)
		return
	}
	stream := append(a.held, data...)
	end, ok := w.end_of_complete_output(a, stream)
	if !ok {
		a.held = stream
		w.send_all_image_data(a)
		return
	}
	a.out.write(stream[:end])
	a.held = bytes.Clone(stream[end:])
	for a.output_since_image_data += end; a.deferred != nil && a.output_since_image_data >= output_per_image_data_piece; {
		a.output_since_image_data -= output_per_image_data_piece
		w.send_image_data_piece(a)
	}
}

// Where the last complete escape code and character of the output, that the
// screen has parsed, ends. False if that cannot be told. What follows is held
// back, so that the data of images can be sent at any time. Must be called with
// the mutex held.
func (w *window) end_of_complete_output(a *attachment, stream []byte) (int, bool) {
	if w.broken {
		return 0, false
	}
	unfinished := w.parser.Unfinished()
	// what the inliner holds is not in the stream yet, it holds from the start of a code
	n := len(unfinished) - len(a.inliner.pending)
	if n <= 0 {
		return len(stream), true
	}
	if !bytes.HasSuffix(stream, unfinished[:min(n, len(unfinished))]) {
		return 0, false
	}
	return len(stream) - n, true
}

// Must be called with the mutex held
func (w *window) send_image_data_piece(a *attachment) {
	if d := a.deferred.Next(image_data_piece); d != "" {
		a.out.write([]byte(d))
	}
	if a.deferred.IsEmpty() {
		w.end_image_data(a)
	}
}

// All the data of images was sent. Must be called with the mutex held.
func (w *window) end_image_data(a *attachment) {
	a.out.write([]byte(state_end))
	a.out.write(a.held)
	a.deferred, a.held = nil, nil
}

// Send what remains, without waiting for the socket. Must be called with the
// mutex held.
func (w *window) send_all_image_data(a *attachment) {
	if a.deferred != nil {
		a.out.write([]byte(a.deferred.All()))
		w.end_image_data(a)
	}
}

// Send the data of images as the socket accepts it
func (w *window) feed_image_data(a *attachment, d *vt.DeferredImageData) {
	for {
		a.out.wait_until_written()
		w.mu.Lock()
		// it is replaced when the state is sent again and removed once all is sent
		if a.deferred != d || a.out.is_closed() {
			w.mu.Unlock()
			return
		}
		w.send_image_data_piece(a)
		w.mu.Unlock()
	}
}
