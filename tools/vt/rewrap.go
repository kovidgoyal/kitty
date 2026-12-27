// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"math"
	"slices"
)

var _ = fmt.Print

// This is a port of kitty/resize.c, except that bidi is not yet supported and
// the reuse of the oldest lines of the history that rewrap to themselves is
// not done, as it is only an optimization.

// The maximum scale of a multicell char, which is the number of rows that
// rewrap holds back at a time to copy multiline chars
const max_multicell_scale = 1<<3 - 1

// A cursor whose position is followed through a rewrap
type tracked_cursor struct {
	x, y           uint
	dest_x, dest_y uint
	pending_wrap   bool
	placed         bool
}

// A position that is followed through a rewrap, that of the placement ref of
// an image. The row is relative to the top of the screen, negative for the
// history. Replaced by the position after the rewrap. Matches TrackedPosition
type tracked_position struct {
	row, column int64
	ref         *image_ref
}

type rewrap_state struct {
	src_lb       *LineBuf
	src_hb       *HistoryBuf
	dest_lb      *LineBuf
	dest_hb      *HistoryBuf
	src_x        uint
	src_y        uint
	dest_x       uint
	dest_y       uint
	src_hb_count uint
	src_line     Line
	dest_line    Line
	// Holds the rows below the first of multiline chars until they are written
	sb      *LineBuf
	cursors []*tracked_cursor

	num_content_lines_before, src_x_limit                                      uint
	prev_src_line_ended_with_wrap                                              bool
	current_src_line_has_multline_cells, current_dest_line_has_multiline_cells bool
	dest_line_from_linebuf, src_is_in_linebuf                                  bool
	// Whether the src line, which continues the line above, has a bidi
	// record, which the dest row its cells are copied to takes if it has
	// none, see join_bidi_record()
	join_bidi bool
	// The number of the dest row being written, counting from the first row written, none is when it is -1
	dest_row int64
	// Sorted by row and then column. Those before next_position have been
	// placed, with rows numbered as dest_row is, those from it to
	// position_limit are in the src row being copied
	positions                     []tracked_position
	next_position, position_limit int
	// The placeholder in the src cell before (x, y), see make_placeholder_explicit()
	placeholder struct {
		x, y uint
		p    image_placeholder
	}
	// Just past the last cells copied from a src row with placeholders, see cells_copied()
	copied struct {
		src_x, src_y, dest_x uint
		dest_row             int64
	}
}

func (r *rewrap_state) src_xnum() uint  { return r.src_lb.xnum }
func (r *rewrap_state) dest_xnum() uint { return r.dest_lb.xnum }

func (r *rewrap_state) exclude_empty_lines_at_bottom() {
	// Find the first line that contains some content
	lb := r.src_lb
	first := lb.ynum
	is_empty := true
	for is_empty && first > 0 {
		first--
		for _, c := range lb.cells_for_line(first) {
			if c.Ch != 0 {
				is_empty = false
				break
			}
		}
	}
	if !is_empty {
		r.num_content_lines_before = first + 1
	}
}

func (r *rewrap_state) init_src_line_basic(y uint, update_state bool) Line {
	switch {
	case r.src_is_in_linebuf:
		return r.src_lb.Line(y - r.src_hb_count)
	case y >= r.src_hb_count:
		if update_state {
			r.src_is_in_linebuf = true
		}
		return r.src_lb.Line(y - r.src_hb_count)
	}
	// the history is indexed from the newest line
	return r.src_hb.Line(r.src_hb_count - y - 1)
}

// Whether the blanks at the end of a line that continues on next_line are part
// of the text, for example, the cursor was moved over them to indent the text
// after them. Otherwise, they are there only because the next char was too wide
// to fit in them, see keep_padding_before_wide_char().
func blanks_are_text(num_blanks uint, next_line []Cell) bool {
	if c := &next_line[0]; c.W2.Is_multicell() != 0 {
		return c.W2.Y() == 0 && c.multicell_x_limit() <= num_blanks
	}
	return next_line[len(next_line)-1].W1.Next_char_was_wrapped() != 0 || slices.ContainsFunc(next_line, func(c Cell) bool { return c.Ch != 0 })
}

