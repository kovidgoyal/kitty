// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var _ = fmt.Print

// An app showing lines numbered from 0, with some of them having words, a
// line shown first at the top, as a jump shows it, see jump_target
func incremental_app(t *testing.T) *app {
	t.Helper()
	words := map[int]string{20: "apple", 50: "apricot", 70: "apple pie"}
	var b strings.Builder
	for i := range 100 {
		if w, ok := words[i]; ok {
			fmt.Fprintf(&b, "%s %d\n", w, i)
		} else {
			fmt.Fprintf(&b, "line %d\n", i)
		}
	}
	return selection_app(t, b.String(), 20, 5)
}

// Type the text, a key for each char, as the terminal reports it
func type_text(t *testing.T, a *app, text string) {
	t.Helper()
	for _, ch := range text {
		press(t, a, string(ch))
	}
}

//kitty:race
func TestIncrementalSearch(t *testing.T) {
	a := incremental_app(t)
	searched := func() { t.Helper(); wait_until(t, a, "the search is done", func() bool { return a.jump == nil }) }
	check := func(what string, line int) {
		t.Helper()
		searched()
		if top_line(a) != line {
			t.Fatalf("%s: the first line shown is %d not %d", what, top_line(a), line)
		}
		if a.message != "" {
			t.Fatalf("%s: a message while typing: %q", what, a.message)
		}
	}
	press(t, a, "/")
	for _, tc := range []struct {
		key  string
		line int
	}{{"a", 20}, {"p", 20}, {"r", 50}, {"backspace", 20}, {"backspace", 20}} {
		press(t, a, tc.key)
		check(string(a.prompt.text), tc.line)
	}
	if s := a.search.Load(); s == nil || s.Query != "a" || a.view.search == nil {
		t.Fatal("the matches of the text typed are not highlighted")
	}
	// escape goes back to the start, with no search, as before
	press(t, a, "esc")
	if top_line(a) != 0 || a.search.Load() != nil || a.view.search != nil || a.prompt != nil {
		t.Fatalf("escape did not go back: line %d search: %v", top_line(a), a.search.Load())
	}

	// a previous search, which escape goes back to
	press(t, a, "/")
	type_text(t, a, "line 5")
	press(t, a, "enter")
	check("line 5", 5)
	before := a.search.Load()
	press(t, a, "/")
	type_text(t, a, "apple")
	check("apple", 20)
	press(t, a, "esc")
	if top_line(a) != 5 || a.search.Load() != before || before.cancelled.Load() || a.view.search != before || !a.view.has_current || a.view.current.Line != 5 {
		t.Fatalf("escape did not go back to the previous search: line %d", top_line(a))
	}

	// enter keeps the search, going back with '' to before it
	press(t, a, "/")
	type_text(t, a, "apr")
	check("apr", 50)
	press(t, a, "enter")
	check("enter", 50)
	if s := a.search.Load(); s == nil || s.Query != "apr" || !before.cancelled.Load() || a.prompt != nil {
		t.Fatal("enter did not keep the search")
	}
	if h := a.history['/']; h[len(h)-1] != "apr" {
		t.Fatalf("the history is %v", h)
	}
	if a.last_position == nil || a.last_position.line != 5 {
		t.Fatalf("the position before the search is %v", a.last_position)
	}

	// no match tells of it only once enter is pressed
	press(t, a, "?")
	type_text(t, a, "zzz")
	check("zzz", 50)
	press(t, a, "enter")
	searched()
	if top_line(a) != 50 || a.message != "Pattern not found: zzz" {
		t.Fatalf("line %d message %q", top_line(a), a.message)
	}

	// a regular expression that is not typed in full shows what was shown before
	press(t, a, "x", "/", "ctrl+r")
	type_text(t, a, "ap")
	// apricot is at the top of the rows shown
	check("ap", 50)
	press(t, a, "(")
	check("ap(", 50)
	if s := a.search.Load(); s == nil || s.Query != "zzz" {
		t.Fatal("the search before the text that is not valid is not shown")
	}
	type_text(t, a, "p)l")
	check("ap(p)l", 70)
	press(t, a, "esc")
	a.regex = false

	// ctrl+k only highlights the matches, @ searches from the start
	press(t, a, "/", "ctrl+k")
	type_text(t, a, "apple")
	check("keep", 50)
	if a.view.search == nil || a.search.Load().Query != "apple" {
		t.Fatal("the matches are not highlighted")
	}
	press(t, a, "ctrl+k")
	check("ctrl+k off", 70)
	press(t, a, "esc")
	press(t, a, "?")
	type_text(t, a, "@line 9")
	// the last line, shown at the bottom
	check("@ backward", 95)
	press(t, a, "esc")

	// the history is searched for as it is shown
	press(t, a, "/", "up", "up")
	check("history", 50)
	if a.search.Load().Query != "apr" {
		t.Fatalf("the history is not searched for: %q", a.search.Load().Query)
	}
	press(t, a, "enter")

	// a jump that waits for the search before the prompt waits until it is closed
	if err := a.view.ScrollToLine(0); err != nil {
		t.Fatal(err)
	}
	a.jump = &pending_jump{from: Match{Line: 0, Start: -1}, forward: true}
	press(t, a, "/")
	type_text(t, a, "line 3")
	check("line 3", 3)
	press(t, a, "esc")
	check("the jump before the prompt", 50)

	// not searched for until enter is pressed with the option off
	a.conf.Incremental_search = false
	press(t, a, "/")
	type_text(t, a, "apple")
	if top_line(a) != 50 || a.search.Load().Query != "apr" {
		t.Fatalf("searched while typing with the option off: line %d", top_line(a))
	}
	press(t, a, "enter")
	check("enter with the option off", 70)
}

