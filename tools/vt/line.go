// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"errors"
	"fmt"
	"slices"
)

var _ = fmt.Print

type PromptKind uint8

const (
	UNKNOWN_PROMPT_KIND PromptKind = iota
	PROMPT_START
	SECONDARY_PROMPT
	OUTPUT_START
)

var ErrStaleStyles = errors.New("The formatting of this copy of a line is no longer valid, as the style table changed after it was copied")

// A line of cells. Lines returned by LineBuf.Line() and HistoryBuf.Line() are
// views into the buffer: Cells is a slice of the cells in it, but changes to
// Attrs are not seen by the buffer.
//
// When cells are copied between lines of different screens, only their style
// indices are remapped to the style table of the destination. Their text cache
// indices (cells with more than one codepoint) and hyperlink ids are copied
// unchanged, so they are only meaningful in the destination if the cells have
// a single codepoint and no hyperlink. The same is true of the C implementation.
type Line struct {
	Cells []Cell
	Attrs LineAttrs
	// The text cache of the screen the line belongs to, which also holds its style table
	text_cache *TextCache
	// For lines that are copies, the generation of the style table when the
	// copy was made, zero for lines that are views into a buffer. The style
	// indices in a copy are invalid after the style table is garbage collected.
	// Similarly, the text cache indices in a copy are invalid after the text
	// cache is garbage collected, but this is not detected, as in the C
	// implementation, so copies must not be kept across a text cache GC.
	style_generation uint32
}

func (self Line) styles_are_valid() bool {
	return self.style_generation == 0 || self.style_generation == self.text_cache.Styles.generation
}

// The style of the cell at x
func (self Line) Style(x uint) *CellStyle {
	return self.text_cache.Styles.Get(self.Cells[x].W2.Style_idx())
}

// A copy of the line that does not share cells with the buffer it came from
func (self Line) Copy() Line {
	self.Cells = slices.Clone(self.Cells)
	if self.style_generation == 0 { // a view of a buffer, its styles are valid now
		self.style_generation = self.text_cache.Styles.generation
	}
	return self
}

// The number of cells up to and including the last one with text
func (self Line) Length() uint {
	for i := len(self.Cells); i > 0; i-- {
		if self.Cells[i-1].Ch != 0 {
			return uint(i)
		}
	}
	return 0
}

func (self Line) LastCharHasWrappedFlag() bool {
	return self.Cells[len(self.Cells)-1].W1.Next_char_was_wrapped() != 0
}

func (self Line) SetWrappedFlag(is_wrapped bool) {
	self.Cells[len(self.Cells)-1].W1.Set_next_char_was_wrapped(b2u8(is_wrapped))
}

func b2u8(x bool) uint8 {
	if x {
		return 1
	}
	return 0
}

// Append the text of the cell c to dest, one codepoint if it has no combining
// chars. Nothing is appended for an invalid index into the text cache.
func (self Line) append_cell_text(dest []rune, c *Cell) []rune {
	if c.Ch.Is_idx() != 0 {
		return self.text_cache.AppendCharsAtIndex(c.Ch.Ch_or_idx(), dest)
	}
	return append(dest, rune(c.Ch.Ch_or_idx()))
}

// The text of the cell at x. For the first cell of a multicell char this is
// the text of the char, for its other cells it is empty.
func (self Line) TextAt(x uint) []rune {
	return self.AppendTextAt(nil, x)
}

// Append the text of the cell at x, as TextAt() returns it, to dest
func (self Line) AppendTextAt(dest []rune, x uint) []rune {
	c := &self.Cells[x]
	if c.Ch.Is_idx() == 0 || c.W2.Is_multicell() == 0 {
		return self.append_cell_text(dest, c)
	}
	if c.W2.X() != 0 || c.W2.Y() != 0 {
		return dest
	}
	start := len(dest)
	if dest = self.text_cache.AppendCharsAtIndex(c.Ch.Ch_or_idx(), dest); len(dest) == start {
		return dest
	}
	// the text of a multicell char is after its first codepoint
	return append(dest[:start], dest[start+1:]...)
}

// The first codepoint of the cell at x, zero for cells that are not the first of a multicell char
func (self Line) CharAt(x uint) rune {
	c := &self.Cells[x]
	if c.Ch.Is_idx() != 0 {
		if c.W2.Is_multicell() != 0 && (c.W2.X() != 0 || c.W2.Y() != 0) {
			return 0
		}
		return self.text_cache.FirstCharAtIndex(c.Ch.Ch_or_idx())
	}
	return rune(c.Ch.Ch_or_idx())
}