// The limit from xlimit_for_line() with the blanks at the end of the line that
// are text. next_line can be nil.
func limit_of_wrapped_line(cells []Cell, limit uint, next_line []Cell) uint {
	columns := uint(len(cells))
	if limit >= columns || cells[columns-1].W1.Next_char_was_wrapped() == 0 || next_line == nil {
		return limit
	}
	// the space next to multiline chars is always treated as left by them
	if limit > 0 && cells[limit-1].W2.Is_multicell() != 0 && cells[limit-1].W1.Scale() > 1 {
		return limit
	}
	if blanks_are_text(columns-limit, next_line) {
		return columns
	}
	return limit
}

// The space next to multiline chars is always treated as left by them.
func (r *rewrap_state) trailing_blanks_are_padding(num_blanks uint) bool {
	if r.current_src_line_has_multline_cells || r.src_y+1 >= r.num_content_lines_before+r.src_hb_count {
		return false
	}
	return blanks_are_text(num_blanks, r.init_src_line_basic(r.src_y+1, false).Cells)
}

// Returns true if a new dest line is needed for the src line
func (r *rewrap_state) init_src_line() bool {
	newline_needed := !r.prev_src_line_ended_with_wrap
	r.src_line = r.init_src_line_basic(r.src_y, true)
	cells := r.src_line.Cells
	r.src_x_limit = r.src_xnum()
	r.prev_src_line_ended_with_wrap = cells[r.src_xnum()-1].W1.Next_char_was_wrapped() != 0
	cells[r.src_xnum()-1].W1.Set_next_char_was_wrapped(0)
	// Trim trailing blanks
	for r.src_x_limit > 0 && cells[r.src_x_limit-1].Ch == 0 {
		r.src_x_limit--
	}
	r.src_x = 0
	r.current_src_line_has_multline_cells = false
	for _, c := range cells[:r.src_x_limit] {
		if c.W2.Is_multicell() != 0 && c.W1.Scale() > 1 {
			r.current_src_line_has_multline_cells = true
			break
		}
	}
	if r.src_x_limit < r.src_xnum() && r.prev_src_line_ended_with_wrap && r.trailing_blanks_are_padding(r.src_xnum()-r.src_x_limit) {
		r.src_x_limit = r.src_xnum()
	}
	return newline_needed
}

// The next line has the attributes of the src line, but only the first line of
// a prompt is marked as one
func (r *rewrap_state) set_dest_line_attrs(dest_y uint) {
	r.dest_lb.attrs[dest_y] = r.src_line.Attrs
	r.src_line.Attrs.Set_prompt_kind(uint8(UNKNOWN_PROMPT_KIND))
}

func (r *rewrap_state) first_dest_line() {
	r.dest_row++
	if r.src_hb_count > 0 {
		r.dest_line = r.hb_next_dest_line(false)
		r.src_line.Attrs.Set_prompt_kind(uint8(UNKNOWN_PROMPT_KIND))
	} else {
		r.dest_line_from_linebuf = true
		r.dest_line = r.dest_lb.Line(0)
		r.set_dest_line_attrs(0)
	}
}

// Add a line to the destination history with the attributes of the src line.
// The cells of the new line are blank, as pushing a line with no cells clears
// them, and Line() marks them all as used, for the caller to write.
func (r *rewrap_state) hb_next_dest_line(continued bool) Line {
	hb := r.dest_hb
	hb.SetLastCharAsContinuation(0, continued)
	hb.push(Line{Attrs: r.src_line.Attrs, text_cache: hb.text_cache}, 0)
	return hb.Line(0)
}

// The attrs of the dest row being written
func (r *rewrap_state) dest_row_attrs() *LineAttrs {
	if r.dest_line_from_linebuf {
		return &r.dest_lb.attrs[r.dest_y]
	}
	return r.dest_hb.attrs_at(r.dest_hb.index_of(0))
}

