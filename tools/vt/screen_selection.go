// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"math"
	"strings"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

type SelectionBoundary struct {
	X, Y                 uint
	In_left_half_of_cell bool
}

type SelectionExtendMode int

const (
	EXTEND_CELL SelectionExtendMode = iota
	EXTEND_WORD
	EXTEND_LINE
	EXTEND_LINE_FROM_BEGIN
	EXTEND_LINE_FROM_POINT
	EXTEND_WORD_AND_LINE_FROM_POINT
)

type x_range struct{ x, x_limit uint }

// The lines and columns of the cells in a selection
type iteration_data struct {
	y, y_limit        int
	first, body, last x_range
}

type Selection struct {
	start, end, input_start, input_current SelectionBoundary
	start_scrolled_by, end_scrolled_by     uint
	rectangle_select, adjusting_start      bool
	initial_extent                         struct {
		start, end  SelectionBoundary
		scrolled_by uint
	}
}

// The selection of text in the screen. Positions are relative to the top of
// the viewport, together with the number of lines the viewport was scrolled
// by when the position was set.
type selections_state struct {
	items                              []Selection
	in_progress, extension_in_progress bool
	extend_mode                        SelectionExtendMode
}

type SelectionUpdate struct {
	// Whether the selection is finished
	Ended                                           bool
	Start_extended_selection, Set_as_nearest_extend bool
}

func (self *selections_state) clear() {
	*self = selections_state{items: self.items[:0]}
}

func (self *Screen) clear_all_selections() {
	self.selections.clear()
	self.url_ranges.clear()
}

func (s *Selection) is_empty() bool {
	start_y, end_y := int(s.start.Y)-int(s.start_scrolled_by), int(s.end.Y)-int(s.end_scrolled_by)
	return s.start.X == s.end.X && s.start.In_left_half_of_cell == s.end.In_left_half_of_cell && start_y == end_y
}

func (s *Selection) screen_lines_range() (top, bottom int) {
	start, end := int(s.start.Y)-int(s.start_scrolled_by), int(s.end.Y)-int(s.end_scrolled_by)
	return min(start, end), max(start, end)
}

func (self *selections_state) intersects_screen_lines(a, b int) bool {
	if a > b {
		a, b = b, a
	}
	for i := range self.items {
		if s := &self.items[i]; !s.is_empty() {
			top, bottom := s.screen_lines_range()
			if (top <= a && bottom >= a) || (top >= a && top <= b) {
				return true
			}
		}
	}
	return false
}

func (self *selections_state) has_screen_line(y int) bool {
	for i := range self.items {
		if s := &self.items[i]; !s.is_empty() {
			if top, bottom := s.screen_lines_range(); top <= y && y <= bottom {
				return true
			}
		}
	}
	return false
}

func (self *Screen) clear_intersecting_selections(y uint) {
	if self.selections.has_screen_line(int(y)) {
		self.selections.clear()
	}
	if self.url_ranges.has_screen_line(int(y)) {
		self.url_ranges.clear()
	}
}

// Move the selection with its text when the lines it is on move up or down by one row
func (self *Screen) move_selection_by_one_row(s *Selection, up bool) {
	if up {
		if s.start.Y == 0 {
			s.start_scrolled_by++
		} else {
			s.start.Y--
			if s.input_start.Y > 0 {
				s.input_start.Y--
			}
			if s.input_current.Y > 0 {
				s.input_current.Y--
			}
			if s.initial_extent.start.Y > 0 {
				s.initial_extent.start.Y--
			}
			if s.initial_extent.end.Y > 0 {
				s.initial_extent.end.Y--
			}
		}
		if s.end.Y == 0 {
			s.end_scrolled_by++
		} else {
			s.end.Y--
		}
	} else {
		if s.start.Y >= self.lines-1 {
			s.start_scrolled_by--
		} else {
			s.start.Y++
			if s.input_start.Y < self.lines-1 {
				s.input_start.Y++
			}
			if s.input_current.Y < self.lines-1 {
				s.input_current.Y++
			}
		}
		if s.end.Y >= self.lines-1 {
			s.end_scrolled_by--
		} else {
			s.end.Y++
		}
	}
}

// Keep selections on the same text when the lines in [top, bottom] are
// scrolled by one. via_history means the line scrolled off the top goes into
// the scrollback (up) or the line scrolled in at the top comes from it (down),
// so the scrollback rows move as well. Selections on the rows that stay in
// place, including those in the scrollback when it does not move, are left
// alone and selections that span moving and stationary rows or are on the line
// that is discarded are cleared.
func (self *Screen) index_selection(up bool, top, bottom uint, via_history bool) {
	self.url_ranges.clear()
	first_moving, last_moving := int(top), int(bottom)
	if via_history {
		first_moving = math.MinInt
	}
	for i := range self.selections.items {
		s := &self.selections.items[i]
		stop, sbottom := s.screen_lines_range()
		if sbottom < first_moving || stop > last_moving {
			continue
		}
		var discarded bool
		if up {
			discarded = !via_history && stop == int(top)
		} else {
			discarded = sbottom == last_moving
		}
		if stop < first_moving || sbottom > last_moving || discarded {
			self.selections.clear()
			return
		}
		self.move_selection_by_one_row(s, up)
	}
}

func (self *Screen) StartSelection(x, y uint, in_left_half_of_cell, rectangle_select bool, extend_mode SelectionExtendMode) {
	self.pause_rendering(false)
	b := SelectionBoundary{X: x, Y: y, In_left_half_of_cell: in_left_half_of_cell}
	s := Selection{start: b, end: b, input_start: b, input_current: b, start_scrolled_by: self.scrolled_by,
		end_scrolled_by: self.scrolled_by, rectangle_select: rectangle_select}
	self.selections.items = append(self.selections.items[:0], s)
	self.selections.in_progress = true
	self.selections.extend_mode = extend_mode
}

func (self *Screen) ClearSelection() { self.selections.clear() }

