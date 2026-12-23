// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"errors"
	"fmt"
	"math"
	"unsafe"
)

var _ = fmt.Print

const extra_capacity uint = 4

// A buffer of lines, the lines of the screen. A port of kitty/line-buf.c
type LineBuf struct {
	cells []Cell
	// The attributes of each line, indexed by line number, not by index into cells
	attrs             []LineAttrs
	line_map, scratch []uint
	xnum, ynum        uint
	text_cache        *TextCache
	// For each row of cells, indexed like cells, not by line number: all the cells of the row from this index on are
	// blank (zero). Scrolling and clearing only need to deal with the cells before it. Getting the cells of a line
	// that can be modified with cells_for_line() sets it to the width of the line, code that knows which cells it
	// writes uses cells_for_line_untracked() and note_written() instead. Clearing a line lowers it again.
	used []uint32
}

// Create a LineBuf with the specified size. The text cache, which also holds
// the style table, is shared between the buffers of a screen, a new one is
// created if tc is nil.
func NewLineBuf(xnum, ynum uint, tc *TextCache) *LineBuf {
	if tc == nil {
		tc = NewTextCache()
	}
	lm := make([]uint, ynum, ynum+extra_capacity)
	var i uint
	for i = range ynum {
		lm[i] = i
	}
	return &LineBuf{
		cells:   make([]Cell, xnum*ynum, xnum*(ynum+extra_capacity)),
		attrs:   make([]LineAttrs, len(lm), cap(lm)),
		scratch: make([]uint, len(lm), cap(lm)),
		used:    make([]uint32, len(lm), cap(lm)),
		xnum:    xnum, ynum: ynum, line_map: lm, text_cache: tc,
	}
}

func (self *LineBuf) Xnum() uint { return self.xnum }
func (self *LineBuf) Ynum() uint { return self.ynum }

func (self *LineBuf) TextCache() *TextCache { return self.text_cache }

// The cells of the line y, which the caller can modify.
func (self *LineBuf) cells_for_line(y uint) []Cell {
	idx := self.line_map[y]
	self.used[idx] = uint32(self.xnum)
	return self.cells[idx*self.xnum : (idx+1)*self.xnum]
}

// The cells of the line y, without marking them all as used, unlike cells_for_line(). The caller can modify cells that
// are not blank, leaving them not blank, any others that it makes not blank it must report with note_written().
func (self *LineBuf) cells_for_line_untracked(y uint) []Cell {
	// This is called for nearly every run of text and escape code, so there is only the bounds check of y. All the values
	// in line_map are less than ynum and there are xnum * ynum cells.
	idx := self.line_map[y]
	return (*max_line_cells)(unsafe.Add(unsafe.Pointer(unsafe.SliceData(self.cells)), idx*self.xnum*uint(unsafe.Sizeof(Cell{}))))[:self.xnum:self.xnum]
}

// Only for converting pointers to slices without the checks of unsafe.Slice()
type max_line_cells [math.MaxInt32 / unsafe.Sizeof(Cell{})]Cell

// The cells of the line y, which the caller must not modify.
func (self *LineBuf) cells_for_line_readonly(y uint) []Cell { return self.cells_for_line_untracked(y) }

// The number of cells at the start of the line y that can be non-blank, the others are blank.
func (self *LineBuf) used_cells(y uint) uint {
	return uint(self.used[self.line_map[y]])
}

// Record that cells before end, which is at most the width of the line, in the line y were modified, after getting them
// with cells_for_line_untracked(). For code that knows exactly which cells it modifies, so that cells_for_line() does
// not have to assume all of them.
func (self *LineBuf) note_written(y, end uint) {
	if u := &self.used[self.line_map[y]]; end > uint(*u) {
		*u = uint32(end)
	}
}

// The line y, which is a view into the buffer, see Line
func (self *LineBuf) Line(y uint) Line {
	return Line{Attrs: self.attrs[y], Cells: self.cells_for_line(y), text_cache: self.text_cache}
}

