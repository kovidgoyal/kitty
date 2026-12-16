// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"slices"
	"sync"
)

var _ = fmt.Print

// When the input has wrap markers, see input_options, the numbers of
// --line and --cursor-line count the rows of the screen the input came from,
// as kitty counts them for INPUT_LINE_NUMBER and CURSOR_LINE, while the pager
// joins the rows that were wrapped into lines. A row_locator finds the line of
// the pager each of some rows is in, and which row of that line it is, as the
// input is read, by another goroutine than the one asking where they are.
type row_locator struct {
	mu sync.Mutex
	// The rows to find, counting from zero, sorted, and the next one to find
	targets []int
	next    int
	found   map[int]row_position
	// The rows read so far, see scan(), the lines, which ended with a \n,
	// and the row of the current line
	rows, line, row int
	// Whether the last byte read was a \r
	after_cr bool
	// Whether the input ended, after which rows not found are past its end
	done bool
	// Where the last row that has text starts, used for rows past the end of
	// the input
	last row_position
}

// A row of a line of the pager, both counting from zero
type row_position struct{ line, row int }

func new_row_locator(rows ...int) *row_locator {
	targets := slices.Clone(rows)
	slices.Sort(targets)
	return &row_locator{targets: slices.Compact(targets), found: make(map[int]row_position, len(targets))}
}

// Look for the rows in data, read from the input, with its \r still in it. A
// row ends with a \r, or a \n that does not follow one, as kitty counts them
// for INPUT_LINE_NUMBER. So a row starts at the first byte after the end of
// the previous one that is not the \n of a \r\n, where its position is
// known, or at the end of the input.
func (self *row_locator) scan(data []byte) {
	self.mu.Lock()
	defer self.mu.Unlock()
	for len(data) > 0 {
		if data[0] != '\n' || !self.after_cr {
			self.found_row()
		}
		i := bytes.IndexAny(data, "\r\n")
		if i != 0 {
			self.after_cr = false
		}
		if i < 0 {
			break
		}
		if data[i] == '\n' {
			if !self.after_cr {
				self.rows++
			}
			self.line, self.row, self.after_cr = self.line+1, 0, false
		} else {
			self.rows, self.row, self.after_cr = self.rows+1, self.row+1, true
		}
		data = data[i+1:]
	}
}

// Note the position of the row that starts at the byte being read, if it is
// one of the rows to find
func (self *row_locator) found_row() {
	self.last = row_position{self.line, self.row}
	for self.next < len(self.targets) && self.targets[self.next] == self.rows {
		self.found[self.rows] = self.last
		self.next++
	}
}

// Called when the input ended
func (self *row_locator) finish() {
	self.mu.Lock()
	defer self.mu.Unlock()
	// the rows not found start after the last marker of the input, so are
	// past its end, see position()
	self.done = true
}

// The position of the row, counting from zero, ok is false while the input
// does not yet have it. Rows past the end of the input are at its last row.
func (self *row_locator) position(row int) (ans row_position, ok bool) {
	self.mu.Lock()
	defer self.mu.Unlock()
	if ans, ok = self.found[row]; ok {
		return
	}
	if self.done {
		return self.last, true
	}
	return
}
