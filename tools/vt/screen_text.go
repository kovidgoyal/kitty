// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Lines written as text by write_lines_as_text(): the range lines [first, first+count)
type text_lines struct {
	first, count int
	// The cells of range line y, as for ANSIState.NeighbourRow
	row_cells func(y int) ([]Cell, bool)
	// The bidi record of the paragraph the first line continues
	bidi_above LineAttrs
	// The hyperlink left open by the text of the lines above, which the text then continues or closes
	hyperlink_above uint16
	// The text is appended to that of the lines above, so a bidi paragraph it opened stays open, see
	// ANSIState.bidi_continue(), and the rows above the first line are written before it when they continue it
	continues_previous bool
	// The text of the lines below is appended to the text, so a bidi paragraph they continue is left open
	continued_by_next bool
	// A newline follows the last line, unless it is continued
	trailing_newline bool
	// The placements of images in the lines, by the range line they start in,
	// written in ANSI text for the scrollback pager, see with_placements()
	placements []pager_placement
}

// The lines, with the placements of the images of the main screen in them
func (self *Screen) with_placements(tl text_lines) text_lines {
	tl.placements = self.main_grman.pager_placements(false, int32(tl.first), int32(tl.first+tl.count), self.columns, self.cell_pixel_size())
	return tl
}

// Write the lines as text, as ANSI text if as_ansi, with a \r after each line if wrap_markers. as_text_generic()
func (self *Screen) write_lines_as_text(sb *strings.Builder, tl *text_lines, as_ansi, wrap_markers bool) {
	var y int
	s := ANSIState{Hyperlinks: self.Hyperlinks, NeighbourRow: func(dy int) ([]Cell, bool) { return tl.row_cells(tl.first + y + dy) }}
	if as_ansi && tl.continues_previous {
		s.active_hyperlink_id = tl.hyperlink_above
	}
	if as_ansi && tl.count > 0 {
		s.bidi_continue(tl.bidi_above, tl.continues_previous)
	}
	need_newline, last_continued := false, false
	for y = 0; y < tl.count; y++ {
		if need_newline {
			sb.WriteByte('\n')
		}
		line := self.range_line(tl.first + y)
		continued := line.Cells[len(line.Cells)-1].W1.Next_char_was_wrapped() != 0
		continues := y > 0 || tl.continues_previous
		var tab_cells uint
		if continues {
			tab_cells, _, _ = line.cells_of_tab_from_lines_above(s.NeighbourRow)
		}
		if as_ansi {
			// less has a bug where it resets colors when it sees a \r, so work
			// around it by resetting SGR at the start of every line.
			// see https://github.com/kovidgoyal/kitty/issues/2381
			s.prev_style = CellStyle{}
			s.Output = s.Output[:0]
			s.bidi_row_start(line)
			// the placements that start in the line
			row := int32(tl.first + y)
			for len(tl.placements) > 0 && tl.placements[0].row < row {
				tl.placements = tl.placements[1:]
			}
			n := 0
			for n < len(tl.placements) && tl.placements[n].row == row {
				n++
			}
			s.placements, tl.placements = tl.placements[:n], tl.placements[n:]
			if n > 0 {
				tab_cells = 0
			}
			if y == 0 && tl.continues_previous {
				// The text continues that of the line above, which can continue on this line, and end with cells
				// not written, as they continue a multiline char written with the rows above it
				if above, known := s.neighbour_row(-1); known && above != nil && above[len(line.Cells)-1].W1.Next_char_was_wrapped() != 0 {
					s.previous_line_continued = true
					// rows that are not known are assumed to continue the char, as in Line.AsANSI()
					if last := &above[len(line.Cells)-1]; last.W2.Is_multicell() != 0 && last.W2.Y() != 0 {
						above2, known2 := s.neighbour_row(-2)
						s.skipped_to_end_of_continued_line = !known2 || (above2 != nil && above2[len(line.Cells)-1].continues_multicell_char(last, last.W2.Y()-1))
					}
				}
			}
			// The rows above the first line are written before it only when the text continues theirs
			s.WriteLine(line, tab_cells, uint(len(line.Cells)), 0, continues)
			// the paragraph is cut by the end of the lines unless the text below continues it
			s.bidi_row_end(continued && (y+1 < tl.count || tl.continued_by_next))
			if len(s.Output) > 0 {
				sb.WriteString("\x1b[m")
			}
			sb.WriteString(string(s.Output))
		} else {
			var above []Cell
			if continues {
				above, _ = tl.row_cells(tl.first + y - 1)
			}
			limit := xlimit_for_line(line.Cells)
			if continued && limit < uint(len(line.Cells)) {
				if below, ok := tl.row_cells(tl.first + y + 1); ok {
					limit = limit_of_wrapped_line(line.Cells, limit, below)
				}
			}
			sb.WriteString(string(self.unicode_in_range_with_row_above(nil, line, above, tab_cells, limit, false, continues)))
		}
		if wrap_markers {
			sb.WriteByte('\r')
		}
		last_continued = continued
		need_newline = !continued
	}
	if s.bidi_open != 0 && !(tl.continued_by_next && last_continued) {
		s.Output = s.Output[:0]
		s.bidi_close()
		sb.WriteString(string(s.Output))
	}
	if need_newline && tl.trailing_newline {
		sb.WriteByte('\n')
	}
	if s.active_hyperlink_id != 0 {
		sb.WriteString("\x1b]8;;\x1b\\")
	}
}

