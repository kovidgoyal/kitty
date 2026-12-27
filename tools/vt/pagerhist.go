// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"fmt"
	"math"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// The lines that no longer fit in the history buffer, as the UTF-8 encoded text
// with ANSI formatting codes that the lines are written as. Only the last
// maximum_size bytes are kept. Soft wrapped lines are separated by \r and
// hard wrapped lines by \r\n, so it can be rewrapped when the screen is resized.
type pager_history struct {
	buf          []byte
	start        int // the first byte of buf that is part of the history
	maximum_size int
	// Whether the screen was resized since the history was written
	rewrap_needed bool
	// The cells of the last line written, so that the lines of the history
	// buffer know the line above them, empty if it is not known
	last_line []Cell
	// The hyperlink that is open at the end of the text, which continues in the lines that follow.
	// hyperlink_max_number, the id of no hyperlink, when it is no longer in the pool, see remap_pagerhist_hyperlink()
	active_hyperlink_id uint16
	// The bidi record of the paragraph that is open at the end of the text, see ANSIState.bidi_row_start()
	bidi_open LineAttrs
	// The text of the line push() writes, as code points then as UTF-8, kept
	// so that they are not allocated for each line
	output []rune
	text   []byte
}

func (ph *pager_history) forget_last_line() { ph.last_line = ph.last_line[:0] }

func (ph *pager_history) len() int { return len(ph.buf) - ph.start }

func (ph *pager_history) bytes() []byte { return ph.buf[ph.start:] }

func (ph *pager_history) clear() {
	ph.buf, ph.start, ph.rewrap_needed, ph.active_hyperlink_id, ph.bidi_open = ph.buf[:0], 0, false, 0, 0
	ph.forget_last_line()
}

// Returns false if b is too large to be stored
func (ph *pager_history) write(b []byte) bool {
	if len(b) > ph.maximum_size {
		return false
	}
	ph.append(b)
	return true
}

// Write UTF-8 text of any size, of which only the last maximum_size bytes are kept, as it is written character by
// character. Returns false if a character is too large to be stored.
func (ph *pager_history) write_text(s []byte) bool {
	if ph.maximum_size < utf8.UTFMax {
		for rest := s; len(rest) > 0; {
			r, n := utf8.DecodeRune(rest)
			if utf8.RuneLen(r) > ph.maximum_size {
				return false
			}
			rest = rest[n:]
		}
	}
	if len(s) > ph.maximum_size {
		s = s[len(s)-ph.maximum_size:]
	}
	ph.append(s)
	return true
}

func (ph *pager_history) append(b []byte) {
	if ph.start > 0 && ph.start >= ph.len() {
		// remove the part that was dropped, amortized
		ph.buf = ph.buf[:copy(ph.buf, ph.buf[ph.start:])]
		ph.start = 0
	}
	ph.buf = append(ph.buf, b...)
	if excess := ph.len() - ph.maximum_size; excess > 0 {
		ph.start += excess
	}
}

func (ph *pager_history) write_string(s string) bool { return ph.write([]byte(s)) }

// Add the line, which is leaving the history buffer
func (ph *pager_history) push(line Line, hyperlinks *HyperlinkPool, neighbour_row func(dy int) ([]Cell, bool)) {
	s := ANSIState{Output: ph.output[:0], Hyperlinks: hyperlinks, NeighbourRow: neighbour_row, active_hyperlink_id: ph.active_hyperlink_id, bidi_open: ph.bidi_open}
	continued := line.Cells[len(line.Cells)-1].W1.Next_char_was_wrapped() != 0
	s.bidi_row_start(line)
	tab_cells, _, _ := line.cells_of_tab_from_lines_above(neighbour_row)
	s.WriteLine(line, tab_cells, uint(len(line.Cells)), 0, true)
	s.bidi_row_end(continued)
	ph.output = s.Output
	ph.text = ph.text[:0]
	for _, r := range s.Output {
		ph.text = utf8.AppendRune(ph.text, r)
	}
	ph.write_string("\x1b[m")
	if ph.write_text(ph.text) {
		ph.active_hyperlink_id = s.active_hyperlink_id
		ph.bidi_open = s.bidi_open
		ph.last_line = append(ph.last_line[:0], line.Cells...)
		if continued {
			ph.write_string("\r")
		} else {
			ph.write_string("\r\n")
		}
	} else {
		ph.forget_last_line() // the line is not in it
	}
}

// Remove the leading bytes that are not valid UTF-8, as it is cut off at an arbitrary byte
func (ph *pager_history) ensure_start_is_valid_utf8() {
	b := ph.bytes()
	n := 0
	for n < min(len(b), 8) {
		r, sz := utf8.DecodeRune(b[n:])
		if r != utf8.RuneError || sz > 1 {
			break
		}
		n++
	}
	ph.start += n
}