// Whether the first selection is a rectangle, false if there are no selections
func (self *Screen) IsRectangleSelect() bool {
	return len(self.selections.items) > 0 && self.selections.items[0].rectangle_select
}

// Whether a is before b, the y values are made absolute by adding the lines scrolled
// this means the oldest line has the highest value and is thus the least
func selection_boundary_less_than(a, b *SelectionBoundary) bool {
	switch {
	case a.Y > b.Y:
		return true
	case a.Y < b.Y:
		return false
	case a.X < b.X:
		return true
	case a.X > b.X:
		return false
	}
	return a.In_left_half_of_cell && !b.In_left_half_of_cell
}

func (self *Screen) num_cells_between_selection_boundaries(a, b *SelectionBoundary) uint {
	// y values are absolutized, so older lines have higher values
	d := int(self.columns*(a.Y-b.Y) + b.X - a.X)
	return uint(max(d, -d))
}

func num_lines_between_selection_boundaries(a, b *SelectionBoundary) uint {
	before, after := b, a
	if selection_boundary_less_than(a, b) {
		before, after = a, b
	}
	return before.Y - after.Y
}

func (s *Selection) is_left_to_right() bool {
	return s.input_start.X < s.input_current.X || (s.input_start.X == s.input_current.X && s.input_start.In_left_half_of_cell)
}

func boundary_x_after(b *SelectionBoundary) uint {
	if b.In_left_half_of_cell {
		return b.X
	}
	return b.X + 1
}

func (sel *Selection) iteration_data(x_limit uint, min_y int, add_scrolled_by int) iteration_data {
	ans := iteration_data{}
	start, end := &sel.start, &sel.end
	start_y, end_y := int(start.Y)-int(sel.start_scrolled_by), int(end.Y)-int(sel.end_scrolled_by)
	// empty selection
	if start.X == end.X && start_y == end_y && start.In_left_half_of_cell == end.In_left_half_of_cell {
		return iteration_data{}
	}
	if sel.rectangle_select {
		// empty selection
		if start.X == end.X && (!start.In_left_half_of_cell || end.In_left_half_of_cell) {
			return iteration_data{}
		}
		ans.y = min(start_y, end_y)
		ans.y_limit = max(start_y, end_y) + 1
		var x, xl uint
		if start.X == end.X {
			x, xl = start.X, start.X+1
		} else if sel.is_left_to_right() {
			x = boundary_x_after(start)
			xl = 1 + end.X
			if end.In_left_half_of_cell {
				xl--
			}
		} else {
			x = boundary_x_after(end)
			xl = 1 + start.X
			if start.In_left_half_of_cell {
				xl--
			}
		}
		r := x_range{x, xl}
		ans.first, ans.body, ans.last = r, r, r
	} else {
		line_limit := x_limit
		last_x_limit := func(b *SelectionBoundary) uint {
			if b.In_left_half_of_cell {
				return b.X
			}
			return b.X + 1
		}
		switch {
		case start_y == end_y:
			if start.X == end.X {
				if start.In_left_half_of_cell && !end.In_left_half_of_cell {
					// single cell selection
					r := x_range{start.X, start.X + 1}
					ans.first, ans.body, ans.last = r, r, r
				} else {
					return iteration_data{} // empty selection
				}
			} else if start.X <= end.X {
				// single line selection
				ans.first.x = boundary_x_after(start)
				ans.first.x_limit = last_x_limit(end)
			} else {
				ans.first.x = boundary_x_after(end)
				ans.first.x_limit = last_x_limit(start)
			}
		case start_y < end_y: // downwards
			ans.body.x_limit = line_limit
			ans.first.x_limit = line_limit
			ans.first.x = boundary_x_after(start)
			ans.last.x_limit = last_x_limit(end)
		default: // upwards
			ans.body.x_limit = line_limit
			ans.first.x_limit = line_limit
			ans.first.x = boundary_x_after(end)
			ans.last.x_limit = last_x_limit(start)
		}
		ans.y = min(start_y, end_y)
		ans.y_limit = max(start_y, end_y) + 1
	}
	ans.y += add_scrolled_by
	ans.y_limit += add_scrolled_by
	ans.y = max(ans.y, min_y)
	ans.y_limit = max(ans.y, ans.y_limit) // iteration is from y to y_limit
	return ans
}

func (idata *iteration_data) xrange_for(y int, line Line) x_range {
	ans := x_range{x_limit: xlimit_for_line(line.Cells)}
	r := &idata.body
	if y == idata.y {
		r = &idata.first
	} else if y == idata.y_limit-1 {
		r = &idata.last
	}
	ans.x_limit = min(r.x_limit, ans.x_limit)
	ans.x = r.x
	return ans
}

func (idata *iteration_data) xrange_for_with_multicells(y int, line Line) x_range {
	ans := idata.xrange_for(y, line)
	if ans.x_limit > ans.x {
		// Extend the range to include all the cells of the multicell chars at
		// its ends, that are present in the line
		xnum := uint(len(line.Cells))
		if ans.x < xnum {
			ans.x, _ = multicell_char_columns(line.Cells, ans.x)
		}
		if ans.x_limit < xnum {
			_, ans.x_limit = multicell_char_columns(line.Cells, ans.x_limit-1)
		}
	}
	return ans
}

func (self *Screen) is_char_ok_for_word_extension(line Line, x uint, forward bool) bool {
	ch := line.CharAt(x)
	if wcswidth.CharPropsFor(ch).Is_word_char() != 0 || self.is_opt_word_char(ch, forward) {
		return true
	}
	// pass : from :// so that common URLs are matched
	return ch == ':' && x+2 < uint(len(line.Cells)) && line.Cells[x+1].IsChar('/') && line.Cells[x+2].IsChar('/')
}

func (self *Screen) is_opt_word_char(ch rune, forward bool) bool {
	if forward && self.SelectByWordCharactersForward != "" {
		return strings.ContainsRune(self.SelectByWordCharactersForward, ch)
	}
	return strings.ContainsRune(self.SelectByWordCharacters, ch)
}