// A continuation joined onto a dest row without a bidi record brings its own
func (r *rewrap_state) join_bidi_record() {
	r.join_bidi = false
	if a := r.dest_row_attrs(); a.Bidi_stamp() == 0 {
		line_attrs_set_bidi(a, r.src_line.Attrs)
	}
}

func (r *rewrap_state) move_placed_cursors_up() {
	// the rows written so far moved up by one, the cursors placed on them must follow
	for _, t := range r.cursors {
		if t.placed && t.dest_y > 0 {
			t.dest_y--
		}
	}
}

func (r *rewrap_state) linebuf_next_dest_line(continued bool) uint {
	dest := r.dest_lb
	dest.SetLastCharAsContinuation(r.dest_y, continued)
	if r.dest_y >= dest.ynum-1 {
		dest.Index(0, dest.ynum-1)
		if r.dest_hb != nil {
			used := dest.used_cells(dest.ynum - 1) // before Line(), which marks all of them as used
			r.dest_hb.push(dest.Line(dest.ynum-1), used)
		}
		dest.ClearLine(dest.ynum-1, true)
		r.move_placed_cursors_up()
	} else {
		r.dest_y++
	}
	r.dest_line = dest.Line(r.dest_y)
	r.set_dest_line_attrs(r.dest_y)
	return r.dest_y
}

func (r *rewrap_state) next_dest_line(continued bool) {
	r.dest_row++
	r.dest_x = 0
	// the new row has the attrs of the src line
	r.join_bidi = false
	r.current_dest_line_has_multiline_cells = false
	switch {
	case r.dest_line_from_linebuf:
		r.dest_y = r.linebuf_next_dest_line(continued)
	case r.src_is_in_linebuf:
		r.dest_line_from_linebuf = true
		r.dest_y = 0
		r.dest_line = r.dest_lb.Line(0)
		r.set_dest_line_attrs(0)
		if continued && r.dest_hb != nil && r.dest_hb.Count() > 0 {
			r.dest_hb.SetLastCharAsContinuation(0, true)
		}
	default:
		r.dest_line = r.hb_next_dest_line(continued)
		r.dest_y++
		r.src_line.Attrs.Set_prompt_kind(uint8(UNKNOWN_PROMPT_KIND))
	}
	if r.sb.attrs[0].Has_dirty_text() != 0 {
		copy(r.dest_line.Cells, r.sb.cells_for_line(0))
		carry_row_flags(r.dest_row_attrs(), r.sb.attrs[0])
		r.current_dest_line_has_multiline_cells = true
	}
	r.sb.Index(0, r.sb.ynum-1)
	if r.sb.attrs[r.sb.ynum-1].Has_dirty_text() != 0 {
		r.sb.ClearLine(r.sb.ynum-1, true)
	}
}

// A row joined from several lines has placeholders if any of them has. Matches carry_row_flags()
func carry_row_flags(dest *LineAttrs, src LineAttrs) {
	if src.Has_image_placeholders() != 0 {
		dest.Set_has_image_placeholders(1)
	}
}

// A placeholder without a row or column has those that follow from the cell to
// the left of it, so when it is no longer next to the same cell, they are added.
// Must be called just after it is copied. Matches make_placeholder_explicit()
func (r *rewrap_state) make_placeholder_explicit() {
	s := &r.placeholder
	if s.y != r.src_y || s.x > r.src_x {
		s.x, s.y, s.p = 0, r.src_y, image_placeholder{}
	}
	for ; s.x <= r.src_x; s.x++ {
		s.p.next(r.src_line, s.x)
	}
	if !s.p.present {
		return
	}
	row, col, id := num_to_diacritic(s.p.row), num_to_diacritic(s.p.col), num_to_diacritic(s.p.id_higher8)
	if row == 0 || col == 0 || id == 0 {
		return // cannot be expressed
	}
	c := &r.dest_line.Cells[r.dest_x]
	c.Ch.Set_ch_or_idx(r.src_line.text_cache.GetOrInsertChars([]rune{image_placeholder_char, row, col, id}))
	c.Ch.Set_is_idx(1)
}