//kitty:race
func TestIncrementalFilter(t *testing.T) {
	a := incremental_app(t)
	filtered := func(what, expected string) {
		t.Helper()
		wait_until(t, a, "the filter is done", func() bool { return a.input_done.Load() })
		if d := source_data(a.src); d != expected {
			t.Fatalf("%s: the text shown is %q not %q", what, d, expected)
		}
	}
	all := source_data(a.src)
	original := a.document
	press(t, a, "&")
	type_text(t, a, "ap")
	filtered("ap", "apple 20\napricot 50\napple pie 70\n")
	type_text(t, a, "pl")
	filtered("appl", "apple 20\napple pie 70\n")
	press(t, a, "esc")
	if a.document != original || a.filter != nil || a.filtering.Load() != nil {
		t.Fatal("escape did not show all the lines again")
	}
	filtered("esc", all)

	// enter keeps the filter, escape goes back to it
	press(t, a, "&")
	type_text(t, a, "apple")
	press(t, a, "enter")
	filtered("enter", "apple 20\napple pie 70\n")
	kept, f := a.document, a.filtering.Load()
	if f == nil || a.filter != f || f.cancelled.Load() || a.prompt != nil {
		t.Fatal("enter did not keep the filter")
	}
	press(t, a, "&")
	type_text(t, a, "!apple")
	filtered("!apple", strings.NewReplacer("apple 20\n", "", "apple pie 70\n", "").Replace(all))
	press(t, a, "esc")
	if a.document != kept || a.filtering.Load() != f || f.cancelled.Load() {
		t.Fatal("escape did not go back to the filter")
	}

	// a pattern that is not valid shows what was shown before
	press(t, a, "&", "ctrl+r")
	type_text(t, a, "^line 1")
	filtered("^line 1", "line 1\nline 10\nline 11\nline 12\nline 13\nline 14\nline 15\nline 16\nline 17\nline 18\nline 19\n")
	press(t, a, "[")
	if a.document != kept {
		t.Fatal("the filter that is not valid is shown")
	}
	press(t, a, "esc")
	a.regex = false

	// no text and enter shows all the lines
	press(t, a, "&", "enter")
	if a.filter != nil || a.filtering.Load() != nil || !f.cancelled.Load() {
		t.Fatal("not all the lines are shown")
	}
	filtered("no filter", all)

	// not filtered until enter is pressed with the option off
	a.conf.Incremental_filter = false
	press(t, a, "&")
	type_text(t, a, "apricot")
	if a.filter != nil {
		t.Fatal("filtered while typing with the option off")
	}
	press(t, a, "enter")
	filtered("enter with the option off", "apricot 50\n")
}

