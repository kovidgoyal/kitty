// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"fmt"
)

var _ = fmt.Print

// The prompt last visited by scrolling to a prompt or setting it directly
type last_visited_prompt_state struct {
	// The line of the prompt, relative to the top of the screen, negative for
	// lines in the history
	row         int
	preferred_y uint
	is_set      bool
}

type prompt_settings struct {
	// Whether the shell redraws its prompts when the window is resized
	redraws_prompts_at_all bool
}

// The line y, which is a line of the history for negative y, -1 being the
// newest line of the history, and ok is false if y is out of bounds
func (self *Screen) checked_range_line(y int) (Line, bool) {
	if -int(self.historybuf.Count()) <= y && y < int(self.lines) {
		return self.range_line(y), true
	}
	return Line{}, false
}

func (self *Screen) range_line(y int) Line {
	if y < 0 {
		return self.historybuf.Line(uint(-(y + 1)))
	}
	return self.linebuf.Line(uint(y))
}

// Whether the row y continues the row above it, as the line it is part of was too
// long for the width of the screen. Rows are numbered as for RowsAsANSI().
func (self *Screen) IsRowContinued(y int) bool { return self.range_line_is_continued(y) }

func (self *Screen) range_line_is_continued(y int) bool {
	if !(-int(self.historybuf.Count()) <= y && y < int(self.lines)) {
		return false
	}
	switch {
	case y < 0:
		return self.historybuf.IsLineContinued(uint(-(y + 1)))
	case y > 0:
		return self.linebuf.IsContinued(uint(y))
	}
	return self.IsMainLineBuf() && self.historybuf.Count() > 0 && self.historybuf.EndsWithWrap()
}

func (self *Screen) ShellPromptMarking(data []byte) {
	// as in C only the part before the first NUL is used
	if i := bytes.IndexByte(data, 0); i > -1 {
		data = data[:i]
	}
	if len(data) == 0 || self.Cursor.Y >= self.lines {
		return
	}
	attrs := &self.linebuf.attrs[self.Cursor.Y]
	switch data[0] {
	case 'A':
		pk := PROMPT_START
		self.prompt_settings = prompt_settings{redraws_prompts_at_all: true}
		for _, token := range bytes.Split(data[1:], []byte{';'}) {
			switch string(token) {
			case "k=s":
				pk = SECONDARY_PROMPT
			case "redraw=0":
				self.prompt_settings.redraws_prompts_at_all = false
			}
		}
		attrs.Set_prompt_kind(uint8(pk))
	case 'C':
		attrs.Set_prompt_kind(uint8(OUTPUT_START))
	}
}

// Keep the last visited prompt on the same content when the lines in
// [top, bottom] of the main screen are scrolled by one. via_history means the
// line scrolled off the top goes into the scrollback (up) or the line scrolled
// in at the top comes from it (down), so the scrollback rows move too.
func (self *Screen) last_visited_prompt_index(top, bottom uint, up, via_history bool) {
	p := &self.last_visited_prompt
	if !p.is_set || !self.IsMainLineBuf() {
		return
	}
	t, b := int(top), int(bottom)
	if p.row > b || (!via_history && p.row < t) {
		return
	}
	if up {
		if !via_history && p.row == t {
			p.is_set = false
		} else {
			p.row--
			// a full scrollback drops its oldest line when one is added
			if p.row < -int(self.historybuf.Count()) {
				p.is_set = false
			}
		}
	} else if p.row == b {
		p.is_set = false
	} else {
		p.row++
	}
}

// Keep the last visited prompt on the same content when count lines are
// inserted or deleted at row at, moving the lines in [at, bottom].
func (self *Screen) last_visited_prompt_insert_or_delete_lines(at, bottom, count uint, insert bool) {
	p := &self.last_visited_prompt
	if !p.is_set || !self.IsMainLineBuf() || p.row < int(at) || p.row > int(bottom) {
		return
	}
	r := uint(p.row)
	if insert {
		if count > bottom-r {
			p.is_set = false // pushed out of the region
		} else {
			p.row += int(count)
		}
	} else if count > r-at {
		p.is_set = false // deleted
	} else {
		p.row -= int(count)
	}
}