func (self *LineBuf) AddLines(n uint) {
	ynum := self.ynum + n
	if uint(cap(self.line_map)) >= ynum {
		self.line_map = self.line_map[0:ynum:cap(self.line_map)]
		self.scratch = self.scratch[0:ynum:cap(self.scratch)]
		self.attrs = self.attrs[0:ynum:cap(self.attrs)]
		self.used = self.used[0:ynum:cap(self.used)]
		clear(self.used[self.ynum:])
		self.cells = self.cells[0 : ynum*self.xnum : cap(self.cells)]
		// the memory beyond the old length can hold what was there before the lines were removed
		clear(self.attrs[self.ynum:])
		clear(self.cells[self.ynum*self.xnum:])
		for i := self.ynum; i < ynum; i++ {
			self.line_map[i] = i
		}
	} else {
		newattrs := make([]LineAttrs, ynum, ynum+extra_capacity)
		copy(newattrs, self.attrs)
		newlinemap := make([]uint, ynum, ynum+extra_capacity)
		newused := make([]uint32, ynum, ynum+extra_capacity)
		copy(newused, self.used)
		copy(newlinemap, self.line_map)
		for n = self.ynum; n < ynum; n++ {
			newlinemap[n] = n
		}
		newcells := make([]Cell, self.xnum*ynum, self.xnum*(ynum+extra_capacity))
		copy(newcells, self.cells)
		self.attrs = newattrs
		self.line_map = newlinemap
		self.used = newused
		self.cells = newcells
		self.scratch = make([]uint, len(self.line_map), cap(self.line_map))
	}
	self.ynum = ynum
}

// Clear all the lines
func (self *LineBuf) Clear() {
	clear(self.cells)
	clear(self.used)
	clear(self.attrs)
	for i := range self.line_map {
		self.line_map[i] = uint(i)
	}
}

func (self *LineBuf) MarkLineDirty(y uint) { self.attrs[y].Set_has_dirty_text(1) }
func (self *LineBuf) MarkLineClean(y uint) { self.attrs[y].Set_has_dirty_text(0) }

func (self *LineBuf) SetLineHasImagePlaceholders(y uint, val bool) {
	self.attrs[y].Set_has_image_placeholders(b2u8(val))
}

func (self *LineBuf) clear_attrs_and_dirty(y uint) {
	self.attrs[y] = 0
	self.attrs[y].Set_has_dirty_text(1)
}

// The numbers of the lines that have dirty text
func (self *LineBuf) DirtyLines() []uint {
	var ans []uint
	for i, a := range self.attrs {
		if a.Has_dirty_text() != 0 {
			ans = append(ans, uint(i))
		}
	}
	return ans
}

// Clear the lines in [start, end), setting their style to that of the cursor
func (self *LineBuf) ClearLines(cursor *Cursor, start, end uint) {
	var blank Cell
	blank.W2.Set_style_idx(cursor.style_idx_in(self.text_cache.Styles))
	if blank == (Cell{}) {
		// the usual case of the default style, for which only the cells that are not blank already need clearing,
		// and the lines stay cheap to scroll
		for i := start; i < end; i++ {
			self.clear_cells_of_line(i)
			self.clear_attrs_and_dirty(i)
		}
		return
	}
	first := self.cells_for_line(start)
	for i := range first {
		first[i] = blank
	}
	self.clear_attrs_and_dirty(start)
	for i := start + 1; i < end; i++ {
		copy(self.cells_for_line(i), first)
		self.clear_attrs_and_dirty(i)
	}
}

// Clear num cells of the line y from at, setting their style to that of the cursor. Cells out of bounds are ignored. Unlike
// Line.apply_cursor() cells that are already blank are not touched.
func (self *LineBuf) clear_cells(cursor *Cursor, y, at, num uint) {
	var blank Cell
	blank.W2.Set_style_idx(cursor.style_idx_in(self.text_cache.Styles))
	at = min(at, self.xnum)
	limit := at + min(num, self.xnum-at)
	if blank == (Cell{}) {
		used := self.used_cells(y)
		if at < used {
			clear(self.cells_for_line_untracked(y)[at:min(limit, used)])
			if limit >= used {
				self.used[self.line_map[y]] = uint32(at)
			}
		}
		return
	}
	cells := self.cells_for_line_untracked(y)[at:limit]
	for i := range cells {
		cells[i] = blank
	}
	self.note_written(y, limit)
}

// Clear the line y, and its attributes if clear_attrs is true
func (self *LineBuf) ClearLine(y uint, clear_attrs bool) {
	self.clear_cells_of_line(y)
	if clear_attrs {
		self.attrs[y] = 0
	}
}

// Whether the last cell of the line y is wrapped, which means that the next line continues it
func (self *LineBuf) LineEndsWithContinuation(y uint) bool {
	return y < self.ynum && self.cells_for_line_readonly(y)[self.xnum-1].W1.Next_char_was_wrapped() != 0
}

func (self *LineBuf) SetLastCharAsContinuation(y uint, continued bool) {
	if y < self.ynum {
		self.cells_for_line(y)[self.xnum-1].W1.Set_next_char_was_wrapped(b2u8(continued))
	}
}

// Whether the line y continues the line above it
func (self *LineBuf) IsContinued(y uint) bool {
	return y > 0 && y < self.ynum && self.LineEndsWithContinuation(y-1)
}

