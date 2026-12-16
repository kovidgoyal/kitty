// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// Copying the text a motion moves over, as y followed by a motion does in
// vim, such as yw, y$ or yiw. The text from the cursor is selected while the
// motion is done, which can take more keys, such as gg or fx, then copied.

// What text a motion moves over, as in vim
type motion_kind int

const (
	// the chars from the cursor up to and including the one it moved to
	motion_inclusive motion_kind = iota
	// the chars from the cursor up to the one it moved to, not including it
	motion_exclusive
	// the lines from the line of the cursor to the line it moved to
	motion_linewise
)

// Whether the key is one of the keys
func is_key(ev *loop.KeyEvent, keys ...string) bool {
	for _, key := range keys {
		if ev.MatchesPressOrRepeat(key) {
			return true
		}
	}
	return false
}

// The kind of the motion the key starts, see motion_kind
func motion_kind_of(ev *loop.KeyEvent) motion_kind {
	switch {
	case is_key(ev, "j", "k", "down", "up", "ctrl+n", "ctrl+p", "enter", "g", "shift+g", "G", "shift+h", "H", "shift+m", "M",
		"shift+l", "L", "ctrl+d", "ctrl+u", "ctrl+f", "ctrl+b", "page_down", "page_up", "ctrl+e", "ctrl+y"):
		return motion_linewise
	case is_key(ev, "w", "shift+w", "W", "b", "shift+b", "B", "h", "l", "left", "right", "backspace", "space", "0", "home",
		"^", "{", "}", "shift+f", "F", "shift+t", "T"):
		return motion_exclusive
	}
	return motion_inclusive
}

// Copy what the motion the key starts moves over, see motion_kind, after y.
// Keys that are not motions cancel it.
func (self *app) start_operator(ev *loop.KeyEvent) error {
	vs := self.visual
	if is_key(ev, "esc", "ctrl+c", "q", "v", "shift+v", "V", "o", "shift+y", "Y", "ctrl+v", "*", "#") {
		return nil
	}
	anchor, ok := self.text_pos_at(vs.x, vs.y)
	if !ok {
		return nil
	}
	kind := motion_kind_of(ev)
	vs.selecting, vs.anchor = select_chars, anchor
	if kind == motion_linewise {
		vs.selecting = select_lines
	}
	if err := self.visual_key(ev); err != nil {
		return err
	}
	vs.operator = &kind
	return self.after_operator_key(ev)
}

// Copy what the motion moved over, if it is done, or stop, if the key was
// not a motion, see start_operator()
func (self *app) after_operator_key(ev *loop.KeyEvent) error {
	vs := self.visual
	switch {
	case vs == nil || vs.operator == nil:
		return nil
	case !ev.Handled:
		self.cancel_operator()
		ev.Handled = true
		return self.draw()
	case vs.pending != "" || self.key_reader != nil:
		// more keys of the motion are to come
		return nil
	}
	return self.finish_operator()
}

// Stop copying, see start_operator()
func (self *app) cancel_operator() {
	vs := self.visual
	vs.operator, vs.selecting = nil, no_selection
	self.clear_selection()
}

// The cell before the cell, coming from from, the end of the line before,
// for the first cell of a line, as in vim
func (self *app) cell_before(pos TextPos) (TextPos, error) {
	switch {
	case pos.X > 0:
		return TextPos{pos.Line, pos.Row, pos.X - 1}, nil
	case pos.Row > 0:
		return TextPos{pos.Line, pos.Row - 1, math.MaxInt32}, nil
	}
	_, end, err := self.view.LineBounds(pos.Line - 1)
	return end, err
}

// Copy the text from where the motion started to the cursor, see
// start_operator(), leaving the cursor at its start
func (self *app) finish_operator() error {
	vs := self.visual
	kind := *vs.operator
	start := vs.anchor
	self.cancel_operator()
	cursor, ok := self.text_pos_at(vs.x, vs.y)
	if !ok {
		return self.draw()
	}
	a, b := start, cursor
	if b.before(a) {
		a, b = b, a
	}
	var err error
	switch kind {
	case motion_linewise:
		if a, _, err = self.view.LineBounds(a.Line); err != nil {
			return err
		}
		if _, b, err = self.view.LineBounds(b.Line); err != nil {
			return err
		}
	case motion_exclusive:
		if a == b {
			return self.draw()
		}
		if b, err = self.cell_before(b); err != nil {
			return err
		}
	}
	self.select_cells(a, b)
	err = self.copy_selection()
	self.clear_selection()
	if err != nil {
		return err
	}
	return self.do_visual(func() error { return self.move_cursor_to(first_pos(start, cursor)) })
}

// The position that is first
func first_pos(a, b TextPos) TextPos {
	if b.before(a) {
		return b
	}
	return a
}
