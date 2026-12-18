// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"github.com/kovidgoyal/kitty/tools/utils/style"
)

// The marks of the matches of a search on the scrollbar, see the
// scrollbar_search_marks option. The track of the scrollbar is divided into
// slots, as high as a mark, and a slot that has the start of a line with
// matches, at its position in the input, by rows, or lines, as for the
// handle, see frame_position(), has a mark. The marks are placements of a
// single image, transmitted once, with the slot as the placement id, so that
// only the placements of the slots that change are sent to the terminal as
// the search finds more matches, and there are no more placements than slots
// however many matches there are. The match that was gone to has a mark of
// another image, above them. The rows of the lines are estimated from the
// rows counted, see row_estimator, as a slot has many rows.

// The height of a slot of the track, in pixels, for cells of the height. The
// mark in a slot is a pixel less high, see search_mark_image_height(), so
// that the marks of adjacent slots, as for a run of lines with matches, are
// separate and do not look like the handle.
func search_mark_height(ch int) int { return max(3, ch/8) }

// The height of the image of a mark, in pixels, in a slot of the height
func search_mark_image_height(slot_height int) int { return max(1, slot_height-1) }

// The height of the image of the mark of the match that was gone to, in
// pixels, for slots of the height, twice that of the others, so that it
// stands out by its shape, not only its color
func current_mark_image_height(slot_height int) int { return 2*slot_height - 1 }

// The top of the mark of the match that was gone to, in the slot of the
// track of the geometry, for slots of the height, centered on the slot and
// within the track
func current_mark_top(g scrollbar_geometry, slot, slot_height int) int {
	top := g.track_top + slot*slot_height - slot_height/2
	return max(g.track_top, min(top, g.track_top+g.track_height-current_mark_image_height(slot_height)))
}

// The slots of the track with marks, in ascending order, and the slot of the
// match that was gone to, -1 if none
type search_marks struct {
	slots   []int
	current int
}

// What the marks were computed for, which are computed again only when it changes
type search_marks_key struct {
	search                  *Search
	generation              uint64
	matches, searched       int
	rows                    bool
	total, counted          int
	num_slots               int
	has_current             bool
	current_line, num_lines int
	counter                 *row_counter
}

// The slots, of num_slots, that the matches of the search are in, for the
// view at the position, see search_marks
func (self *View) search_marks(s *Search, pos scroll_position, num_slots int) (ans search_marks) {
	ans.current = -1
	total := float64(max(1, pos.total))
	slot := func(at float64) int { return min(num_slots-1, max(0, int(at/total*float64(num_slots)))) }
	add := func(at float64) {
		if n := slot(at); len(ans.slots) == 0 || ans.slots[len(ans.slots)-1] != n {
			ans.slots = append(ans.slots, n)
		}
	}
	c := self.rows
	if !pos.rows || c == nil || c.generation != self.generation {
		s.matched_lines(func(line int) bool { add(float64(line)); return true })
		if self.has_current {
			ans.current = slot(float64(self.current.Line))
		}
		return
	}
	c.with_marks(self.NumLines(), pos.total, func(e *row_estimator) {
		s.matched_lines(func(line int) bool { add(e.row(line)); return true })
		if self.has_current {
			// a new estimator, as the lines are not after those above
			e = &row_estimator{marks: e.marks, num_lines: e.num_lines, rows: e.rows}
			ans.current = slot(e.row(self.current.Line))
		}
	})
	return
}

// Whether the search highlighted in the view has matches to mark
func (self *app) has_search_marks() bool {
	s := self.view.search
	if s == nil || !self.conf.Scrollbar_search_marks {
		return false
	}
	_, matches, _ := s.progress()
	return matches > 0
}

// The marks of the search on the track of the scrollbar of the geometry, for
// the frame at the position, cached until what they depend on changes
func (self *app) scrollbar_search_marks(pos scroll_position, g scrollbar_geometry) search_marks {
	sb := &self.scrollbar
	s := self.view.search
	num_slots := g.track_height / search_mark_height(self.cell_height)
	if s == nil || !self.conf.Scrollbar_search_marks || num_slots <= 0 {
		return search_marks{current: -1}
	}
	key := search_marks_key{
		search: s, rows: pos.rows, total: pos.total, num_slots: num_slots, has_current: self.view.has_current,
		current_line: self.view.current.Line, num_lines: self.view.NumLines(),
	}
	key.generation, key.matches, key.searched = s.progress()
	if pos.rows && self.view.rows != nil {
		key.counter, key.counted = self.view.rows, self.view.rows.rows_counted()
	}
	if sb.marks_key != key {
		sb.marks_key, sb.marks = key, self.view.search_marks(s, pos, num_slots)
	}
	return sb.marks
}

// The image of a mark, of the size in pixels, in the color, which, if it is
// a color of the palette of the terminal, is drawn by the terminal in the
// color its palette has. The indices of the palette from first_special_index
// on are special colors in images, see indexed_color_data in
// docs/graphics-protocol.rst, so for those the color the terminal replied it
// has in its palette is used instead, see query_terminal_colors().
func search_mark_image(width, height int, c style.ColorOrIndex, colors *terminal_colors) scrollbar_image {
	ans := scrollbar_image{width: width, height: height, opacity: 1, color: c.Color}
	switch {
	case !c.IsIndex:
	case c.Index < first_special_index:
		ans.indexed, ans.index = true, c.Index
	default:
		ans.color = colors.palette_color(c.Index)
	}
	return ans
}

// The placements of the marks on the track of the scrollbar of the geometry
func search_mark_placements(m search_marks, g scrollbar_geometry, mark_height int, match_id, current_id uint32) []scrollbar_placement {
	ans := make([]scrollbar_placement, 0, len(m.slots)+1)
	for _, n := range m.slots {
		ans = append(ans, scrollbar_placement{match_id, uint32(n + 1), g.left, g.track_top + n*mark_height})
	}
	if m.current > -1 {
		ans = append(ans, scrollbar_placement{current_id, 1, g.left, current_mark_top(g, m.current, mark_height)})
	}
	return ans
}
