// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// How text is selected in cursor mode, from the anchor to the cursor
type selection_kind int

const (
	no_selection selection_kind = iota
	select_chars
	select_lines
)

// Cursor mode: a cursor in a cell of the window of the terminal, which moves
// with the keys of vim, from which text is selected, see on_visual_key_event()
type visual_state struct {
	x, y      int
	selecting selection_kind
	anchor    TextPos
	// Whether the mode was started by selecting, in which case it ends when
	// the selection does, as from the visual mode of vim to normal mode
	started_selecting bool
	// The first key of a command of two keys, such as gg, if it was pressed
	pending string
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

// Start cursor mode at the cursor of the screen the input came from, if it
// is shown, see cursor_cell(), else at the match of the search that was gone
// to, if it is shown, else at the top left cell, selecting from there, if
// selecting is not no_selection, or start selecting at the cursor, if in
// cursor mode
func (self *app) start_visual(selecting selection_kind) error {
	self.hints = nil
	if self.visual == nil {
		if len(self.frame.Info) == 0 {
			return nil
		}
		self.visual = &visual_state{started_selecting: selecting != no_selection}
		x, y, ok := self.cursor_cell()
		if ok {
			self.visual.x, self.visual.y = x, y
		} else if pos, ok := self.view.CurrentMatchStart(); ok {
			for y, ri := range self.frame.Info {
				if ri.Line == pos.Line && ri.Row == pos.Row {
					self.visual.x, self.visual.y = pos.X-ri.X, y
				}
			}
		}
	}
	vs := self.visual
	if selecting != no_selection {
		vs.selecting = selecting
		vs.anchor, _ = self.text_pos_at(vs.x, vs.y)
	}
	return self.update_visual()
}

// Stop selecting, ending cursor mode if it was started by selecting
func (self *app) stop_selecting() {
	vs := self.visual
	if vs.started_selecting {
		self.visual = nil
	} else {
		vs.selecting = no_selection
	}
	self.clear_selection()
}

// Select from the anchor to the cursor, if selecting, scrolling to keep the cursor shown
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
	if !ok || vs.selecting == no_selection {
		return self.draw()
	}
	a, b := vs.anchor, cursor
	if b.before(a) {
		a, b = b, a
	}
	if vs.selecting == select_lines {
		var err error
		if a, _, err = self.view.LineBounds(a.Line); err != nil {
			return err
		}
		if _, b, err = self.view.LineBounds(b.Line); err != nil {
			return err
		}
	}
	self.select_cells(a, b)
	return self.draw()
}

// Move the cursor to the cell of the input, scrolling as little as needed to show it
func (self *app) move_cursor_to(pos TextPos) error {
	vs := self.visual
	find := func() (int, bool) {
		for y, ri := range self.frame.Info {
			if ri.Line == pos.Line && ri.Row == pos.Row {
				return y, true
			}
		}
		return 0, false
	}
	y, found := find()
	if !found && len(self.frame.Info) > 0 {
		first := self.frame.Info[0]
		below := first.Line < pos.Line || first.Line == pos.Line && first.Row < pos.Row
		// show the row at the top, or as near it as the end of the input allows
		if err := self.view.ScrollToLine(pos.Line); err != nil {
			return err
		}
		if err := self.view.ScrollBy(pos.Row); err != nil {
			return err
		}
		if err := self.draw(); err != nil {
			return err
		}
		if y, found = find(); found && below {
			// then at the bottom, as it is below the rows that were shown
			if err := self.view.ScrollBy(y - int(self.view.height) + 1); err != nil {
				return err
			}
			if err := self.draw(); err != nil {
				return err
			}
			y, found = find()
		}
	}
	if found {
		// update_visual() scrolls sideways to show it
		vs.x, vs.y = pos.X-self.frame.Info[y].X, y
	}
	return nil
}

// The kinds of words that motions move by: those of vim, made of letters,
// digits and some punctuation, or of other punctuation, or WORDs, which are
// made of any chars that are not blank
func word_class(text []byte, big bool) int {
	c := char_class(text)
	if big && c != 0 {
		return 1
	}
	return c
}

// The first cell of the first word that starts after from, or the last one
// that starts before it if not forward, or of the first char that ends a word
// after it if end is set, as for the w, b and e motions of vim, searching the
// rows shown. ok is false if there is none. A line can have words in
// different rows.
func (self *app) word_shown(from TextPos, forward, end, big bool) (pos TextPos, ok bool) {
	info := self.frame.Info
	var w *window
	var lt line_text
	// the line whose text lt is, and the row of the window shown first
	text_line, top := -1, 0
	class := func(j int) int { return word_class(lt.char_text(j), big) }
	at_boundary := func(j int) bool {
		c := class(j)
		if end {
			return c != 0 && (j+1 == len(lt.chars) || class(j+1) != c)
		}
		return c != 0 && (j == 0 || class(j-1) != c)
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
				return pos, false
			}
			top = row - y
		}
		for m := range lt.chars {
			j := m
			if !forward {
				j = len(lt.chars) - 1 - m
			}
			if c := lt.chars[j]; c.row == top+y && at_boundary(j) {
				pos = self.view.text_pos(w, text_line, c.row, c.x)
				if forward && from.before(pos) || !forward && pos.before(from) {
					return pos, true
				}
			}
		}
	}
	return pos, false
}

