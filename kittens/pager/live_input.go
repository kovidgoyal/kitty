// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"slices"
)

var _ = fmt.Print

// The input of --live-input, the scrollback of a window, which kitty appends
// the lines the window gets to while the pager runs. The rows of the screen
// of the window, which can still change, are the tail of the input, which
// kitty replaces, with markers in the input, see LiveHistoryFeed in
// kitty/scrollback_pager.py:
//
//	ESC P @kitty-pager-tail|start ESC \  the data after it is the tail
//	ESC P @kitty-pager-tail|drop ESC \   remove the tail
//
// The markers are removed from the input.

const live_marker_prefix = "\x1bP@kitty-pager-tail|"
const live_marker_suffix = "\x1b\\"

// The longest a marker can be, so that a marker that does not end is not
// waited for forever
const max_live_marker_len = len(live_marker_prefix) + 16 + len(live_marker_suffix)

type live_input struct {
	// The start of a marker, at the end of the data read so far
	pending []byte
	// The size of the source where the tail starts, -1 if there is none
	tail_start int64
	// Whether the tail was removed, after which the rows of the input are
	// no longer counted, see row_locator, as the rows to find are in the
	// input as it was first given
	dropped bool
}

func new_live_input() *live_input { return &live_input{tail_start: -1} }

// The length of the end of data that is the start of a marker
func partial_marker_len(data []byte) int {
	for i := max(0, len(data)-len(live_marker_prefix)+1); i < len(data); i++ {
		if data[i] == 0x1b && bytes.HasPrefix([]byte(live_marker_prefix), data[i:]) {
			return len(data) - i
		}
	}
	return 0
}

// Handle the data read, with its markers, calling add with the data between
// them, before the source is changed for a marker
func (self *live_input) feed(data []byte, src *Source, add func([]byte)) {
	if len(self.pending) > 0 {
		data = append(self.pending, data...)
		self.pending = nil
	}
	for len(data) > 0 {
		idx := bytes.Index(data, []byte(live_marker_prefix))
		if idx < 0 {
			n := len(data) - partial_marker_len(data)
			add(data[:n])
			self.pending = slices.Clone(data[n:])
			return
		}
		add(data[:idx])
		data = data[idx:]
		end := bytes.Index(data, []byte(live_marker_suffix))
		if end < 0 || end > max_live_marker_len {
			if len(data) < max_live_marker_len {
				self.pending = slices.Clone(data)
				return
			}
			// not a marker, as it does not end
			add(data[:1])
			data = data[1:]
			continue
		}
		switch string(data[len(live_marker_prefix):end]) {
		case "start":
			_, self.tail_start, _ = src.State()
		case "drop":
			if self.tail_start > -1 {
				src.Truncate(self.tail_start)
				self.tail_start = -1
			}
			self.dropped = true
		}
		data = data[end+len(live_marker_suffix):]
	}
}