// Rewrap the history to have at most cells_in_line cells in a line, the soft wraps being \r
func (ph *pager_history) rewrap(cells_in_line int) {
	ph.rewrap_needed = false
	if ph.len() == 0 {
		return
	}
	src := ph.bytes()
	out := make([]byte, 0, len(src)+4096)
	w := wcswidth.CreateWCWidthIterator()
	num_in_current_line := 0
	for len(src) > 0 {
		r, sz := utf8.DecodeRune(src)
		rec := src[:sz]
		src = src[sz:]
		if r == '\r' {
			continue
		}
		var ch_width int
		if r == '\n' {
			w.Reset()
			ch_width = 1
		} else {
			ch_width = w.Parse(rec)
		}
		// a char added to the previous cell, such as a spacing mark, must not be wrapped away from it
		if num_in_current_line+ch_width > cells_in_line && !(r != '\n' && w.LastCombined()) {
			out = append(out, '\r')
			num_in_current_line = 0
		}
		if ch_width >= 0 || num_in_current_line >= -ch_width {
			num_in_current_line += ch_width
		}
		out = append(out, rec...)
		if r == '\n' {
			num_in_current_line = 0
		}
	}
	ph.buf, ph.start = out, 0
	if ph.len() > ph.maximum_size {
		ph.start = ph.len() - ph.maximum_size
	}
}

// The bidi record of the paragraph the pager history ends in, which the oldest line of the history continues, 0 for none
func (self *HistoryBuf) pager_history_bidi_open() LineAttrs {
	if self.pagerhist != nil {
		return self.pagerhist.bidi_open
	}
	return 0
}

// Called when the history becomes empty: no history line is left to continue
// the paragraph the pager history ends in, and the serializers of the screen
// do not look up its record, so its controls are reset where its text ends.
// pagerhist_close_bidi_if_history_empty()
func (self *HistoryBuf) pager_history_close_bidi_if_empty() {
	ph := self.pagerhist
	if self.count > 0 || ph == nil || ph.bidi_open == 0 {
		return
	}
	s := ANSIState{bidi_open: ph.bidi_open}
	s.bidi_close()
	if ph.write_string(string(s.Output)) {
		ph.bidi_open = 0
	}
}

// Set the maximum size in bytes of the scrollback pager history, zero disables it. Existing contents are removed.
func (self *HistoryBuf) SetPagerHistorySize(sz uint) {
	if sz == 0 {
		self.pagerhist = nil
	} else {
		self.pagerhist = &pager_history{maximum_size: int(min(sz, math.MaxInt))}
	}
}

// Write text directly to the pager history
func (self *HistoryBuf) PagerHistoryWrite(text string) {
	if self.pagerhist != nil {
		self.pagerhist.write_string(text)
	}
}

func (self *HistoryBuf) PagerHistoryRewrap(cells_in_line uint) {
	if self.pagerhist != nil {
		self.pagerhist.ensure_start_is_valid_utf8()
		self.pagerhist.rewrap(int(cells_in_line))
	}
}

func (self *HistoryBuf) pager_history_for_export(upto_output_start bool) []byte {
	ph := self.pagerhist
	if ph == nil || ph.len() == 0 {
		return nil
	}
	ph.ensure_start_is_valid_utf8()
	if ph.rewrap_needed {
		ph.rewrap(int(self.xnum))
	}
	ans := ph.bytes()
	if upto_output_start {
		if p := bytes.LastIndex(ans, []byte("\x1b]133;C\x1b\\")); p > -1 {
			ans = ans[p:]
		}
	}
	return ans
}

// The pager history as bytes. If upto_output_start is true then only from the last shell integration output start mark.
func (self *HistoryBuf) PagerHistoryAsBytes(upto_output_start bool) []byte {
	return bytes.Clone(self.pager_history_for_export(upto_output_start))
}

// The hyperlink open at the end of the pager history, which the text of the oldest line continues or closes, 0 for none.
// It is 0 too when the exported part of the pager history, see PagerHistoryAsBytes(), does not contain the opening
// escape code of the link, so that the lines written after it open the link themselves.
func (self *HistoryBuf) pager_history_hyperlink_open(upto_output_start bool) uint16 {
	if ph := self.pagerhist; ph != nil && ph.active_hyperlink_id != 0 && bytes.Contains(self.pager_history_for_export(upto_output_start), []byte("\x1b]8;")) {
		return ph.active_hyperlink_id
	}
	return 0
}

// The text of the pager history, see PagerHistoryAsBytes(), with invalid UTF-8
// removed. Empty if there is no pager history.
func (self *HistoryBuf) PagerHistoryAsText(upto_output_start bool) string {
	return string(bytes.ToValidUTF8(self.PagerHistoryAsBytes(upto_output_start), nil))
}

// The garbage collection of the hyperlink pool renumbers the hyperlinks of the
// cells, the hyperlink open at the end of the pager history must follow,
// otherwise its old id can be that of another hyperlink, which the line
// written next would then not open. A hyperlink no cell has is dropped from
// the pool while it is still open in the pager history, it gets an id no
// hyperlink has, so that the line written next closes it or opens its own.
func (self *HistoryBuf) remap_pagerhist_hyperlink(gc *HyperlinkGC) {
	if ph := self.pagerhist; ph != nil && ph.active_hyperlink_id != 0 {
		if ph.active_hyperlink_id = gc.mapped(ph.active_hyperlink_id); ph.active_hyperlink_id == 0 {
			ph.active_hyperlink_id = hyperlink_max_number
		}
	}
}

// Set the maximum size in bytes of the scrollback pager history of the screen, zero disables it
func (self *Screen) SetScrollbackPagerHistorySize(sz uint) { self.historybuf.SetPagerHistorySize(sz) }

// The text of the scrollback pager history, see HistoryBuf.PagerHistoryAsBytes()
func (self *Screen) ScrollbackPagerHistory(upto_output_start bool) []byte {
	return self.historybuf.PagerHistoryAsBytes(upto_output_start)
}