// Must be called after num cells are copied from (src_x, src_y) to (dest_x, dest_y). Matches cells_copied()
func (r *rewrap_state) cells_copied(num uint) {
	if r.src_line.Attrs.Has_image_placeholders() != 0 {
		carry_row_flags(r.dest_row_attrs(), r.src_line.Attrs)
		// The cell to the left can change in the middle of a row as well, when skipping over multiline chars
		same_left_cell := r.dest_x == 0
		if r.src_x != 0 {
			c := &r.copied
			same_left_cell = c.src_x == r.src_x && c.src_y == r.src_y && c.dest_x == r.dest_x && c.dest_row == r.dest_row
		}
		if !same_left_cell {
			r.make_placeholder_explicit()
		}
		r.copied.src_x, r.copied.src_y = r.src_x+num, r.src_y
		r.copied.dest_x, r.copied.dest_row = r.dest_x+num, r.dest_row
	}
}

// Place the positions in the cells of the current src row before x_limit, when
// the cell at src_x is moved to dest_x in the current dest row. Matches place_positions()
func (r *rewrap_state) place_positions(x_limit int64) {
	for ; r.next_position < r.position_limit && r.positions[r.next_position].column < x_limit; r.next_position++ {
		p := &r.positions[r.next_position]
		p.row = r.dest_row
		p.column += int64(r.dest_x) - int64(r.src_x)
	}
}

// Matches begin_positions_in_src_row()
func (r *rewrap_state) begin_positions_in_src_row() {
	if r.next_position >= len(r.positions) {
		return
	}
	row := int64(r.src_y) - int64(r.src_hb_count)
	for r.position_limit < len(r.positions) && r.positions[r.position_limit].row == row {
		r.position_limit++
	}
}

// Matches begin_positions()
func (r *rewrap_state) begin_positions() {
	// The rows above those being rewrapped keep their distance from them
	for ; r.next_position < len(r.positions) && r.positions[r.next_position].row < -int64(r.src_hb_count); r.next_position++ {
		r.positions[r.next_position].row += int64(r.src_hb_count)
	}
	r.position_limit = r.next_position
}

// Matches finish_positions()
func (r *rewrap_state) finish_positions() {
	if len(r.positions) == 0 {
		return
	}
	// The rows below the content keep their distance from it
	for ; r.next_position < len(r.positions); r.next_position++ {
		r.positions[r.next_position].row += r.dest_row + 1 - int64(r.num_content_lines_before)
	}
	top_row_of_screen := r.dest_row + 1
	if r.dest_line_from_linebuf {
		top_row_of_screen = r.dest_row - int64(r.dest_y)
	}
	for i := range r.positions {
		r.positions[i].row -= top_row_of_screen
	}
}

func (r *rewrap_state) update_tracked_cursors(num_cells, src_y, dest_y, x_limit uint) {
	if !r.src_is_in_linebuf {
		return
	}
	src_y -= r.src_hb_count
	for _, t := range r.cursors {
		if t.y == src_y && r.src_x <= t.x && (t.x < r.src_x+num_cells || t.x >= x_limit) {
			t.dest_y = dest_y
			t.dest_x = r.dest_x + (t.x - r.src_x)
			t.pending_wrap = t.dest_x == r.dest_xnum()
			if t.dest_x > r.dest_xnum() {
				t.dest_x = r.dest_xnum()
			}
			t.placed = true
		}
	}
}

func (r *rewrap_state) find_space_in_dest_line(num_cells uint) bool {
	cells := r.dest_line.Cells
	for r.dest_x+num_cells <= r.dest_xnum() {
		before := r.dest_x
		for x := r.dest_x; x < r.dest_x+num_cells; x++ {
			if cells[x].W2.Is_multicell() != 0 {
				// past the cells of the char, which can be partial
				_, r.dest_x = multicell_char_columns(cells, x)
				break
			}
		}
		if before == r.dest_x {
			return true
		}
	}
	return false
}