// Scroll all the lines in [top, bottom] up by one. After scrolling, the line
// at bottom is the one that was at top, it is not cleared.
func (self *LineBuf) Index(top, bottom uint) {
	if top+1 >= self.ynum || bottom >= self.ynum || bottom <= top {
		return
	}
	old_top, old_attrs := self.line_map[top], self.attrs[top]
	copy(self.line_map[top:bottom], self.line_map[top+1:bottom+1])
	copy(self.attrs[top:bottom], self.attrs[top+1:bottom+1])
	self.line_map[bottom], self.attrs[bottom] = old_top, old_attrs
}

// Scroll all the lines in [top, bottom] down by one. After scrolling, the line
// at top is the one that was at bottom, it is not cleared.
func (self *LineBuf) ReverseIndex(top, bottom uint) {
	if top+1 >= self.ynum || bottom >= self.ynum || bottom <= top {
		return
	}
	old_bottom, old_attrs := self.line_map[bottom], self.attrs[bottom]
	copy(self.line_map[top+1:bottom+1], self.line_map[top:bottom])
	copy(self.attrs[top+1:bottom+1], self.attrs[top:bottom])
	self.line_map[top], self.attrs[top] = old_bottom, old_attrs
}

// Insert num blank lines at y, only changing lines in [y, bottom]
func (self *LineBuf) InsertLines(num, y, bottom uint) {
	if y >= self.ynum || y > bottom || bottom >= self.ynum {
		return
	}
	ylimit := bottom + 1
	if num = min(ylimit-y, num); num < 1 {
		return
	}
	scratch := self.scratch[:num]
	copy(scratch, self.line_map[ylimit-num:ylimit])
	copy(self.line_map[y+num:ylimit], self.line_map[y:ylimit-num])
	copy(self.attrs[y+num:ylimit], self.attrs[y:ylimit-num])
	copy(self.line_map[y:y+num], scratch)
	for i := y; i < y+num; i++ {
		self.clear_line_and_attrs(i)
	}
}

// Delete num lines at y, only changing lines in [y, bottom], blank lines are added at the bottom
func (self *LineBuf) DeleteLines(num, y, bottom uint) {
	if y >= self.ynum || y > bottom || bottom >= self.ynum {
		return
	}
	ylimit := bottom + 1
	if num = min(ylimit-y, num); num < 1 {
		return
	}
	scratch := self.scratch[:num]
	copy(scratch, self.line_map[y:y+num])
	for i := y; i < ylimit && i+num < self.ynum; i++ {
		self.line_map[i] = self.line_map[i+num]
		self.attrs[i] = self.attrs[i+num]
	}
	copy(self.line_map[ylimit-num:ylimit], scratch)
	for i := ylimit - num; i < ylimit; i++ {
		self.clear_line_and_attrs(i)
	}
}

// Blank the cells of the line y, only the ones that are not blank already
func (self *LineBuf) clear_cells_of_line(y uint) {
	idx := self.line_map[y]
	clear(self.cells[idx*self.xnum : idx*self.xnum+uint(self.used[idx])])
	self.used[idx] = 0
}

func (self *LineBuf) clear_line_and_attrs(y uint) {
	self.clear_cells_of_line(y)
	self.attrs[y] = 0
}

// A copy of the line y, that does not share cells with the buffer
func (self *LineBuf) CreateLineCopy(y uint) (Line, error) {
	if y >= self.ynum {
		return Line{}, errors.New("Out of bounds")
	}
	return self.Line(y).Copy(), nil
}

// Copy the line y to dest, which can belong to a different screen (see Line for
// the limitations), setting its attributes to those of the line
func (self *LineBuf) CopyLineTo(y uint, dest *Line) error {
	if y >= self.ynum {
		return errors.New("Out of bounds")
	}
	src := self.Line(y)
	dest.Attrs = src.Attrs
	copy(dest.Cells, src.Cells)
	if self.text_cache != dest.text_cache {
		dest.remap_style_idx_range(self.text_cache.Styles, 0, uint(min(len(src.Cells), len(dest.Cells))))
	}
	// all the cells of dest now have current style indices
	if dest.style_generation != 0 {
		dest.style_generation = dest.text_cache.Styles.generation
	}
	return nil
}

// Set the line at y to a copy of the line, which must belong to the same screen
func (self *LineBuf) SetLine(y uint, line Line) error {
	if y >= self.ynum {
		return errors.New("Out of bounds")
	}
	if !line.styles_are_valid() {
		return ErrStaleStyles
	}
	self.set_line(y, line)
	return nil
}

// SetLine() for a line whose styles are known to be valid, such as a view of a buffer of the same screen
func (self *LineBuf) set_line(y uint, line Line) {
	copy(self.cells_for_line(y), line.Cells)
	self.attrs[y] = line.Attrs
	self.attrs[y].Set_has_dirty_text(1)
}