func cell_is_blank(c *Cell) bool { return !c.HasText() || c.IsChar(' ') }

// The columns of the first and last non blank cells in the line
func selection_range_for_line(line Line) (start, end uint) {
	xlimit, xstart := uint(len(line.Cells)), uint(0)
	for xlimit > 0 && cell_is_blank(&line.Cells[xlimit-1]) {
		xlimit--
	}
	for xstart < xlimit && cell_is_blank(&line.Cells[xstart]) {
		xstart++
	}
	if xlimit > 0 {
		xlimit--
	}
	return xstart, xlimit
}

func (self *Screen) selection_range_for_line(y uint) (start, end uint, ok bool) {
	if y >= self.lines {
		return 0, 0, false
	}
	start, end = selection_range_for_line(self.VisualLine(y))
	return start, end, true
}

func (self *Screen) selection_range_for_word(x, y uint, initial_selection bool) (y1, y2, s, e uint, ok bool) {
	if y >= self.lines || x >= self.columns {
		return
	}
	line := self.VisualLine(y)
	y1, y2 = y, y
	is_ok := func(x uint, forward bool) bool { return self.is_char_ok_for_word_extension(line, x, forward) }
	if !is_ok(x, false) {
		if initial_selection {
			return
		}
		return y1, y2, x, x, true
	}
	start, end := x, x
	for {
		for start > 0 && is_ok(start-1, false) {
			start--
		}
		if start > 0 || !self.visual_line_is_continued(y1) || y1 == 0 {
			break
		}
		line = self.VisualLine(y1 - 1)
		if !is_ok(self.columns-1, false) {
			break
		}
		y1--
		start = self.columns - 1
	}
	line = self.VisualLine(y2)
	for {
		for end < self.columns-1 && is_ok(end+1, true) {
			end++
		}
		if end < self.columns-1 || y2 >= self.lines-1 {
			break
		}
		line = self.VisualLine(y2 + 1)
		if !self.visual_line_is_continued(y2+1) || !is_ok(0, true) {
			break
		}
		y2++
		end = 0
	}
	return y1, y2, start, end, true
}

func (self *Screen) continue_line_upwards(top_line uint, start, end *uint) uint {
	for top_line > 0 && self.visual_line_is_continued(top_line) {
		s, e, ok := self.selection_range_for_line(top_line - 1)
		if !ok {
			break
		}
		*start, *end = s, e
		top_line--
	}
	return top_line
}

func (self *Screen) continue_line_upwards_scrollback(top_line int, start, end *uint) uint {
	num_in_scrollback := uint(0)
	for self.range_line_is_continued(top_line) {
		line, ok := self.checked_range_line(top_line - 1)
		if !ok {
			break
		}
		*start, *end = selection_range_for_line(line)
		top_line--
		num_in_scrollback++
	}
	return num_in_scrollback
}

func (self *Screen) continue_line_downwards(bottom_line uint, start, end *uint) uint {
	for bottom_line+1 < self.lines && self.visual_line_is_continued(bottom_line+1) {
		s, e, ok := self.selection_range_for_line(bottom_line + 1)
		if !ok {
			break
		}
		*start, *end = s, e
		bottom_line++
	}
	return bottom_line
}

func (self *Screen) continue_line_downwards_offscreen(bottom_line int, start, end *uint) uint {
	num_offscreen := uint(0)
	for {
		line, ok := self.checked_range_line(bottom_line + 1)
		if !ok || !self.range_line_is_continued(bottom_line+1) {
			break
		}
		*start, *end = selection_range_for_line(line)
		bottom_line++
		num_offscreen++
	}
	return num_offscreen
}

func (self *Screen) continue_word_upwards_scrollback(range_y int, start_x *uint) uint {
	num_in_scrollback := uint(0)
	for *start_x == 0 && self.range_line_is_continued(range_y) {
		line, ok := self.checked_range_line(range_y - 1)
		if !ok || !self.is_char_ok_for_word_extension(line, self.columns-1, false) {
			break
		}
		range_y--
		num_in_scrollback++
		s := self.columns - 1
		for s > 0 && self.is_char_ok_for_word_extension(line, s-1, false) {
			s--
		}
		*start_x = s
	}
	return num_in_scrollback
}

func (self *Screen) continue_word_downwards_offscreen(range_y int, end_x *uint) uint {
	num_offscreen := uint(0)
	for *end_x >= self.columns-1 {
		line, ok := self.checked_range_line(range_y + 1)
		if !ok || !self.range_line_is_continued(range_y+1) || !self.is_char_ok_for_word_extension(line, 0, true) {
			break
		}
		range_y++
		num_offscreen++
		e := uint(0)
		for e < self.columns-1 && self.is_char_ok_for_word_extension(line, e+1, true) {
			e++
		}
		*end_x = e
	}
	return num_offscreen
}

// A selection started in a multiline char is kept in it, returns the number
// of rows the position needs to be moved by to be in the same row of the char
func (self *Screen) clamp_selection_input_to_multicell(s *Selection, x, y uint, in_left_half_of_cell bool) int {
	abs_y, abs_start_y := int(y)-int(self.scrolled_by), int(s.start.Y)-int(s.start_scrolled_by)
	if abs_y == abs_start_y {
		return 0
	}
	line, ok := self.checked_range_line(abs_start_y)
	if !ok || s.start.X >= uint(len(line.Cells)) {
		return 0
	}
	start := &line.Cells[s.start.X]
	if start.W2.Is_multicell() == 0 || start.W1.Scale() < 2 {
		return 0
	}
	abs_start_top := abs_start_y - int(start.W2.Y())
	line, ok = self.checked_range_line(abs_y)
	if x > s.start.X && in_left_half_of_cell {
		x--
	} else if x < s.start.X && !in_left_half_of_cell {
		x++
	}
	if !ok || x >= uint(len(line.Cells)) {
		return 0
	}
	current := &line.Cells[x]
	if current.W2.Is_multicell() == 0 {
		return 0
	}
	abs_current_top := abs_y - int(current.W2.Y())
	if current.W1.Scale() == start.W1.Scale() && current.W1.Subscale_n() == start.W1.Subscale_n() &&
		current.W1.Subscale_d() == start.W1.Subscale_d() && abs_current_top == abs_start_top {
		return abs_y - abs_start_y
	}
	return 0
}

