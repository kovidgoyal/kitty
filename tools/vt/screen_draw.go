// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

const (
	// matches MAX_NUM_CODEPOINTS_PER_CELL in kitty/line.h
	max_num_codepoints_per_cell = 24
	vs15                        = 0xfe0e
	vs16                        = 0xfe0f
	// matches IMAGE_PLACEHOLDER_CHAR in kitty/data-types.h, the char that places images by Unicode placeholders
	image_placeholder_char = 0x10EEEE
)

type draw_state struct {
	// Whether seg and prev_x, prev_y, have_prev have to be read from the cell before the cursor before they are used, see
	// refresh_draw_state(). Set by control chars, so that it is done only once for the text after several of them.
	stale bool
	seg   wcswidth.GraphemeSegmentationResult
	// The cell the next combining char is added to, valid when have_prev
	prev_x, prev_y uint
	have_prev      bool
	// The cells to write for the text, with the style of the cursor
	template Cell
	// The cells made from template by draw_non_ascii_run(), when have_pairs
	have_pairs bool
	pairs      cell_pairs
	// Whether the text updates the bidi records of the lines it is written
	// to, see Screen.bidi_records_writes(), and the record it writes
	implicit bool
	record   LineAttrs
}

// All the codepoints of the cell at x in the line y, including the first of a multicell char.
// The result is self.text_scratch, see text_of_cell().
func (self *Screen) cell_text(y, x uint) []rune {
	return self.text_of_cell(&self.linebuf.cells_for_line_readonly(y)[x])
}

// All the codepoints of the cell c. To avoid allocating, the result is self.text_scratch, a buffer shared with
// cell_text() and add_combining_chars(), so it is only valid until the next call to any of them. Callers that
// need the text for longer must copy it, and must not pass it to code that calls them.
func (self *Screen) text_of_cell(c *Cell) []rune {
	if c.Ch.Is_idx() != 0 {
		self.text_scratch = self.text_cache.AppendCharsAtIndex(c.Ch.Ch_or_idx(), self.text_scratch[:0])
	} else {
		self.text_scratch = append(self.text_scratch[:0], rune(c.Ch.Ch_or_idx()))
	}
	return self.text_scratch
}

func (self *Screen) cell_takes_combining_chars(c *Cell) bool {
	return c.HasText() && !(c.W2.Is_multicell() != 0 && c.W2.Y() != 0)
}

// The segmentation state after each printable ASCII char, from the reset state
var ascii_segmentation_state = func() (ans [0x7f - ' ']wcswidth.GraphemeSegmentationResult) {
	for i := range ans {
		var s wcswidth.GraphemeSegmentationResult
		ans[i] = s.Step(wcswidth.CharPropsFor(rune(i) + ' '))
	}
	return
}()

// The segmentation state after an empty cell, from the reset state
var empty_cell_segmentation_state = wcswidth.GraphemeSegmentationResult(0).Step(wcswidth.CharPropsFor(0))

// Must be called before drawing text, but not control chars
func (self *Screen) refresh_draw_state(s *draw_state) {
	if s.stale {
		self.init_draw_state(s)
	}
}

func (self *Screen) init_draw_state(s *draw_state) {
	s.stale = false
	s.seg.Reset()
	s.have_prev = false
	if self.Cursor.X > 0 {
		s.prev_y, s.prev_x, s.have_prev = self.Cursor.Y, min(self.Cursor.X, self.columns)-1, true
	} else if self.Cursor.Y > 0 && self.linebuf.IsContinued(self.Cursor.Y) {
		s.prev_y, s.prev_x, s.have_prev = self.Cursor.Y-1, self.columns-1, true
	}
	if !s.have_prev {
		return
	}
	c := &self.linebuf.cells_for_line_readonly(s.prev_y)[s.prev_x]
	if c.Ch.Is_idx() == 0 {
		if ch := rune(c.Ch.Ch_or_idx()); is_printable_ascii(ch) {
			s.seg = ascii_segmentation_state[ch-' ']
		} else if ch == 0 {
			s.seg = empty_cell_segmentation_state
		} else {
			// Text whose colors change with every char needs this for every char, usually for the same few chars
			if last := &self.last_segmented_char; last.ch != ch {
				last.ch, last.seg = ch, s.seg.Step(wcswidth.CharPropsFor(ch))
			}
			s.seg = self.last_segmented_char.seg
		}
	} else {
		for _, ch := range self.text_of_cell(c) {
			s.seg = s.seg.Step(wcswidth.CharPropsFor(ch))
		}
	}
}

func (self *Screen) set_draw_template(s *draw_state) {
	s.template = Cell{}
	s.template.W1.Set_hyperlink_id(self.active_hyperlink_id)
	s.template.W2.Set_style_idx(self.cursor_style_idx())
}

func (self *Screen) prepare_for_draw_text(s *draw_state) {
	if self.text_cache.ShouldGC() {
		self.GarbageCollectTextCache()
	}
	if self.text_cache.Styles.NeedsGC() {
		self.GarbageCollectStyleTable()
	}
	self.set_draw_template(s)
}