// The lines of the screen as shown, scrolled into the scrollback by scrolled_by lines
func (self *Screen) visual_text_lines() text_lines {
	first := -int(self.scrolled_by)
	return text_lines{first: first, count: int(self.lines), row_cells: self.range_row_cells, bidi_above: self.bidi_record_above(first)}
}

// The lines of the screen, not scrolled
func (self *Screen) screen_text_lines(continues_previous bool) text_lines {
	return text_lines{count: int(self.lines), row_cells: self.range_row_cells, bidi_above: self.bidi_record_above(0), continues_previous: continues_previous}
}

// The lines of the scrollback, from the oldest. The rows below the newest are those of the main screen, whichever
// screen is in use, and the row above the oldest is the last line of the pager history.
func (self *Screen) history_text_lines(continues_previous bool) text_lines {
	hb := self.historybuf
	return text_lines{
		first: -int(hb.Count()), count: int(hb.Count()),
		row_cells: func(y int) ([]Cell, bool) {
			switch {
			case y < 0:
				return hb.row_cells(uint(-y - 1)), true
			case y < int(self.lines):
				return self.main_linebuf.Line(uint(y)).Cells, true
			}
			return nil, true
		},
		bidi_above: hb.pager_history_bidi_open(), hyperlink_above: hb.pager_history_hyperlink_open(false),
		continues_previous: continues_previous, continued_by_next: true, trailing_newline: true,
	}
}

var kitty_ansi_pat = sync.OnceValue(func() *regexp.Regexp {
	// The escape codes of the ANSI text kitty writes, not suitable for removing escape codes in general. Replace with
	// ${1} to keep the text of sized text, which is written once, by the cells with no x or y.
	return regexp.MustCompile(`\x1b(?:\[[0-9;:]*?m|\[8[hl]|\[\?2501[hl]|\[[02] k|\]66;(?:[^;xy]*;([^\a\x1b\n]*)|[^;]*;[^\a\x1b\n]*)\a|\].*?\x1b\\)`)
})

// The pager history as text, without the escape codes unless as_ansi and without the \r at the ends of its lines
// that are continued unless wrap_markers. pagerhist() in kitty/window.py
func (self *Screen) pager_history_text(as_ansi, wrap_markers bool) string {
	ans := self.historybuf.PagerHistoryAsText(false)
	if !wrap_markers {
		ans = strings.ReplaceAll(ans, "\r", "")
	}
	if !as_ansi {
		// a space that is moved back over is removed too, strip_kitty_ansi() in C
		ans = kitty_ansi_pat().ReplaceAllString(strings.ReplaceAll(ans, " \x1b[D", ""), "${1}")
	}
	return ans
}

