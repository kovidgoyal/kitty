// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The sections of man pages, which scroll_to next-section and prev-section
// go to, and ]] and [[ in cursor mode, as in vim. The headings of sections
// start in the first column, and those of subsections are indented by three
// spaces, as in the outline of man pages of nvim. The text of the sections is
// indented more, by five columns or more.

// Whether the text of a line of a man page is the heading of a section or a
// subsection
func is_man_heading(text string) bool {
	t := strings.TrimLeft(text, " ")
	indent := len(text) - len(t)
	return t != "" && (indent == 0 || indent == 3)
}

// The line of the nth heading after the line, or before it, if not forward,
// or of the last heading there is in that direction, if there are fewer, -1
// if there are none. The first and last lines of a page are not headings, as
// they are its header and footer, which start in the first column too.
func (self *app) man_heading_line(line, n int, forward bool) (int, error) {
	num_lines := self.view.NumLines()
	found := func(text string, l int) bool { return l > 0 && l < num_lines-1 && is_man_heading(text) }
	ans := -1
	for range max(1, n) {
		m, err := scan_lines(self.src, num_lines, line+utils.IfElse(forward, 1, -1), forward, found)
		if err != nil {
			return -1, err
		}
		if m < 0 {
			break
		}
		ans, line = m, m
	}
	return ans, nil
}

// Scroll to show the heading of the nth section after the one at the top of
// the window, or before it, if not forward, at the top, see man_heading_line()
func (self *app) scroll_to_section(forward bool, n int) error {
	if !self.man.enabled {
		self.message = "Only man pages have sections, see --role=man"
		return nil
	}
	info := self.frame.Info
	if len(info) == 0 {
		return nil
	}
	line := info[0].Line
	if !forward && info[0].Row > 0 {
		// a heading wrapped into rows above the top goes to its first row
		line++
	}
	m, err := self.man_heading_line(line, n, forward)
	if err != nil {
		return err
	}
	if m < 0 {
		self.message = utils.IfElse(forward, "No next section", "No previous section")
		return nil
	}
	self.remember_position()
	return self.view.ScrollToLine(m)
}

// Move the cursor to the heading of the nth section after the line of the
// cursor, or before it, if not forward, as ]] and [[ do in vim, to the end or
// start of the text if there are no more, see man_heading_line()
func (self *app) section_motion(forward bool, n int) error {
	ri, ok := self.text_pos_at(self.visual.x, self.visual.y)
	if !ok {
		return nil
	}
	line, err := self.man_heading_line(ri.Line, n, forward)
	if err != nil {
		return err
	}
	switch {
	case line > -1:
		return self.move_cursor_to(TextPos{Line: line})
	case forward:
		if err = self.move_cursor_to(TextPos{Line: self.view.NumLines() - 1}); err != nil {
			return err
		}
		self.visual.motion = motion_to_end
		return nil
	}
	return self.move_cursor_to(TextPos{})
}