func (self *Screen) Draw(text []rune) {
	var s draw_state
	self.prepare_for_draw_text(&s)
	self.IsDirty = true
	s.stale = true
	if self.bidi_records_writes() {
		// Text records each line it is written to, with the empty record when bidi mode is off or under ForceLTR, and
		// drops a record its line kept while it held no text
		s.implicit, s.record = true, self.current_bidi_record()
		self.bidi_line_gets_text(self.Cursor.Y)
	}
	// Set after a run of non-ASCII chars, which stops at a char it cannot draw, so that draw_char() draws it without the run
	// looking at it again. A run is only tried when at least two non-ASCII chars follow each other, as for one it costs more
	// than it saves.
	after_run := false
	for i := 0; i < len(text); {
		ch := text[i]
		if ch < ' ' && self.charset.current == nil {
			if ch == '\r' {
				self.CarriageReturn()
				s.stale, after_run = true, false
				i++
				continue
			}
			self.draw_control_char_in_text(&s, ch)
			after_run = false
			i++
			continue
		}
		self.refresh_draw_state(&s)
		if is_printable_ascii(ch) {
			if self.Cursor.X >= self.columns && self.charset.current == nil && self.Modes.DECAWM && !self.Modes.IRM && s.seg.Grapheme_break() <= uint8(wcswidth.GBP_None) {
				// wrap as draw_char() does before drawing the char, so that it is drawn as part of a run
				self.continue_to_next_line()
				if s.implicit {
					self.bidi_line_gets_text(self.Cursor.Y)
				}
			}
			if n := self.draw_ascii_run(&s, text[i:]); n > 0 {
				if s.implicit {
					self.record_written_line(self.Cursor.Y, s.record)
				}
				i += n
				after_run = false
				continue
			}
		} else if ch > 0x7f && batched_non_ascii_draw && !s.implicit && self.charset.current == nil && wcswidth.CharDrawInfoFor(ch).Cells == 0 {
			if n := self.draw_combining_run_on_single_cell(&s, text[i:]); n > 0 {
				i += n
				after_run = false
				continue
			}
		} else if !after_run && ch > 0x7f && i+1 < len(text) && text[i+1] > 0x7f && batched_non_ascii_draw && self.charset.current == nil && !self.Modes.IRM && self.Cursor.X < self.columns {
			if n := self.draw_non_ascii_run(&s, text[i:]); n > 0 {
				if s.implicit {
					self.record_written_line(self.Cursor.Y, s.record)
				}
				i += n
				after_run = true
				continue
			}
		}
		after_run = false
		i += 1 + self.draw_char(&s, ch, text[i+1:])
	}
}

// Whether runs of non-ASCII text and of combining chars are drawn in batches, as C does. Tests turn it off to check
// that drawing in batches gives the same result as drawing one char at a time.
var batched_non_ascii_draw = true

func is_printable_ascii(ch rune) bool { return ' ' <= ch && ch < 0x7f }

// Draw the printable ASCII chars at the start of text that fit in the cursor line, as draw_char() would, without
// looking up the line for every char. Returns the number of chars drawn, which is zero if the first one needs the
// general code, as it is mapped by a charset, wraps or overwrites a multicell char.
func (self *Screen) draw_ascii_run(s *draw_state, text []rune) int {
	if self.charset.current != nil || self.Modes.IRM || self.Cursor.X >= self.columns ||
		s.seg.Grapheme_break() > uint8(wcswidth.GBP_None) {
		return 0
	}
	// cells and text of the same length, so that the loop has no bounds checks
	cells := self.cursor_line_cells_untracked()[self.Cursor.X:self.columns]
	text = text[:min(len(text), len(cells))]
	cells = cells[:len(text)]
	var n int
	var done bool
	if len(text) < 8 || !draw_ascii_in_blocks { // too few to be worth drawing in blocks
	} else if self.Cursor.X >= self.linebuf.used_cells(self.Cursor.Y) {
		n, done = draw_ascii_blocks_on_blank(cells, text, &s.template)
	} else {
		n, done = draw_ascii_blocks(cells, text, &s.template)
	}
	if !done {
		c := s.template
		for ; n < len(text); n++ {
			if !is_printable_ascii(text[n]) || cells[n].W2.Is_multicell() != 0 {
				break
			}
			c.SetChar(text[n])
			cells[n] = c
		}
	}
	if n > 0 {
		x := self.Cursor.X + uint(n)
		self.linebuf.note_written(self.Cursor.Y, x)
		s.seg.Reset()
		s.seg.Set_grapheme_break(uint8(wcswidth.GBP_None))
		self.last_graphic_char = text[n-1]
		s.prev_y, s.prev_x, s.have_prev = self.Cursor.Y, x-1, true
		self.Cursor.X = x
	}
	return n
}

