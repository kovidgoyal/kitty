// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// The chars that the labels of hyperlinks are made of
const hint_alphabet = "asdfghjklqwertyuiopzxcvbnm"

// A hyperlink that was shown, and the label typed to open it
type hint struct {
	label, url string
	// The text of the link where it is first shown
	text string
	// Where the label is drawn, the first cell of the link in the window of
	// the terminal, if the link is still shown, see place_hints()
	x, y  int
	shown bool
}

// Choosing a hyperlink to open with the keyboard
type hint_state struct {
	hints []hint
	typed string
}

// Labels for n hyperlinks, all of the same length, one char if there are few enough
func hint_labels(n int) []string {
	ans := make([]string, 0, n)
	size := len(hint_alphabet)
	for i := range n {
		if n <= size {
			ans = append(ans, string(hint_alphabet[i]))
		} else {
			ans = append(ans, string(hint_alphabet[(i/size)%size])+string(hint_alphabet[i%size]))
		}
	}
	return ans
}

// Label the hyperlinks that are shown, a hyperlink that is in more than one place has one label
func (self *app) start_hints() error {
	var hints []hint
	seen := map[string]bool{}
	for _, info := range self.frame.Info {
		for _, l := range info.links {
			if !seen[l.url] {
				seen[l.url] = true
				hints = append(hints, hint{url: l.url, text: l.text})
			}
		}
	}
	if len(hints) == 0 {
		self.message = "No hyperlinks are shown"
		return self.draw()
	}
	// more than two chars of labels are not needed for the hyperlinks of a screen
	hints = hints[:min(len(hints), len(hint_alphabet)*len(hint_alphabet))]
	for i, label := range hint_labels(len(hints)) {
		hints[i].label = label
	}
	self.hints = &hint_state{hints: hints}
	return self.draw()
}

// Put the labels at the first cells of their hyperlinks in the rows shown,
// which change as the view scrolls, while choosing one. The hyperlinks that
// are not shown any more are not labelled, and cannot be chosen.
func (self *app) place_hints() {
	if self.hints == nil {
		return
	}
	type cell struct{ x, y int }
	first := map[string]cell{}
	for y, info := range self.frame.Info {
		for _, l := range info.links {
			if _, found := first[l.url]; !found {
				first[l.url] = cell{int(l.first), y}
			}
		}
	}
	for i := range self.hints.hints {
		h := &self.hints.hints[i]
		var c cell
		c, h.shown = first[h.url]
		// the label is drawn in the window, even if the link is at its right edge
		h.x, h.y = max(0, min(c.x, int(self.text_columns())-len(h.label))), c.y
	}
}

// Add a char to the label typed, opening the hyperlink once its label is
// complete, in response to the key event with the serial
func (self *app) type_hint_char(ch string, serial uint32) error {
	hs := self.hints
	hs.typed += ch
	var matching []hint
	for _, h := range hs.hints {
		if h.shown && strings.HasPrefix(h.label, hs.typed) {
			matching = append(matching, h)
		}
	}
	switch {
	case len(matching) == 0:
		self.hints = nil
		self.message = "No hyperlink has that label"
	case len(matching) == 1 && matching[0].label == hs.typed:
		self.hints = nil
		if msg, err := self.open_url(matching[0].url, matching[0].text, serial); err != nil {
			self.message = err.Error()
		} else {
			self.message = msg
		}
	}
	return self.draw()
}

// Keys while choosing a hyperlink
func (self *app) on_hints_key_event(ev *loop.KeyEvent) error {
	if ev.Type == loop.RELEASE {
		return nil
	}
	ev.Handled = true
	switch {
	case ev.MatchesPressOrRepeat("esc") || ev.MatchesPressOrRepeat("ctrl+c"):
		self.hints = nil
		return self.draw()
	case ev.MatchesPressOrRepeat("backspace"):
		if self.hints.typed == "" {
			self.hints = nil
		} else {
			self.hints.typed = self.hints.typed[:len(self.hints.typed)-1]
		}
		return self.draw()
	case ev.Mods.WithoutLocks() == 0 && len(ev.Key) == 1 && strings.Contains(hint_alphabet, ev.Key):
		return self.type_hint_char(ev.Key, ev.Serial)
	}
	return nil
}

// Draw the labels of the hyperlinks that can still be chosen, over the rows,
// which are drawn again by the next draw
func (self *app) paint_hints() {
	if self.hints == nil {
		return
	}
	self.place_hints()
	for _, h := range self.hints.hints {
		if h.shown && strings.HasPrefix(h.label, self.hints.typed) && h.y < len(self.painted) {
			self.term.draw(self.gutter+h.x, h.y, "\x1b[1;"+self.colors.hint.sgr()+"m"+h.label+"\x1b[m")
			self.painted[h.y] = ""
		}
	}
}
