// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Matching brackets, as { } ( ) [ ] do in less: { goes to the } that matches
// the first { of the top line shown, showing it in the bottom line, and }
// goes to the { that matches the first } of the bottom line, showing it in
// the top line. A count is the bracket of the line, counting from one.

// The number of lines read at a time to find a matching bracket
const bracket_batch = 256

// The pairs of brackets, by the open one
var bracket_pairs = map[byte]byte{'{': '}', '(': ')', '[': ']'}

// The pair of brackets the char is in, and whether it is the open one, ok is
// false if it is not a bracket
func bracket_pair(c byte) (open, closing byte, is_open, ok bool) {
	if closing, is_open = bracket_pairs[c]; is_open {
		return c, closing, true, true
	}
	for o, cl := range bracket_pairs {
		if cl == c {
			return o, c, false, true
		}
	}
	return 0, 0, false, false
}

// The line of the bracket that matches the nth bracket of the line, counting
// from one, an open bracket if forward, otherwise a closing one, -1 if there is none
func (self *app) matching_bracket_line(line, n int, open, closing byte, forward bool) (int, error) {
	texts, err := line_texts(self.src, line, line)
	if err != nil || len(texts) == 0 {
		return -1, err
	}
	bracket := utils.IfElse(forward, open, closing)
	text := texts[0]
	// the index of the nth bracket in the text
	pos := -1
	for range max(1, n) {
		idx := strings.IndexByte(text[pos+1:], bracket)
		if idx < 0 {
			return -1, nil
		}
		pos += idx + 1
	}
	m, _, err := self.bracket_match(line, text, pos, open, closing, forward)
	return m, err
}

// The line and the offset in its text of the bracket that matches the one at
// pos of the text of the line, an open one if forward, otherwise a closing
// one, -1 if there is none. The texts of other lines are those of line_texts().
func (self *app) bracket_match(line int, text string, pos int, open, closing byte, forward bool) (int, int, error) {
	// how deep the text after the bracket is nested, and the step through
	// the text, which is also the change of depth for an open bracket
	depth, step := 0, utils.IfElse(forward, 1, -1)
	// the offset of the bracket that matches, if it is in the text of the line l
	scan := func(text string, l int) int {
		i := utils.IfElse(forward, 0, len(text)-1)
		if l == line {
			i = pos
		}
		for ; i >= 0 && i < len(text); i += step {
			switch text[i] {
			case open:
				depth += step
			case closing:
				depth -= step
			}
			if depth == 0 {
				return i
			}
		}
		return -1
	}
	if i := scan(text, line); i > -1 {
		return line, i, nil
	}
	num_lines := self.view.NumLines()
	for start := line; ; {
		first, last := start+1, start+bracket_batch
		if !forward {
			first, last = start-bracket_batch, start-1
		}
		first, last = max(0, first), min(last, num_lines-1)
		if first > last {
			return -1, -1, nil
		}
		texts, err := line_texts(self.src, first, last)
		if err != nil {
			return -1, -1, err
		}
		for k := range texts {
			i := k
			if !forward {
				i = len(texts) - 1 - k
			}
			if j := scan(texts[i], first+i); j > -1 {
				return first + i, j, nil
			}
		}
		start = utils.IfElse(forward, last, first)
	}
}

// Go to the bracket that matches the nth one of the top line shown, the open
// one, or that of the bottom line, if bracket is a closing one
func (self *app) match_bracket(bracket byte, n int) error {
	info := self.frame.Info
	if len(info) == 0 {
		return nil
	}
	open, closing, forward, _ := bracket_pair(bracket)
	line := utils.IfElse(forward, info[0].Line, info[len(info)-1].Line)
	m, err := self.matching_bracket_line(line, n, open, closing, forward)
	if err != nil {
		return err
	}
	if m < 0 {
		self.message = "No matching bracket"
		return nil
	}
	self.remember_position()
	if err = self.view.ScrollToLine(m); err != nil || !forward {
		return err
	}
	// the line of the matching bracket is at the bottom, it can be below the
	// top, at the end of the text
	frame, err := self.view.Render()
	if err != nil {
		return err
	}
	last := 0
	for y, ri := range frame.Info {
		if ri.Line == m {
			last = y
		}
	}
	return self.view.ScrollBy(last - (int(self.view.height) - 1))
}
