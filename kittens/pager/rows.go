// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
)

var _ = fmt.Print

// The rows of the input, as it is laid out in the view, are counted by laying
// all of it out, from its start, keeping only the rows that some lines start
// in, see row_mark. The number of lines is known as soon as the input is read,
// see Source, but the number of rows depends on the layout, the width lines are
// wrapped at, and is only known once the input is laid out, which the view
// does only around the rows shown. Laying out the input is a few times slower
// than reading it, so the input read since the rows were last counted is
// counted when the view is rendered, unless there is a lot of it, which a
// goroutine counts instead, while the rows counted so far, with an estimate
// of the others, are used. Where the view is is given by lines until the
// rows down to it are counted.
//
// The row of any line is the row of the checkpoint of the source at or before
// it plus the rows of the lines between them, which are laid out again, from
// the checkpoint, see line_row(). There are few, as the source has checkpoints
// every few lines, or after a long line, so that the long line, if any, is the
// last line before the next checkpoint, and is not laid out again. Scaled text
// in the lines above a checkpoint that is not safe, which the window that lays
// out the lines again does not know of, can move the text of the lines after
// it to the rows below, but not of the lines unsafe_lines after it, see
// window.exact_for(), so the rows of those lines are kept, and the rows of the
// lines after them are counted from the last of them. Images do not take up
// rows, as they do not move the cursor, see
// window_handler.HandleGraphicsCommand(), so the rows do not depend on the
// size of a cell.

// The most input counted while the view is rendered, more is counted by a
// goroutine, if the view has one, see View.rows_counted
const sync_count_limit = 256 * 1024

// The rows of history of the screens of the windows that count rows, which
// only need the row the cursor is on
const count_history = 64

// The columns of the band of the windows that count rows when lines are not
// wrapped, as the rows do not depend on it
const count_band_columns = 64

// The row a line starts in, kept for the line of each checkpoint of the
// source, and for the unsafe_lines lines after it, if it is not safe, of
// which the last is the one rows are counted from, last_kept
type row_mark struct {
	line, row int
	last_kept bool
}

// Counts the rows of the input of the generation, laid out as the layout
type row_counter struct {
	src        *Source
	generation uint64
	layout     layout
	// Set to stop the goroutine counting, if any, as the rows are not needed now
	stopped atomic.Bool

	lock sync.Mutex
	// The rows kept, sorted by line, for the lines counted so far
	marks []row_mark
	// The rows counted so far, and the offset of the input counted up to
	rows   int
	offset int64
	// Whether the goroutine is counting, which then has the window
	running bool

	// The window that lays out the input, the row it starts in, the next
	// line whose row can be kept, the last checkpoint at or before it, and
	// the checkpoints after it, from the index next, used by whatever
	// counts, the goroutine while running, and the last line the
	// checkpoints were looked up at
	w                 *window
	first_row         int
	next_line         int
	checkpoint        checkpoint_line
	pending           []checkpoint_line
	next              int
	looked_up_through int

	// The last line whose row was looked up, see line_row()
	cached_line, cached_row int

	// Called by the goroutine counting before it counts, in tests
	before_counting func()
}

// A counter of the rows, nil if the source is no longer of the generation
func new_row_counter(src *Source, generation uint64, l layout) (*row_counter, error) {
	start, ok := src.CheckpointAt(generation, 0)
	if !ok {
		return nil, nil
	}
	w, err := new_window(src, generation, start, l, count_history, nil)
	if err != nil {
		return nil, err
	}
	return &row_counter{
		src: src, generation: generation, layout: l, w: w, cached_line: -1, next: 1, looked_up_through: -1,
		checkpoint: checkpoint_line{start.line, start.safe}}, nil
}