// Move the cursor to the start of the next word, or the previous one if not
// forward, or the end of the next one if end is set, scrolling to find it if
// it is not shown, a row at a time, as far as the height of the window
func (self *app) word_motion(forward, end, big bool) error {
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
		if pos, found := self.word_shown(from, forward, end, big); found {
			return self.move_cursor_to(pos)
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
	}
	return nil
}

// The first cell of the first char of the line of the cursor that is not
// blank, or of the last one, if last is set, or of the row of the cursor only,
// if in_row is set, ok is false if it has none
func (self *app) line_char(last, in_row bool) (pos TextPos, ok bool) {
	w, lt, line, row, _, ok := self.view.line_text_at(self.visual.y, 0)
	if !ok {
		return
	}
	for m := range lt.chars {
		j := m
		if last {
			j = len(lt.chars) - 1 - m
		}
		if c := lt.chars[j]; (!in_row || c.row == row) && char_class(lt.char_text(j)) != 0 {
			return self.view.text_pos(w, line, c.row, c.x), true
		}
	}
	return pos, false
}

// Move the cursor to the line, counting from zero, keeping the cell of the
// window it is in, if the line is shown
func (self *app) cursor_to_line(line int) error {
	if err := self.move_cursor_to(TextPos{Line: max(0, min(line, self.view.NumLines()-1))}); err != nil {
		return err
	}
	return self.cursor_to_char(false, false)
}

// Move the cursor to the first char of its line that is not blank, or the
// last one, see line_char()
func (self *app) cursor_to_char(last, in_row bool) error {
	if pos, ok := self.line_char(last, in_row); ok {
		return self.move_cursor_to(pos)
	}
	return nil
}

// Do the motion, then select to where it moved the cursor
func (self *app) do_visual(motion func() error) error {
	if err := motion(); err != nil {
		return err
	}
	return self.update_visual()
}

// Start selecting at the cursor, in the way, stop selecting, if selecting
// in that way, as v and V do in vim
func (self *app) toggle_selecting(kind selection_kind) error {
	vs := self.visual
	switch vs.selecting {
	case kind:
		self.stop_selecting()
		return self.draw()
	case no_selection:
		vs.anchor, _ = self.text_pos_at(vs.x, vs.y)
	}
	vs.selecting = kind
	return self.update_visual()
}

// Scroll by rows, keeping the cursor at the same cell of the input, as far as
// it stays shown, for ctrl+e and ctrl+y
func (self *app) scroll_keeping_cursor(rows int) error {
	n, err := self.view.ScrollRows(rows)
	if err == nil {
		self.visual.y -= n
		self.visual.y = max(0, min(self.visual.y, int(self.view.height)-1))
	}
	return err
}

// Scroll by rows, moving the cursor by them too, as far as the start or end,
// for ctrl+d, ctrl+f and so on
func (self *app) scroll_with_cursor(rows int) error {
	n, err := self.view.ScrollRows(rows)
	if err == nil {
		// what could not be scrolled, at the start or end, moves the cursor
		self.visual.y += rows - n
	}
	return err
}

// Copy the text of the line of the cursor, as Y does in vim
func (self *app) copy_line() error {
	first, last, ok := self.view.LineAt(self.visual.y)
	if !ok {
		return nil
	}
	self.select_cells(first, last)
	err := self.copy_selection()
	self.clear_selection()
	return err
}