// The width of the char at x
func (self Line) Width(x uint) uint {
	c := &self.Cells[x]
	if !c.HasText() {
		return 0
	}
	if c.W2.Is_multicell() != 0 {
		if c.W2.X() != 0 || c.W2.Y() != 0 {
			return 0
		}
		return uint(c.W2.Width())
	}
	return 1
}

// Append the text of the line to dest, without trailing blank cells. Blank
// cells are spaces, unless skip_zero_cells is true. The text of a multicell
// char is that of its first cell, its other cells are skipped.
func (self Line) AppendText(dest []rune, skip_zero_cells bool) []rune {
	xlimit := self.Length()
	for i := uint(0); i < xlimit; i++ {
		c := &self.Cells[i]
		start := len(dest)
		dest = self.append_cell_text(dest, c)
		if len(dest) == start {
			dest = append(dest, 0)
		}
		if c.W2.Is_multicell() != 0 {
			if c.W2.X() != 0 {
				if s, _ := multicell_char_columns(self.Cells, i); s != i {
					dest = dest[:start]
					continue
				}
			}
			// the rows of a multiline char below the first are not known here
			if c.W2.Y() != 0 {
				dest = dest[:start]
				continue
			}
		}
		if dest[start] == 0 {
			if skip_zero_cells {
				dest = dest[:start]
				continue
			}
			dest[start] = ' '
		}
		if dest[start] == '\t' {
			// the cells after a tab that are spaces are part of it, its second codepoint is their number
			var num_cells_to_skip uint
			if len(dest) > start+1 {
				num_cells_to_skip = uint(dest[start+1])
			}
			dest = dest[:start+1]
			for ; num_cells_to_skip > 0 && i+1 < xlimit && self.Cells[i+1].is_tab_filler(); num_cells_to_skip-- {
				i++
			}
		}
	}
	return dest
}

// The number of cells at the start of the line that are covered by a tab in the lines it continues, which a resize
// wrapped. The tab is in the row dy rows below and the column tab_x.
func (self Line) cells_of_tab_from_lines_above(neighbour_row func(dy int) ([]Cell, bool)) (ans uint, dy int, tab_x uint) {
	xnum, num_spaces := uint(len(self.Cells)), uint(0)
	// Wider tabs are not looked for, as doing that for every row of a long line of spaces takes quadratic time
	for dy = -1; num_spaces < 512 && self.Cells[0].is_tab_filler(); dy-- {
		above, known := neighbour_row(dy)
		if !known || above == nil || above[xnum-1].W1.Next_char_was_wrapped() == 0 {
			break
		}
		x := xnum
		for x > 0 && above[x-1].is_tab_filler() {
			x--
		}
		num_spaces += xnum - x
		if x == 0 {
			continue
		}
		if c := &above[x-1]; c.Ch.Is_idx() != 0 && c.W2.Is_multicell() == 0 {
			if chars := self.append_cell_text(nil, c); len(chars) > 1 && chars[0] == '\t' && uint(chars[1]) > num_spaces {
				limit := min(xnum, uint(chars[1])-num_spaces)
				for ans = 1; ans < limit && self.Cells[ans].is_tab_filler(); ans++ {
				}
				return ans, dy, x - 1
			}
		}
		break
	}
	return
}

func (self Line) String() string {
	return string(self.AppendText(make([]rune, 0, len(self.Cells)), false))
}

// Add ch as a combining char to the cell at x, which must not be part of a multicell char.
func (self Line) AddCombiningChar(x uint, ch rune) error {
	if x >= uint(len(self.Cells)) {
		return errors.New("Column index out of bounds")
	}
	c := &self.Cells[x]
	if c.W2.Is_multicell() != 0 {
		return errors.New("cannot set combining char in a multicell")
	}
	var buf [8]rune
	var glyph *vg_glyph
	if c.Ch.Is_idx() != 0 {
		// a glyph bound to the cell when it was printed stays bound
		glyph = self.text_cache.GlyphAtIndex(c.Ch.Ch_or_idx())
	}
	c.Ch = Ch(self.text_cache.GetOrInsertCharsWithGlyph(append(self.append_cell_text(buf[:0], c), ch), glyph))
	c.Ch.Set_is_idx(1)
	return nil
}

// Set the text and style of cells, from the cursor position, to the specified
// part of text. The part must be in bounds, text that does not fit in the line is ignored.
func (self Line) SetText(text []rune, offset, sz uint, cursor *Cursor) error {
	if !self.styles_are_valid() {
		return ErrStaleStyles
	}
	if offset+sz > uint(len(text)) {
		return errors.New("Out of bounds offset/sz")
	}
	var template Cell
	template.W2.Set_style_idx(self.text_cache.Styles.InternCached(&cursor.Style, &cursor.style_idx))
	for i, ch := range text[offset : offset+sz] {
		x := cursor.X + uint(i)
		if x >= uint(len(self.Cells)) {
			break
		}
		c := &self.Cells[x]
		*c = template
		c.Ch.Set_ch_or_idx(uint32(ch))
	}
	return nil
}