// A counter of the rows of the generation of the source, which has the
// lines before line of the generation counted, see Source.Unchanged(), that
// keeps the rows counted of the lines before the last safe checkpoint before
// line, and counts the rest. nil if it has no such checkpoint, or the source
// is no longer of the generation.
func (self *row_counter) resumed(generation uint64, line int) (*row_counter, error) {
	self.lock.Lock()
	marks := self.marks[:sort.Search(len(self.marks), func(i int) bool { return self.marks[i].line > line })]
	for i := len(marks) - 1; i >= 0; i-- {
		m := marks[i]
		idx, cp, ok := self.src.CheckpointForLine(generation, m.line)
		if !ok {
			break
		}
		if cp.line != m.line || !cp.safe {
			continue
		}
		marks = slices.Clone(marks[:i])
		self.lock.Unlock()
		w, err := new_window(self.src, generation, cp, self.layout, count_history, nil)
		if err != nil {
			return nil, err
		}
		return &row_counter{
			src: self.src, generation: generation, layout: self.layout, w: w, first_row: m.row, marks: marks, rows: m.row,
			offset: cp.offset, next_line: m.line, cached_line: -1, next: idx + 1, looked_up_through: m.line - 1,
			checkpoint: checkpoint_line{cp.line, cp.safe}}, nil
	}
	self.lock.Unlock()
	return nil, nil
}

// The layout that the rows of the view are counted in
func (self *View) count_layout() layout {
	if self.wrap {
		return layout{wrap: true, columns: self.columns}
	}
	return layout{columns: count_band_columns}
}

// Stop counting, as the rows are not needed now, until catch_up() is called again
func (self *row_counter) stop() { self.stopped.Store(true) }

// Lay out the input up to the offset, or as far as it was read
func (self *row_counter) count(limit int64) {
	var marks []row_mark
	publish := func() {
		self.lock.Lock()
		defer self.lock.Unlock()
		self.marks = append(self.marks, marks...)
		self.rows, self.offset = self.first_row+self.w.num_rows(), self.w.offset
		marks = marks[:0]
	}
	for steps := 1; self.w.offset < limit && !self.stopped.Load(); steps++ {
		more := self.w.parse_more()
		marks = self.record(marks)
		if !more {
			break
		}
		if steps%1024 == 0 {
			publish()
		}
	}
	publish()
}

// Append the rows of the lines that started that are kept to marks, and
// forget where the lines before the last one start
func (self *row_counter) record(marks []row_mark) []row_mark {
	w := self.w
	last := w.last_line()
	for ; self.next_line <= last; self.next_line++ {
		line := self.next_line
		for {
			if len(self.pending) == 0 {
				// the source has the checkpoints of the input the window
				// parsed, which can be more once more is parsed
				if line <= self.looked_up_through {
					break
				}
				self.looked_up_through = line
				if self.pending = self.src.CheckpointLines(self.generation, self.next, self.pending[:0]); len(self.pending) == 0 {
					break
				}
			}
			if self.pending[0].line > line {
				break
			}
			self.checkpoint = self.pending[0]
			self.pending = self.pending[1:]
			self.next++
		}
		switch n := line - self.checkpoint.line; {
		case n == 0 && self.checkpoint.safe:
			marks = append(marks, row_mark{line, self.first_row + w.line_start(line), true})
		case n <= unsafe_lines && !self.checkpoint.safe:
			marks = append(marks, row_mark{line, self.first_row + w.line_start(line), n == unsafe_lines})
		}
	}
	w.forget_lines_before(last)
	return marks
}

// Count the rows of the input read up to size that are not counted, in a
// goroutine that calls done when it is finished, if there is a lot of it and
// done is not nil. Returns whether all of it is counted.
func (self *row_counter) catch_up(size int64, done func()) bool {
	self.lock.Lock()
	if self.running {
		self.lock.Unlock()
		return false
	}
	gap := size - self.offset
	if gap <= 0 {
		self.lock.Unlock()
		return true
	}
	self.stopped.Store(false)
	if done != nil && gap > sync_count_limit {
		self.running = true
		self.lock.Unlock()
		go func() {
			if self.before_counting != nil {
				self.before_counting()
			}
			self.count(size)
			self.lock.Lock()
			self.running = false
			self.lock.Unlock()
			if !self.stopped.Load() {
				done()
			}
		}()
		return false
	}
	self.lock.Unlock()
	self.count(size)
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.offset >= size
}

// The number of rows counted, and the offset of the input counted up to
func (self *row_counter) counted() (rows int, offset int64) {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.rows, self.offset
}

// The number of rows of the input of the size, an estimate if not all of it
// is counted, from the rows of the input counted
func (self *row_counter) total(size int64) int {
	rows, offset := self.counted()
	if offset >= size || offset == 0 {
		return rows
	}
	return rows + int(math.Ceil(float64(size-offset)*float64(rows)/float64(offset)))
}