func (self *Screen) UpdateSelection(x, y uint, in_left_half_of_cell bool, upd SelectionUpdate) {
	if len(self.selections.items) == 0 {
		return
	}
	self.selections.in_progress = !upd.Ended
	s := &self.selections.items[0]
	delta := self.clamp_selection_input_to_multicell(s, x, y, in_left_half_of_cell)
	orig := self.scrolled_by
	if delta != 0 {
		if new_y := int(y) - delta; new_y < 0 {
			y = 0
			self.scrolled_by += uint(-new_y)
		} else {
			y = uint(new_y)
		}
	}
	self.do_update_selection(s, x, y, in_left_half_of_cell, upd)
	self.scrolled_by = orig
}

func (self *Screen) do_update_selection(s *Selection, x, y uint, in_left_half_of_cell bool, upd SelectionUpdate) {
	s.input_current = SelectionBoundary{x, y, in_left_half_of_cell}
	a, b := &s.start, &s.end
	set_abs := func(which SelectionBoundary, scrolled_by uint) SelectionBoundary {
		which.Y = scrolled_by + self.lines - 1 - which.Y
		return which
	}
	abs_start, abs_end := set_abs(s.start, s.start_scrolled_by), set_abs(s.end, s.end_scrolled_by)
	abs_current_input := set_abs(s.input_current, self.scrolled_by)
	return_word_sel_to_start_line := false
	extend_mode := self.selections.extend_mode
	if upd.Set_as_nearest_extend || self.selections.extension_in_progress {
		self.selections.extension_in_progress = true
		var start_is_nearer bool
		switch extend_mode {
		case EXTEND_LINE, EXTEND_LINE_FROM_BEGIN, EXTEND_LINE_FROM_POINT, EXTEND_WORD_AND_LINE_FROM_POINT:
			if abs_start.Y == abs_end.Y {
				if abs_current_input.Y == abs_start.Y {
					if selection_boundary_less_than(&abs_start, &abs_end) {
						start_is_nearer = abs_current_input.X <= abs_start.X
					} else {
						start_is_nearer = abs_current_input.X <= abs_end.X
					}
				} else if selection_boundary_less_than(&abs_start, &abs_end) {
					start_is_nearer = abs_current_input.Y > abs_start.Y
				} else {
					start_is_nearer = abs_current_input.Y < abs_end.Y
				}
			} else {
				start_is_nearer = num_lines_between_selection_boundaries(&abs_start, &abs_current_input) <
					num_lines_between_selection_boundaries(&abs_end, &abs_current_input)
			}
		default:
			start_is_nearer = self.num_cells_between_selection_boundaries(&abs_start, &abs_current_input) <
				self.num_cells_between_selection_boundaries(&abs_end, &abs_current_input)
		}
		if start_is_nearer {
			s.adjusting_start = true
		}
	} else if !upd.Start_extended_selection && extend_mode != EXTEND_CELL {
		abs_initial_start, abs_initial_end := set_abs(s.initial_extent.start, s.initial_extent.scrolled_by), set_abs(s.initial_extent.end, s.initial_extent.scrolled_by)
		if extend_mode == EXTEND_WORD {
			if abs_current_input.Y == abs_initial_start.Y && abs_start.Y != abs_end.Y {
				if abs_start.Y != abs_initial_start.Y {
					s.adjusting_start = true
				} else if abs_end.Y != abs_initial_start.Y {
					s.adjusting_start = false
				} else {
					s.adjusting_start = selection_boundary_less_than(&abs_current_input, &abs_initial_end)
				}
				return_word_sel_to_start_line = true
			} else if s.adjusting_start {
				s.adjusting_start = selection_boundary_less_than(&abs_current_input, &abs_initial_end)
			} else {
				s.adjusting_start = selection_boundary_less_than(&abs_current_input, &abs_initial_start)
			}
		} else {
			initial_line := abs_initial_start.Y
			if initial_line == abs_current_input.Y {
				s.adjusting_start = false
				s.start = s.initial_extent.start
				s.start_scrolled_by = s.initial_extent.scrolled_by
				s.end = s.initial_extent.end
				s.end_scrolled_by = s.initial_extent.scrolled_by
			} else {
				s.adjusting_start = abs_current_input.Y > initial_line
			}
		}
	}
	var adjusted_boundary_is_before bool
	if s.adjusting_start {
		adjusted_boundary_is_before = selection_boundary_less_than(&abs_start, &abs_end)
	} else {
		adjusted_boundary_is_before = selection_boundary_less_than(&abs_end, &abs_start)
	}
	is_main := self.IsMainLineBuf()

	switch extend_mode {
	case EXTEND_WORD:
		if !s.adjusting_start {
			a, b = &s.end, &s.start
		}
		y1, y2, sx, ex, word_found_at_cursor := self.selection_range_for_word(s.input_current.X, s.input_current.Y, true)
		start, end := SelectionBoundary{X: sx, Y: y1}, SelectionBoundary{X: ex, Y: y2}
		adjust_both_ends := s.is_empty()
		switch {
		case return_word_sel_to_start_line:
			ox := a.X
			if s.adjusting_start {
				*a = s.initial_extent.start
				if ox < a.X {
					a.X = ox
				}
			} else {
				*a = s.initial_extent.end
				if ox > a.X {
					a.X = ox
				}
			}
		case word_found_at_cursor:
			if adjusted_boundary_is_before {
				*a = start
				a.In_left_half_of_cell = true
				if adjust_both_ends {
					*b = end
					b.In_left_half_of_cell = false
				}
			} else {
				*a = end
				a.In_left_half_of_cell = false
				if adjust_both_ends {
					*b = start
					b.In_left_half_of_cell = true
				}
			}
			if s.adjusting_start || adjust_both_ends {
				s.start_scrolled_by = self.scrolled_by
			}
			if !s.adjusting_start || adjust_both_ends {
				s.end_scrolled_by = self.scrolled_by
			}
			// extend word into scrollback if needed
			if start.Y == 0 && is_main && (adjust_both_ends || adjusted_boundary_is_before) {
				if n := self.continue_word_upwards_scrollback(0, &start.X); n > 0 {
					s.start_scrolled_by += n
					s.start.X = start.X
				}
			}
			// extend word below viewport if needed
			if end.Y >= self.lines-1 && self.scrolled_by > 0 && is_main && (adjust_both_ends || !adjusted_boundary_is_before) {
				range_bottom := int(end.Y) - int(self.scrolled_by)
				if n := self.continue_word_downwards_offscreen(range_bottom, &end.X); n > 0 {
					s.end_scrolled_by -= n
					s.end.X = end.X
				}
			}
		default:
			*a = s.input_current
			if s.adjusting_start {
				s.start_scrolled_by = self.scrolled_by
			} else {
				s.end_scrolled_by = self.scrolled_by
			}
		}
	case EXTEND_LINE_FROM_BEGIN, EXTEND_LINE_FROM_POINT, EXTEND_WORD_AND_LINE_FROM_POINT, EXTEND_LINE:
		adjust_both_ends := s.is_empty()
		if s.adjusting_start || adjust_both_ends {
			s.start_scrolled_by = self.scrolled_by
		}
		if !s.adjusting_start || adjust_both_ends {
			s.end_scrolled_by = self.scrolled_by
		}
		var up_start, up_end, down_start, down_end uint
		top_line, bottom_line := s.input_current.Y, s.input_current.Y
		var ok bool
		if up_start, up_end, ok = self.selection_range_for_line(top_line); !ok {
			break
		}
		if adjust_both_ends {
			// empty initial selection
			set := func() {
				s.start.Y = top_line
				s.end.Y = bottom_line
				s.start.In_left_half_of_cell = true
				s.end.In_left_half_of_cell = false
				s.start.X = up_start
				if bottom_line == top_line {
					s.end.X = up_end
				} else {
					s.end.X = down_end
				}
			}
			down_start, down_end = up_start, up_end
			bottom_line = self.continue_line_downwards(bottom_line, &down_start, &down_end)
			switch extend_mode {
			case EXTEND_LINE_FROM_BEGIN:
				set()
				s.start.X = 0
			case EXTEND_LINE_FROM_POINT:
				if x <= up_end {
					set()
					s.start.X = max(x, up_start)
				}
			case EXTEND_WORD_AND_LINE_FROM_POINT:
				if x <= up_end {
					set()
					s.start.X = max(x, up_start)
				}
				if y1, _, sx, _, found := self.selection_range_for_word(s.input_current.X, s.input_current.Y, true); found {
					*a = SelectionBoundary{X: sx, Y: y1, In_left_half_of_cell: true}
				}
			default:
				top_line = self.continue_line_upwards(top_line, &up_start, &up_end)
				set()
				// extend into scrollback if needed
				if top_line == 0 && is_main {
					if n := self.continue_line_upwards_scrollback(int(top_line), &up_start, &up_end); n > 0 {
						s.start_scrolled_by += n
						s.start.X = up_start
					}
				}
				// extend below viewport if needed
				if bottom_line >= self.lines-1 && self.scrolled_by > 0 && is_main {
					range_bottom := int(bottom_line) - int(self.scrolled_by)
					if n := self.continue_line_downwards_offscreen(range_bottom, &down_start, &down_end); n > 0 {
						s.end_scrolled_by -= n
						s.end.X = down_end
					}
				}
			}
		} else {
			// extending an existing selection
			down_start, down_end = up_start, up_end
			top_line = self.continue_line_upwards(top_line, &up_start, &up_end)
			bottom_line = self.continue_line_downwards(bottom_line, &down_start, &down_end)
			if !s.adjusting_start {
				a, b = &s.end, &s.start
			}
			if adjusted_boundary_is_before {
				a.In_left_half_of_cell = true
				a.X = up_start
				a.Y = top_line
				// extend into scrollback if needed
				if top_line == 0 && is_main {
					if n := self.continue_line_upwards_scrollback(int(top_line), &up_start, &up_end); n > 0 {
						s.start_scrolled_by += n
						s.start.X = up_start
					}
				}
			} else {
				a.In_left_half_of_cell = false
				a.X = down_end
				a.Y = bottom_line
				// extend below viewport if needed
				if bottom_line >= self.lines-1 && self.scrolled_by > 0 && is_main {
					range_bottom := int(bottom_line) - int(self.scrolled_by)
					if n := self.continue_line_downwards_offscreen(range_bottom, &down_start, &down_end); n > 0 {
						s.end_scrolled_by -= n
						s.end.X = down_end
					}
				}
			}
			// allow selecting whitespace at the start of the top line
			if a.Y == top_line && s.input_current.Y == top_line && s.input_current.X < a.X && adjusted_boundary_is_before {
				a.X = s.input_current.X
			}
		}
	default: // EXTEND_CELL
		if s.adjusting_start {
			b = &s.start
		}
		*b = SelectionBoundary{x, y, in_left_half_of_cell}
		if s.adjusting_start {
			s.start_scrolled_by = self.scrolled_by
		} else {
			s.end_scrolled_by = self.scrolled_by
		}
	}
	if !self.selections.in_progress {
		s.adjusting_start = false
		self.selections.extension_in_progress = false
	} else if upd.Start_extended_selection && extend_mode != EXTEND_CELL {
		s.initial_extent.start = s.start
		s.initial_extent.end = s.end
		s.initial_extent.scrolled_by = s.start_scrolled_by
	}
}

