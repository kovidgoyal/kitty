// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// What is being typed in the status line
type prompt struct {
	// The char shown before the text, / for a search forward, ? for
	// backward and : for a line to go to, or s for the file to save to
	kind rune
	text []rune
}

// A jump to a match that waits for the search to find it
type pending_jump struct {
	// The match is the first one after from, before it if not forward
	from    Match
	forward bool
}

// Start typing in the status line
func (self *app) start_prompt(kind rune) error {
	self.prompt = &prompt{kind: kind}
	return self.draw()
}

// Keys while something is typed in the status line, the text typed is added by on_text()
func (self *app) on_prompt_key_event(ev *loop.KeyEvent) error {
	p := self.prompt
	ev.Handled = true
	switch {
	case ev.MatchesPressOrRepeat("esc") || ev.MatchesPressOrRepeat("ctrl+c"):
		self.prompt = nil
	case ev.MatchesPressOrRepeat("enter"):
		self.prompt = nil
		if len(p.text) > 0 {
			if err := self.apply_input_changes(); err != nil {
				return err
			}
			var err error
			switch p.kind {
			case ':':
				err = self.goto_position(string(p.text))
			case 's':
				err = self.save(string(p.text))
			default:
				err = self.start_search(string(p.text), p.kind == '/')
			}
			if err != nil {
				return err
			}
		}
	case ev.MatchesPressOrRepeat("backspace"):
		if len(p.text) == 0 {
			self.prompt = nil
		} else {
			p.text = p.text[:len(p.text)-1]
		}
	case ev.MatchesPressOrRepeat("ctrl+r") && p.is_search():
		self.regex = !self.regex
	default:
		ev.Handled = false
		return nil
	}
	return self.draw()
}

// Text that was typed or pasted, which is added to the prompt, if any
func (self *app) on_text(text string, from_key_event, in_bracketed_paste bool) error {
	if self.prompt == nil {
		return nil
	}
	// a newline or other control char would mess up the status line
	self.prompt.text = append(self.prompt.text, []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text))...)
	return self.draw()
}

// Whether the text typed is a search
func (p *prompt) is_search() bool { return p.kind == '/' || p.kind == '?' }

// The text of the prompt, for the status line
func (self *app) prompt_text() string {
	p := self.prompt
	ans := string(p.kind)
	switch {
	case p.kind == 's':
		ans = "Save to: "
	case self.regex && p.is_search():
		ans = "[regex] " + ans
	}
	return ans + string(p.text) + "█"
}

// Go to the line number, counting from one, or the percentage of the input, that was typed
func (self *app) goto_position(text string) error {
	text = strings.TrimSpace(text)
	percent := strings.HasSuffix(text, "%")
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(text, "%")))
	switch {
	case err != nil || n < 0:
		self.message = "Not a line number: " + text
		return nil
	case percent:
		return self.view.ScrollToLine(self.view.NumLines() * min(n, 100) / 100)
	default:
		return self.view.ScrollToLine(max(1, n) - 1)
	}
}

// Set the style of a cell to the colors
func colors_style(fg, bg style.RGBA) func(*vt.CellStyle) {
	f, b := vt.RGBColor(fg.Red, fg.Green, fg.Blue), vt.RGBColor(bg.Red, bg.Green, bg.Blue)
	return func(st *vt.CellStyle) { st.Fg, st.Bg = f, b }
}

// Stop the current search, if any, and remove its highlights
func (self *app) clear_search() {
	if s := self.search.Swap(nil); s != nil {
		s.Cancel()
	}
	self.view.SetSearch(nil, nil, nil)
	self.jump = nil
}

// Search for the query, and go to the first match after the top of the rows
// shown, or before their bottom if not forward
func (self *app) start_search(query string, forward bool) error {
	s, err := NewSearch(self.src, query, self.regex)
	if err != nil {
		self.message = err.Error()
		return nil
	}
	self.clear_search()
	self.search_forward = forward
	self.search.Store(s)
	c := self.conf
	self.view.SetSearch(s, colors_style(c.Search_fg, c.Search_bg), colors_style(c.Current_match_fg, c.Current_match_bg))
	go s.run(self.input_done.Load, func() { self.lp.WakeupMainThread() })
	return self.jump_from_view(forward)
}

// Go to the first match after the top of the rows shown, or before their
// bottom if not forward, or after or before the match that was gone to, if
// it is still shown, see View.SearchFrom()
func (self *app) jump_from_view(forward bool) error {
	from, err := self.view.SearchFrom(forward)
	if err != nil {
		return err
	}
	self.jump = &pending_jump{from: from, forward: forward}
	return self.do_jump()
}

// Go to the next match of the search, in its direction, or the other one if
// reverse is set, from the match that was gone to if it is still shown,
// otherwise from the rows shown, see View.SearchFrom()
func (self *app) next_match(reverse bool) error {
	s := self.search.Load()
	if s == nil {
		self.message = "No previous search"
		return nil
	}
	return self.jump_from_view(self.search_forward != reverse)
}

// Go to the match the jump waits for, if the search has found it
func (self *app) do_jump() error {
	s, j := self.search.Load(), self.jump
	if s == nil || j == nil {
		return nil
	}
	m, found := s.next(j.from, j.forward)
	if !found {
		if s.is_done() {
			self.jump = nil
			if err := s.failure(); err != nil {
				self.message = err.Error()
			} else {
				self.message = "Pattern not found: " + s.Query
			}
		}
		return nil
	}
	self.jump = nil
	// tell that the search went on from the other end, as less and vim do
	if c := compare_matches(m, j.from); j.forward && c <= 0 {
		self.message = "wrapped to the top"
	} else if !j.forward && c >= 0 {
		self.message = "wrapped to the bottom"
	}
	return self.view.ShowMatch(m)
}

// A description of the search, for the status line
func (self *app) search_status() string {
	s := self.search.Load()
	if s == nil {
		return ""
	}
	var current *Match
	if self.view.has_current {
		current = &self.view.current
	}
	return fmt.Sprintf("[%s: %s]", s.Query, s.status(current))
}
