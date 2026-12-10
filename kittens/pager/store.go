// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// The pager only needs the text, including scaled text, formatting and
// hyperlinks of its input, so all other escape codes are ignored. As the ones that move the cursor are
// ignored, the cursor is always at the end of the text.
type handler struct {
	vt.NoopHandler
	screen *vt.Screen
}

// Draw the text on the screen
func (h *handler) Draw(text []rune) { h.screen.Draw(text) }

// Change the formatting of the text drawn after
func (h *handler) SelectGraphicRendition(params []int32, is_group bool) {
	h.screen.SelectGraphicRendition(params, is_group)
}

// Draw text in multiple cells, as text that is scaled, which takes up the rows below too
func (h *handler) HandleMultiCellCommand(cmd *vt.MultiCellCommand, payload []byte) {
	h.screen.HandleMultiCellCommand(cmd, payload)
}

// Make the text drawn after a hyperlink
func (h *handler) SetActiveHyperlink(id []byte, url []byte) { h.screen.SetActiveHyperlink(id, url) }

// The number of lines of the screen the input is drawn on. The rows that
// scroll off its top are kept in its history, which grows without limit, so the
// history and the screen together hold all the rows of the input. It has to be
// taller than the tallest multiline char.
const screen_lines = 16

// The input parsed once, from the start, into rows of cells laid out for a
// number of columns. Rows are numbered from 0, the first row of the input. All
// the methods are safe to call from different goroutines.
type Store struct {
	lock   sync.Mutex
	screen *vt.Screen
	parser *vt.Parser
	// The number of rows and their layout, published whenever they change so
	// that they can be read without waiting for the lock, which is held while
	// the rows are laid out again.
	published atomic.Pointer[published_state]
}

// The number of rows and their layout, see Store.Layout()
type published_state struct {
	num_rows int
	layout   uint64
}

// A store with no rows, laid out for the number of columns, which is at least one
func NewStore(columns uint) (*Store, error) {
	ans := &Store{}
	if err := ans.reset(max(1, columns)); err != nil {
		return nil, err
	}
	return ans, nil
}

// Replace the screen and parser with new ones, for the number of columns
func (self *Store) reset(columns uint) error {
	s, err := vt.NewScreen(columns, screen_lines, vt.UnlimitedScrollback)
	if err != nil {
		return err
	}
	// a newline also returns to the start of the line, as in the output of programs to a terminal
	s.SetMode(vt.LNM, false)
	self.screen, self.parser = s, vt.NewParser(&handler{screen: s})
	self.publish(true)
	return nil
}

// Publish the number of rows, and a new layout if the rows were laid out again
// so that row numbers from before no longer refer to the same text. Must be
// called with the lock held.
func (self *Store) publish(new_layout bool) {
	layout := self.Layout()
	if new_layout {
		layout++
	}
	self.published.Store(&published_state{num_rows: self.num_rows(), layout: layout})
}

// The layout the rows are in, which changes when they are laid out again, as
// row numbers then no longer refer to the same text. Does not wait for the lock.
func (self *Store) Layout() uint64 {
	if p := self.published.Load(); p != nil {
		return p.layout
	}
	return 0
}

// Remove all the rows, for input that starts again, such as a file that was truncated
func (self *Store) Clear() error {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.reset(self.screen.Columns())
}

// Parse more of the input, which continues the input parsed before
func (self *Store) Feed(data []byte) {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.parser.Parse(data)
	self.publish(false)
}

// The number of columns the rows are laid out for
func (self *Store) Columns() uint {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.screen.Columns()
}

// The number of rows and the layout they are in, see Layout(). Does not wait
// for the lock, so the rows can be newer.
func (self *Store) NumRows() (int, uint64) {
	p := self.published.Load()
	return p.num_rows, p.layout
}

// The y coordinate of the screen of a row, negative for the rows in the history
func (self *Store) screen_y(row int) int { return row - int(self.screen.ScrollbackCount()) }

// NumRows() for callers that hold the lock
func (self *Store) num_rows() int {
	s := self.screen
	// the row the cursor is on has text if the cursor is not at its start
	y := s.Cursor.Y
	if s.Cursor.X > 0 {
		y++
	}
	// multiline chars take up the rows below the row they are drawn on, which the cursor stays on
	for ; y < s.Lines(); y++ {
		if !has_multicell_cells(s.Line(y).Cells) {
			break
		}
	}
	return int(s.ScrollbackCount()) + int(y)
}

// Whether any of the cells are part of a multicell char
func has_multicell_cells(cells []vt.Cell) bool {
	for i := range cells {
		if cells[i].W2.Is_multicell() != 0 {
			return true
		}
	}
	return false
}

// The rows first up to but not including limit, as text with the escape codes
// for their formatting and hyperlinks, ready to be written to a terminal at the
// start of a row. Fewer rows are returned at the end of the input. Returns false
// if the rows cannot be got without waiting, as the store is busy, for example
// being laid out for new columns, or are not in the layout.
func (self *Store) TryRows(first, limit int, layout uint64) ([]string, bool) {
	if !self.lock.TryLock() {
		return nil, false
	}
	defer self.lock.Unlock()
	if layout != self.Layout() {
		return nil, false
	}
	return self.rows(first, limit), true
}

// The rows first up to but not including limit, see TryRows()
func (self *Store) Rows(first, limit int) []string {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.rows(first, limit)
}

// Rows() for callers that hold the lock
func (self *Store) rows(first, limit int) []string {
	first, limit = max(0, first), min(limit, self.num_rows())
	if first >= limit {
		return nil
	}
	return self.screen.RowsAsANSI(self.screen_y(first), self.screen_y(limit))
}

// Whether the row continues the row above it, as its line is too long for the width of a row
func (self *Store) is_continued(row int) bool { return self.screen.IsRowContinued(self.screen_y(row)) }

// The number of the line the row is in, counting the lines from 0, and how
// many cells of the line are in the rows above it.
func (self *Store) line_of_row(row int) (line, cells_before int) {
	start := 0
	for r := 1; r <= row; r++ {
		if !self.is_continued(r) {
			line++
			start = r
		}
	}
	return line, (row - start) * int(self.screen.Columns())
}

// The row that has the cell cells_before of the line, counting the lines from 0.
// The last row if there are fewer lines.
func (self *Store) row_of_line(line, cells_before int) int {
	n := self.num_rows()
	if n == 0 {
		return 0
	}
	row := 0
	for current := 0; current < line && row+1 < n; {
		row++
		if !self.is_continued(row) {
			current++
		}
	}
	// the rows of the line after its first one
	for skip := cells_before / int(self.screen.Columns()); skip > 0 && row+1 < n && self.is_continued(row+1); skip-- {
		row++
	}
	return row
}

// Lay out the rows for a number of columns, which is at least one. top is a
// row of the current layout. Returns the row that now has the start of what
// was in that row, so that a view showing it can keep showing the same text,
// and the new layout, see Layout(). This takes time proportional to the size
// of the input.
func (self *Store) Resize(columns uint, top int) (int, uint64, error) {
	self.lock.Lock()
	defer self.lock.Unlock()
	columns = max(1, columns)
	if columns == self.screen.Columns() {
		return top, self.Layout(), nil
	}
	top = max(0, min(top, self.num_rows()-1))
	line, cells_before := self.line_of_row(top)
	if err := self.screen.Resize(screen_lines, columns); err != nil {
		return top, self.Layout(), err
	}
	self.publish(true)
	return self.row_of_line(line, cells_before), self.Layout(), nil
}
