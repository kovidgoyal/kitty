// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
)

var _ = fmt.Print

// The default for View.max_checkpoint_lag
const default_max_checkpoint_lag = 4

// What of the input is shown in a window of the terminal, height rows starting
// at a row of a line. The rows are got from a window, see window, which is
// laid out again from a later checkpoint when the view moves down far enough,
// and from an earlier one when it moves up above where the window is safe, so
// only the part of the input around the view is laid out. Not safe for
// concurrent use.
type View struct {
	src             *Source
	columns, height uint
	// Whether the view stays at the end of the input when it grows, if it is there
	follow bool
	// The first row shown is row skip of line
	line, skip int
	win        *window
	generation uint64
	// How many checkpoints the window can start before the one that would be
	// used for the first line shown, before it is laid out again, which
	// limits how much of the input is laid out
	max_checkpoint_lag int
}

// A view of the input, which stays at the end of it as it grows if follow is set and it is at the end
func NewView(src *Source, follow bool) *View {
	generation, _, _ := src.State()
	return &View{src: src, follow: follow, columns: 80, generation: generation, max_checkpoint_lag: default_max_checkpoint_lag}
}

// The window to get the rows of the line from, laid out from a checkpoint at
// least unsafe_lines above the line, so that scaled text above it is drawn.
func (self *View) window_for(line int) (*window, error) {
	idx, cp, ok := self.src.CheckpointForLine(self.generation, line-unsafe_lines)
	if !ok {
		// the input started again, the view is reset by SourceChanged(),
		// until then it shows an empty window
		idx, cp = 0, checkpoint{}
	}
	if w := self.win; w != nil && w.columns == self.columns && w.generation == self.generation && w.checkpoint <= idx && idx-w.checkpoint <= self.max_checkpoint_lag {
		return w, nil
	}
	w, err := new_window(self.src, self.generation, idx, cp, self.columns)
	if err != nil {
		return nil, err
	}
	self.win = w
	return w, nil
}

// The window to get the rows from and the first row shown in it. If the line
// of the view is not in the input, which can be the case after the window is
// laid out for a different number of columns, it is moved to the last line.
func (self *View) locate() (*window, int, error) {
	w, err := self.window_for(self.line)
	if err != nil {
		return nil, 0, err
	}
	if !w.parse_to_line(self.line) {
		self.line, self.skip = w.last_line(), 0
	}
	return w, w.line_start(self.line) + self.skip, nil
}

// Scroll down, without checking for the end of the input
func (self *View) scroll_down(rows int) error {
	for rows > 0 {
		w, _, err := self.locate()
		if err != nil {
			return err
		}
		n := w.rows_of_line(self.line)
		if self.skip+rows < n || self.line >= w.last_line() {
			self.skip = min(self.skip+rows, max(self.skip, n))
			return nil
		}
		rows -= n - self.skip
		self.line, self.skip = self.line+1, 0
	}
	return nil
}

// Scroll up, not past the start of the input
func (self *View) scroll_up(rows int) error {
	for rows > 0 {
		if self.skip >= rows {
			self.skip -= rows
			return nil
		}
		rows -= self.skip
		if self.line == 0 {
			self.skip = 0
			return nil
		}
		self.line--
		w, _, err := self.locate()
		if err != nil {
			return err
		}
		self.skip = w.rows_of_line(self.line)
	}
	return nil
}

// Parse the input as far as needed to show the rows of the view, returns the
// window and the first row shown in it
func (self *View) parse_shown() (*window, int, error) {
	w, top, err := self.locate()
	if err != nil {
		return nil, 0, err
	}
	w.parse_to_row(top + int(self.height))
	return w, top, nil
}

// Keep the view from being so far down that the last page is not full
func (self *View) clamp() error {
	w, top, err := self.parse_shown()
	if err != nil {
		return err
	}
	if missing := int(self.height) - (w.num_rows() - top); missing > 0 {
		return self.scroll_up(missing)
	}
	return nil
}

// Whether the last row of the input is shown
func (self *View) at_end() (bool, error) {
	w, top, err := self.parse_shown()
	if err != nil {
		return false, err
	}
	return w.num_rows() <= top+int(self.height), nil
}

// Change the size of the window of the terminal, keeping the first row
// shown, or the last one if the view is at the end and follows the input
func (self *View) SetSize(columns, height uint) error {
	stay_at_end := false
	if self.follow && self.height > 0 {
		var err error
		if stay_at_end, err = self.at_end(); err != nil {
			return err
		}
	}
	columns = max(1, columns)
	if columns != self.columns {
		// keep showing the cells of the line that were shown, as far as possible
		self.skip = self.skip * int(self.columns) / int(columns)
		self.columns, self.win = columns, nil
	}
	self.height = height
	w, _, err := self.locate()
	if err != nil {
		return err
	}
	if n := w.rows_of_line(self.line); self.skip >= n {
		self.skip = max(0, n-1)
	}
	if stay_at_end {
		return self.ScrollToEnd()
	}
	return self.clamp()
}

// Scroll down by rows, up if negative, not past the start or past the last full page
func (self *View) ScrollBy(rows int) error {
	var err error
	if rows > 0 {
		err = self.scroll_down(rows)
	} else {
		err = self.scroll_up(-rows)
	}
	if err != nil {
		return err
	}
	return self.clamp()
}

// Scroll by a number of pages, positive is down, a page overlaps the previous one by a row
func (self *View) ScrollPages(pages int) error {
	return self.ScrollBy(pages * max(1, int(self.height)-1))
}

// Scroll by a number of half pages, positive is down
func (self *View) ScrollHalfPages(halves int) error {
	return self.ScrollBy(halves * max(1, int(self.height)/2))
}

// Show the start of the input
func (self *View) ScrollToStart() error {
	self.line, self.skip = 0, 0
	return self.clamp()
}

// Show the end of the input
func (self *View) ScrollToEnd() error {
	_, _, num_lines := self.src.State()
	self.line, self.skip = max(0, num_lines-1), 0
	w, _, err := self.locate()
	if err != nil {
		return err
	}
	w.parse_to_end()
	self.line, self.skip = w.line_of_row(w.num_rows())
	return self.clamp()
}

// Called when the input has grown or started again, scrolls to the end if the
// view was there and follows, or to the start if the input started again
func (self *View) SourceChanged(was_at_end bool) error {
	if generation, _, _ := self.src.State(); generation != self.generation {
		self.generation, self.win = generation, nil
		self.line, self.skip = 0, 0
	}
	if self.follow && was_at_end {
		return self.ScrollToEnd()
	}
	return self.clamp()
}

// What to show of the input in the window of the terminal
type Frame struct {
	// The rows, each is text with the escape codes for its formatting and
	// hyperlinks. Fewer rows than the height at the end of the input.
	Rows []string
	// A description of where the view is in the input, for the status line
	Status string
	// Whether the last row of the input is shown
	AtEnd bool
}

// What to show of the input
func (self *View) Render() (ans Frame, err error) {
	w, top, err := self.parse_shown()
	if err != nil {
		return ans, err
	}
	bottom := top + int(self.height)
	ans.Rows, ans.AtEnd = w.rows(top, bottom), w.num_rows() <= bottom
	_, size, num_lines := self.src.State()
	switch {
	case size == 0:
		ans.Status = "(empty)"
	case ans.AtEnd:
		ans.Status = "(END)"
	default:
		last, _ := w.line_of_row(max(top, bottom-1))
		ans.Status = fmt.Sprintf("%d%%", 100*(last+1)/max(1, num_lines, last+1))
	}
	return ans, nil
}
