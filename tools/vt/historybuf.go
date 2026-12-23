// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
)

var _ = fmt.Print

// The history buffer is allocated in segments of this many lines as needed, to
// not allocate the memory for the maximum number of lines up front
const history_segment_size = 2048

// A history buffer, or the scrollback of a Screen, with this many lines keeps
// every line that is added. Its memory is allocated a segment at a time as
// lines are added, so the size does not cost anything up front. Half the
// range of uint, so that the arithmetic on buffer positions cannot overflow.
const UnlimitedScrollback uint = math.MaxUint / 2

type history_segment struct {
	cells []Cell
	attrs []LineAttrs
	// For each line, all the cells of it from this index on are blank. Getting the cells of a line that can be modified
	// sets it to the width of the line. Pushing a line only has to clear the cells that are not blank.
	used []uint32
}

// A ring buffer of the lines that have scrolled off the top of the screen. A
// port of kitty/history.c, without the pager history, rewrapping and deleting
// lines, which are added with the Screen.
type HistoryBuf struct {
	xnum, ynum           uint // ynum is the maximum number of lines
	segments             []history_segment
	start_of_data, count uint
	// The number of lines pushed minus the number popped, so that the newest
	// line has the absolute line number num_pushed - 1, which does not change
	// while it is in the buffer.
	num_pushed uint64
	text_cache *TextCache
	// Lines that no longer fit, nil if disabled
	pagerhist *pager_history
	// The hyperlinks of the lines, which are written to the pager history. Set by the Screen.
	Hyperlinks *HyperlinkPool
	// neighbour_row_of_oldest_line() as a func value, which is allocated each
	// time one is made
	neighbour_row func(dy int) ([]Cell, bool)
}

// Create a history buffer for at most ynum lines of xnum cells. The text cache,
// which also holds the style table, is shared between the buffers of a screen,
// a new one is created if tc is nil.
func NewHistoryBuf(xnum, ynum uint, tc *TextCache) (*HistoryBuf, error) {
	if xnum == 0 || ynum == 0 {
		return nil, errors.New("Cannot create an empty history buffer")
	}
	if tc == nil {
		tc = NewTextCache()
	}
	ans := &HistoryBuf{xnum: xnum, ynum: ynum, text_cache: tc}
	ans.neighbour_row = ans.neighbour_row_of_oldest_line
	return ans, nil
}

func (self *HistoryBuf) Xnum() uint        { return self.xnum }
func (self *HistoryBuf) Ynum() uint        { return self.ynum }
func (self *HistoryBuf) Count() uint       { return self.count }
func (self *HistoryBuf) NumPushed() uint64 { return self.num_pushed }

func (self *HistoryBuf) TextCache() *TextCache { return self.text_cache }

// The segment holding the line at buffer position pos and the index of the line in it. pos must be less than ynum, as
// the segments only have room for ynum lines.
func (self *HistoryBuf) segment_for(pos uint) (*history_segment, uint) {
	seg_num := pos / history_segment_size
	for seg_num >= uint(len(self.segments)) {
		// the last segment has only the lines that are left, so that a small
		// history, of which there can be many, takes up only what it needs
		n := min(history_segment_size, self.ynum-uint(len(self.segments))*history_segment_size)
		self.segments = append(self.segments, history_segment{
			cells: make([]Cell, self.xnum*n), attrs: make([]LineAttrs, n), used: make([]uint32, n),
		})
	}
	return &self.segments[seg_num], pos % history_segment_size
}

// The cells of the line at buffer position pos, which the caller can modify
func (self *HistoryBuf) cells_at(pos uint) []Cell {
	s, i := self.segment_for(pos)
	s.used[i] = uint32(self.xnum)
	return s.cells[i*self.xnum : (i+1)*self.xnum]
}

// The cells of the line at buffer position pos, without marking them all as used. The caller can modify only the cells
// that are not blank, and must leave them not blank, so that the cells after the used ones stay blank.
func (self *HistoryBuf) cells_at_untracked(pos uint) []Cell {
	s, i := self.segment_for(pos)
	return s.cells[i*self.xnum : (i+1)*self.xnum]
}