// The cells of the line the cursor is on, the line is marked dirty
func (self *Screen) cursor_line_cells() []Cell {
	if len(self.selections.items) > 0 || len(self.url_ranges.items) > 0 {
		self.clear_intersecting_selections(self.Cursor.Y)
	}
	self.linebuf.MarkLineDirty(self.Cursor.Y)
	return self.linebuf.cells_for_line(self.Cursor.Y)
}

// Like cursor_line_cells() for code that tells the line buffer which cells it modifies, see
// LineBuf.cells_for_line_untracked()
func (self *Screen) cursor_line_cells_untracked() []Cell {
	if len(self.selections.items) > 0 || len(self.url_ranges.items) > 0 {
		self.clear_intersecting_selections(self.Cursor.Y)
	}
	self.linebuf.MarkLineDirty(self.Cursor.Y)
	return self.linebuf.cells_for_line_untracked(self.Cursor.Y)
}

func (self *Screen) draw_control_char(s *draw_state, ch rune) {
	switch ch {
	case 0x08:
		self.Backspace()
	case 0x09:
		if self.Cursor.X >= self.columns {
			if self.Modes.DECAWM {
				// xterm discards the TAB in this case so match its behavior
				self.continue_to_next_line()
			} else if self.columns > 0 {
				self.Cursor.X = self.columns - 1
				if c := &self.linebuf.Line(self.Cursor.Y).Cells[self.Cursor.X]; c.W2.Is_multicell() != 0 {
					if c.W2.Y() != 0 {
						// The move can go to another row or scroll
						self.move_cursor_past_multicell(1)
					} else {
						self.nuke_multicell_char_at(self.Cursor.X, self.Cursor.Y, true)
					}
				}
				self.Tab()
			}
		} else {
			self.Tab()
		}
	case 0x0a, 0x0b, 0x0c:
		self.Linefeed()
	case 0x0d:
		self.CarriageReturn()
	case 0x0e:
		self.change_charset(1)
	case 0x0f:
		self.change_charset(0)
	}
	s.stale = true
}

func (self *Screen) draw_control_char_in_text(s *draw_state, ch rune) {
	if !s.implicit {
		self.draw_control_char(s, ch)
		return
	}
	// A control char that leaves the cursor on its row stores no text there, or a tab cell after the line's check;
	// a line feed that scrolls leaves the cursor on a cleared line
	y := self.Cursor.Y
	self.draw_control_char(s, ch)
	if self.Cursor.Y != y {
		self.bidi_line_gets_text(self.Cursor.Y)
	}
}

