// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// What is being typed in the status line
type prompt struct {
	// The char shown before the text, / for a search forward, ? for
	// backward and : for a command, or s for the file to save to
	kind rune
	text []rune
	// The entry of the history shown, as up and down move through it, the
	// length of the history if none, and the text typed before moving
	history_pos int
	typed       []rune
	// Whether a search highlights its matches without going to one, see ctrl+k
	keep bool
	// For a search, the count typed before the key that started it, which goes
	// to that match, as in vim
	count int
	// The state before the prompt, when the text is searched for, or
	// filtered with, as it is typed, nil if it is not, see incremental.go
	incremental *incremental_state
}

// The texts typed in the status line before, the most recent last, kept
// for each kind of prompt, a search in either direction is one kind, see prompt
type prompt_history map[rune][]string

// The most texts kept for each kind of prompt
const max_history = 100

func history_kind(kind rune) rune {
	if kind == '?' {
		return '/'
	}
	return kind
}

// Add the text typed, unless it is the same as the most recent one
func (self prompt_history) add(kind rune, text string) {
	kind = history_kind(kind)
	h := self[kind]
	if len(h) > 0 && h[len(h)-1] == text {
		return
	}
	if len(h) >= max_history {
		h = h[1:]
	}
	self[kind] = append(h, text)
}

// Show the entry of the history that is delta entries after the one shown,
// before if negative, or what was typed, after the last one
func (self *app) move_in_history(delta int) {
	p := self.prompt
	h := self.history[history_kind(p.kind)]
	pos := max(0, min(p.history_pos+delta, len(h)))
	if pos == p.history_pos {
		return
	}
	if p.history_pos == len(h) {
		p.typed = p.text
	}
	p.history_pos = pos
	if pos == len(h) {
		p.text = p.typed
	} else {
		p.text = []rune(h[pos])
	}
}

// A jump to a match that waits for the search to find it
type pending_jump struct {
	// The match is the first one after from, before it if not forward
	from    Match
	forward bool
	// Whether to go on to the next file, or the previous one if not
	// forward, rather than wrap around, see files.go
	in_files bool
	// Whether it is for a search as it is typed, which does not tell of a
	// wrap, or no match, and does not move the cursor of cursor mode
	incremental bool
	// The number of matches to go past, for a count typed before, the matches
	// gone past so far, and the first of them, with the number gone past then,
	// to find out how many there are, when they wrap around
	skip, skipped, first_at int
	first                   *Match
	// Whether the matches gone past went on from the other end
	wrapped bool
}

// The match m was found, returns whether the jump goes on to the one after it,
// or before it, see pending_jump.skip
func (self *pending_jump) go_past(m Match) bool {
	switch {
	case self.first == nil:
		self.first, self.first_at = &m, self.skipped
	case *self.first == m:
		// all the matches were gone past, so going around them again is skipped
		self.skip %= self.skipped - self.first_at
	}
	if self.skip <= 0 {
		return false
	}
	self.skip--
	self.skipped++
	self.from = m
	return true
}

// Start typing in the status line
func (self *app) start_prompt(kind rune) error {
	if self.history == nil {
		self.history = prompt_history{}
	}
	self.prompt = &prompt{kind: kind, history_pos: len(self.history[history_kind(kind)])}
	if self.is_incremental(kind) {
		self.prompt.incremental = &incremental_state{}
	}
	return self.draw()
}

// Keys while something is typed in the status line, the text typed is added by on_text()
func (self *app) on_prompt_key_event(ev *loop.KeyEvent) error {
	p := self.prompt
	ev.Handled = true
	switch {
	case ev.MatchesPressOrRepeat("esc") || ev.MatchesPressOrRepeat("ctrl+c"):
		self.prompt = nil
		if err := self.restore_incremental(p, true); err != nil {
			return err
		}
	case ev.MatchesPressOrRepeat("enter"):
		self.prompt = nil
		if done, err := self.commit_incremental(p); err != nil {
			return err
		} else if done {
			self.history.add(p.kind, string(p.text))
		} else if len(p.text) > 0 {
			if err := self.apply_input_changes(); err != nil {
				return err
			}
			self.history.add(p.kind, string(p.text))
			var err error
			switch p.kind {
			case ':':
				if err = self.run_command(string(p.text)); err != nil || self.help != nil {
					return err
				}
			case 's':
				err = self.save(string(p.text))
			case '&':
				err = self.start_filter(string(p.text))
			case '!':
				err = self.run_shell_command(string(p.text), nil)
			case '|':
				err = self.pipe_to_command(self.pipe_mark, string(p.text))
			default:
				err = self.search_typed(string(p.text), p.kind == '/', p.keep, p.count)
			}
			if err != nil {
				return err
			}
		} else if p.kind == '&' {
			if err := self.stop_filter(); err != nil {
				return err
			}
		} else if p.kind == '!' {
			// a shell, as in less
			if err := self.run_shell_command("", nil); err != nil {
				return err
			}
		} else if p.is_search() {
			if err := self.apply_input_changes(); err != nil {
				return err
			}
			if err := self.repeat_search(p.kind == '/', p.count); err != nil {
				return err
			}
		}
	case ev.MatchesPressOrRepeat("backspace"):
		if len(p.text) == 0 {
			self.prompt = nil
			if err := self.restore_incremental(p, true); err != nil {
				return err
			}
		} else {
			p.text = p.text[:len(p.text)-1]
		}
	case ev.MatchesPressOrRepeat("ctrl+r") && (p.is_search() || p.kind == '&'):
		self.regex = !self.regex
	case ev.MatchesPressOrRepeat("ctrl+k") && p.is_search():
		p.keep = !p.keep
	case ev.MatchesPressOrRepeat("up"):
		self.move_in_history(-1)
	case ev.MatchesPressOrRepeat("down"):
		self.move_in_history(1)
	case ev.MatchesPressOrRepeat("tab") && p.kind == ':':
		p.text = []rune(complete_command(string(p.text)))
	default:
		ev.Handled = false
		return nil
	}
	if self.prompt != nil {
		if err := self.incremental_update(); err != nil {
			return err
		}
	}
	return self.draw()
}