// The cells of the line at buffer position pos that can be non-blank, the
// others are blank. The caller can modify them as for cells_at_untracked().
func (self *HistoryBuf) used_cells_at_untracked(pos uint) []Cell {
	s, i := self.segment_for(pos)
	return s.cells[i*self.xnum : i*self.xnum+uint(s.used[i])]
}

// The cells of the line at buffer position pos, which the caller must not modify
func (self *HistoryBuf) cells_at_readonly(pos uint) []Cell { return self.cells_at_untracked(pos) }

func (self *HistoryBuf) attrs_at(pos uint) *LineAttrs {
	s, i := self.segment_for(pos)
	return &s.attrs[i]
}

// The buffer position of the line with line number lnum, line number 0 being
// the last line in the buffer, the most recently added.
func (self *HistoryBuf) index_of(lnum uint) uint {
	if self.count == 0 {
		return 0
	}
	idx := self.count - 1 - min(self.count-1, lnum)
	return (self.start_of_data + idx) % self.ynum
}

// A view of the line at buffer position pos that must not be modified
func (self *HistoryBuf) line_at_readonly(pos uint) Line {
	return Line{Cells: self.cells_at_readonly(pos), Attrs: *self.attrs_at(pos), text_cache: self.text_cache}
}

func (self *HistoryBuf) line_at(pos uint) Line {
	return Line{Cells: self.cells_at(pos), Attrs: *self.attrs_at(pos), text_cache: self.text_cache}
}

// The line with line number lnum, 0 being the most recently added line. This
// is a view into the buffer, see Line. lnum must be less than Count(),
// otherwise the oldest line is returned, or a blank line if the buffer is empty.
func (self *HistoryBuf) Line(lnum uint) Line {
	return self.line_at(self.index_of(lnum))
}

func (self *HistoryBuf) MarkLineClean(lnum uint) {
	self.attrs_at(self.index_of(lnum)).Set_has_dirty_text(0)
}
func (self *HistoryBuf) MarkLineDirty(lnum uint) {
	self.attrs_at(self.index_of(lnum)).Set_has_dirty_text(1)
}

func (self *HistoryBuf) SetLineHasImagePlaceholders(lnum uint, val bool) {
	self.attrs_at(self.index_of(lnum)).Set_has_image_placeholders(b2u8(val))
}

// Whether the line with line number lnum continues the line before it, which
// is the next older line. Does not consider the pager history, which is not
// yet implemented.
func (self *HistoryBuf) IsLineContinued(lnum uint) bool {
	pos := self.index_of(lnum)
	if pos == self.start_of_data {
		// the line continues the last one in the pager history if that does not end with a newline
		if ph := self.pagerhist; ph != nil && ph.len() > 0 {
			return !bytes.HasSuffix(ph.bytes(), []byte("\n"))
		}
		return false
	}
	return self.cells_at((pos + self.ynum - 1) % self.ynum)[self.xnum-1].W1.Next_char_was_wrapped() != 0
}

// Whether the newest line is wrapped, which means that the next line pushed continues it
func (self *HistoryBuf) EndsWithWrap() bool {
	return self.cells_at(self.index_of(0))[self.xnum-1].W1.Next_char_was_wrapped() != 0
}

func (self *HistoryBuf) SetLastCharAsContinuation(lnum uint, wrapped bool) {
	if self.count > 0 {
		self.cells_at(self.index_of(lnum))[self.xnum-1].W1.Set_next_char_was_wrapped(b2u8(wrapped))
	}
}

// Remove all the lines
func (self *HistoryBuf) Clear() {
	self.count, self.start_of_data = 0, 0
	self.segments = nil
	if self.pagerhist != nil {
		self.pagerhist.clear()
	}
}

// Add the line as the newest line, removing the oldest line if the buffer is
// full. The line can belong to a different screen, see Line for the limitations.
func (self *HistoryBuf) Push(line Line) error {
	if !line.styles_are_valid() {
		return ErrStaleStyles
	}
	self.push(line, uint(len(line.Cells)))
	finish_history_writes()
	return nil
}

