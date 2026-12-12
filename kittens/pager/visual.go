// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// Selecting text with the keyboard: the selection is from the cell where
// visual mode started to the cursor, a cell of the window of the terminal,
// which moves with the keys of vim
type visual_state struct {
	anchor TextPos
	x, y   int
}

// The cell of the input the cell of the window is, see TextPos
func (self *app) text_pos_at(x, y int) (TextPos, bool) {
	info := self.frame.Info
	if y < 0 || y >= len(info) {
		return TextPos{}, false
	}
	ri := info[y]
	return TextPos{ri.Line, ri.Row, ri.X + x}, true
}

// Start selecting with the keyboard at the cursor, see cursor_cell()
func (self *app) start_visual() error {
	self.hints = nil
	if len(self.frame.Info) == 0 {
		return nil
	}
	self.visual = &visual_state{}
	self.visual.x, self.visual.y = self.cursor_cell()
	self.visual.anchor, _ = self.text_pos_at(self.visual.x, self.visual.y)
	return self.update_visual()
}

// Select from the anchor to the cursor, scrolling to keep the cursor shown
func (self *app) update_visual() error {
	vs := self.visual
	if vs.y < 0 || vs.y >= int(self.view.height) {
		amt := vs.y
		if vs.y > 0 {
			amt = vs.y - int(self.view.height) + 1
		}
		if err := self.view.ScrollBy(amt); err != nil {
			return err
		}
		if err := self.draw(); err != nil {
			return err
		}
	}
	vs.y = max(0, min(vs.y, len(self.frame.Info)-1))
	vs.x = max(0, min(vs.x, int(self.view.columns)-1))
	cursor, ok := self.text_pos_at(vs.x, vs.y)
	if !ok {
		return nil
	}
	a, b := vs.anchor, cursor
	if b.before(a) {
		a, b = b, a
	}
	self.select_cells(a, b)
	self.selected_by_clicks = false
	return self.draw()
}

// The column of the start of the next word, or the previous one, in the row
// of the cursor, or the column of the cursor, if there is none
func (self *app) word_motion(forward bool) int {
	vs := self.visual
	_, lt, _, row, wx, ok := self.view.line_text_at(vs.y, vs.x)
	if !ok {
		return vs.x
	}
	i := lt.char_at(row, wx)
	if i < 0 {
		return vs.x
	}
	start_of_word := func(j int) bool {
		c := char_class(lt.char_text(j))
		return c != 0 && (j == 0 || lt.chars[j-1].row != lt.chars[j].row || char_class(lt.char_text(j-1)) != c)
	}
	step := 1
	if !forward {
		step = -1
	}
	for j := i + step; j >= 0 && j < len(lt.chars) && lt.chars[j].row == row; j += step {
		if start_of_word(j) {
			return vs.x + int(lt.chars[j].x) - int(wx)
		}
	}
	return vs.x
}

// Keys while selecting with the keyboard
func (self *app) on_visual_key_event(ev *loop.KeyEvent) error {
	if ev.Type == loop.RELEASE {
		return nil
	}
	vs := self.visual
	ev.Handled = true
	k := func(keys ...string) bool {
		for _, key := range keys {
			if ev.MatchesPressOrRepeat(key) {
				return true
			}
		}
		return false
	}
	switch {
	case k("esc", "ctrl+c", "v"):
		self.visual = nil
		self.clear_selection()
		return self.draw()
	case k("y", "enter"):
		self.visual = nil
		return self.copy_selection(false, true)
	case k("h", "left"):
		vs.x--
	case k("l", "right"):
		vs.x++
	case k("j", "down"):
		vs.y++
	case k("k", "up"):
		vs.y--
	case k("0", "home"):
		vs.x = 0
	case k("$", "shift+4", "end"):
		if vs.y < len(self.frame.Info) {
			ri := self.frame.Info[vs.y]
			vs.x = max(0, ri.MaxX-ri.X)
		}
	case k("w"):
		vs.x = self.word_motion(true)
	case k("b"):
		vs.x = self.word_motion(false)
	case k("g"):
		if err := self.view.ScrollToStart(); err != nil {
			return err
		}
		if err := self.draw(); err != nil {
			return err
		}
		vs.x, vs.y = 0, 0
	case k("shift+g", "G"):
		if err := self.view.ScrollToEnd(); err != nil {
			return err
		}
		if err := self.draw(); err != nil {
			return err
		}
		vs.x, vs.y = 0, len(self.frame.Info)-1
	default:
		ev.Handled = false
		return nil
	}
	return self.update_visual()
}

// The cell of the window that the cursor of the screen the input came from
// is in, the top left cell if it is not shown, see app.cursor_line
func (self *app) cursor_cell() (x, y int) {
	if self.cursor_line < 0 {
		return
	}
	row, column := 0, self.cursor_column
	if self.view.wrap {
		row, column = column/int(self.view.columns), column%int(self.view.columns)
	}
	for i, ri := range self.frame.Info {
		if ri.Line == self.cursor_line && ri.Row == row && column >= ri.X && column < ri.X+int(self.view.columns) {
			return column - ri.X, i
		}
	}
	return
}