type AsTextOptions struct {
	// Text with the escape codes for the formatting, hyperlinks and bidi
	// controls of the cells, each line starting with SGR reset
	ANSI bool
	// Put the scrollback, the scrollback pager history included, before the
	// lines, when they are those of the main screen
	History bool
	// Put a \r at the end of every line, so that the lines that are continued
	// on the next line can be told apart
	WrapMarkers bool
	// The lines of the screen buffer that is not in use, not of the one in use
	AlternateScreen bool
	// End with the escape codes that set the position, visibility and shape of the cursor
	Cursor bool
	// The ANSI text of the main screen and its history places the images in
	// it, for the scrollback pager, which is given copies of the images, see
	// PagerVirtualPlacements()
	Placements bool
}

// The lines of the screen part of AsText(), after_history when they follow the history, with the placements of the
// images in them if add_placements
func (self *Screen) write_screen_lines_as_text(sb *strings.Builder, opts AsTextOptions, after_history, add_placements bool) {
	if opts.AlternateScreen {
		// the lines of the other buffer are written as in C, with it as the buffer in use
		original := self.linebuf
		defer func() { self.linebuf = original }()
		if self.linebuf = self.alt_linebuf; original == self.alt_linebuf {
			self.linebuf = self.main_linebuf
		}
	}
	var tl text_lines
	if opts.AlternateScreen || after_history {
		tl = self.screen_text_lines(after_history)
		if add_placements {
			tl = self.with_placements(tl)
		}
	} else {
		tl = self.visual_text_lines()
	}
	self.write_lines_as_text(sb, &tl, opts.ANSI, opts.WrapMarkers)
}

// The text of the lines of the screen, as shown, or not scrolled when the
// scrollback is added. as_text() in kitty/window.py
func (self *Screen) AsText(opts AsTextOptions) string {
	var sb strings.Builder
	add_history := opts.History && self.IsMainLineBuf() != opts.AlternateScreen
	add_placements := opts.Placements && opts.ANSI && add_history
	// The history comes first, its text continues in that of the screen
	if add_history {
		if add_placements {
			sb.WriteString(self.PagerVirtualPlacements())
		}
		pht := self.pager_history_text(opts.ANSI, opts.WrapMarkers)
		sb.WriteString(pht)
		tl := self.history_text_lines(pht != "")
		if add_placements {
			tl = self.with_placements(tl)
		}
		self.write_lines_as_text(&sb, &tl, opts.ANSI, opts.WrapMarkers)
		// the virtual placements are text of the history, even when there are none
		if opts.ANSI && (pht != "" || tl.count > 0 || add_placements) {
			sb.WriteString("\x1b[m")
		}
	}
	self.write_screen_lines_as_text(&sb, opts, add_history, add_placements)
	if opts.Cursor {
		visible := "l"
		if self.Modes.DECTCEM {
			visible = "h"
		}
		fmt.Fprintf(&sb, "\x1b[?25%s\x1b[%d;%dH", visible, self.Cursor.Y+1, self.Cursor.X+1)
		code := 0
		switch self.Cursor.Shape {
		case NO_CURSOR_SHAPE:
			blink := "h"
			if self.Cursor.NonBlinking {
				blink = "l"
			}
			sb.WriteString("\x1b[?12" + blink)
		case CURSOR_BLOCK:
			code = 1
		case CURSOR_UNDERLINE:
			code = 3
		case CURSOR_BEAM:
			code = 5
		}
		if code > 0 {
			if self.Cursor.NonBlinking {
				code++
			}
			fmt.Fprintf(&sb, "\x1b[%d q", code)
		}
	}
	return sb.String()
}