// Push a line whose styles are known to be valid, such as a view of a buffer. All its cells from used on must be blank.
func (self *HistoryBuf) push(line Line, used uint) {
	// both are at most ynum, avoid the division as this is done for every line that is scrolled
	pos := self.start_of_data + self.count
	if pos >= self.ynum {
		pos -= self.ynum
	}
	self.num_pushed++
	if self.count == self.ynum {
		if self.pagerhist != nil {
			self.pagerhist.push(self.line_at_readonly(self.start_of_data), self.Hyperlinks, self.neighbour_row)
		}
		if self.start_of_data++; self.start_of_data >= self.ynum {
			self.start_of_data = 0
		}
	} else {
		self.count++
	}
	seg, i := self.segment_for(pos)
	dest := seg.cells[i*self.xnum : (i+1)*self.xnum]
	used = min(used, self.xnum)
	// The cells of the line that is replaced that are not blank must be as well
	num := max(used, uint(seg.used[i]))
	if len(line.Cells) >= len(dest) {
		copy_cells_to_history(dest, line.Cells, num)
	} else {
		n := copy(dest, line.Cells)
		clear(dest[n:max(uint(n), num)])
		used = min(used, uint(n))
	}
	seg.used[i] = uint32(used)
	attrs := &seg.attrs[i]
	*attrs = line.Attrs
	// the render data of the line is not stored, so it must be rendered if displayed
	attrs.Set_has_dirty_text(1)
	if line.text_cache != self.text_cache {
		Line{Cells: dest, text_cache: self.text_cache}.remap_style_idx_range(line.text_cache.Styles, 0, used)
	}
}

// Make this buffer, which must be empty and have the same size as src, a copy of src
func (self *HistoryBuf) copy_from(src *HistoryBuf) {
	self.count, self.num_pushed, self.start_of_data = src.count, uint64(src.count), src.start_of_data
	self.segments = make([]history_segment, len(src.segments))
	for i, s := range src.segments {
		self.segments[i] = history_segment{cells: slices.Clone(s.cells), attrs: slices.Clone(s.attrs), used: slices.Clone(s.used)}
	}
}

// Remove the newest line and return it. The cells of the returned line are
// valid until another line is pushed.
func (self *HistoryBuf) Pop() (Line, bool) {
	if self.count == 0 {
		return Line{}, false
	}
	ans := self.line_at((self.start_of_data + self.count - 1) % self.ynum)
	self.count--
	self.num_pushed--
	self.pager_history_close_bidi_if_empty()
	return ans, true
}

// The text of all the lines, the newest first, separated by newlines
func (self *HistoryBuf) String() string {
	lines := make([]string, self.count)
	for i := range lines {
		lines[i] = self.Line(uint(i)).String()
	}
	return strings.Join(lines, "\n")
}

func (self *HistoryBuf) clear_multicell_cell(lnum, x uint) {
	idx := self.index_of(lnum)
	c := &self.cells_at(idx)[x]
	c.SetChar(0)
	c.W2.Set_is_multicell(0)
	c.W2.Set_x(0)
	c.W2.Set_y(0)
	c.W2.Set_width(0)
	c.W2.Set_natural_width(0)
	c.W1.Set_scale(0)
	self.attrs_at(idx).Set_has_dirty_text(1)
}

// Delete the count newest lines
func (self *HistoryBuf) DeleteNewestLines(count uint) {
	if count == 0 {
		return
	}
	count = min(self.count, count)
	if count == 0 {
		return
	}
	// With no lines left, the last line of the pager history no longer adjoins the lines added after
	if count >= self.count && self.pagerhist != nil {
		self.pagerhist.forget_last_line()
	}
	self.num_pushed -= uint64(count)
	// the oldest of the lines being deleted
	cells := self.cells_at((self.start_of_data + self.count - count) % self.ynum)
	self.count -= count
	// now nuke multi cell chars that overlap onto the last line
	for x := range cells {
		c := cells[x]
		if c.W2.Is_multicell() != 0 && c.W2.Y() > 0 {
			// the rows above, stopping at the first that does not continue the char, as it may be partial or torn
			for lnum := uint(0); lnum < uint(c.W2.Y()) && lnum < self.count; lnum++ {
				if !self.cells_at(self.index_of(lnum))[x].continues_multicell_char(&c, c.W2.Y()-1-uint8(lnum)) {
					break
				}
				self.clear_multicell_cell(lnum, uint(x))
			}
		}
	}
	self.pager_history_close_bidi_if_empty()
}