// Keys in cursor mode, which are those of vim. Others are those of the pager,
// after which the cursor stays at the same cell of the window. The count
// typed before a key, see app.count, repeats motions, or is the line to go to.
func (self *app) on_visual_key_event(ev *loop.KeyEvent) (err error) {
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
	pending := vs.pending
	vs.pending = ""
	if pending != "" {
		switch {
		case pending == "g" && k("g"):
			line, _ := self.take_count()
			return self.do_visual(func() error { return self.cursor_to_line(max(1, line) - 1) })
		case pending == "y" && k("y"):
			self.take_count()
			return self.copy_line()
		}
		// an unknown command, as vim does, the second key is not used
		self.take_count()
		return nil
	}
	repeat := func(f func() error) error {
		n, _ := self.take_count()
		return self.do_visual(func() error {
			for range max(1, n) {
				if err := f(); err != nil {
					return err
				}
			}
			return nil
		})
	}
	page, half := max(1, int(self.view.height)-1), max(1, int(self.view.height)/2)
	switch {
	case k("esc"):
		if vs.selecting == no_selection {
			self.visual = nil
		} else {
			self.stop_selecting()
		}
		return self.draw()
	case k("ctrl+c", "q"):
		self.visual = nil
		self.clear_selection()
		return self.draw()
	case k("v"):
		return self.toggle_selecting(select_chars)
	case k("shift+v", "V"):
		return self.toggle_selecting(select_lines)
	case k("o"):
		if vs.selecting == no_selection {
			return nil
		}
		cursor, ok := self.text_pos_at(vs.x, vs.y)
		if !ok {
			return nil
		}
		return self.do_visual(func() error {
			anchor := vs.anchor
			vs.anchor = cursor
			return self.move_cursor_to(anchor)
		})
	case k("y", "enter") && vs.selecting != no_selection:
		started := vs.started_selecting
		if err = self.copy_selection(); err != nil {
			return err
		}
		if started {
			// the selection stays shown, until esc
			self.visual = nil
			return self.draw()
		}
		vs.selecting = no_selection
		self.clear_selection()
		return self.draw()
	case k("y"):
		vs.pending = "y"
		return nil
	case k("shift+y", "Y"):
		self.take_count()
		return self.copy_line()
	case k("h", "left", "backspace"):
		return repeat(func() error { vs.x--; return nil })
	case k("l", "right"):
		return repeat(func() error { vs.x++; return nil })
	case k("j", "down", "ctrl+n", "enter"):
		return repeat(func() error { vs.y++; return nil })
	case k("k", "up", "ctrl+p"):
		return repeat(func() error { vs.y--; return nil })
	case k("0", "home"):
		return self.do_visual(func() error {
			if y := vs.y; y < len(self.frame.Info) {
				return self.move_cursor_to(TextPos{Line: self.frame.Info[y].Line})
			}
			return nil
		})
	case k("^"):
		return self.do_visual(func() error { return self.cursor_to_char(false, false) })
	case k("$", "end"):
		return self.do_visual(func() error { return self.cursor_to_char(true, false) })
	case k("w"):
		return repeat(func() error { return self.word_motion(true, false, false) })
	case k("shift+w", "W"):
		return repeat(func() error { return self.word_motion(true, false, true) })
	case k("b"):
		return repeat(func() error { return self.word_motion(false, false, false) })
	case k("shift+b", "B"):
		return repeat(func() error { return self.word_motion(false, false, true) })
	case k("e"):
		return repeat(func() error { return self.word_motion(true, true, false) })
	case k("shift+e", "E"):
		return repeat(func() error { return self.word_motion(true, true, true) })
	case k("g"):
		vs.pending = "g"
		return nil
	case k("shift+g", "G"):
		line, has := self.take_count()
		return self.do_visual(func() error {
			if !has {
				line = self.view.NumLines()
			}
			return self.cursor_to_line(line - 1)
		})
	case k("shift+h", "H"):
		self.take_count()
		return self.do_visual(func() error { vs.y = 0; return self.cursor_to_char(false, true) })
	case k("shift+m", "M"):
		self.take_count()
		return self.do_visual(func() error { vs.y = (len(self.frame.Info) - 1) / 2; return self.cursor_to_char(false, true) })
	case k("shift+l", "L"):
		self.take_count()
		return self.do_visual(func() error { vs.y = len(self.frame.Info) - 1; return self.cursor_to_char(false, true) })
	case k("ctrl+e"):
		return repeat(func() error { return self.scroll_keeping_cursor(1) })
	case k("ctrl+y"):
		return repeat(func() error { return self.scroll_keeping_cursor(-1) })
	case k("ctrl+d"):
		return repeat(func() error { return self.scroll_with_cursor(half) })
	case k("ctrl+u"):
		return repeat(func() error { return self.scroll_with_cursor(-half) })
	case k("ctrl+f", "page_down"):
		return repeat(func() error { return self.scroll_with_cursor(page) })
	case k("ctrl+b", "page_up"):
		return repeat(func() error { return self.scroll_with_cursor(-page) })
	}
	ev.Handled = false
	return nil
}

// The cell of the window that the cursor of the screen the input came from
// is in, ok is false if it is not shown, see app.cursor_line
func (self *app) cursor_cell() (x, y int, ok bool) {
	if self.cursor_line < 0 {
		return
	}
	row, column := 0, self.cursor_column
	if self.view.wrap {
		row, column = column/int(self.view.columns), column%int(self.view.columns)
	}
	for i, ri := range self.frame.Info {
		if ri.Line == self.cursor_line && ri.Row == row && column >= ri.X && column < ri.X+int(self.view.columns) {
			return column - ri.X, i, true
		}
	}
	return
}