// Draw ch, which may combine with the chars of rest that follow it, returns the number of chars of rest it drew
// The state must not be stale, see refresh_draw_state().
func (self *Screen) draw_char(s *draw_state, ch rune, rest []rune) int {
	ch = self.map_char(ch)
	if ch < ' ' {
		self.draw_control_char_in_text(s, ch)
		return 0
	}
	var width int
	if ch < 0x7f && s.seg.Grapheme_break() <= uint8(wcswidth.GBP_None) {
		// printable ASCII, which never combines with the previous char
		width = 1
		s.seg.Reset()
		s.seg.Set_grapheme_break(uint8(wcswidth.GBP_None))
	} else {
		props, property := wcswidth.CharPropsAndSegmentationPropertyFor(ch)
		if props.Is_invalid() != 0 {
			return 0
		}
		s.seg = s.seg.StepForProperty(property)
		if s.seg.Add_to_current_cell() != 0 && s.have_prev && self.spacing_mark_combines_with_prev_cell(s, props) {
			if s.implicit {
				return self.draw_combining_char_run_implicit(s, ch, props, rest)
			}
			return self.draw_combining_char_run(s, ch, props, rest)
		}
		width = props.Width()
		if width < 1 {
			if width == 0 {
				if s.have_prev && self.spacing_mark_combines_with_prev_cell(s, props) {
					if s.implicit {
						return self.draw_combining_char_run_implicit(s, ch, props, rest)
					}
					return self.draw_combining_char_run(s, ch, props, rest)
				}
				if sw := int(props.Spacing_width()); sw != 0 {
					// a spacing mark with no previous cell is in a cell of its own
					width = sw
				} else {
					if s.implicit && ch|1 == 0x200f { // LRM, RLM
						self.set_record_at_leading_mark(ch, s.record)
					}
					return 0
				}
			} else {
				width = 1
			}
		}
	}
	cells := self.cursor_line_cells_untracked()
	if self.Cursor.X < self.columns && cells[self.Cursor.X].W2.Is_multicell() != 0 {
		if cells[self.Cursor.X].W2.Y() != 0 {
			self.move_cursor_past_multicell(1)
			cells = self.cursor_line_cells()
			if s.implicit {
				self.bidi_line_gets_text(self.Cursor.Y)
			}
		} else {
			self.nuke_multicell_char_at(self.Cursor.X, self.Cursor.Y, cells[self.Cursor.X].W2.X() != 0)
		}
	}
	self.last_graphic_char = ch
	if self.columns < self.Cursor.X+uint(width) {
		if uint(width) > self.columns {
			// discard too wide character, which must not affect the segmentation of the text after it
			self.init_draw_state(s)
			return 0
		}
		if self.Modes.DECAWM {
			self.continue_to_next_line()
			cells = self.cursor_line_cells()
			if s.implicit {
				self.bidi_line_gets_text(self.Cursor.Y)
			}
		} else {
			self.Cursor.X = self.columns - uint(width)
		}
		if c := &cells[self.Cursor.X]; c.W2.Is_multicell() != 0 {
			if c.W2.Y() != 0 {
				// this also removes the multicell chars in the cells the char will occupy
				self.move_cursor_past_multicell(uint(width))
				cells = self.cursor_line_cells()
				if s.implicit {
					self.bidi_line_gets_text(self.Cursor.Y)
				}
			} else {
				self.nuke_multicell_char_at(self.Cursor.X, self.Cursor.Y, c.W2.X() > 0)
			}
		}
	}
	if self.Modes.IRM {
		self.insert_characters_at(self.Cursor.X, uint(width), self.Cursor.Y, true)
	}
	if ch == image_placeholder_char {
		self.linebuf.SetLineHasImagePlaceholders(self.Cursor.Y, true)
	}
	fc := cells[self.Cursor.X:]
	if width == 2 {
		if fc[1].W2.Is_multicell() != 0 {
			if fc[1].W2.Y() != 0 {
				self.Cursor.X++
				self.move_cursor_past_multicell(2)
				cells = self.cursor_line_cells()
				if s.implicit {
					self.bidi_line_gets_text(self.Cursor.Y)
				}
				fc = cells[self.Cursor.X:]
			} else {
				self.nuke_multicell_char_at(self.Cursor.X+1, self.Cursor.Y, true)
			}
		}
		self.write_multicell_char(fc, ch, s.template, uint(width))
		s.prev_y, s.prev_x, s.have_prev = self.Cursor.Y, self.Cursor.X, true
		self.Cursor.X += 2
	} else if width > 2 {
		self.write_multicell_char(fc, ch, s.template, uint(width))
		s.prev_y, s.prev_x, s.have_prev = self.Cursor.Y, self.Cursor.X, true
		self.Cursor.X += uint(width)
	} else {
		fc[0] = s.template
		fc[0].SetChar(ch)
		if is_glyph_block_codepoint(ch) {
			self.bind_registered_glyph(&fc[0], ch)
		}
		s.prev_y, s.prev_x, s.have_prev = self.Cursor.Y, self.Cursor.X, true
		self.Cursor.X++
	}
	self.linebuf.note_written(self.Cursor.Y, self.Cursor.X)
	if s.implicit {
		self.record_written_line(s.prev_y, s.record)
	}
	return 0
}

// draw_combining_char_run(), which records the line of the cell the chars are added to when they change its text.
// Not in draw_combining_char_run() as the extra call, which is not inlined, slows down text without records.
func (self *Screen) draw_combining_char_run_implicit(s *draw_state, ch rune, props wcswidth.CharProps, rest []rune) int {
	before := self.linebuf.cells_for_line_readonly(s.prev_y)[s.prev_x].Ch
	n := self.draw_combining_char_run(s, ch, props, rest)
	self.record_combining_write(s, before)
	return n
}