// The mark of the last line at or before the line that has one
func (self *row_counter) mark_for_line(line int) (row_mark, bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	idx := sort.Search(len(self.marks), func(i int) bool { return self.marks[i].line > line }) - 1
	if idx < 0 {
		return row_mark{}, false
	}
	return self.marks[idx], true
}

// The mark of the last line that starts at or before the row
func (self *row_counter) mark_for_row(row int) (row_mark, bool) {
	self.lock.Lock()
	defer self.lock.Unlock()
	idx := sort.Search(len(self.marks), func(i int) bool { return self.marks[i].row > row }) - 1
	if idx < 0 {
		return row_mark{}, false
	}
	return self.marks[idx], true
}

// A window that lays out the input from the checkpoint at or before the
// line of the mark, which is the last line kept after it, with the row the
// line of the mark starts in, in the window, and the line of the next
// checkpoint, or the number of lines, which the lines laid out again are
// before. Lines after the mark are laid out exactly by the window, see
// window.exact_for(). ok is false if the source is no longer of the generation.
func (self *row_counter) window_for(m row_mark) (w *window, start, limit int, ok bool, err error) {
	idx, cp, ok := self.src.CheckpointForLine(self.generation, m.line)
	if !ok {
		return
	}
	_, _, limit = self.src.State()
	if next, has_next := self.src.CheckpointAt(self.generation, idx+1); has_next {
		limit = next.line
	}
	if w, err = new_window(self.src, self.generation, cp, self.layout, count_history, nil); err != nil {
		return nil, 0, 0, false, err
	}
	if !w.parse_to_line(m.line) {
		return nil, 0, 0, false, nil
	}
	return w, w.line_start(m.line), limit, true, nil
}

// The row the line starts in, false if it is not counted yet. A window that
// has the line, which lays it out exactly, can be given, which is used
// instead of laying out the lines before it again, if it lays out the line
// of the mark exactly too.
func (self *row_counter) line_row(line int, has *window) (int, bool, error) {
	if line == self.cached_line {
		return self.cached_row, true, nil
	}
	m, ok := self.mark_for_line(line)
	switch {
	case !ok:
		return 0, false, nil
	case m.line == line:
	case !m.last_kept:
		// the line is not counted yet
		return 0, false, nil
	case has != nil && m.line >= has.start.line && has.exact_for(m.line, 0) && has.parse_to_line(line):
		m.row += has.line_start(line) - has.line_start(m.line)
	default:
		w, start, limit, ok, err := self.window_for(m)
		// the line of the next checkpoint has a mark, if it is counted, and
		// the long line before it is not laid out again
		if err != nil || !ok || line >= limit || !w.parse_to_line(line) {
			return 0, false, err
		}
		m.row += w.line_start(line) - start
	}
	if m.row >= self.rows_counted() {
		return 0, false, nil
	}
	self.cached_line, self.cached_row = line, m.row
	return m.row, true, nil
}

func (self *row_counter) rows_counted() int {
	rows, _ := self.counted()
	return rows
}

// The line the row is in and the row of the line it is, false if the row is
// not counted
func (self *row_counter) find(row int) (line, skip int, ok bool, err error) {
	if row < 0 || row >= self.rows_counted() {
		return 0, 0, false, nil
	}
	m, ok := self.mark_for_row(row)
	if !ok {
		return 0, 0, false, nil
	}
	if !m.last_kept {
		// the row is in the line of the mark, as the next line has a mark
		// too, or is not counted yet
		return m.line, row - m.row, true, nil
	}
	w, start, limit, ok, err := self.window_for(m)
	if err != nil || !ok {
		return 0, 0, false, err
	}
	// the lines after the mark are laid out up to the one the row is in, the
	// long line, if any, being the last line before the next checkpoint or
	// the last line, which is not laid out
	row_of := func(line int) int { return m.row + w.line_start(line) - start }
	line = m.line
	for n := line + 1; n < limit && w.parse_to_line(n) && row_of(n) <= row; n++ {
		line = n
	}
	return line, row - row_of(line), true, nil
}

// The counter of the rows of the view, for its layout, nil if they are not
// counted, or the source is no longer of the generation of the view
func (self *View) row_counter() (*row_counter, error) {
	if self.no_row_count {
		return nil, nil
	}
	l := self.count_layout()
	if c := self.rows; c != nil && c.generation == self.generation && c.layout == l {
		return c, nil
	}
	var c *row_counter
	var err error
	if self.rows != nil {
		self.rows.stop()
		// the rows of the lines that are the same are kept, as when the
		// tail of live input is replaced, see Source.Truncate()
		if lines, unchanged := self.src.Unchanged(self.rows.generation); unchanged && self.rows.layout == l {
			c, err = self.rows.resumed(self.generation, lines)
		}
	}
	if c == nil && err == nil {
		c, err = new_row_counter(self.src, self.generation, l)
	}
	self.rows = c
	return c, err
}