// The next char is wrapped to the next row and can leave blanks after the last
// cell copied to this row. If that cell is blank as well, make it a space, so
// that the next rewrap can tell them apart.
func (r *rewrap_state) keep_padding_before_wide_char() {
	if r.dest_x > 0 {
		if c := &r.dest_line.Cells[r.dest_x-1]; c.Ch == 0 && c.W2.Is_multicell() == 0 {
			c.SetChar(' ')
		}
	}
}

func (r *rewrap_state) find_space_in_dest(num_cells uint) {
	for !r.find_space_in_dest_line(num_cells) {
		if num_cells > 1 {
			r.keep_padding_before_wide_char()
		}
		r.next_dest_line(true)
	}
}

func (r *rewrap_state) copy_multiline_extra_lines(mc_width, num_rows uint) {
	// Copy the rows below the first of the multicell char at the src and dest
	// positions, num_rows in all, which src_rows_continuing_char() has checked
	// are present in src. The bound is kept so that this never reads out of bounds.
	num_src_lines := r.src_hb_count + r.src_lb.ynum
	for i := uint(1); i < num_rows && i <= r.sb.ynum && r.src_y+i < num_src_lines; i++ {
		src := r.init_src_line_basic(r.src_y+i, false)
		r.sb.MarkLineDirty(i - 1)
		copy(r.sb.cells_for_line(i - 1)[r.dest_x:r.dest_x+mc_width], src.Cells[r.src_x:r.src_x+mc_width])
		// ensure the cursor is moved only if in the region being copied
		r.update_tracked_cursors(mc_width, r.src_y+i, r.dest_y+i, r.src_xnum()+10000)
	}
}

// The number of src rows, up to max, below the current one when step is 1 and
// above it when step is -1, that continue the multicell char whose cells in the
// current row are in the columns start to limit, with the same columns. Chars
// can be partial, with some of their rows scrolled off, torn, or drawn partially,
// so rows are not trusted to be present.
func (r *rewrap_state) src_rows_continuing_char(start, limit uint, step int, max uint) uint {
	ref := r.src_line.Cells[start]
	num_src_lines := int64(r.src_hb_count + r.src_lb.ynum)
	for n := uint(0); n < max; n++ {
		dy := step * int(n+1)
		y := int64(r.src_y) + int64(dy)
		if y < 0 || y >= num_src_lines {
			return n
		}
		// The src row is got from where it is, regardless of how far the
		// copying has progressed, as the row above can be in the history
		// while the current one is in the linebuf. src is not modified while
		// copying, so the rows above are intact.
		var other Line
		if y >= int64(r.src_hb_count) {
			other = r.src_lb.Line(uint(y) - r.src_hb_count)
		} else {
			other = r.src_hb.Line(r.src_hb_count - uint(y) - 1)
		}
		if !other.Cells[start].continues_multicell_char(&ref, uint8(int(ref.W2.Y())+dy)) {
			return n
		}
		ostart, olimit := multicell_char_columns(other.Cells, start)
		if ostart != start || olimit != limit {
			return n
		}
	}
	return max
}

func (r *rewrap_state) multiline_copy_src_to_dest() {
	for r.src_x < r.src_x_limit {
		c := &r.src_line.Cells[r.src_x]
		num_rows := uint(1)
		mc_width := uint(1)
		if c.W2.Is_multicell() != 0 {
			// The char can be partial, missing some of its columns or rows,
			// so only the cells that actually continue it are copied, as a
			// block, from the top row of the part of it present
			start, limit := multicell_char_columns(r.src_line.Cells, r.src_x)
			mc_width = limit - r.src_x
			if mc_width > r.dest_xnum() {
				r.update_tracked_cursors(mc_width, r.src_y, r.dest_y, r.src_x_limit)
				r.place_positions(int64(r.src_x + mc_width))
				r.src_x += mc_width
				continue
			}
			if c.W2.Y() != 0 && r.src_rows_continuing_char(start, limit, -1, 1) > 0 {
				// copied with the row above
				r.place_positions(int64(r.src_x + mc_width))
				r.src_x += mc_width
				continue
			}
			if scale := uint(c.W1.Scale()); scale > uint(c.W2.Y())+1 {
				num_rows += r.src_rows_continuing_char(start, limit, 1, scale-uint(c.W2.Y())-1)
			}
		}
		r.find_space_in_dest(mc_width)
		copy(r.dest_line.Cells[r.dest_x:r.dest_x+mc_width], r.src_line.Cells[r.src_x:r.src_x+mc_width])
		if r.join_bidi {
			r.join_bidi_record()
		}
		r.cells_copied(mc_width)
		r.update_tracked_cursors(mc_width, r.src_y, r.dest_y, r.src_x_limit)
		r.place_positions(int64(r.src_x + mc_width))
		if num_rows > 1 {
			r.copy_multiline_extra_lines(mc_width, num_rows)
		}
		r.src_x += mc_width
		r.dest_x += mc_width
	}
}

