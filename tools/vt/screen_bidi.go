// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// Bidi records. The Go Screen does not reorder text, but it applies the bidi
// controls as C does: each line keeps the record of the controls (BDSM,
// CSI ? 2501 and SCP) that its text was first written under, in the bidi bits
// of LineAttrs, see kitty/line.h. Serializing the text as ANSI writes the
// controls of its paragraphs, see ANSIState.bidi_row_start(), and resizes and
// smooth scroll regions carry the records with the text.
//
// C also keeps flags per buffer, so that buffers without records are not
// looked at, and drops the records of lines left without text when it renders
// them. Neither changes what is recorded, as the record of a line without
// text is never used, see line_bidi_record(), so the Go Screen has a single
// flag, bidi_records, instead.

// The bits of LineAttrs that are the bidi record of a line: bidi_stamp,
// bidi_rtl and bidi_auto. bidi_may_reorder is for the renderer, which the Go
// Screen does not have, so it is never set.
const bidi_record_bits LineAttrs = 0b1101_0000

// Whether a has a record, or the direction a leading mark set for the first
// text of its line, line_has_bidi_bits()
func line_has_bidi_bits(a LineAttrs) bool { return a&bidi_record_bits != 0 }

// Copies the record of src, or clears it when src has none, line_attrs_set_bidi()
func line_attrs_set_bidi(dest *LineAttrs, src LineAttrs) {
	*dest = *dest&^bidi_record_bits | src&bidi_record_bits
}

// The bidi record the text of the line is written with, 0 for none. A line
// without text has none, so that the next text written to it records the
// controls current then. line_bidi_record_for_ansi()
func line_bidi_record(line Line) LineAttrs {
	if line.Attrs.Bidi_stamp() == 0 || line_is_empty(line) {
		return 0
	}
	return line.Attrs & bidi_record_bits
}

// The record of text written now, 0 when bidi mode is off or under ForceLTR,
// current_bidi_record()
func (self *Screen) current_bidi_record() (ans LineAttrs) {
	if self.Modes.BDSM && !self.ForceLTR {
		ans.Set_bidi_stamp(1)
		ans.Set_bidi_rtl(b2u8(self.bidi_rtl))
		ans.Set_bidi_auto(b2u8(self.Modes.BIDI_AUTODETECT))
	}
	return
}

// Whether text written now must update the records of the lines it is
// written to, which it can only do after a record was written, while bidi
// mode is on, see bidi_records
func (self *Screen) bidi_records_writes() bool { return self.Modes.BDSM || self.bidi_records }

// A line without a record takes the record of the text written to it. With
// bidi mode off that record is empty, and the text drops the direction a
// leading mark set. record_written_line() and stamp_line_for_bidi()
func (self *Screen) record_written_line(y uint, record LineAttrs) {
	a := &self.linebuf.attrs[y]
	switch {
	case a.Bidi_stamp() != 0:
	case record == 0:
		a.Set_bidi_rtl(0)
		a.Set_bidi_auto(0)
	case a.Bidi_auto() != 0:
		// the direction a leading mark set
		a.Set_bidi_stamp(1)
		a.Set_bidi_auto(0)
		self.bidi_records = true
	default:
		*a |= record
		self.bidi_records = true
	}
}

// Called before text is stored on line y: a record the line kept while it held
// no text is not the record of that text, bidi_line_gets_text()
func (self *Screen) bidi_line_gets_text(y uint) {
	if a := &self.linebuf.attrs[y]; a.Bidi_stamp() != 0 && line_is_empty(self.linebuf.Line(y)) {
		line_attrs_set_bidi(a, 0)
	}
}

// A leading mark fixes the direction of a line that would otherwise take it
// from its text. A line without a record gets none: its first text written in
// bidi mode takes the direction. set_record_at_leading_mark()
func (self *Screen) set_record_at_leading_mark(ch rune, record LineAttrs) {
	if record.Bidi_auto() == 0 {
		return
	}
	// Main buffer row 0 continuing a history line starts no paragraph, as no
	// other continuation row does, though the draw loop has no previous cell for it
	if self.Cursor.Y == 0 && self.IsMainLineBuf() && self.historybuf.EndsWithWrap() {
		return
	}
	a := &self.linebuf.attrs[self.Cursor.Y]
	a.Set_bidi_auto(b2u8(a.Bidi_stamp() == 0))
	a.Set_bidi_rtl(b2u8(ch == 0x200f)) // RLM
	self.bidi_records = true
}

// After a combining char was drawn, before is the text the cell it was added
// to held, record_combining_write()
func (self *Screen) record_combining_write(s *draw_state, before Ch) {
	if s.have_prev && self.linebuf.cells_for_line_readonly(s.prev_y)[s.prev_x].Ch != before {
		self.record_written_line(s.prev_y, s.record)
	}
}

// The bidi record of the paragraph that range line y continues: that of the
// first line of its paragraph above it holding one, the scrollback pager
// history included, 0 for none. Serializing lines from y writes the paragraph
// under it, see ANSIState.bidi_continue(). screen_bidi_record_above()
func (self *Screen) bidi_record_above(y int) (ans LineAttrs) {
	hb := self.historybuf
	continues_history := self.IsMainLineBuf() && hb.Count() > 0
	if (y <= 0 && !continues_history) || !self.bidi_records {
		return 0
	}
	for ; self.range_line_is_continued(y); y-- {
		if y == -int(hb.Count()) {
			// the oldest history line continues the pager history, whose paragraph comes first
			if p := hb.pager_history_bidi_open(); p != 0 {
				ans = p
			}
			break
		}
		if y == 0 && !continues_history {
			break
		}
		if rec := line_bidi_record(self.range_line(y - 1)); rec != 0 {
			ans = rec
		}
	}
	return
}
