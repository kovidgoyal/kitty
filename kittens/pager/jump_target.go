// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strconv"
	"strings"
)

var _ = fmt.Print

// The row of the window at which the line gone to by a jump, such as to a
// match, a line number or a percentage, is shown, as with less --jump-target,
// see the jump_target option. The zero value is the top row.
type jump_target struct {
	// Counting from one from the top, or from minus one from the bottom if
	// negative, zero is the top row, unless is_fraction
	line int
	// The fraction of the height of the window, if is_fraction
	fraction    float64
	is_fraction bool
}

// Parse the value of the jump_target option: a number of a row, counting
// from one from the top, or from -1 from the bottom, or a fraction of the
// height of the window, as in less, such as .5, or a percentage of it, such
// as 50%
func parse_jump_target(text string) (ans jump_target, err error) {
	text = strings.TrimSpace(text)
	invalid := func() error {
		return fmt.Errorf("The jump_target is not a row number, a fraction such as .5 or a percentage: %#v", text)
	}
	switch {
	case strings.HasSuffix(text, "%"):
		p, perr := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(text, "%")), 64)
		if perr != nil || p < 0 || p > 100 {
			return ans, invalid()
		}
		ans.is_fraction, ans.fraction = true, p/100
	case strings.Contains(text, "."):
		f, perr := strconv.ParseFloat(text, 64)
		if perr != nil || f < 0 || f > 1 {
			return ans, invalid()
		}
		ans.is_fraction, ans.fraction = true, f
	default:
		n, perr := strconv.Atoi(text)
		if perr != nil {
			return ans, invalid()
		}
		ans.line = n
	}
	return ans, nil
}

// The row of a window of the height, counting from zero, that the target is
func (self jump_target) row(height int) int {
	if height <= 0 {
		return 0
	}
	var row int
	switch {
	case self.is_fraction:
		row = int(self.fraction * float64(height))
	case self.line > 0:
		row = self.line - 1
	case self.line < 0:
		row = height + self.line
	}
	return max(0, min(row, height-1))
}

// Scroll up to show the first row shown at the jump target, then keep the
// last page full, so that the target is not reached near the start or end of
// the input, see clamp()
func (self *View) show_at_target() error {
	if n := self.jump_target.row(int(self.height)); n > 0 {
		if _, err := self.scroll_up(n); err != nil {
			return err
		}
	}
	return self.clamp()
}

// As ScrollToRow(), showing the row at the jump target, see jump_target
func (self *View) JumpToRow(line, row int) error {
	if err := self.move_to_row(line, row); err != nil {
		return err
	}
	return self.show_at_target()
}

// As ScrollToLine(), showing the line at the jump target, see jump_target
func (self *View) JumpToLine(line int) error { return self.JumpToRow(line, 0) }