// The counter of the rows of the view, having counted the input read that it
// had not counted, unless a goroutine counts it, nil if the rows are not
// counted, and the size of the input read
func (self *View) counted_rows() (*row_counter, int64, error) {
	c, err := self.row_counter()
	if c == nil || err != nil {
		return nil, 0, err
	}
	_, size, _ := self.src.State()
	c.catch_up(size, self.rows_counted)
	return c, size, nil
}

// Stop counting the rows, as the view is not shown, until it is rendered again
func (self *View) PauseCountingRows() {
	if self.rows != nil {
		self.rows.stop()
	}
}

// Where the view, showing the number of rows, is in the rows of the input:
// the first row shown, counting from the first row of the input, and the
// number of rows, an estimate if not all of the input is counted, false if
// the rows down to the view are not counted yet. The window has the rows shown.
func (self *View) row_position(w *window, shown int) (first, total int, ok bool, err error) {
	c, size, err := self.counted_rows()
	if c == nil || err != nil {
		return 0, 0, false, err
	}
	// from the first line shown, as the window of the view lays out its rows
	// exactly, unlike those of the lines near its start, see window.exact_for()
	start, ok, err := c.line_row(self.line, w)
	if !ok || err != nil {
		return 0, 0, false, err
	}
	first = start + self.skip()
	return first, max(c.total(size), first+shown), true, nil
}

// Show the row of the input first, counting from its first row, returns
// false if the row is not counted yet
func (self *View) ScrollToCountedRow(row int) (bool, error) {
	c, _, err := self.counted_rows()
	if c == nil || err != nil {
		return false, err
	}
	line, skip, ok, err := c.find(row)
	if !ok || err != nil {
		return false, err
	}
	return true, self.ScrollToRow(line, skip)
}

// Show the row at the percentage of the rows of the input at the jump target,
// see jump_target, or of its lines, if the rows down to it are not counted yet
func (self *View) ScrollToPercent(percent int) error {
	percent = max(0, min(percent, 100))
	c, size, err := self.counted_rows()
	if err != nil {
		return err
	}
	if c != nil {
		line, skip, ok, err := c.find(c.total(size) * percent / 100)
		if err != nil {
			return err
		}
		if ok {
			return self.JumpToRow(line, skip)
		}
	}
	return self.JumpToLine(self.NumLines() * percent / 100)
}

// Estimates the rows lines start in from the rows kept for some lines,
// interpolating between them, and between the last of them and the end of
// the input, of num_lines lines and total rows, for lines given in
// ascending order, see row_counter.with_marks()
type row_estimator struct {
	marks           []row_mark
	idx             int
	num_lines, rows int
}

// The estimated row of the line, which is not before the line of the
// previous call
func (self *row_estimator) row(line int) float64 {
	for self.idx+1 < len(self.marks) && self.marks[self.idx+1].line <= line {
		self.idx++
	}
	var from, to row_mark
	switch {
	case len(self.marks) == 0 || self.marks[0].line > line:
		to = row_mark{line: self.num_lines, row: self.rows}
		if len(self.marks) > 0 {
			to = self.marks[0]
		}
	case self.idx+1 < len(self.marks):
		from, to = self.marks[self.idx], self.marks[self.idx+1]
	default:
		from, to = self.marks[self.idx], row_mark{line: self.num_lines, row: self.rows}
	}
	if to.line <= from.line || line <= from.line {
		return float64(from.row)
	}
	return float64(from.row) + float64(line-from.line)*float64(to.row-from.row)/float64(to.line-from.line)
}

// Call f with an estimator of the rows of lines, for the input of num_lines
// lines and total rows, with the rows kept so far, which do not change until f returns
func (self *row_counter) with_marks(num_lines, total int, f func(e *row_estimator)) {
	self.lock.Lock()
	defer self.lock.Unlock()
	f(&row_estimator{marks: self.marks, num_lines: num_lines, rows: max(total, self.rows)})
}