// Draw the chars at the start of text that are not ASCII, each of which starts a cell of width one or two in the cursor
// line, as draw_char() would, keeping the state in locals instead of updating it for every char. Stops at the first
// char needing draw_char(): one that is invalid, has no width or too much, combines with the previous cell, does not fit
// in the line, or overwrites a multicell char. The caller must ensure there is no charset or insert mode and that the
// cursor is in the line. Returns the number of chars drawn.
func (self *Screen) draw_non_ascii_run(s *draw_state, text []rune) int {
	// limited to the width of the line, so that the bounds check of a cell is also the check that the char fits
	cells := self.linebuf.cells_for_line_untracked(self.Cursor.Y)
	x, last_x := self.Cursor.X, self.Cursor.X
	if !s.have_pairs {
		s.have_pairs, s.pairs = true, cell_pairs_from(&s.template)
	}
	pairs := &s.pairs
	on_blank := x >= self.linebuf.used_cells(self.Cursor.Y)
	seg := s.seg
	// The segmentation step depends on the state and the property of the char, which usually repeat in a run of text
	var cached_key uint32 = ^uint32(0)
	var cached_seg wcswidth.GraphemeSegmentationResult
	n := 0
	for ; n < len(text); n++ {
		ch := text[n]
		// the image placeholder and glyph protocol codepoints end the run as they do in C, which handles them
		// specially when drawing
		if ch <= 0x7f || ch == image_placeholder_char || is_glyph_block_codepoint(ch) {
			break
		}
		info := wcswidth.CharDrawInfoFor(ch)
		if info.Cells == 0 || x >= uint(len(cells)) || (!on_blank && cells[x].W2.Is_multicell() != 0) {
			break
		}
		key := uint32(seg)<<8 | uint32(info.GraphemeSegmentationProperty)
		if key != cached_key {
			cached_seg, cached_key = seg.StepForProperty(info.GraphemeSegmentationProperty), key
		}
		if cached_seg.Add_to_current_cell() != 0 {
			break
		}
		word := Ch(ch) & 0x7fffffff
		if on_blank && x+1 < uint(len(cells)) {
			// There is no need to branch on the number of cells, which in text that mixes them is not predictable
			p := &pairs[info.Cells&3]
			a, b := &cells[x], &cells[x+1]
			a.Ch, a.W1, a.W2 = word, p.first_w1, p.first_w2
			b.Ch, b.W1, b.W2 = word&p.second_ch_mask, p.second_w1, p.second_w2
			last_x = x
			x += uint(info.Cells)
			seg = cached_seg
			continue
		}
		if info.Cells == 1 {
			c := &cells[x]
			c.Ch, c.W1, c.W2 = word, pairs[1].first_w1, pairs[1].first_w2
			last_x = x
			x++
		} else {
			if x+1 >= uint(len(cells)) || cells[x+1].W2.Is_multicell() != 0 {
				break
			}
			a, b := &cells[x], &cells[x+1]
			p := &pairs[2]
			a.Ch, a.W1, a.W2 = word, p.first_w1, p.first_w2
			b.Ch, b.W1, b.W2 = word, p.second_w1, p.second_w2
			last_x = x
			x += 2
		}
		seg = cached_seg
	}
	if n > 0 {
		// The selections that intersect the line are cleared and the line is marked dirty
		self.cursor_line_cells_untracked()
		self.linebuf.note_written(self.Cursor.Y, x)
		self.Cursor.X = x
		self.last_graphic_char = text[n-1]
		s.seg = seg
		s.prev_y, s.prev_x, s.have_prev = self.Cursor.Y, last_x, true
	}
	return n
}

// The bits of the cells of a wide char that are the same for all of them, as written by write_multicell_char()
var wide_cell_bits = func() (ans [2]Cell) {
	for i := range ans {
		c := &ans[i]
		c.W2.Set_is_multicell(1)
		c.W2.Set_natural_width(1)
		c.W2.Set_width(2)
		c.W2.Set_x(uint8(i))
		c.W1.Set_scale(1)
	}
	return
}()

// The words of two cells to write for a char, except for the char itself
type cell_pair struct {
	first_w1       CellWord1
	first_w2       CellWord2
	second_ch_mask Ch
	second_w1      CellWord1
	second_w2      CellWord2
}

// The two cells to write for a char, by its number of cells. The second is blank for a char of one cell, so writing it to
// a cell that is blank changes nothing.
type cell_pairs [4]cell_pair

// The template must not be multicell
func cell_pairs_from(template *Cell) cell_pairs {
	a, b := &wide_cell_bits[0], &wide_cell_bits[1]
	return cell_pairs{
		1: {first_w1: template.W1, first_w2: template.W2},
		2: {template.W1 | a.W1, template.W2 | a.W2, 0x7fffffff, template.W1 | b.W1, template.W2 | b.W2},
	}
}

// Write a char that takes width cells, at the start of cells, as a multicell
// char of scale one, like a wide char is
func (self *Screen) write_multicell_char(cells []Cell, ch rune, template Cell, width uint) {
	for x := uint(0); x < width; x++ {
		c := &cells[x]
		*c = template
		c.SetChar(ch)
		c.W2.Set_is_multicell(1)
		c.W2.Set_natural_width(1)
		c.W2.Set_width(uint8(width))
		c.W2.Set_x(uint8(x))
		c.W1.Set_scale(1)
	}
}

func (self *Screen) spacing_mark_combines_with_prev_cell(s *draw_state, props wcswidth.CharProps) bool {
	// A spacing mark that cannot be added to the previous cell, because it has
	// no text, is in a cell of its own, as it is when there is no previous cell
	if props.Spacing_width() == 0 {
		return true
	}
	return s.have_prev && self.cell_takes_combining_chars(&self.linebuf.cells_for_line_readonly(s.prev_y)[s.prev_x])
}