// Text that was typed or pasted, which is added to the prompt, if any
func (self *app) on_text(text string, from_key_event, in_bracketed_paste bool) error {
	if self.help != nil {
		return self.help.on_text(text, from_key_event, in_bracketed_paste)
	}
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
	if in_bracketed_paste { // search for and draw pasted text only at the end of the paste
		return nil
	}
	if err := self.incremental_update(); err != nil {
		return err
	}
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
	case p.kind == '|':
		ans = "|" + self.pipe_mark + " "
	case self.regex && (p.is_search() || p.kind == '&'):
		ans = "[regex] " + ans
	}
	if p.keep {
		ans = "[keep] " + ans
	}
	return ans + string(p.text) + "█"
}

// Start typing the text to search for, see prompt.count
func (self *app) start_search_prompt(kind rune, count int) error {
	err := self.start_prompt(kind)
	self.prompt.count = count
	return err
}

// Go to the line number, counting from one, or the percentage of the input,
// that was typed, showing it at the jump target, see jump_target
func (self *app) goto_position(text string) error {
	text = strings.TrimSpace(text)
	percent := strings.HasSuffix(text, "%")
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(text, "%")))
	if err != nil || n < 0 {
		self.message = "Not a line number: " + text
		return nil
	}
	self.remember_position()
	switch {
	case percent:
		return self.view.ScrollToPercent(n)
	default:
		return self.view.JumpToLine(max(1, n) - 1)
	}
}

// Stop the current search, if any, and remove its highlights
func (self *app) clear_search() {
	if s := self.search.Swap(nil); s != nil {
		s.Cancel()
	}
	self.view.SetSearch(nil, nil, nil)
	self.jump = nil
}

// The text to search for, typed after the chars at its start that change
// how it is searched for, as in less: ! for the lines that do not match, @
// to search from the start of the text, or its end, if not forward, * to
// go on to the next file, or the previous one, see files.go
type search_modifiers struct{ invert, from_start, in_files bool }

func parse_search_modifiers(text string) (query string, m search_modifiers) {
	for len(text) > 0 {
		switch text[0] {
		case '!':
			m.invert = true
		case '@':
			m.from_start = true
		case '*':
			m.in_files = true
		default:
			return text, m
		}
		text = text[1:]
	}
	return
}

// Search for the text typed, see parse_search_modifiers(), going to the
// first match, or the one of the count, unless keep is set, when its matches
// are only highlighted
func (self *app) search_typed(text string, forward, keep bool, count int) error {
	query, m := parse_search_modifiers(text)
	if query == "" {
		return self.repeat_search(forward, count)
	}
	self.search_forward = forward
	if s, err := self.new_search(query, m.invert); err != nil || s == nil || keep {
		return err
	}
	return self.jump_to_first_match(m, forward, count)
}

// Go to the first match of the search, see search_typed()
func (self *app) jump_to_first_match(m search_modifiers, forward bool, count int) error {
	self.search_spans = m.in_files && len(self.files.paths) > 1
	if m.from_start {
		self.remember_position()
		self.jump = &pending_jump{from: Match{Line: utils.IfElse(forward, 0, math.MaxInt32), Start: -1}, forward: forward, in_files: self.search_spans, skip: count - 1}
		return self.do_jump()
	}
	return self.jump_from_view(forward, false, count)
}

// Search for the query, and go to the first match after the top of the rows
// shown, or before their bottom if not forward
func (self *app) start_search(query string, forward bool, count int) error {
	self.search_forward = forward
	if s, err := self.new_search(query, false); err != nil || s == nil {
		return err
	}
	return self.jump_from_view(forward, false, count)
}

// Start a search for the query, or for the lines that do not match it,
// highlighting its matches, nil if the query is not valid, which the
// message tells of
func (self *app) new_search(query string, invert bool) (*Search, error) {
	s, err := new_search(self.src, query, self.regex, self.case_sensitive)
	if err != nil {
		self.message = err.Error()
		return nil, nil
	}
	if invert {
		s.invert()
	}
	self.run_search(s)
	return s, nil
}