// The bit set of the cells whose text is extracted for a selection, for the lines in [y_start, y_limit)
type selected_cells struct {
	y_start, y_limit int
	columns          uint
	bits             []bool
}

func (sc *selected_cells) pos(y int, x uint) int { return (y-sc.y_start)*int(sc.columns) + int(x) }
func (sc *selected_cells) is_selected(y int, x uint) bool {
	return sc.bits[sc.pos(y, x)]
}
func (sc *selected_cells) select_cell(y int, x uint) { sc.bits[sc.pos(y, x)] = true }

// The cells of range line y, nil when it is not in the screen or the
// scrollback. The rows above the scrollback are not included as they cannot be
// displayed or selected.
func (self *Screen) scrollback_row_cells(y int) []Cell {
	if y < -int(self.historybuf.Count()) || y >= int(self.lines) {
		return nil
	}
	if y >= 0 {
		return self.linebuf.Line(uint(y)).Cells
	}
	// The scrollback is above the main screen only
	if !self.IsMainLineBuf() {
		return nil
	}
	return self.historybuf.Line(uint(-y - 1)).Cells
}

// Whether the cell c, in column x of range line y, continues a multiline char
// from the row above, rather than being the top row of the part of the char present.
func (self *Screen) continues_from_row_above(y int, x uint, c *Cell) bool {
	if c.W2.Is_multicell() == 0 || c.W2.Y() == 0 {
		return false
	}
	above := self.scrollback_row_cells(y - 1)
	return above != nil && above[x].continues_multicell_char(c, c.W2.Y()-1)
}

