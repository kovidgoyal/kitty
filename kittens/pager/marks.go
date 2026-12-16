// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"unicode"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Marks, as in less: m followed by a letter marks the position of the view
// with it, ' followed by the letter goes back to it. ' followed by ' goes back
// to where the view was before the last jump, such as to a match or a line.

// What the next key pressed is read by, see app.read_key()
type key_reader struct {
	// Shown in the status line while the key is waited for
	prompt string
	// Called with the text of the key
	read func(text string) error
}

// Where the view is, see View.line
type view_position struct{ line, col, x int }

// Where the view is in the input
func (self *View) Position() view_position { return view_position{self.line, self.col, self.x} }

// Show the input from the position
func (self *View) SetPosition(p view_position) error {
	self.line, self.col, self.x = p.line, p.col, p.x
	return self.clamp()
}

// Remember where the view is, before a jump, for ”
func (self *app) remember_position() {
	p := self.view.Position()
	self.last_position = &p
}

// Read the next key that is pressed, which can be any key that types text,
// with the prompt shown in the status line
func (self *app) read_key(prompt string, read func(text string) error) error {
	self.key_reader = &key_reader{prompt: prompt, read: read}
	return self.draw()
}

// A key pressed while it is read, see read_key(), other keys cancel the reading
func (self *app) on_read_key(ev *loop.KeyEvent) error {
	if ev.Type == loop.RELEASE || is_modifier_key(ev) {
		return nil
	}
	ev.Handled = true
	r := self.key_reader
	self.key_reader = nil
	if ev.Text != "" {
		if err := r.read(ev.Text); err != nil {
			return err
		}
	}
	return self.draw()
}

// Whether the text of a key is the letter of a mark, as in less
func is_mark_letter(name string) bool {
	r := []rune(name)
	return len(r) == 1 && unicode.IsLetter(r[0])
}

// Mark the position of the view with the text of the key, see read_key()
func (self *app) set_mark(name string) error {
	if !is_mark_letter(name) {
		self.message = "Marks are letters, not: " + name
		return nil
	}
	if self.marks == nil {
		self.marks = map[string]view_position{}
	}
	self.marks[name] = self.view.Position()
	return nil
}

// Go to the position marked with the text of the key, see set_mark(), or
// back to where the view was before the last jump, for ', or to the start or
// end of the input, for ^ and $
func (self *app) goto_mark(name string) error {
	previous := self.last_position
	self.remember_position()
	switch name {
	case "'":
		if previous == nil {
			return self.view.ScrollToStart()
		}
		return self.view.SetPosition(*previous)
	case "^":
		return self.view.ScrollToStart()
	case "$":
		return self.view.ScrollToEnd()
	}
	if p, ok := self.marks[name]; ok {
		return self.view.SetPosition(p)
	}
	self.last_position = previous
	self.message = utils.IfElse(is_mark_letter(name), "Mark not set: ", "Marks are letters, not: ") + name
	return nil
}
