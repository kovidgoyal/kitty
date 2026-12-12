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
	if !self.view.wrap && (vs.x < 0 || vs.x >= int(self.view.columns)) {
		// scroll sideways to show the cursor, as far as the lines shown go
		amt := vs.x
		if vs.x > 0 {
			amt = vs.x - int(self.view.columns) + 1
		}
		n, err := self.view.ScrollColumns(amt)
		if err != nil {
			return err
		}
		vs.x -= n
		if err := self.draw(); err != nil {
			return err
		}
	}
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
	return self.draw()
}

// The cell shown of the start of the first word after the cell of the
// input, or of the last one before it if not forward, ok is false if no word
// that is shown starts there. A line can have words in different rows.
func (self *app) word_start_shown(from TextPos, forward bool) (x, y int, ok bool) {
	info := self.frame.Info
	var w *window
	var lt line_text
	// the line whose text lt is, and the row of the window shown first
	text_line, top := -1, 0
	start_of_word := func(j int) bool {
		c := char_class(lt.char_text(j))
		return c != 0 && (j == 0 || char_class(lt.char_text(j-1)) != c)
	}
	for n := range info {
		y := n
		if !forward {
			y = len(info) - 1 - n
		}
		ri := info[y]
		if ri.Line != text_line {
			var row int
			if w, lt, text_line, row, _, ok = self.view.line_text_at(y, 0); !ok {
				return 0, 0, false
			}
			top = row - y
		}
		for m := range lt.chars {
			j := m
			if !forward {
				j = len(lt.chars) - 1 - m
			}
			if c := lt.chars[j]; c.row == top+y && start_of_word(j) {
				pos := self.view.text_pos(w, text_line, c.row, c.x)
				if forward && from.before(pos) || !forward && pos.before(from) {
					return pos.X - ri.X, y, true
				}
			}
		}
	}
	return 0, 0, false
}

// Move the cursor to the start of the next word, or the previous one if not
// forward, scrolling to find it if it is not shown, a row at a time, as far
// as the height of the window
func (self *app) word_motion(forward bool) error {
	vs := self.visual
	from, ok := self.text_pos_at(vs.x, vs.y)
	if !ok {
		return nil
	}
	amt := 1
	if !forward {
		amt = -1
	}
	for range self.view.height + 1 {
		if x, y, found := self.word_start_shown(from, forward); found {
			vs.x, vs.y = x, y
			return nil
		}
		before := self.frame.Info[0]
		if err := self.view.ScrollBy(amt); err != nil {
			return err
		}
		if err := self.draw(); err != nil {
			return err
		}
		if len(self.frame.Info) == 0 {
			break
		}
		if after := self.frame.Info[0]; after.Line == before.Line && after.Row == before.Row {
			// at the start or end of the input
			break
		}
		// the cursor stays at the same cell of the input
		vs.y -= amt
	}
	return nil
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
		// the first column of the line, when lines are not wrapped
		if vs.y < len(self.frame.Info) {
			vs.x = -self.frame.Info[vs.y].X
		}
	case k("$", "end"):
		if vs.y < len(self.frame.Info) {
			ri := self.frame.Info[vs.y]
			vs.x = max(0, ri.MaxX-ri.X)
		}
	case k("w"):
		if err := self.word_motion(true); err != nil {
			return err
		}
	case k("b"):
		if err := self.word_motion(false); err != nil {
			return err
		}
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
