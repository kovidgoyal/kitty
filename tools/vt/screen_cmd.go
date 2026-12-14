// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"strings"
)

var _ = fmt.Print

// The lines of the output of a command, as set by shell prompt marking
type output_offset struct {
	// The first line, relative to the top of the screen, negative for lines in the history
	start               int
	num_lines           uint
	reached_upper_limit bool
}

// Find the output of a command, in the direction given by direction: upwards
// if negative, downwards if positive, or around start_screen_y if zero.
func (self *Screen) find_cmd_output(oo *output_offset, start_screen_y, scrolled_by uint, direction int, on_screen_only bool) bool {
	var found_prompt, found_output, found_next_prompt bool
	var start, end int
	init_y := int(start_screen_y) - int(scrolled_by)
	y1, y2 := init_y, init_y
	upward_limit := -int(self.historybuf.Count())
	downward_limit := int(self.lines) - 1
	screen_limit := -int(scrolled_by) + downward_limit
	kind := func(y int) (PromptKind, bool) {
		if line, ok := self.checked_range_line(y); ok {
			return PromptKind(line.Attrs.Prompt_kind()), true
		}
		return UNKNOWN_PROMPT_KIND, false
	}

	// find around
	if direction == 0 {
		switch k, _ := kind(y1); k {
		case PROMPT_START:
			found_prompt = true
			// change direction to downwards to find command output
			direction = 1
		case OUTPUT_START:
			found_output, start, found_prompt = true, y1, true
			direction = 1
		}
		y1--
		y2++
	}

	// find upwards
	if direction <= 0 {
		// find around: only needs to find the first output start
		// find upwards: find prompt after the output, and the first output
		for ; y1 >= upward_limit; y1-- {
			k, _ := kind(y1)
			if k == PROMPT_START {
				if direction == 0 {
					found_prompt = true
					break
				}
				found_next_prompt = true
				end = y1
			} else if k == OUTPUT_START {
				found_output, start, found_prompt = true, y1, true
				break
			}
		}
		if y1 < upward_limit {
			oo.reached_upper_limit = true
			found_output = direction != 0
			start = upward_limit
			found_prompt = direction != 0
		}
	}

	// find downwards
	if direction >= 0 {
		for ; y2 <= downward_limit; y2++ {
			if on_screen_only && !found_output && y2 > screen_limit {
				break
			}
			k, _ := kind(y2)
			if k == PROMPT_START {
				if !found_prompt {
					if direction == 0 {
						found_next_prompt = true
						end = y2
						break
					}
					found_prompt = true
				} else if !found_output {
					// skip fetching wrapped prompt lines
					for self.range_line_is_continued(y2) {
						y2++
					}
				} else if !found_next_prompt {
					found_next_prompt = true
					end = y2
					break
				}
			} else if k == OUTPUT_START && !found_output {
				found_output = true
				start = y2
				found_prompt = true
			}
		}
	}

	switch {
	case found_next_prompt:
		oo.num_lines = 0
		if end >= start {
			oo.num_lines = uint(end - start)
		}
	case found_output:
		if direction < 0 {
			end = min(init_y, downward_limit) + 1
		} else {
			end = downward_limit + 1
		}
		oo.num_lines = 0
		if end >= start {
			oo.num_lines = uint(end - start)
		}
	default:
		return false
	}
	oo.start = start
	return oo.num_lines > 0
}

// Which command output to get with CmdOutput
const (
	CMD_OUTPUT_LAST_RUN = iota
	CMD_OUTPUT_FIRST_ON_SCREEN
	CMD_OUTPUT_LAST_VISITED
	CMD_OUTPUT_LAST_NON_EMPTY
)