// Add the codepoints to the char that has a cell at x in the line y, which
// stores the text in all the cells of the char. Returns the number of codepoints added, which is less
// than the number given when the cell has no room for all of them and zero when they cannot be added.
func (self *Screen) add_combining_chars(x, y uint, chars ...rune) (start, limit uint, added int) {
	// the cells of a char that has text are not blank, so modifying their text leaves the cells after the used ones blank
	cells := self.linebuf.cells_for_line_untracked(y)
	start, limit = multicell_char_columns(cells, x)
	cell := &cells[start]
	if !self.cell_takes_combining_chars(cell) {
		return start, limit, 0
	}
	text := self.text_of_cell(cell)
	if len(text) >= max_num_codepoints_per_cell {
		return start, limit, 0
	}
	// must be computed before the char is changed
	is_multicell := cell.W2.Is_multicell() != 0
	rows_start, rows_limit := int(y), int(y)+1
	if is_multicell {
		rows_start, rows_limit = self.multicell_char_rows(start, y)
		// The text of a multicell char is in all its cells, so it can only be changed if they are all present,
		// rather than some of them being in the overflow buffers of a smooth scroll region, which would leave
		// cells that no longer continue the char. A char cut off at the bottom of the screen is fine, its rows
		// below the screen are gone. Its top row is on screen as the y of the cell is zero.
		if !multicell_char_columns_are_complete(cells, start, limit) || (rows_limit-rows_start < int(cell.W1.Scale()) &&
			self.ssr_char_continues_into_overflow_below(cell, start, rows_start, rows_limit)) {
			return start, limit, 0
		}
	}
	added = min(len(chars), max_num_codepoints_per_cell-len(text))
	text = append_runes(text, chars[:added])
	self.text_scratch = text
	ch := Ch(0)
	// A glyph bound to the cell when it was printed stays bound
	ch.Set_ch_or_idx(self.text_cache.GetOrInsertCharsWithGlyph(text, self.cell_registered_glyph(cell)))
	ch.Set_is_idx(1)
	if !is_multicell {
		// the usual case of one cell, for which the line is already known
		for i := start; i < limit; i++ {
			cells[i].Ch = ch
		}
		self.linebuf.MarkLineDirty(y)
		return start, limit, added
	}
	self.set_multicell_char_text(start, limit, rows_start, rows_limit, ch)
	return start, limit, added
}

// Set the text of the cells of the multicell char, in all the rows it occupies
func (self *Screen) set_multicell_char_text(start, limit uint, rows_start, rows_limit int, ch Ch) {
	// the cell has y == 0 so rows_start == y, the lower rows can be cut off at the bottom of the screen
	for r := rows_start; r < rows_limit; r++ {
		row := self.range_line(r).Cells
		for i := start; i < limit; i++ {
			row[i].Ch = ch
		}
		self.mark_range_line_dirty(r)
	}
}

func (self *Screen) draw_combining_char(s *draw_state, ch rune, props wcswidth.CharProps) {
	start, _, added := self.add_combining_chars(s.prev_x, s.prev_y, ch)
	if added == 0 {
		// a char that was dropped must not affect the segmentation of the text after it
		self.init_draw_state(s)
		return
	}
	cells := self.linebuf.cells_for_line_readonly(s.prev_y)
	cell := &cells[start]
	switch {
	case ch == vs16:
		text := self.cell_text(s.prev_y, start)
		if len(text) >= 2 && text[len(text)-1] == vs16 && cell.W2.Is_multicell() == 0 && wcswidth.IsEmojiPresentationBase(text[len(text)-2]) {
			self.widen_cell(s, start, 2)
		}
	case ch == vs15:
		text := self.cell_text(s.prev_y, start)
		if len(text) >= 2 && text[len(text)-1] == vs15 && cell.W2.Is_multicell() != 0 && cell.W2.Natural_width() != 0 && cell.W2.Width() == 2 &&
			wcswidth.IsEmojiPresentationBase(text[len(text)-2]) {
			self.halve_multicell_width(start, s.prev_y)
			s.have_prev = false
			self.init_draw_state(s)
		}
	case props.Spacing_width() != 0 && cell_can_be_widened_by_spacing_mark(cell):
		old_width := 1
		if cell.W2.Is_multicell() != 0 {
			old_width = int(cell.W2.Width())
		}
		if new_width := wcswidth.CellWidthWithSpacingMark(old_width, props); new_width > old_width {
			self.widen_cell(s, start, uint(new_width))
		}
	}
}