func (r *rewrap_state) fast_copy_src_to_dest() {
	for r.src_x < r.src_x_limit {
		if r.dest_x >= r.dest_xnum() {
			if r.src_line.Cells[r.src_x].W2.Is_multicell() != 0 {
				r.keep_padding_before_wide_char()
			}
			r.next_dest_line(true)
			if r.current_dest_line_has_multiline_cells {
				r.multiline_copy_src_to_dest()
				return
			}
		}
		num := min(r.src_x_limit-r.src_x, r.dest_xnum()-r.dest_x)
		if num > 0 {
			if c := &r.src_line.Cells[r.src_x+num-1]; c.W2.Is_multicell() != 0 && uint(c.W2.X()) != c.multicell_x_limit()-1 {
				// we have a split multicell at the right edge of the copy region
				r.multiline_copy_src_to_dest()
				return
			}
		}
		copy(r.dest_line.Cells[r.dest_x:r.dest_x+num], r.src_line.Cells[r.src_x:r.src_x+num])
		if r.join_bidi {
			r.join_bidi_record()
		}
		r.cells_copied(num)
		r.update_tracked_cursors(num, r.src_y, r.dest_y, r.src_x_limit)
		r.place_positions(int64(r.src_x + num))
		r.src_x += num
		r.dest_x += num
	}
}

func (r *rewrap_state) rewrap() {
	r.src_hb_count = 0
	if r.src_hb != nil {
		r.src_hb_count = r.src_hb.Count()
	}
	// Fast path
	if r.dest_lb.xnum == r.src_lb.xnum && r.dest_lb.ynum == r.src_lb.ynum {
		copy(r.dest_lb.line_map, r.src_lb.line_map)
		copy(r.dest_lb.attrs, r.src_lb.attrs)
		copy(r.dest_lb.cells, r.src_lb.cells)
		copy(r.dest_lb.used, r.src_lb.used)
		r.num_content_lines_before = r.src_lb.ynum
		if r.dest_hb != nil && r.src_hb != nil {
			r.dest_hb.copy_from(r.src_hb)
		}
		r.dest_y = r.src_lb.ynum - 1
		return
	}
	r.exclude_empty_lines_at_bottom()
	r.begin_positions()
	for ; r.src_y < r.num_content_lines_before+r.src_hb_count; r.src_y++ {
		if r.init_src_line() {
			if r.src_y > 0 {
				r.next_dest_line(false)
			} else {
				r.first_dest_line()
			}
		} else {
			r.join_bidi = line_bidi_record(r.src_line) != 0
		}
		r.begin_positions_in_src_row()
		if r.src_x_limit == 0 {
			// cursors are otherwise placed when the text of their line is copied
			r.update_tracked_cursors(0, r.src_y, r.dest_y, 0)
		}
		if r.current_src_line_has_multline_cells || r.current_dest_line_has_multiline_cells {
			r.multiline_copy_src_to_dest()
		} else {
			r.fast_copy_src_to_dest()
		}
		// those after the text of the line stay at the same distance from its end
		r.place_positions(math.MaxInt64)
	}
	// The lower rows of multiline chars are written to dest from sb when moving to
	// the next dest line. If the src ended without that happening, for example,
	// because the lines after a multiline char were continuations that fit on
	// its first row, write out the remaining rows.
	for i := uint(0); i < r.sb.ynum && r.sb.attrs[0].Has_dirty_text() != 0; i++ {
		r.next_dest_line(false)
	}
	r.finish_positions()
}