// Run the search, highlighting its matches, replacing the search, if any
func (self *app) run_search(s *Search) {
	self.clear_search()
	self.search_spans = false
	self.search.Store(s)
	self.highlight_matches(s)
	go s.run(self.input_done.Load, func() { self.lp.WakeupMainThread() })
}

// Search for the word, which starts at the offset in the text of the line,
// going to the next match after it, or the one before it, if not forward,
// or the one of the count, as * and # do in vim. The whole word is found, if it starts and ends with
// the chars of words of regular expressions.
func (self *app) search_word(word string, line, offset int, forward bool, count int) error {
	query := regexp.QuoteMeta(word)
	is_word_char := func(c byte) bool {
		return c == '_' || c < utf8.RuneSelf && (unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c)))
	}
	if is_word_char(word[0]) {
		query = `\b` + query
	}
	if is_word_char(word[len(word)-1]) {
		query += `\b`
	}
	s, err := new_search(self.src, query, true, self.case_sensitive)
	if err != nil {
		return err
	}
	self.run_search(s)
	self.search_forward = forward
	self.remember_position()
	self.jump = &pending_jump{from: Match{Line: line, Start: offset}, forward: forward, skip: count - 1}
	return self.do_jump()
}

// Highlight the matches of the search, see the clear_search action
func (self *app) highlight_matches(s *Search) {
	self.view.SetSearch(s, self.colors.match_style, self.colors.current_match_style)
}

// Go to the first match after the top of the rows shown, or before their
// bottom if not forward, or after or before the match that was gone to, if
// it is still shown, or from the jump target, for a repeated search, see
// View.SearchFrom(). A count above one goes to that match, counting from there.
func (self *app) jump_from_view(forward, repeated bool, count int) error {
	self.remember_position()
	from, err := self.view.SearchFrom(forward, repeated)
	if err != nil {
		return err
	}
	self.jump = &pending_jump{from: from, forward: forward, in_files: self.search_spans, skip: count - 1}
	return self.do_jump()
}

// Search again for the text of the last search, in the direction, for a
// search with no text, as in less. The search, if it was not stopped, is
// kept, as is whether its matches are highlighted.
func (self *app) repeat_search(forward bool, count int) error {
	if s := self.search.Load(); s != nil {
		self.search_forward = forward
		return self.next_match(false, count)
	}
	if h := self.history[history_kind('/')]; len(h) > 0 {
		return self.start_search(h[len(h)-1], forward, count)
	}
	self.message = "No previous search"
	return nil
}

// Go to the next match of the search, in its direction, or the other one if
// reverse is set, from the match that was gone to if it is still shown,
// otherwise from the rows shown, see View.SearchFrom(). A count above one
// goes to that match.
func (self *app) next_match(reverse bool, count int) error {
	s := self.search.Load()
	if s == nil {
		self.message = "No previous search"
		return nil
	}
	if self.view.search == nil {
		self.highlight_matches(s)
	}
	return self.jump_from_view(self.search_forward != reverse, true, count)
}

// Go to the match the jump waits for, if the search has found it
func (self *app) do_jump() error {
	s, j := self.search.Load(), self.jump
	if s == nil || j == nil {
		return nil
	}
	var m Match
	for {
		// whether the search is done is read before the match is looked for, as
		// it can end in between, after the match was not found, but before it
		// was known to be done, which would then skip a match found meanwhile
		done := s.is_done()
		var found bool
		m, found = s.next(j.from, j.forward)
		c := compare_matches(m, j.from)
		// whether the search went on from the other end
		wrapped := found && (j.forward && c <= 0 || !j.forward && c >= 0)
		if j.in_files && (wrapped || !found && done && s.failure() == nil) {
			// the match is in the next file, if any, rather than this one again
			return self.jump_to_next_file(j)
		}
		if !found {
			if done {
				self.jump = nil
				if j.incremental {
					// the text shown is that before the search, see incremental.go
					return nil
				}
				if err := s.failure(); err != nil {
					self.message = err.Error()
				} else {
					self.message = "Pattern not found: " + s.Query
				}
			}
			return nil
		}
		j.wrapped = j.wrapped || wrapped
		if !j.go_past(m) {
			break
		}
	}
	self.jump = nil
	if j.incremental {
		return self.view.ShowMatch(m)
	}
	// tell that the search went on from the other end, as less and vim do
	if j.wrapped {
		self.message = utils.IfElse(j.forward, "wrapped to the top", "wrapped to the bottom")
	}
	if err := self.view.ShowMatch(m); err != nil || self.visual == nil {
		return err
	}
	// in cursor mode the cursor goes to the match, as in vim
	pos, ok := self.view.CurrentMatchStart()
	if !ok {
		return nil
	}
	if err := self.draw(); err != nil {
		return err
	}
	return self.do_visual(func() error { return self.move_cursor_to(pos) })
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
	return fmt.Sprintf("[%s%s: %s]", utils.IfElse(s.Invert, "!", ""), s.Query, s.status(current))
}