// The scrolled_by that shows the last visited prompt at the row it was
// visited at, if the scrollback allows it
func (self *Screen) last_visited_prompt_viewport() (y, scrolled_by uint, ok bool) {
	p := &self.last_visited_prompt
	if !p.is_set || !self.IsMainLineBuf() {
		return 0, 0, false
	}
	history_count := int(self.historybuf.Count())
	if p.row < -history_count || p.row >= int(self.lines) {
		return 0, 0, false
	}
	sb := max(0, min(int(p.preferred_y)-p.row, history_count))
	return uint(p.row + sb), uint(sb), true
}

// Remember the prompt at row y of the viewport as the last visited. Returns
// false, leaving it unchanged, if y is not a row of the screen.
func (self *Screen) SetLastVisitedPrompt(y uint) bool {
	if y >= self.lines {
		return false
	}
	self.last_visited_prompt = last_visited_prompt_state{row: int(y) - int(self.scrolled_by), preferred_y: y, is_set: true}
	return true
}

// Scroll the viewport to the num_of_prompts_to_jump-th prompt, backwards if
// negative, forwards if positive, or to the last visited prompt if zero.
// Returns true if the viewport moved.
func (self *Screen) ScrollToPrompt(num_of_prompts_to_jump, scroll_offset int) bool {
	if !self.IsMainLineBuf() {
		return false
	}
	old := self.scrolled_by
	if num_of_prompts_to_jump == 0 {
		_, scrolled_by, ok := self.last_visited_prompt_viewport()
		if !ok {
			return false
		}
		self.scrolled_by = scrolled_by
	} else {
		delta := 1
		if num_of_prompts_to_jump < 0 {
			delta, num_of_prompts_to_jump = -1, -num_of_prompts_to_jump
		}
		oldest_y := -int(self.historybuf.Count())
		y := -int(self.scrolled_by)
		in_bounds := func() bool { return y < int(self.lines) && y >= oldest_y }
		if !in_bounds() {
			return false
		}
		y += scroll_offset
		for num_of_prompts_to_jump > 0 {
			y += delta
			if !in_bounds() {
				return false
			}
			if PromptKind(self.range_line(y).Attrs.Prompt_kind()) == PROMPT_START {
				num_of_prompts_to_jump--
			}
		}
		viewport_top := max(oldest_y, min(0, y-scroll_offset))
		self.scrolled_by = uint(-viewport_top)
		// The context above the prompt can include another command's output.
		if prompt_y := y - viewport_top; prompt_y >= 0 && prompt_y < int(self.lines) {
			self.SetLastVisitedPrompt(uint(prompt_y))
		} else {
			self.SetLastVisitedPrompt(0)
		}
	}
	return old != self.scrolled_by
}