type resize_result struct {
	lb, sb                                            *LineBuf
	hb                                                *HistoryBuf
	num_content_lines_before, num_content_lines_after uint
}

// Resize the screen buffers, rewrapping lines, to the specified size. The
// history buffer is consumed. The positions of cursors and images are tracked,
// the latter must be sorted by row and then column.
func resize_screen_buffers(lb *LineBuf, hb *HistoryBuf, lines, columns uint, cursors []*tracked_cursor, positions []tracked_position) (ans resize_result, err error) {
	ans.lb = NewLineBuf(columns, lines, lb.text_cache)
	sb := NewLineBuf(columns, 2*max_multicell_scale, lb.text_cache)
	if hb != nil {
		if ans.hb, err = NewHistoryBuf(columns, hb.ynum, hb.text_cache); err != nil {
			return resize_result{}, err
		}
		// Needed whenever the pager history is on, which it can be turned on after the resize
		ans.hb.Hyperlinks = hb.Hyperlinks
	}
	r := rewrap_state{src_lb: lb, src_hb: hb, dest_lb: ans.lb, dest_hb: ans.hb, sb: sb, cursors: cursors, positions: positions, dest_row: -1}
	for _, t := range cursors {
		t.dest_x, t.dest_y, t.placed = t.x, t.y, false
		t.pending_wrap = t.x >= lb.xnum
	}
	r.rewrap()
	finish_history_writes()
	if hb != nil && hb.pagerhist != nil {
		ans.hb.pagerhist = hb.pagerhist
		hb.pagerhist = nil
		// Its last line no longer adjoins the oldest line of the history when its lines are rewrapped or
		// when lines that did not fit in the history were dropped while rewrapping, without being written to it
		ans.hb.pagerhist.forget_last_line()
		if ans.hb.xnum != hb.xnum && ans.hb.pagerhist.len() > 0 {
			ans.hb.pagerhist.rewrap_needed = true
		}
		ans.hb.pager_history_close_bidi_if_empty()
	}
	ans.num_content_lines_before = r.num_content_lines_before
	ans.num_content_lines_after = min(r.dest_y+1, ans.lb.ynum)
	if ans.hb != nil {
		for i := uint(0); i < ans.hb.count; i++ {
			ans.hb.attrs_at((ans.hb.start_of_data + i) % ans.hb.ynum).Set_has_dirty_text(1)
		}
	}
	for i := uint(0); i < ans.num_content_lines_after; i++ {
		ans.lb.MarkLineDirty(i)
	}
	for _, t := range cursors {
		t.dest_x = min(t.dest_x, columns)
		t.dest_y = min(t.dest_y, lines)
	}
	return ans, nil
}

