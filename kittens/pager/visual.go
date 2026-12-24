// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"sort"

	"github.com/kovidgoyal/kitty/tools/utils"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// How text is selected in cursor mode, from the anchor to the cursor
type selection_kind int

const (
	no_selection selection_kind = iota
	select_chars
	select_lines
	// a block of the columns from the anchor to the cursor, of the rows
	// from the anchor to the cursor, as ctrl+v selects in vim
	select_block
)

// How the last key moved the cursor, which is how its desired column, see
// visual_state.want, changes
type cursor_motion int

const (
	// the desired column is where the cursor moved to
	motion_sideways cursor_motion = iota
	// the cursor moves to the desired column of the row it moved to
	motion_vertical
	// the desired column is the end of rows, as after $ in vim
	motion_to_end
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
	// The column the cursor goes to in the rows it moves to, or the last
	// char of a row, if the row ends before it, as the curswant of vim. The
	// column is that of TextPos.
	want   int
	motion cursor_motion
	// The last find in the line, by f, F, t or T, which ; and , repeat
	last_find line_find
	// The kind of motion whose text is copied when it is done, see operator.go
	operator *motion_kind
}

// A find of a char in the line of the cursor, see find_in_line()
type line_find struct {
	text            string
	forward, before bool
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

// Select from the anchor to the cursor, if selecting, scrolling to keep the
// cursor shown, and keep the desired column of the cursor, see visual_state.want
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
	motion := vs.motion
	vs.motion = motion_sideways
	if motion != motion_sideways && vs.y < len(self.frame.Info) {
		if motion == motion_to_end {
			vs.want = math.MaxInt32
		}
		vs.x = self.column_in_row(vs.y, vs.want) - self.frame.Info[vs.y].X
	}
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
	vs.x = max(0, min(vs.x, int(self.view.columns)-1))
	cursor, ok := self.text_pos_at(vs.x, vs.y)
	if ok && motion == motion_sideways {
		vs.want = cursor.X
	}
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
	if vs.selecting == select_block {
		self.block = &block_selection{first: a, last: b, left: min(vs.anchor.X, cursor.X), right: max(vs.anchor.X, cursor.X)}
	}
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

// The column, as that of TextPos, of the row shown at y, that is the column,
// or the first column of the last char of the row, if the row ends before it,
// 0 if the row is empty
func (self *app) column_in_row(y, column int) int {
	w, lt, line, row, _, ok := self.view.line_text_at(y, 0)
	if !ok {
		return 0
	}
	// the chars after the row
	i := sort.Search(len(lt.chars), func(i int) bool { return lt.chars[i].row > row })
	if i == 0 || lt.chars[i-1].row != row {
		return 0
	}
	return min(column, self.view.text_pos(w, line, row, lt.chars[i-1].x).X)
}

// The chars of the line of the cursor, as far as the window has them, and
// the char the cursor is in, see cursor_text()
type cursor_text struct {
	w    *window
	lt   line_text
	line int
	// the index of the char the cursor is in, or of the last char before
	// it, -1 if there is none
	i int
	// whether the cursor is in the char i, not in blank cells after it
	in bool
}

// The chars of the line of the cursor, ok is false if it is not on a line
func (self *app) cursor_text() (ct cursor_text, ok bool) {
	vs := self.visual
	var row int
	var wx uint
	if ct.w, ct.lt, ct.line, row, wx, ok = self.view.line_text_at(vs.y, vs.x); !ok {
		return
	}
	chars := ct.lt.chars
	ct.i = sort.Search(len(chars), func(i int) bool { return chars[i].row > row || chars[i].row == row && chars[i].x > wx }) - 1
	ct.in = ct.i > -1 && chars[ct.i].row == row && wx < chars[ct.i].x+chars[ct.i].width
	return ct, true
}

// The first cell of the char i of the line of the cursor
func (self *app) char_pos(ct *cursor_text, i int) TextPos {
	c := ct.lt.chars[i]
	return self.view.text_pos(ct.w, ct.line, c.row, c.x)
}

// Move the cursor to the next char of its line, or the previous one, if not
// forward, if it has one, as l and h do in vim
func (self *app) cursor_to_next_char(forward bool) error {
	ct, ok := self.cursor_text()
	if !ok || ct.i < 0 {
		return nil
	}
	i := ct.i
	switch {
	case forward && ct.in:
		i++
	case !forward && ct.in:
		i--
	}
	if !forward && !ct.in || i >= 0 && i < len(ct.lt.chars) && i != ct.i {
		return self.move_cursor_to(self.char_pos(&ct, i))
	}
	return nil
}

// Move the cursor to the nth char after it in its line that is the text, or
// before it, if not forward, or to the char before that, coming from the
// cursor, if before is set, as f, F, t and T do in vim. When repeating, as ;
// and , do, a char next to the cursor is skipped, if before is set, so that
// the cursor moves.
func (self *app) find_in_line(f line_find, n int, repeating bool) error {
	ct, ok := self.cursor_text()
	if !ok {
		return nil
	}
	step := utils.IfElse(f.forward, 1, -1)
	// the char after the cursor, or before it, which is ct.i if the cursor
	// is in blank cells after it
	start := ct.i + 1
	if !f.forward {
		start = utils.IfElse(ct.in, ct.i-1, ct.i)
	}
	if f.before && repeating {
		start += step
	}
	for j := start; j >= 0 && j < len(ct.lt.chars); j += step {
		if string(ct.lt.char_text(j)) == f.text {
			if n--; n < 1 {
				return self.move_cursor_to(self.char_pos(&ct, utils.IfElse(f.before, j-step, j)))
			}
		}
	}
	return nil
}

// Move the cursor to the bracket that matches the first one in its line from
// the cursor, as % does in vim
func (self *app) cursor_to_matching_bracket() error {
	ct, ok := self.cursor_text()
	if !ok {
		return nil
	}
	for j := utils.IfElse(ct.in, ct.i, ct.i+1); j < len(ct.lt.chars); j++ {
		t := ct.lt.char_text(j)
		if len(t) != 1 {
			continue
		}
		if open, closing, forward, is_bracket := bracket_pair(t[0]); is_bracket {
			line, offset, err := self.bracket_match(ct.line, string(ct.lt.text), ct.lt.chars[j].offset, open, closing, forward)
			if err != nil || line < 0 {
				return err
			}
			return self.cursor_to_offset(line, offset)
		}
	}
	return nil
}

// Move the cursor to the char at the offset in the text of the line, see
// line_text, scrolling to the line if the window does not have it from its
// start, or to the start of the line, if it then does not
func (self *app) cursor_to_offset(line, offset int) error {
	for attempt := range 2 {
		w, _, err := self.view.parse_shown()
		if err != nil {
			return err
		}
		var lt line_text
		if w.line_text(line, &lt) {
			if i := sort.Search(len(lt.chars), func(i int) bool { return lt.chars[i].offset >= offset }); i < len(lt.chars) {
				c := lt.chars[i]
				return self.move_cursor_to(self.view.text_pos(w, line, c.row, c.x))
			}
		}
		if err := self.move_cursor_to(TextPos{Line: line}); err != nil || attempt > 0 {
			return err
		}
		if err := self.draw(); err != nil {
			return err
		}
	}
	return nil
}

// Move the cursor to the empty line after the paragraph of its line, or the
// next paragraph, if its line is empty, or before it, if not forward, as }
// and { do in vim, or to the end of the last line, or the start of the
// first, if there is none
func (self *app) paragraph_motion(forward bool) error {
	ri, ok := self.text_pos_at(self.visual.x, self.visual.y)
	if !ok {
		return nil
	}
	n := self.view.NumLines()
	empty := false
	// the first line that is not empty, from the line of the cursor, then
	// the first empty line from it
	found := func(text string, _ int) bool { return (text == "") == empty }
	line, err := scan_lines(self.src, n, ri.Line, forward, found)
	if err != nil {
		return err
	}
	if line > -1 {
		empty = true
		if line, err = scan_lines(self.src, n, line, forward, found); err != nil {
			return err
		}
	}
	switch {
	case line > -1:
		return self.move_cursor_to(TextPos{Line: line})
	case forward:
		if err = self.move_cursor_to(TextPos{Line: n - 1}); err != nil {
			return err
		}
		self.visual.motion = motion_to_end
		return nil
	}
	return self.move_cursor_to(TextPos{})
}

// The word the cursor is in, or the next one in its line, preferring words
// of letters and digits, see char_class(), with its line and the offset of
// its first char in the text of the line, as * and # find, ok is false if
// there is none
func (self *app) cursor_word() (word string, line, offset int, ok bool) {
	ct, ok := self.cursor_text()
	if !ok {
		return
	}
	chars := ct.lt.chars
	class := func(j int) int { return char_class(ct.lt.char_text(j)) }
	for _, want := range []int{1, 2} {
		for j := utils.IfElse(ct.in, ct.i, ct.i+1); j < len(chars); j++ {
			if class(j) != want {
				continue
			}
			first, last := j, j
			for first > 0 && class(first-1) == want {
				first--
			}
			for last+1 < len(chars) && class(last+1) == want {
				last++
			}
			end := len(ct.lt.text)
			if last+1 < len(chars) {
				end = chars[last+1].offset
			}
			return string(ct.lt.text[chars[first].offset:end]), ct.line, chars[first].offset, true
		}
	}
	return "", 0, 0, false
}

// The first and last chars of the word the cursor is in, or the blanks, or
// WORD, if big is set, with the blanks after it, or before it, if there are
// none after it, or the word after the blanks, if around is set, as the
// text objects iw, aw, iW and aW of vim select, ok is false if the cursor
// is not in a char
func (self *app) word_object(around, big bool) (ct cursor_text, first, last int, ok bool) {
	if ct, ok = self.cursor_text(); !ok || !ct.in {
		return ct, 0, 0, false
	}
	n := len(ct.lt.chars)
	class := func(j int) int { return word_class(ct.lt.char_text(j), big) }
	// the chars from j of the class of the char j, after it, or before it, if not forward
	extend := func(j int, forward bool) int {
		c, step := class(j), utils.IfElse(forward, 1, -1)
		for j+step >= 0 && j+step < n && class(j+step) == c {
			j += step
		}
		return j
	}
	first, last = extend(ct.i, false), extend(ct.i, true)
	if around {
		switch {
		case last+1 < n && (class(ct.i) == 0 || class(last+1) == 0):
			last = extend(last+1, true)
		case first > 0 && class(first-1) == 0:
			first = extend(first-1, false)
		}
	}
	return ct, first, last, true
}

// Select the text object of words, see word_object()
func (self *app) select_word_object(around, big bool) error {
	ct, first, last, ok := self.word_object(around, big)
	if !ok {
		return nil
	}
	vs := self.visual
	vs.selecting, vs.anchor = select_chars, self.char_pos(&ct, first)
	return self.move_cursor_to(self.char_pos(&ct, last))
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
	if vs.operator != nil && vs.pending == "" {
		// the motion to copy the text of was not done, as for f followed
		// by a key that types no text
		self.cancel_operator()
	}
	copying := vs.operator != nil
	if err = self.visual_key(ev); err != nil || !copying {
		return err
	}
	return self.after_operator_key(ev)
}

// A key in cursor mode, see on_visual_key_event()
func (self *app) visual_key(ev *loop.KeyEvent) (err error) {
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
		case pending == "g" && k("_"):
			// the last char that is not blank, of the line of the count
			n, _ := self.take_count()
			if vs.operator != nil {
				*vs.operator, vs.selecting = motion_inclusive, select_chars
			}
			return self.do_visual(func() error {
				if n > 1 {
					vs.y += n - 1
					if err := self.update_visual(); err != nil {
						return err
					}
				}
				return self.cursor_to_char(true, false)
			})
		case (pending == "i" || pending == "a") && k("w", "shift+w", "W"):
			self.take_count()
			return self.do_visual(func() error { return self.select_word_object(pending == "a", !k("w")) })
		case pending == "]" && k("]"), pending == "[" && k("["):
			n, _ := self.take_count()
			return self.do_visual(func() error { return self.section_motion(pending == "]", n) })
		case pending == "y" && k("y"):
			self.take_count()
			return self.copy_line()
		case pending == "y":
			return self.start_operator(ev)
		}
		// an unknown command, as vim does, the second key is not used
		self.take_count()
		if vs.operator != nil {
			self.cancel_operator()
			return self.draw()
		}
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
	vertical := func(f func() error) error {
		vs.motion = motion_vertical
		return repeat(f)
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
	case k("ctrl+v"):
		return self.toggle_selecting(select_block)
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
		return repeat(func() error { return self.cursor_to_next_char(false) })
	case k("l", "right", "space"):
		return repeat(func() error { return self.cursor_to_next_char(true) })
	case k("j", "down", "ctrl+n", "enter"):
		return vertical(func() error { vs.y++; return nil })
	case k("k", "up", "ctrl+p"):
		return vertical(func() error { vs.y--; return nil })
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
		// the end of the line, of the count of lines, as in vim
		n, _ := self.take_count()
		vs.y += max(1, n) - 1
		if err := self.update_visual(); err != nil {
			return err
		}
		if ct, ok := self.cursor_text(); ok && len(ct.lt.chars) > 0 {
			if err := self.move_cursor_to(self.char_pos(&ct, len(ct.lt.chars)-1)); err != nil {
				return err
			}
		}
		vs.motion = motion_to_end
		return self.update_visual()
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
	case k("i", "a") && vs.selecting != no_selection:
		vs.pending = ev.Key
		return nil
	case k("f", "shift+f", "F", "t", "shift+t", "T"):
		n, _ := self.take_count()
		f := line_find{forward: k("f", "t"), before: k("t", "shift+t", "T")}
		return self.read_key(utils.IfElse(ev.Text != "", ev.Text, ev.Key), func(text string) error {
			f.text = text
			vs.last_find = f
			before := [2]int{vs.x, vs.y}
			if err := self.do_visual(func() error { return self.find_in_line(f, max(1, n), false) }); err != nil || vs.operator == nil {
				return err
			}
			if before == [2]int{vs.x, vs.y} {
				// the char was not found, so nothing is copied, as in vim
				self.cancel_operator()
				return self.draw()
			}
			return self.finish_operator()
		})
	case k("shift+k", "K", "ctrl+]"):
		self.take_count()
		return self.open_at_cursor(ev.Serial)
	case k("*", "#"):
		n, _ := self.take_count()
		word, line, offset, found := self.cursor_word()
		if !found {
			self.message = "No word under the cursor"
			return self.draw()
		}
		return self.search_word(word, line, offset, k("*"), n)
	case k("]", "[") && self.man.enabled:
		// ]] and [[ go to the sections of man pages, see man_sections.go,
		// otherwise ] and [ go to the matching bracket, as in normal mode
		vs.pending = utils.IfElse(k("]"), "]", "[")
		return nil
	case k("}"):
		return repeat(func() error { return self.paragraph_motion(true) })
	case k("{"):
		return repeat(func() error { return self.paragraph_motion(false) })
	case k("%"):
		// a count is the percentage of the lines to go to, as in vim
		if n, has := self.take_count(); has {
			return self.do_visual(func() error { return self.cursor_to_line((n*self.view.NumLines()+99)/100 - 1) })
		}
		return self.do_visual(self.cursor_to_matching_bracket)
	case k(";", ","):
		n, _ := self.take_count()
		f := vs.last_find
		if f.text == "" {
			return nil
		}
		f.forward = f.forward == k(";")
		return self.do_visual(func() error { return self.find_in_line(f, max(1, n), true) })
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
		return vertical(func() error { return self.scroll_keeping_cursor(1) })
	case k("ctrl+y"):
		return vertical(func() error { return self.scroll_keeping_cursor(-1) })
	case k("ctrl+d"):
		return vertical(func() error { return self.scroll_with_cursor(half) })
	case k("ctrl+u"):
		return vertical(func() error { return self.scroll_with_cursor(-half) })
	case k("ctrl+f", "page_down"):
		return vertical(func() error { return self.scroll_with_cursor(page) })
	case k("ctrl+b", "page_up"):
		return vertical(func() error { return self.scroll_with_cursor(-page) })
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