// Draw the combining char ch, which segmentation added to the previous cell, along with the combining chars that
// directly follow it in rest, with a single lookup in the text cache, rather than one for each char, and widening the cell
// once for all the spacing marks among them. Returns the number of chars from rest that were drawn.
func (self *Screen) draw_combining_char_run(s *draw_state, ch rune, props wcswidth.CharProps, rest []rune) int {
	run := &self.combining_run
	n := 0
	spacing_width := int(props.Spacing_width())
	seg := s.seg
	cells := self.linebuf.cells_for_line_readonly(s.prev_y)
	// When the previous cell cannot take combining chars they are dropped, except for spacing marks, which are put
	// into cells of their own, so draw them one at a time
	if batched_non_ascii_draw && ch != vs15 && ch != vs16 && self.cell_takes_combining_chars(&cells[s.prev_x]) {
		run[n] = ch
		n++
		// The segmentation step of most combining chars that follow each other is the same, and a branch that is predicted is
		// faster than waiting for the result of the previous step
		cached_key := ^uint32(0)
		var cached_seg wcswidth.GraphemeSegmentationResult
		for _, r := range rest {
			if n == len(run) {
				break
			}
			c := self.map_char(r)
			p, property := wcswidth.CharPropsAndSegmentationPropertyFor(c)
			if p.Is_invalid() != 0 || c == vs15 || c == vs16 {
				break
			}
			if key := uint32(seg)<<8 | uint32(property); key != cached_key {
				cached_seg, cached_key = seg.StepForProperty(property), key
			}
			next := cached_seg
			// zero width chars after a grapheme boundary are also added to the previous cell
			if next.Add_to_current_cell() == 0 && p.Width() != 0 {
				break
			}
			seg = next
			run[n] = c
			n++
			spacing_width += int(p.Spacing_width())
		}
	}
	if n < 2 {
		self.draw_combining_char(s, ch, props)
		return 0
	}
	start, _ := multicell_char_columns(cells, s.prev_x)
	old_width, new_width := 0, 0
	if spacing_width != 0 && cell_can_be_widened_by_spacing_mark(&cells[start]) {
		old_width = 1
		if cells[start].W2.Is_multicell() != 0 {
			old_width = int(cells[start].W2.Width())
		}
		new_width = wcswidth.CellWidthWithSpacingWidth(old_width, spacing_width)
		// A char that does not have room to be widened to its final width, as it would go past the end of the line or into
		// a multiline char, is moved or discarded when a spacing mark makes it too wide, after the marks before that one have
		// widened it where it is. Drawing only this char now and the rest one at a time after it gives that result.
		if new_width > old_width && (start+uint(new_width) > self.columns || has_multiline_cells_in_span(cells, start+uint(old_width), uint(new_width-old_width))) {
			n = 1
		}
	}
	if n < 2 {
		self.draw_combining_char(s, ch, props)
		return 0
	}
	_, _, added := self.add_combining_chars(s.prev_x, s.prev_y, run[:n]...)
	drawn := n
	if added == n {
		s.seg = seg
	} else {
		self.init_draw_state(s)
	}
	if added < n || n == len(run) {
		// the chars that are dropped do not affect the segmentation of the text after them, which can start a new cell
		for drawn = max(1, added); drawn <= len(rest); drawn++ {
			if p := wcswidth.CharPropsFor(self.map_char(rest[drawn-1])); p.Is_invalid() != 0 || (p.Width() != 0 && s.seg.Step(p).Add_to_current_cell() == 0) {
				break
			}
		}
	}
	if new_width > old_width {
		// Only the spacing marks that the cell had room for widen it
		if added < n {
			spacing_width = 0
			for _, c := range run[:added] {
				spacing_width += int(wcswidth.CharPropsFor(c).Spacing_width())
			}
			new_width = wcswidth.CellWidthWithSpacingWidth(old_width, spacing_width)
		}
		if new_width > old_width {
			self.widen_cell(s, start, uint(new_width))
		}
	}
	return drawn - 1
}

// Add the chars at the start of text that combine with the previous cell to it, as draw_combining_char_run() does, for the
// usual case of a cell that is not multicell and has room for them. The caller must ensure there is no charset and
// that no bidi records are needed. Returns the number of chars drawn, zero if the general code is needed.
func (self *Screen) draw_combining_run_on_single_cell(s *draw_state, text []rune) int {
	if !s.have_prev {
		return 0
	}
	cell := &self.linebuf.cells_for_line_untracked(s.prev_y)[s.prev_x]
	if cell.W2.Is_multicell() != 0 || !cell.HasText() || self.text_cache.has_bound_entries() {
		return 0
	}
	key := self.text_of_cell(cell)
	seg := s.seg
	// See draw_combining_char_run()
	cached_key := ^uint32(0)
	var cached_seg wcswidth.GraphemeSegmentationResult
	n, spacing_width := 0, 0
	for ; n < len(text); n++ {
		ch := text[n]
		props, property := wcswidth.CharPropsAndSegmentationPropertyFor(ch)
		if props.Is_invalid() != 0 || ch == vs15 || ch == vs16 {
			break
		}
		if k := uint32(seg)<<8 | uint32(property); k != cached_key {
			cached_seg, cached_key = seg.StepForProperty(property), k
		}
		if cached_seg.Add_to_current_cell() == 0 && props.Width() != 0 {
			break
		}
		spacing_width += int(props.Spacing_width())
		seg = cached_seg
		key = append(key, ch)
		if len(key) > max_num_codepoints_per_cell {
			return 0
		}
	}
	if n > 0 {
		new_width := uint(1)
		if spacing_width != 0 {
			new_width = uint(max(1, wcswidth.CellWidthWithSpacingWidth(1, spacing_width)))
			if s.prev_x+new_width > self.columns || (new_width > 1 && has_multiline_cells_in_span(self.linebuf.cells_for_line_readonly(s.prev_y), s.prev_x+1, new_width-1)) {
				return 0
			}
		}
		self.text_scratch = key
		s.seg = seg
		// the cell has text so it is not blank and there is no need to tell the line buffer that it is used
		cell.Ch.Set_ch_or_idx(self.text_cache.GetOrInsertChars(key))
		cell.Ch.Set_is_idx(1)
		self.linebuf.MarkLineDirty(s.prev_y)
		if new_width > 1 {
			self.widen_cell(s, s.prev_x, new_width)
		}
	}
	return n
}