// The text of the output of a command, ok is false if there is no such output,
// in which case text is empty. That is also the case when the alternate screen
// is in use, with reached_upper_limit false. reached_upper_limit is true when
// the output starts at the oldest line of the history, in which case it may
// continue in the pager history.
func (self *Screen) CmdOutput(which int, as_ansi bool) (text string, reached_upper_limit, ok bool) {
	if !self.IsMainLineBuf() {
		return "", false, false
	}
	var oo output_offset
	found := false
	switch which {
	case CMD_OUTPUT_LAST_RUN:
		// When scrolled, the starting point of the search for the last command output
		// is actually out of the screen, so add the number of scrolled lines
		found = self.find_cmd_output(&oo, self.Cursor.Y+self.scrolled_by, self.scrolled_by, -1, false)
	case CMD_OUTPUT_FIRST_ON_SCREEN:
		found = self.find_cmd_output(&oo, 0, self.scrolled_by, 1, true)
	case CMD_OUTPUT_LAST_VISITED:
		if y, scrolled_by, has := self.last_visited_prompt_viewport(); has {
			found = self.find_cmd_output(&oo, y, scrolled_by, 0, false)
		}
	case CMD_OUTPUT_LAST_NON_EMPTY:
		y := int(self.Cursor.Y)
		for !found && !oo.reached_upper_limit {
			line, has := self.checked_range_line(y)
			if !has || PromptKind(line.Attrs.Prompt_kind()) == OUTPUT_START {
				start := y + 1
				if has {
					start = y
				}
				reached_upper_limit := !has
				num_lines, found_content := uint(0), false
				for y2 := start; ; y2++ {
					l, has := self.checked_range_line(y2)
					if !has || PromptKind(l.Attrs.Prompt_kind()) == PROMPT_START {
						break
					}
					if !found_content {
						found_content = xlimit_for_line(l.Cells) > 0
					}
					num_lines++
				}
				if found_content {
					found = true
					oo = output_offset{start: start, num_lines: num_lines, reached_upper_limit: reached_upper_limit}
					break
				}
				if reached_upper_limit {
					break
				}
			}
			y--
		}
	}
	// The caller then puts the scrollback pager history before the output
	after_pagerhist := oo.reached_upper_limit && self.historybuf.pagerhist != nil
	if !found {
		if !after_pagerhist {
			return "", oo.reached_upper_limit, false
		}
		// With no output found below the pager history, no line is written, only the close of the hyperlink left
		// open at its end, as the output is then all in the pager history
		oo.num_lines = 0
	}
	var sb strings.Builder
	need_newline := false
	var row int
	ansi := ANSIState{Hyperlinks: self.Hyperlinks, NeighbourRow: func(dy int) ([]Cell, bool) { return self.range_row_cells(oo.start + row + dy) }}
	if as_ansi && after_pagerhist {
		ansi.active_hyperlink_id = self.historybuf.pager_history_hyperlink_open(true)
	}
	for y := range int(oo.num_lines) {
		row = y
		if need_newline {
			sb.WriteByte('\n')
		}
		line := self.range_line(oo.start + y)
		if as_ansi {
			// less has a bug where it resets colors when it sees a \r, so work
			// around it by resetting SGR at the start of every line.
			// see https://github.com/kovidgoyal/kitty/issues/2381
			ansi.prev_style = CellStyle{}
			ansi.Output = ansi.Output[:0]
			if y == 0 && after_pagerhist {
				// The output continues that of the line above, which can continue on this line, and end with cells
				// not written, as they continue a multiline char written with the rows above it
				if above, known := self.range_row_cells(oo.start - 1); known && above != nil && above[len(line.Cells)-1].W1.Next_char_was_wrapped() != 0 {
					ansi.previous_line_continued = true
					last := &above[len(line.Cells)-1]
					if last.W2.Is_multicell() != 0 && last.W2.Y() != 0 {
						above2, known2 := self.range_row_cells(oo.start - 2)
						ansi.skipped_to_end_of_continued_line = !known2 || (above2 != nil && above2[len(line.Cells)-1].continues_multicell_char(last, last.W2.Y()-1))
					}
				}
			}
			ansi.WriteLine(line, 0, uint(len(line.Cells)), 0, y > 0 || after_pagerhist)
			if len(ansi.Output) > 0 {
				sb.WriteString("\x1b[m")
			}
			sb.WriteString(string(ansi.Output))
		} else {
			var above []Cell
			if y > 0 || after_pagerhist {
				// the row above the oldest line is the last line of the pager history
				above, _ = self.range_row_cells(oo.start + y - 1)
			}
			sb.WriteString(string(self.unicode_in_range_with_row_above(nil, line, above, 0, xlimit_for_line(line.Cells), false, y > 0 || after_pagerhist)))
		}
		need_newline = line.Cells[len(line.Cells)-1].W1.Next_char_was_wrapped() == 0
	}
	if ansi.active_hyperlink_id != 0 {
		sb.WriteString("\x1b]8;;\x1b\\")
	}
	return sb.String(), oo.reached_upper_limit, found
}

func (self *Screen) delete_lines_impl(start, count, top, bottom uint) {
	if len(self.smooth_scroll.regions) > 0 {
		self.ssr_lines_moved(start, bottom, true, false)
	}
	// remove the multiline chars intersecting the deleted lines [start, start + count)
	self.nuke_multiline_char_intersecting_with(0, self.columns, start, start+1, false)
	if int64(start)+int64(count) <= int64(bottom) {
		self.nuke_multiline_chars_crossing(int(start + count - 1))
	}
	// blank lines come in at the bottom, separating the chars crossing the bottom margin
	self.nuke_multiline_chars_crossing(int(bottom))
	self.dirty_line_graphics(top, bottom, self.IsMainLineBuf())
	self.linebuf.DeleteLines(count, start, bottom)
	self.IsDirty = true
	self.clear_all_selections()
}

