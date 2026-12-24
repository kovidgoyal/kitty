// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"strings"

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

// The kinds of the motions of cursor mode, by their actions, others are not
// motions
var motion_kinds = map[string]motion_kind{
	"cursor_move up": motion_linewise, "cursor_move down": motion_linewise,
	"cursor_move left": motion_exclusive, "cursor_move right": motion_exclusive,
	"cursor_word next": motion_exclusive, "cursor_word next big": motion_exclusive,
	"cursor_word previous": motion_exclusive, "cursor_word previous big": motion_exclusive,
	"cursor_word end": motion_inclusive, "cursor_word end big": motion_inclusive,
	"cursor_line start": motion_exclusive, "cursor_line first-char": motion_exclusive,
	"cursor_line end": motion_inclusive, "cursor_line last-char": motion_inclusive,
	"cursor_goto first-line": motion_linewise, "cursor_goto last-line": motion_linewise,
	"cursor_window top": motion_linewise, "cursor_window middle": motion_linewise, "cursor_window bottom": motion_linewise,
	"cursor_scroll line-down": motion_linewise, "cursor_scroll line-up": motion_linewise,
	"cursor_scroll half-page-down": motion_linewise, "cursor_scroll half-page-up": motion_linewise,
	"cursor_scroll page-down": motion_linewise, "cursor_scroll page-up": motion_linewise,
	"cursor_paragraph next": motion_exclusive, "cursor_paragraph previous": motion_exclusive,
	"cursor_section next": motion_inclusive, "cursor_section previous": motion_inclusive,
	"cursor_percent":      motion_inclusive,
	"cursor_find forward": motion_inclusive, "cursor_find backward": motion_exclusive,
	"cursor_find till-forward": motion_inclusive, "cursor_find till-backward": motion_exclusive,
	"cursor_repeat_find same": motion_inclusive, "cursor_repeat_find reverse": motion_inclusive,
	"cursor_select_word inner": motion_inclusive, "cursor_select_word inner big": motion_inclusive,
	"cursor_select_word outer": motion_inclusive, "cursor_select_word outer big": motion_inclusive,
}

// Copy what the motion moves over, see motion_kind, after y. Actions that are
// not motions cancel it.
func (self *app) start_operator(action string, ev *loop.KeyEvent) error {
	vs := self.visual
	// enter copies a selection, which there is not yet
	if action == "cursor_copy_or_down" {
		action = "cursor_move down"
	}
	kind, is_motion := motion_kinds[action]
	anchor, ok := self.text_pos_at(vs.x, vs.y)
	if !is_motion || !ok {
		self.take_count()
		return self.draw()
	}
	vs.selecting, vs.anchor = select_chars, anchor
	if kind == motion_linewise {
		vs.selecting = select_lines
	}
	vs.operator = &kind
	name, args, _ := strings.Cut(action, " ")
	if err := self.cursor_action(name, args, ev); err != nil {
		return err
	}
	// a find copies once its char is typed
	if self.visual == nil || vs.operator == nil || self.key_reader != nil {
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
