// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Searching and filtering as the text is typed in the status line, see the
// incremental_search and incremental_filter options. Every change to the
// text searches, or filters, again, from the state when the prompt was
// started, which escape goes back to, and enter keeps.
type incremental_state struct {
	// Whether the state before the prompt was saved, which is done once, the
	// first time the text typed is searched for, or filtered with
	saved bool
	// Whether the state is changed, by a search or a filter for the text
	// typed, and the text, with whether it was a regular expression, whether
	// the matches were only highlighted and whether case mattered, it is for
	active    bool
	applied   string
	regex     bool
	keep      bool
	sensitive bool

	// The state before the prompt. The search and the filter are held aside,
	// not cancelled, so that they go on if they are restored. The jump that
	// waits for the search waits until the prompt is closed, so that it does
	// not tell of a match while the text is typed.
	position       view_position
	was_at_end     bool
	search         *Search
	highlighted    bool
	current        Match
	has_current    bool
	current_at     match_position
	search_forward bool
	search_spans   bool
	jump           *pending_jump

	// The state of a filter, before the prompt, the document shown and its
	// filter, with the generation of the text it filters, and the selection
	// and cursor mode, which showing another document removes
	document        *document
	filtering       *filter
	base_generation uint64
	visual          *visual_state
	selection       tui.MouseSelection
	block           *block_selection
}

// The longest time the rows shown are kept on the screen after the text
// typed changed, while the search, or the filter, for it has nothing to show
// yet, see held_rows
const incremental_hold_time = 150 * time.Millisecond

// The rows shown when the text typed changed, kept on the screen, with only
// the status line drawn, until the search for the text has gone to its
// match, or the filter with it has enough lines to fill the rows, or ended.
// Otherwise every change to the text would first show the rows before the
// prompt, or no rows, for a filter, until the search or the filter, which
// run in the background, catch up, making the rows flicker as it is typed.
// They are kept at most incremental_hold_time after the first change that
// held them, so that a search, or a filter, that takes long is seen.
type held_rows struct {
	until time.Time
	// Whether what the text typed shows is ready to be drawn
	ready func() bool
}

// Keep the rows on the screen until ready, see held_rows. A change to the
// text while they are kept does not keep them for longer.
func (self *app) hold_rows(ready func() bool) error {
	if self.held != nil {
		self.held.ready = ready
		return nil
	}
	self.held = &held_rows{until: time.Now().Add(incremental_hold_time), ready: ready}
	// the rows are drawn then, even if nothing else happens until then
	_, err := self.timers.AddTimer(incremental_hold_time, false, func(loop.IdType) error { return self.draw() })
	return err
}

// Whether the rows on the screen are kept, rather than drawn again, see held_rows
func (self *app) rows_held() bool {
	h := self.held
	if h == nil {
		return false
	}
	if self.prompt == nil || self.prompt.incremental == nil || h.ready() || !time.Now().Before(h.until) {
		self.held = nil
		return false
	}
	return true
}

// Draw the status line, with the text typed, leaving the rows as they are
func (self *app) draw_status_only() {
	self.term.start_update()
	defer self.term.end_update()
	self.term.draw(0, len(self.painted), self.status_line(self.frame.Status))
}

// Whether the text typed in a prompt of the kind is searched for, or
// filtered with, as it is typed
func (self *app) is_incremental(kind rune) bool {
	switch kind {
	case '/', '?':
		return self.conf.Incremental_search
	case '&':
		return self.conf.Incremental_filter
	}
	return false
}

// Whether the state is for the text of the prompt, as it is now
func (self *app) incremental_is_current(p *prompt) bool {
	st := p.incremental
	return st != nil && st.active && st.applied == string(p.text) && st.regex == self.regex && st.keep == p.keep && st.sensitive == self.case_sensitive
}

// Search, or filter, for the text of the prompt, after it changed
func (self *app) incremental_update() error {
	p := self.prompt
	if p == nil || p.incremental == nil || self.incremental_is_current(p) {
		return nil
	}
	if err := self.apply_input_changes(); err != nil {
		return err
	}
	if p.kind == '&' {
		return self.incremental_filter(p)
	}
	return self.incremental_search(p)
}

// Save the state before the prompt, the first time
func (self *app) save_incremental_state(st *incremental_state) {
	if st.saved {
		return
	}
	st.saved = true
	v := self.view
	st.position, st.was_at_end = v.Position(), self.was_at_end
	st.search = self.search.Load()
	st.highlighted = v.search != nil
	st.current, st.has_current, st.current_at = v.current, v.has_current, v.current_at
	st.search_forward, st.search_spans, st.jump = self.search_forward, self.search_spans, self.jump
	self.jump = nil
	st.document, st.filtering = self.document, self.filtering.Load()
	if f := st.filtering; f != nil {
		st.base_generation, _, _ = f.base.src.State()
	}
	st.visual, st.selection, st.block = self.visual, self.selection, self.block
}