//kitty:race
func TestIncrementalSearchFollowing(t *testing.T) {
	a := incremental_app(t)
	a.view.follow = true
	more := func(text string) {
		t.Helper()
		a.src.Feed([]byte(text))
		a.on_input_changed(a.document)
		wait_until(t, a, "the input is applied", func() bool { return !a.input_changed.Load() })
	}
	// escape goes back to the top, though the match was at the end, which follows the input
	press(t, a, "/")
	type_text(t, a, "line 97")
	wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
	more("line 100\n")
	press(t, a, "esc")
	more("line 101\n")
	if top_line(a) != 0 {
		t.Fatalf("escape did not go back to the top: %d", top_line(a))
	}
	// and to the end, following the input again
	press(t, a, "shift+g", "/")
	type_text(t, a, "line 5")
	wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
	if top_line(a) != 5 {
		t.Fatalf("the match is not shown: %d", top_line(a))
	}
	press(t, a, "esc")
	more("line 102\n")
	if top_line(a) != 98 {
		t.Fatalf("escape did not go back to the end: %d", top_line(a))
	}
}

// The rows on the screen are kept while the search, or the filter, of the
// text typed has nothing to show yet, rather than flickering back to the
// rows before the prompt, or no rows, see held_rows
//
//kitty:race
func TestIncrementalHold(t *testing.T) {
	a := incremental_app(t)
	// so that a search, or a filter, for text not in it is never done
	a.input_done.Store(false)
	term := a.term.(*sim_terminal)
	shown := func(y int) string { return strings.TrimRight(string(term.rows[y]), " ") }
	check := func(what, top, status string) {
		t.Helper()
		if shown(0) != top || shown(len(a.painted)) != status {
			t.Fatalf("%s: the first row is %q not %q and the status line %q not %q", what, shown(0), top, shown(len(a.painted)), status)
		}
	}
	expire := func() {
		t.Helper()
		a.held.until = time.Now()
		if err := a.draw(); err != nil {
			t.Fatal(err)
		}
	}

	press(t, a, "/")
	type_text(t, a, "apple")
	wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
	check("apple", "apple 20", "/apple█")
	press(t, a, "x")
	check("no match yet", "apple 20", "/applex█")
	// drawn once the match is found
	a.src.Feed([]byte("applex 100\nline 101\nline 102\nline 103\nline 104\n"))
	a.on_input_changed(a.document)
	wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
	check("found", "applex 100", "/applex█")
	// and after a while, if it is not found
	press(t, a, "y")
	check("no match yet", "applex 100", "/applexy█")
	expire()
	check("not found in time", "line 0", "/applexy█")
	press(t, a, "esc")
	if a.held != nil {
		t.Fatal("the rows are still held after escape")
	}

	// a filter shows no rows until it has lines for them, or after a while
	press(t, a, "&")
	type_text(t, a, "zzz")
	check("filter", "line 0", "&zzz█")
	expire()
	if strings.Trim(shown(0), "?") != "" {
		t.Fatalf("filter not done in time: the first row is %q", shown(0))
	}
	press(t, a, "esc")
	wait_until(t, a, "the lines are shown", func() bool { return a.filter == nil })
	check("filter escape", "line 0", shown(len(a.painted)))
}