const max_multicell_scale_for_selection = 7

// Find the cells whose text is in the selection
func (self *Screen) flag_selection_to_extract_text(s *Selection) (min_y, y_limit int, sc selected_cells) {
	has_history := self.IsMainLineBuf()
	min_y_limit := 0
	if has_history {
		min_y_limit = -int(self.historybuf.Count())
	}
	idata := s.iteration_data(self.columns, min_y_limit, 0)
	min_y = idata.y
	y_limit = min(idata.y_limit, int(self.lines))
	if min_y >= y_limit {
		return
	}
	// Multiline chars can extend above the first line of the selection
	sc.y_start = idata.y - max_multicell_scale_for_selection
	sc.y_limit = y_limit
	sc.columns = self.columns
	sc.bits = make([]bool, (sc.y_limit-sc.y_start)*int(sc.columns))
	for y := idata.y; y < y_limit; y++ {
		line := self.range_line(y)
		xr := idata.xrange_for_with_multicells(y, line)
		if !s.rectangle_select && y+1 < y_limit {
			// the selection includes the whole end of the line and the start of the next one
			xr.x_limit = limit_of_wrapped_line(line.Cells, xr.x_limit, self.scrollback_row_cells(y+1))
		}
		for x := xr.x; x < xr.x_limit; x++ {
			c := &line.Cells[x]
			sc.select_cell(y, x)
			// The text of a multiline char is written in the top row of the
			// part of it present, which can be partial, so select that row
			cur := c
			for ym := y; ym > sc.y_start && self.continues_from_row_above(ym, x, cur); ym-- {
				sc.select_cell(ym-1, x)
				min_y = min(min_y, ym-1)
				// the cell of the char in the row above, which is present as it continues the char
				cur = &self.scrollback_row_cells(ym - 1)[x]
			}
		}
	}
	// remove lines from bottom that contain only cells of multiline chars continuing from the rows above, whose text is in those rows
	for y_limit > min_y {
		line := self.range_line(y_limit - 1)
		for x := range line.Cells {
			c := &line.Cells[x]
			if sc.is_selected(y_limit-1, uint(x)) && c.Ch != 0 && !self.continues_from_row_above(y_limit-1, uint(x), c) {
				return
			}
		}
		y_limit--
	}
	return
}

func limit_without_trailing_whitespace(line Line, limit uint) uint {
	if limit == 0 {
		return limit
	}
	limit = min(limit, uint(len(line.Cells)))
	for limit > 0 {
		c := &line.Cells[limit-1]
		if c.W2.Is_multicell() != 0 && (c.W2.X() != 0 || c.W2.Y() != 0) {
			limit--
			continue
		}
		if c.Ch.Is_idx() != 0 {
			break
		}
		switch c.Ch.Ch_or_idx() {
		case ' ', '\t', '\n', '\r', 0:
		default:
			return limit
		}
		limit--
	}
	return limit
}

// Append the text of the cells in [start, limit) of the line. When
// skip_multiline_non_zero_lines is true, cells continuing a multiline char
// from the row above are not written, as they are written with it.
func (self *Screen) unicode_in_range(dest []rune, line Line, y int, start, limit uint, add_trailing_newline, skip_multiline_non_zero_lines bool) []rune {
	var above []Cell
	if skip_multiline_non_zero_lines {
		// The rows above the screen, and scrollback, are not known
		above = self.scrollback_row_cells(y - 1)
	}
	return self.unicode_in_range_with_row_above(dest, line, above, start, limit, add_trailing_newline, skip_multiline_non_zero_lines)
}

// As unicode_in_range() with the cells of the row above the line, nil if there is none
func (self *Screen) unicode_in_range_with_row_above(dest []rune, line Line, above []Cell, start, limit uint, add_trailing_newline, skip_multiline_non_zero_lines bool) []rune {
	for i := start; i < limit; i++ {
		c := &line.Cells[i]
		if c.W2.Is_multicell() != 0 {
			if c.W2.X() != 0 {
				if s, _ := multicell_char_columns(line.Cells, i); s != i {
					continue
				}
			}
			if skip_multiline_non_zero_lines && c.W2.Y() != 0 {
				if above != nil && above[i].continues_multicell_char(c, c.W2.Y()-1) {
					continue
				}
			}
		}
		pos := len(dest)
		dest = line.append_cell_text(dest, c)
		if len(dest) == pos {
			dest = append(dest, 0)
		}
		if dest[pos] == 0 {
			dest[pos] = ' '
		}
		if dest[pos] == '\t' {
			var num_cells_to_skip uint
			if len(dest) > pos+1 {
				num_cells_to_skip = uint(dest[pos+1])
			}
			dest = dest[:pos+1]
			for ; num_cells_to_skip > 0 && i+1 < limit && line.Cells[i+1].is_tab_filler(); num_cells_to_skip-- {
				i++
			}
		}
	}
	if add_trailing_newline && line.Cells[len(line.Cells)-1].W1.Next_char_was_wrapped() == 0 {
		dest = append(dest, '\n')
	}
	return dest
}