// Delete count lines that have num_newer more recently added lines after
// them, i.e. the lines with line numbers [num_newer, num_newer + count),
// moving the num_newer lines up to take their place.
func (self *HistoryBuf) DeleteLines(num_newer, count uint) {
	if count == 0 || num_newer >= self.count {
		return
	}
	count = min(count, self.count-num_newer)
	oldest_deleted := num_newer + count - 1
	// The last line of the pager history no longer adjoins the oldest line when it is deleted
	if oldest_deleted+1 >= self.count && self.pagerhist != nil {
		self.pagerhist.forget_last_line()
	}
	// Remove the parts of multicell chars that are cut by the deletion: those
	// that start above the deleted lines and extend into them...
	for x := uint(0); x < self.xnum; x++ {
		c := self.cells_at(self.index_of(oldest_deleted))[x]
		if c.W2.Is_multicell() != 0 && c.W2.Y() > 0 {
			limit := min(oldest_deleted+uint(c.W2.Y())+1, self.count)
			for lnum := oldest_deleted + 1; lnum < limit; lnum++ {
				// stop at the first row that does not continue the char, as it may be partial or torn
				if !self.cells_at(self.index_of(lnum))[x].continues_multicell_char(&c, c.W2.Y()-uint8(lnum-oldest_deleted)) {
					break
				}
				self.clear_multicell_cell(lnum, x)
			}
		}
	}
	// ...and those that start in or above the deleted lines and extend below them
	for below := uint(0); below < num_newer; below++ {
		lnum := num_newer - 1 - below
		found := false
		for x := uint(0); x < self.xnum; x++ {
			c := self.cells_at(self.index_of(lnum))[x]
			if c.W2.Is_multicell() != 0 && uint(c.W2.Y()) > below {
				found = true
				self.clear_multicell_cell(lnum, x)
			}
		}
		if !found {
			break // a multicell char cannot skip a line
		}
	}
	// Move the newer lines up, oldest first so that no source is overwritten before it is copied
	for i := num_newer; i > 0; i-- {
		src, dest := self.index_of(i-1), self.index_of(i-1+count)
		copy(self.cells_at(dest), self.cells_at(src))
		*self.attrs_at(dest) = *self.attrs_at(src)
		self.attrs_at(dest).Set_has_dirty_text(1)
	}
	self.count -= count
	// Lines older than the deleted ones keep their absolute line numbers
	self.num_pushed -= uint64(count)
	self.pager_history_close_bidi_if_empty()
}

// The cells of the row dy rows below, if dy is positive, otherwise above, the oldest line, as for ANSIState.NeighbourRow.
// The rows below the newest line are not known. The row above the oldest line is not remembered, so is not a line.
func (self *HistoryBuf) neighbour_row_of_oldest_line(dy int) ([]Cell, bool) {
	// line numbers count from the newest line, so the rows below have smaller ones
	lnum := int(self.count) - 1 - dy
	if lnum < 0 {
		return nil, false
	}
	return self.row_cells(uint(lnum)), true
}

// The cells of the line with line number lnum, counting from the newest. The row above the oldest line is the last
// line written to the pager history, if there is one. Otherwise there is no such line and nil is returned. The cells
// must not be modified. The cells of the pager history line are overwritten by the next line pushed to it, so they
// are valid only until then.
func (self *HistoryBuf) row_cells(lnum uint) []Cell {
	if lnum < self.count {
		return self.cells_at_readonly(self.index_of(lnum))
	}
	if ph := self.pagerhist; lnum == self.count && ph != nil && uint(len(ph.last_line)) == self.xnum {
		return ph.last_line
	}
	return nil
}