// Remove the multicell chars on screen whose top was in lines deleted from the
// scrollback, leaving num_lines_above_screen lines between them and the top of the screen.
func (self *Screen) remove_multicell_fragments_cut_off_above_screen(num_lines_above_screen uint) {
	for y := uint(0); y < self.lines; y++ {
		cells := self.linebuf.Line(y).Cells
		found := false
		for x := range cells[:self.columns] {
			c := &cells[x]
			if c.W2.Is_multicell() != 0 && uint(c.W2.Y()) > num_lines_above_screen+y {
				found = true
				c.SetChar(0)
				c.W2.Set_is_multicell(0)
				c.W2.Set_x(0)
				c.W2.Set_y(0)
				c.W2.Set_width(0)
				c.W2.Set_natural_width(0)
				c.W1.Set_scale(0)
			}
		}
		if !found {
			break // a multicell char cannot skip a line
		}
		self.linebuf.MarkLineDirty(y)
	}
}

// Erase the most recent command: the prompt block immediately above the
// current (live) prompt, regardless of whether that command produced any
// output. Commands without output (an empty Enter, a comment, cd, export,
// ...) emit no OSC 133;C, so a search anchored on OUTPUT_START would skip them
// and erase an older command instead. Selecting by prompt marks makes every
// submitted command one unit, removed newest-first.
// Returns false, changing nothing, if the alternate screen is in use or there is
// no prompt above the live one.
func (self *Screen) EraseLastCommand() bool {
	if !self.IsMainLineBuf() {
		return false
	}
	// Range line numbers are relative to the live screen, independent of scrolled_by
	find_prompt := func(y int) (int, bool) {
		for ; ; y-- {
			line, ok := self.checked_range_line(y)
			if !ok {
				return 0, false
			}
			if PromptKind(line.Attrs.Prompt_kind()) == PROMPT_START {
				return y, true
			}
		}
	}
	live_prompt_start, found := find_prompt(int(self.Cursor.Y))
	if !found {
		return false
	}
	start, found := find_prompt(live_prompt_start - 1)
	if !found {
		return false // nothing above the current prompt to erase
	}
	// The erased region is [start, live_prompt_start). Its part in the
	// scrollback is [start, history_end) and its part on screen is
	// [screen_start, live_prompt_start). Either can be empty, the screen part
	// is when a long live prompt has itself scrolled into the scrollback.
	history_end, screen_start := min(live_prompt_start, 0), max(start, 0)
	var num_deleted_from_history, num_lines_to_erase_in_screen uint
	if start < history_end {
		num_deleted_from_history = uint(history_end - start)
	}
	if live_prompt_start > screen_start {
		num_lines_to_erase_in_screen = uint(live_prompt_start - screen_start)
	}
	// The lines of the live prompt that are in the scrollback, newer than the erased lines
	num_newer_in_history := uint(-history_end)
	if p := &self.last_visited_prompt; p.is_set {
		// Move the last visited prompt with the lines that remain: lines above
		// the erased region move down by the number of lines removed from the
		// scrollback, lines below it move up by the number removed from the screen.
		if start <= p.row && p.row < live_prompt_start {
			p.is_set = false
		} else if p.row < start {
			p.row += int(num_deleted_from_history)
		} else {
			p.row -= int(num_lines_to_erase_in_screen)
		}
	}
	// The line above the erased region no longer wraps into the line after it
	if line, ok := self.checked_range_line(start - 1); ok {
		line.Cells[len(line.Cells)-1].W1.Set_next_char_was_wrapped(0)
	}
	if num_lines_to_erase_in_screen > 0 {
		// Anchor the on-screen deletion at the top of the region, not at
		// cursor.Y - count: a multi-line prompt or rows skipped above would
		// otherwise shift the deletion and leave residual lines on screen.
		self.delete_lines_impl(uint(screen_start), num_lines_to_erase_in_screen, 0, self.lines-1)
		self.Cursor.Y -= num_lines_to_erase_in_screen
	}
	if num_deleted_from_history > 0 {
		if num_newer_in_history > 0 {
			self.historybuf.DeleteLines(num_newer_in_history, num_deleted_from_history)
		} else {
			self.historybuf.DeleteNewestLines(num_deleted_from_history)
		}
		if num_lines_to_erase_in_screen == 0 {
			self.remove_multicell_fragments_cut_off_above_screen(num_newer_in_history)
		}
		// Keep a scrolled back viewport anchored on the same content: lines
		// above the removed ones move down, lines below them do not move. If
		// the top of the viewport was among the removed lines, there is
		// nothing to anchor to, so go to the bottom.
		viewport_top := -int(self.scrolled_by)
		if viewport_top < start {
			self.scrolled_by -= num_deleted_from_history
		} else if viewport_top < history_end {
			self.scrolled_by = 0
		}
		self.scrolled_by = min(self.scrolled_by, self.historybuf.Count())
		self.clear_all_selections()
		self.IsDirty = true
	}
	return true
}