// Make a cursor with the formatting of the cell at x and the specified y
func (self Line) CursorFrom(x, y uint) (Cursor, error) {
	if !self.styles_are_valid() {
		return Cursor{}, ErrStaleStyles
	}
	if x >= uint(len(self.Cells)) {
		return Cursor{}, errors.New("Out of bounds x")
	}
	return Cursor{X: x, Y: y, Style: *self.Style(x)}, nil
}

// Clear the text of num cells from at, to ch, keeping their style. Cells out of bounds are ignored.
func (self Line) ClearText(at, num uint, ch rune) {
	at = min(at, uint(len(self.Cells)))
	num = min(num, uint(len(self.Cells))-at)
	for i := at; i < at+num; i++ {
		c := &self.Cells[i]
		style_idx := c.W2.Style_idx()
		*c = Cell{}
		c.SetChar(ch)
		c.W2.Set_style_idx(style_idx)
	}
}

// Apply the style of the cursor to num cells from at, optionally also clearing
// their text and everything else about them. Cells out of bounds are ignored.
func (self Line) ApplyCursor(cursor *Cursor, at, num uint, clear_char bool) error {
	if !self.styles_are_valid() {
		return ErrStaleStyles
	}
	self.apply_cursor(cursor, at, num, clear_char)
	return nil
}

// ApplyCursor() for a line whose styles are known to be valid, such as a view of a buffer
func (self Line) apply_cursor(cursor *Cursor, at, num uint, clear_char bool) {
	at = min(at, uint(len(self.Cells)))
	num = min(num, uint(len(self.Cells))-at)
	style_idx := cursor.style_idx_in(self.text_cache.Styles)
	cells := self.Cells[at : at+num]
	if clear_char {
		var blank Cell
		blank.W2.Set_style_idx(style_idx)
		for i := range cells {
			cells[i] = blank
		}
	} else {
		for i := range cells {
			cells[i].W2.Set_style_idx(style_idx)
		}
	}
}

// Set the char at x, with the style of the cursor if there is one, otherwise
// keeping the style of the cell. The cell is otherwise cleared. Unlike in C,
// the style of hyperlinks, from the underline_hyperlinks option, is not applied,
// the caller has to do that.
func (self Line) SetChar(x uint, ch rune, cursor *Cursor, hyperlink_id uint16) error {
	if !self.styles_are_valid() {
		return ErrStaleStyles
	}
	if x >= uint(len(self.Cells)) {
		return errors.New("Out of bounds")
	}
	c := &self.Cells[x]
	style := *self.Style(x)
	if cursor != nil {
		style = cursor.Style
	}
	*c = Cell{}
	c.SetChar(ch)
	c.W1.Set_hyperlink_id(hyperlink_id)
	c.W2.Set_style_idx(self.text_cache.Styles.Intern(&style))
	return nil
}

// Copy the cell at src to the cell at x of dest, which can be on a different
// screen, see Line for the limitations
func (self Line) CopyChar(src uint, dest Line, x uint) error {
	if !self.styles_are_valid() || !dest.styles_are_valid() {
		return ErrStaleStyles
	}
	if src >= uint(len(self.Cells)) || x >= uint(len(dest.Cells)) {
		return errors.New("Out of bounds")
	}
	dest.Cells[x] = self.Cells[src]
	if self.text_cache != dest.text_cache {
		dest.remap_style_idx_range(self.text_cache.Styles, x, 1)
	}
	return nil
}

// Change the style indices of cells copied from a buffer with a different style table
func (self Line) remap_style_idx_range(src *CellStyleTable, at, num uint) {
	var cache uint32
	dest := self.text_cache.Styles
	for i := at; i < at+num; i++ {
		c := &self.Cells[i]
		c.W2.Set_style_idx(dest.InternCached(src.Get(c.W2.Style_idx()), &cache))
	}
}

// Whether the cells of the lines are the same, comparing their styles by value
// if the lines are from different screens. Text cache indices and hyperlink ids
// are compared as raw numbers, see Line.
func (self Line) Equal(other Line) bool {
	if len(self.Cells) != len(other.Cells) || !self.styles_are_valid() || !other.styles_are_valid() {
		return false
	}
	if self.text_cache == other.text_cache {
		return slices.Equal(self.Cells, other.Cells)
	}
	for x, ca := range self.Cells {
		cb := other.Cells[x]
		if *self.Style(uint(x)) != *other.Style(uint(x)) {
			return false
		}
		ca.W2.Set_style_idx(0)
		cb.W2.Set_style_idx(0)
		if ca != cb {
			return false
		}
	}
	return true
}