func line_is_empty(line Line) bool {
	return xlimit_for_line(line.Cells) == 0
}

// The columns of the selected text of the line, and whether all of it is whitespace that is stripped
func selected_columns_with_text(sel *Selection, sc *selected_cells, line Line, y, y_limit int, strip_trailing_whitespace bool) (x_start, x_limit uint, is_only_whitespace bool) {
	x_limit = uint(len(line.Cells))
	for x_limit > 0 && !sc.is_selected(y, x_limit-1) {
		x_limit--
	}
	is_last_line, text_limit := y+1 >= y_limit, xlimit_for_line(line.Cells)
	if is_last_line {
		// blanks before text that is not selected
		x_limit = min(x_limit, text_limit)
	}
	for x_start < x_limit && !sc.is_selected(y, x_start) {
		x_start++
	}
	// Don't strip trailing whitespace from soft-wrapped lines as those spaces
	// are part of the original text content that continues on the next line
	line_is_continued := line.Cells[len(line.Cells)-1].W1.Next_char_was_wrapped() != 0 &&
		(x_limit == uint(len(line.Cells)) || (x_limit == text_limit && !is_last_line && !sel.rectangle_select))
	if strip_trailing_whitespace && !line_is_continued {
		if limit := limit_without_trailing_whitespace(line, x_limit); limit != x_limit {
			return x_start, limit, limit <= x_start
		}
	}
	return
}

// The number of cells at the start of the line covered by a selected tab in the lines above
func (self *Screen) cells_of_selected_tab(sc *selected_cells, line Line, y int) uint {
	ans, dy, x := line.cells_of_tab_from_lines_above(func(dy int) ([]Cell, bool) { return self.scrollback_row_cells(y + dy), true })
	if ans > 0 && y+dy >= sc.y_start && sc.is_selected(y+dy, x) {
		return ans
	}
	return 0
}

// The text in the selection, one string per line of it. Wrapped lines are
// not joined, but have no trailing newline.
func (self *Screen) text_for_range(sel *Selection, insert_newlines, strip_trailing_whitespace bool) []string {
	min_y, y_limit, sc := self.flag_selection_to_extract_text(sel)
	if min_y >= y_limit {
		return nil
	}
	ans := make([]string, 0, y_limit-min_y)
	var buf []rune
	for y := min_y; y < y_limit; y++ {
		line := self.range_line(y)
		x_start, x_limit, is_only_whitespace_line := selected_columns_with_text(sel, &sc, line, y, y_limit, strip_trailing_whitespace)
		if y > min_y && x_start == 0 && !sel.rectangle_select {
			x_start = min(x_limit, self.cells_of_selected_tab(&sc, line, y))
		}
		is_first_line, is_last_line := y == min_y, y+1 >= y_limit
		add_trailing_newline := insert_newlines && !is_last_line
		buf = buf[:0]
		if x_limit <= x_start && (is_only_whitespace_line || line_is_empty(line)) {
			// we want a newline on only whitespace lines even if they are continued
			if add_trailing_newline {
				buf = append(buf, '\n')
			}
		} else {
			for x_start < x_limit {
				end := x_start
				for end < x_limit && sc.is_selected(y, end) {
					end++
				}
				buf = self.unicode_in_range(buf, line, y, x_start, end, false, !is_first_line)
				x_start = max(x_start+1, end)
			}
			// the line break after the text, also when there is none in the selected columns
			buf = self.unicode_in_range(buf, line, y, x_limit, x_limit, add_trailing_newline, false)
		}
		ans = append(ans, string(buf))
	}
	return ans
}

// The ANSI text in the selection, one string per line of it, followed by a
// string that resets formatting and hyperlinks if any were written
func (self *Screen) ansi_for_range(sel *Selection, insert_newlines, strip_trailing_whitespace bool) []string {
	min_y, y_limit, sc := self.flag_selection_to_extract_text(sel)
	if min_y >= y_limit {
		return nil
	}
	var y int
	s := ANSIState{Hyperlinks: self.Hyperlinks, NeighbourRow: func(dy int) ([]Cell, bool) {
		// Selections are of the screen and the scrollback, the rows above the
		// scrollback, including the last line of the pager history, are not part of them
		return self.scrollback_row_cells(y + dy), true
	}}
	ans := make([]string, 0, y_limit-min_y+1)
	has_escape_codes, need_newline := false, false
	s.bidi_continue(self.bidi_record_above(min_y), false)
	for y = min_y; y < y_limit; y++ {
		s.Output = s.Output[:0]
		line := self.range_line(y)
		s.bidi_row_start(line)
		bidi_continued := line.Cells[len(line.Cells)-1].W1.Next_char_was_wrapped() != 0 && y+1 < y_limit
		x_start, x_limit, is_only_whitespace_line := selected_columns_with_text(sel, &sc, line, y, y_limit, strip_trailing_whitespace)
		if y > min_y && x_start == 0 && !sel.rectangle_select {
			x_start = min(x_limit, self.cells_of_selected_tab(&sc, line, y))
		}
		if x_limit <= x_start {
			need_newline_before := need_newline
			// we want a newline on only whitespace lines even if they are continued
			need_newline = insert_newlines && (is_only_whitespace_line || line_is_empty(line) || line.Cells[len(line.Cells)-1].W1.Next_char_was_wrapped() == 0)
			if s.bidi_open != 0 {
				// No text of the paragraph is written here, so its controls are
				// not opened here. Those written are reset before the newline,
				// which can be forced on a continued line, so that they are the
				// defaults at every hard line break, and opened again before
				// the next text of the paragraph.
				record, written := s.bidi_open, s.bidi_prefix == 0
				if written && (need_newline || !bidi_continued) {
					s.bidi_close()
					has_escape_codes = true
				}
				if need_newline_before {
					s.Output = append(s.Output, '\n')
				}
				if bidi_continued {
					s.bidi_continue(record, written && !need_newline)
				} else {
					s.bidi_open, s.bidi_prefix = 0, 0
				}
			}
			switch {
			case len(s.Output) > 0:
				ans = append(ans, string(s.Output))
			case need_newline_before:
				ans = append(ans, "\n")
			default:
				ans = append(ans, "")
			}
		} else {
			var prefix_char rune
			if need_newline {
				prefix_char = '\n'
			}
			for x_start < x_limit {
				end := x_start
				for end < x_limit && sc.is_selected(y, end) {
					end++
				}
				if s.WriteLine(line, x_start, end, prefix_char, y != min_y) {
					has_escape_codes = true
				}
				need_newline = insert_newlines && line.Cells[len(line.Cells)-1].W1.Next_char_was_wrapped() == 0
				prefix_char = 0
				x_start = max(x_start+1, end)
			}
			if s.bidi_open != 0 && !bidi_continued {
				s.bidi_close()
				has_escape_codes = true
			}
			ans = append(ans, string(s.Output))
		}
	}
	var tail strings.Builder
	// A paragraph cut by the end of the selection
	s.Output = s.Output[:0]
	if s.bidi_open != 0 && s.bidi_prefix == 0 {
		s.bidi_close()
	}
	tail.WriteString(string(s.Output))
	if has_escape_codes {
		tail.WriteString("\x1b[m")
	}
	if s.active_hyperlink_id != 0 {
		tail.WriteString("\x1b]8;;\x1b\\")
	}
	return append(ans, tail.String())
}