// Resize a buffer without rewrapping its lines, they are cut off or extended
func resize_screen_buffer_without_rewrap(lb *LineBuf, lines, columns uint, cursors []*tracked_cursor) resize_result {
	var ans resize_result
	ans.lb = NewLineBuf(columns, lines, lb.text_cache)
	r := rewrap_state{src_lb: lb}
	r.exclude_empty_lines_at_bottom()
	ans.num_content_lines_before = r.num_content_lines_before
	ans.num_content_lines_after = min(lines, r.num_content_lines_before)
	xcommon := min(lb.xnum, ans.lb.xnum)
	for y := uint(0); y < ans.num_content_lines_after; y++ {
		src, dest := lb.Line(y), ans.lb.Line(y)
		ans.lb.attrs[y] = lb.attrs[y]
		ans.lb.attrs[y].Set_has_dirty_text(1)
		copy(dest.Cells, src.Cells[:xcommon])
		if xcommon < lb.xnum {
			// remove multicell chars that were split at the right edge
			last_x := xcommon - 1
			if c := &dest.Cells[last_x]; c.W2.Is_multicell() != 0 && uint(c.W2.X())+1 < c.multicell_x_limit() {
				for dest.Cells[last_x].W2.X() != 0 && last_x > 0 {
					last_x--
				}
				for x := last_x; x < ans.lb.xnum; x++ {
					nuke_cell(&dest.Cells[x], 0)
				}
			}
		}
	}
	// Fill new empty lines at the bottom with the most common background color
	// from the existing content, so expanding the screen looks visually smooth
	// without flashing app-specific colors (e.g. a statusline at the last row).
	if ans.num_content_lines_before < lines {
		freq := map[CellColor]uint{}
		var fill_bg CellColor
		var best_count uint
		styles := lb.text_cache.Styles
		for y := uint(0); y < ans.num_content_lines_after; y++ {
			for _, c := range lb.cells_for_line(y) {
				bg := styles.Get(c.W2.Style_idx()).Bg
				freq[bg]++
				if n := freq[bg]; n > best_count || (n == best_count && bg < fill_bg) {
					best_count, fill_bg = n, bg
				}
			}
		}
		if fill_bg != 0 {
			var style_cache uint32
			dest_styles := ans.lb.text_cache.Styles
			for y := ans.num_content_lines_after; y < ans.lb.ynum; y++ {
				for x := range ans.lb.cells_for_line(y) {
					c := &ans.lb.cells_for_line(y)[x]
					st := *dest_styles.Get(c.W2.Style_idx())
					st.Bg = fill_bg
					c.W2.Set_style_idx(dest_styles.InternCached(&st, &style_cache))
				}
			}
		}
	}
	if n := ans.num_content_lines_after; n > 0 && (n < ans.num_content_lines_before || n < lines) {
		// delete multicell chars split at the bottom, and chars that were cut
		// off at the bottom of the screen but no longer are, as there are now
		// lines below them
		for x, c := range ans.lb.cells_for_line(n - 1) {
			if c.W2.Is_multicell() != 0 && c.W2.Y() < c.W1.Scale()-1 {
				nuke_multicell_char_in_linebuf(ans.lb, uint(x), n-1, false)
			}
		}
	}
	for _, t := range cursors {
		// waiting to wrap before, or just past the last cell after the resize
		t.pending_wrap = t.x >= lb.xnum || t.x == ans.lb.xnum
		t.dest_x = min(t.x, ans.lb.xnum-1)
		t.dest_y = min(t.y, ans.lb.ynum-1)
	}
	return ans
}

func nuke_cell(c *Cell, ch rune) {
	c.SetChar(ch)
	c.W2.Set_is_multicell(0)
	c.W2.Set_x(0)
	c.W2.Set_y(0)
	c.W2.Set_width(0)
	c.W2.Set_natural_width(0)
	c.W1.Set_scale(0)
}

// Remove the multicell char with a cell at x, y, using only the cells of the rows that continue it
func nuke_multicell_char_in_linebuf(lb *LineBuf, x, y uint, replace_with_spaces bool) {
	ref := lb.cells_for_line(y)[x]
	// only the adjacent rows that continue the char, as it may be partial or torn
	y_start, y_limit := y, y+1
	for y_start > 0 && y-y_start < uint(ref.W2.Y()) && lb.cells_for_line(y_start - 1)[x].continues_multicell_char(&ref, ref.W2.Y()-uint8(y-y_start)-1) {
		y_start--
	}
	for y_limit < lb.ynum && y_limit-y+uint(ref.W2.Y()) < uint(ref.W1.Scale()) &&
		lb.cells_for_line(y_limit)[x].continues_multicell_char(&ref, ref.W2.Y()+uint8(y_limit-y)) {
		y_limit++
	}
	for lb.cells_for_line(y)[x].W2.X() != 0 && x > 0 {
		x--
	}
	cells := lb.cells_for_line(y)
	x_limit := min(lb.xnum, x+cells[x].multicell_x_limit())
	ch := rune(0)
	if replace_with_spaces {
		ch = ' '
	}
	for row := y_start; row < y_limit; row++ {
		for i := x; i < x_limit; i++ {
			nuke_cell(&lb.cells_for_line(row)[i], ch)
		}
		lb.MarkLineDirty(row)
	}
}