// Search for the text of the prompt, from the rows shown before the prompt,
// going to the first match, but not to other files, or highlighting the
// matches only, with keep. Text that is not a valid search shows what was
// shown before the prompt.
func (self *app) incremental_search(p *prompt) error {
	st := p.incremental
	query, m := parse_search_modifiers(string(p.text))
	if query == "" {
		return self.restore_incremental(p, false)
	}
	s, err := new_search(self.src, query, self.regex, self.case_sensitive)
	if err != nil {
		// such as a regular expression that is not typed in full yet
		return self.restore_incremental(p, false)
	}
	self.save_incremental_state(st)
	if !st.active {
		// the search before the prompt is held aside, not cancelled
		self.search.Store(nil)
		self.view.SetSearch(nil, nil, nil)
		st.active = true
	}
	st.applied, st.regex, st.keep, st.sensitive = string(p.text), self.regex, p.keep, self.case_sensitive
	if m.invert {
		s.invert()
	}
	self.run_search(s)
	forward := p.kind == '/'
	self.search_forward = forward
	if err := self.view.SetPosition(st.position); err != nil {
		return err
	}
	if p.keep {
		return nil
	}
	from := Match{Line: utils.IfElse(forward, 0, math.MaxInt32), Start: -1}
	if !m.from_start {
		if from, err = self.view.SearchFrom(forward, false); err != nil {
			return err
		}
	}
	self.jump = &pending_jump{from: from, forward: forward, incremental: true, skip: p.count - 1}
	if err := self.do_jump(); err != nil {
		return err
	}
	// until the search finds the match the rows before the prompt are not shown
	return self.hold_rows(func() bool { return self.jump == nil })
}

// Filter with the text of the prompt the text shown before the prompt, or
// what it is a filter of, see start_filter(). Text that is not a valid
// filter shows what was shown before the prompt.
func (self *app) incremental_filter(p *prompt) error {
	st := p.incremental
	pattern := string(p.text)
	if _, err := new_filter(self.document, pattern, self.regex, self.case_sensitive); err != nil {
		// such as a regular expression that is not typed in full yet
		return self.restore_incremental(p, false)
	}
	self.save_incremental_state(st)
	if !st.active {
		// the filter before the prompt is held aside, not cancelled
		self.filtering.Store(nil)
		st.active = true
	}
	st.applied, st.regex, st.keep, st.sensitive = pattern, self.regex, p.keep, self.case_sensitive
	// until the filter has the lines to fill the rows, an empty document is
	// not shown, the filter runs in the background
	if err := self.hold_rows(func() bool {
		return !self.streaming() || self.view.NumLines() >= int(self.view.height)
	}); err != nil {
		return err
	}
	return self.start_filter(pattern)
}

// Go back to what was shown before the prompt, cancelling the search or the
// filter for the text typed, if any, and the jump that waited for the search
// before the prompt, if the prompt is closed
func (self *app) restore_incremental(p *prompt, closed bool) error {
	st := p.incremental
	if st == nil || !st.saved {
		return nil
	}
	// what was shown before the prompt is shown at once, there is nothing to wait for
	self.held = nil
	if st.active {
		st.active = false
		// as the view is changed, see apply_input_changes()
		if err := self.apply_input_changes(); err != nil {
			return err
		}
		if p.kind == '&' {
			if err := self.restore_filter(st); err != nil {
				return err
			}
		} else if err := self.restore_search(st); err != nil {
			return err
		}
	}
	if closed && st.jump != nil {
		self.jump, st.jump = st.jump, nil
		return self.do_jump()
	}
	return nil
}

// Show the document shown before the prompt, with its filter, see restore_incremental()
func (self *app) restore_filter(st *incremental_state) error {
	if f := self.filtering.Swap(st.filtering); f != nil && f != st.filtering {
		f.Cancel()
	}
	if f := st.filtering; f != nil {
		// it can have missed changes to the text it filters, or its
		// restyling, see refilter()
		f.InputChanged()
		if g, _, _ := f.base.src.State(); g != st.base_generation {
			st.base_generation = g
			go self.refilter(f.base)
		}
	}
	if err := self.show_document(st.document); err != nil {
		return err
	}
	self.visual, self.selection, self.block = st.visual, st.selection, st.block
	return nil
}

// Show the search before the prompt, from the rows shown before it, see restore_incremental()
func (self *app) restore_search(st *incremental_state) error {
	self.clear_search()
	v := self.view
	if s := st.search; s != nil {
		self.search.Store(s)
		// it can have missed changes to the input
		s.InputChanged()
		if st.highlighted {
			self.highlight_matches(s)
		}
	}
	v.current, v.has_current, v.current_at = st.current, st.has_current, st.current_at
	self.search_forward, self.search_spans = st.search_forward, st.search_spans
	// when the view was at the end, it follows the input from there, see apply_input_changes()
	self.was_at_end = st.was_at_end
	return v.SetPosition(st.position)
}

// Keep the search, or filter, for the text typed, when enter is pressed,
// false if there is none for it, when it is restored, so that the text is
// searched for as when it is not typed incrementally
func (self *app) commit_incremental(p *prompt) (bool, error) {
	st := p.incremental
	if st == nil || !st.saved {
		return false, nil
	}
	if !self.incremental_is_current(p) {
		return false, self.restore_incremental(p, true)
	}
	if err := self.apply_input_changes(); err != nil {
		return true, err
	}
	if p.kind == '&' {
		if st.filtering != nil {
			// replaced by the filter of the text typed, as in start_filter()
			st.filtering.Cancel()
		}
		return true, nil
	}
	if st.search != nil {
		st.search.Cancel()
	}
	// go to the match as a search that is not incremental does, from the
	// rows shown before the prompt, telling of a wrap, going on to the next
	// file, and moving the cursor of cursor mode, as the search was found
	// incrementally from there
	self.jump = nil
	self.view.has_current = false
	if err := self.view.SetPosition(st.position); err != nil {
		return true, err
	}
	if p.keep {
		return true, nil
	}
	_, m := parse_search_modifiers(string(p.text))
	return true, self.jump_to_first_match(m, p.kind == '/', p.count)
}