// Before a resize, the lines of the prompt the cursor is in are moved out of
// the way, as the shell will redraw them. They are returned in prompt_copy and
// the number of lines above the cursor is returned. Returns the number of lines
// moved.
func (self *Screen) prevent_current_prompt_from_rewrapping(prompt_copy *LineBuf) (num_of_prompt_lines, num_of_prompt_lines_above_cursor uint) {
	if !self.prompt_settings.redraws_prompts_at_all {
		return 0, 0
	}
	lb := self.main_linebuf
	y := int(self.Cursor.Y)
search:
	for ; y >= 0; y-- {
		switch PromptKind(lb.attrs[y].Prompt_kind()) {
		case PROMPT_START, SECONDARY_PROMPT:
			break search
		case OUTPUT_START:
			return 0, 0
		}
	}
	if y < 0 {
		return 0, 0
	}
	// we have identified a prompt at which the cursor is present, the shell
	// will redraw this prompt. However when doing so it gets confused if the
	// cursor vertical position relative to the first prompt line changes. This
	// can easily be seen for instance in zsh when a right side prompt is used
	// so when resizing, simply blank all lines after the current
	// prompt and trust the shell to redraw them.
	// technically only need to nuke partial multichar cells but since we dont
	// know what the shell will do in terms of clearing, best to be safe and
	// nuke all
	// The chars can extend into the history, which is why this is not done on the linebuf alone.
	if self.multiline_chars_used {
		func() {
			orig := self.linebuf
			self.linebuf = lb
			defer func() { self.linebuf = orig }()
			self.nuke_multiline_char_intersecting_with(0, self.columns, uint(y), lb.ynum, true)
		}()
	}
	for ; y < int(lb.ynum); y++ {
		prompt_copy.set_line(num_of_prompt_lines, lb.Line(uint(y)))
		num_of_prompt_lines++
		lb.ClearLine(uint(y), false)
		if y <= int(self.Cursor.Y) {
			// this is needed because Resize() checks to see if the cursor is beyond the content,
			// so insert some fake content
			lb.cells_for_line(uint(y))[0].SetChar(' ')
			if y < int(self.Cursor.Y) {
				num_of_prompt_lines_above_cursor++
			}
		}
	}
	return num_of_prompt_lines, num_of_prompt_lines_above_cursor
}

// A blank line at the cursor, where output starts, must be preserved by
// reflow, so a dummy char is inserted. Returns true if it was.
func (self *Screen) preserve_blank_output_start_line(cursor *Cursor, lb *LineBuf) bool {
	if cursor.X != 0 || cursor.Y >= lb.ynum || (cursor.Y > 0 && lb.LineEndsWithContinuation(cursor.Y-1)) {
		return false
	}
	if cursor.Y == 0 && lb == self.main_linebuf && self.historybuf.EndsWithWrap() {
		return false
	}
	// only blank lines after the last line with text are not preserved by reflow
	for y := cursor.Y; y < lb.ynum; y++ {
		if xlimit_for_line(lb.cells_for_line_readonly(y)) > 0 {
			return false
		}
	}
	lb.cells_for_line(cursor.Y)[0].SetChar('<')
	cursor.X++
	return true
}

// The cursor was moved past the marker, so the marker is just before it. It is
// not necessarily at the start of the line, as rewrap places it after the lower
// rows of multiline chars from the lines above.
func remove_blank_output_line_reservation_marker(cursor *Cursor, lb *LineBuf) {
	if cursor.Y >= lb.ynum {
		return
	}
	cells := lb.cells_for_line(cursor.Y)
	is_marker := func(x uint) bool { return cells[x].W2.Is_multicell() == 0 && cells[x].IsChar('<') }
	x := uint(0)
	if cursor.X > 0 {
		x = min(cursor.X, lb.xnum) - 1
	}
	// the cursor is kept inside the row when the marker is in its last cell
	if cursor.X+1 == lb.xnum && is_marker(cursor.X) {
		x = cursor.X
	}
	if !is_marker(x) {
		x = 0
	}
	if is_marker(x) {
		cells[x].SetChar(0)
	}
	cursor.X = x
}

// OSC 7 and ConEmu's OSC 9;9, which give the working directory of the
// program, as a URL or a path. OSC 6 is ignored.
func (self *Screen) ProcessCwdNotification(code uint, data []byte) {
	switch code {
	case 7:
		self.last_reported_cwd = append([]byte{}, data...)
	case 9:
		// a plain, possibly quoted path, only absolute paths are meaningful
		if len(data) > 1 && data[0] == '"' && data[len(data)-1] == '"' {
			data = data[1 : len(data)-1]
		}
		if len(data) > 0 && data[0] == '/' {
			self.last_reported_cwd = append([]byte("kitty-shell-cwd://"), data...)
		}
	}
}

// The working directory the program last reported, as a URL, ok is false if
// it reported none since the last reset
func (self *Screen) LastReportedCwd() (url string, ok bool) {
	return string(self.last_reported_cwd), self.last_reported_cwd != nil
}