// The text in the selections, one string per line, wrapped lines are not
// joined. When ansi is true, the text has formatting codes and an extra last
// string that resets them.
func (self *Screen) TextForSelection(ansi, strip_trailing_whitespace bool) []string {
	lines := []string{}
	for i := range self.selections.items {
		sel := &self.selections.items[i]
		if ansi {
			lines = append(lines, self.ansi_for_range(sel, true, strip_trailing_whitespace)...)
		} else {
			lines = append(lines, self.text_for_range(sel, true, strip_trailing_whitespace)...)
		}
	}
	return lines
}

// The cells of range line y, nil if there is no such line. All rows of the
// screen and the scrollback are known, so that multiline chars crossing the
// edges of the lines being written are written as they are.
func (self *Screen) range_row_cells(y int) ([]Cell, bool) {
	switch {
	case y >= int(self.lines):
		return nil, true
	case y >= 0:
		return self.linebuf.Line(uint(y)).Cells, true
	case !self.IsMainLineBuf(): // the scrollback is above the main screen only
		return nil, true
	}
	return self.historybuf.row_cells(uint(-y - 1)), true
}

// The state of each cell of the viewport, row by row, for rendering: bit 0 is set for cells in a selection, bit 1 for
// cells in the URL under the mouse and the bits from bit 2 for the shape of the extra cursor in the cell
func (self *Screen) SelectionFlags() []uint8 {
	ans := make([]uint8, self.lines*self.columns)
	scrolled_by := int(self.scrolled_by)
	apply := func(s *Selection, mask uint8) {
		idata := s.iteration_data(self.columns, -int(self.historybuf.Count()), 0)
		y_min, y_limit := idata.y, min(idata.y_limit, int(self.lines)-scrolled_by)
		for y := max(-scrolled_by, y_min); y < y_limit; y++ {
			line, ok := self.checked_range_line(y)
			if !ok {
				continue
			}
			y_in_data := y + scrolled_by
			xr := idata.xrange_for_with_multicells(y, line)
			for x := xr.x; x < xr.x_limit; x++ {
				ans[uint(y_in_data)*self.columns+x] |= mask
				c := &line.Cells[x]
				if c.W2.Is_multicell() == 0 || c.W1.Scale() <= 1 {
					continue
				}
				// The rows of the char above and below, only those present, as it can be partial
				for k := 1; k <= int(c.W2.Y()) && y_in_data-k >= 0; k++ {
					other := self.scrollback_row_cells(y - k)
					if other == nil || !other[x].continues_multicell_char(c, c.W2.Y()-uint8(k)) {
						break
					}
					ans[uint(y_in_data-k)*self.columns+x] |= mask
				}
				for k := 1; int(c.W2.Y())+k < int(c.W1.Scale()) && y_in_data+k < int(self.lines); k++ {
					other := self.scrollback_row_cells(y + k)
					if other == nil || !other[x].continues_multicell_char(c, c.W2.Y()+uint8(k)) {
						break
					}
					ans[uint(y_in_data+k)*self.columns+x] |= mask
				}
			}
		}
	}
	for i := range self.selections.items {
		apply(&self.selections.items[i], 1)
	}
	for i := range self.url_ranges.items {
		apply(&self.url_ranges.items[i], 2)
	}
	for _, c := range self.extra_cursors.locations {
		if int(c.cell) < len(ans) {
			ans[c.cell] |= (c.shape & 7) << 2
		}
	}
	return ans
}

// Whether there are no cells in the iteration data. Matches iteration_data_is_empty()
func (self *Screen) iteration_data_is_empty(idata iteration_data) bool {
	if idata.y >= idata.y_limit {
		return true
	}
	has_cells := func(r x_range) bool { return r.x < min(r.x_limit, self.columns) }
	return !has_cells(idata.first) && !(has_cells(idata.body) && idata.y_limit-idata.y > 2) && !has_cells(idata.last)
}

// Whether the selections have any cells. Matches screen_has_selection()
func (self *Screen) HasSelection() bool {
	for i := range self.selections.items {
		s := &self.selections.items[i]
		if !s.is_empty() && !self.iteration_data_is_empty(s.iteration_data(self.columns, -int(self.historybuf.Count()), 0)) {
			return true
		}
	}
	return false
}