func cell_can_be_widened_by_spacing_mark(c *Cell) bool {
	// A single cell or a multicell char with a single row whose width was not
	// set explicitly by the text sizing protocol
	return c.W2.Is_multicell() == 0 || (c.W2.Natural_width() != 0 && c.W1.Scale() == 1 && c.W1.Subscale_n() == 0)
}

// Widen the char at xpos in the line s.prev_y to new_width cells. If it does
// not fit in its line at its new width it is moved to the next line, or, if it
// is wider than the screen, discarded, as a wide char that is too wide is.
func (self *Screen) widen_cell(s *draw_state, xpos, new_width uint) {
	y := s.prev_y
	cells := self.linebuf.cells_for_line(y)
	cell := cells[xpos]
	old_width := uint(1)
	if cell.W2.Is_multicell() != 0 {
		old_width = uint(cell.W2.Width())
	}
	if new_width <= old_width {
		return
	}
	cell.W2.Set_is_multicell(1)
	cell.W2.Set_width(uint8(new_width))
	cell.W2.Set_natural_width(1)
	cell.W2.Set_x(0)
	cell.W2.Set_y(0)
	if cell.W1.Scale() == 0 {
		cell.W1.Set_scale(1)
	}
	if xpos+new_width > self.columns {
		self.move_widened_char(s, xpos, y, old_width, cell, new_width)
		return
	}
	for x := xpos + old_width; x < xpos+new_width; x++ {
		if cells[x].W2.Is_multicell() != 0 {
			if cells[x].W2.Y() != 0 {
				self.move_widened_char(s, xpos, y, old_width, cell, new_width)
				return
			}
			self.nuke_multicell_char_at(x, y, false)
		}
	}
	for x := uint(0); x < new_width; x++ {
		cells[xpos+x] = cell
		cells[xpos+x].W2.Set_x(uint8(x))
	}
	self.linebuf.MarkLineDirty(y)
	self.Cursor.X = max(self.Cursor.X, xpos+new_width)
}

// Move the char, of old_width cells at xpos in the line y, to the first place
// at or after it with enough room for it at its new width, which is the width
// of c, the cell to write.
func (self *Screen) move_widened_char(s *draw_state, xpos, y, old_width uint, c Cell, new_width uint) {
	cells := self.linebuf.Line(y).Cells
	// Remove the char from its current cells before moving it, so that it is
	// not removed as a multicell char in the way and the cells it is moved to
	// can include its current cells
	clear(cells[xpos:min(xpos+old_width, self.columns)])
	self.linebuf.MarkLineDirty(y)
	if new_width > self.columns {
		// The char is too wide for the screen and is discarded, leaving the
		// cursor where it was.
		self.init_draw_state(s)
		return
	}
	self.Cursor.X, self.Cursor.Y = xpos, y
	if self.move_cursor_past_multicell(new_width) {
		dest := self.cursor_line_cells()
		if self.bidi_records {
			self.bidi_line_gets_text(self.Cursor.Y)
		}
		for x := uint(0); x < new_width; x++ {
			dest[self.Cursor.X] = c
			dest[self.Cursor.X].W2.Set_x(uint8(x))
			self.Cursor.X++
		}
	}
	s.prev_y, s.prev_x, s.have_prev = self.Cursor.Y, self.Cursor.X-new_width, true
}

// Halve the width of the wide char whose first cell is at x in the line y
func (self *Screen) halve_multicell_width(x, y uint) {
	start, limit := multicell_char_columns(self.linebuf.Line(y).Cells, x)
	rows_start, rows_limit := self.multicell_char_rows(start, y)
	ref := self.linebuf.Line(y).Cells[start]
	new_width := ref.W2.Width() / 2
	half_limit := min(limit, start+ref.multicell_x_limit()/2)
	for r := rows_start; r < rows_limit; r++ {
		cells := self.range_line(r).Cells
		for i := start; i < half_limit; i++ {
			cells[i].W2.Set_width(new_width)
		}
		for i := half_limit; i < limit; i++ {
			// preserve the soft wrap marker, which lives in the last cell of the line
			var blank Cell
			blank.W2.Set_style_idx(cells[i].W2.Style_idx())
			blank.W1.Set_next_char_was_wrapped(cells[i].W1.Next_char_was_wrapped())
			cells[i] = blank
		}
		self.mark_range_line_dirty(r)
	}
	self.IsDirty = true
	old_limit := start + uint(ref.W1.Scale())*uint(ref.W2.Width())
	new_limit := old_limit - (uint(ref.W1.Scale())*uint(ref.W2.Width()))/2
	if self.Cursor.Y == y && self.Cursor.X > new_limit {
		if self.Cursor.X >= old_limit {
			self.Cursor.X -= old_limit - new_limit
		} else {
			self.Cursor.X = new_limit
		}
	}
}
