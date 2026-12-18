// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"strings"
	"testing"
)

func TestStreamingSpinner(t *testing.T) {
	a := selection_app(t, "a\nb\n", 30, 2)
	timers := &idle_timers{}
	a.timers = timers
	term := a.term.(*sim_terminal)
	a.name = "doc"
	status := func() string { return strings.TrimSpace(string(term.rows[2])) }
	tick := func() {
		t.Helper()
		if err := a.spinner_tick(0); err != nil {
			t.Fatal(err)
		}
	}

	// all of the input was read, there is no spinner
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if s := status(); !strings.HasPrefix(s, "doc ") || timers.added != 0 {
		t.Fatalf("status: %q timers: %d", s, timers.added)
	}

	// more can come, the spinner is shown, and animated by one timer at a time
	a.input_done.Store(false)
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if s := status(); strings.HasPrefix(s, "doc") || !strings.Contains(s, " doc ") || timers.added != 1 {
		t.Fatalf("status: %q timers: %d", s, timers.added)
	}
	// a tick draws only the status line, and starts the next timer
	draws := 0
	term.on_draw = func(x, y int, text string) {
		if y != 2 {
			t.Fatalf("a tick drew row %d", y)
		}
		draws++
	}
	tick()
	if draws != 1 || timers.added != 2 {
		t.Fatalf("draws: %d timers: %d", draws, timers.added)
	}
	// the cursor of cursor mode stays where it is
	if err := a.start_visual(no_selection); err != nil {
		t.Fatal(err)
	}
	term.on_draw = nil
	before := *term.cursor
	term.cursor = nil
	a.spinner_pending = false
	tick()
	if term.cursor == nil || *term.cursor != before {
		t.Fatalf("cursor: %v != %v", term.cursor, before)
	}
	a.visual, a.cursor_shown = nil, false

	// when the input ends the spinner goes, and its timer stops
	a.input_done.Store(true)
	added := timers.added
	tick()
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if s := status(); !strings.HasPrefix(s, "doc ") || timers.added != added {
		t.Fatalf("status: %q timers: %d", s, timers.added)
	}

	// an error reading the input ends it as well
	a.input_done.Store(false)
	err := errors.New("failed")
	a.input_error.Store(&err)
	if a.streaming() {
		t.Fatal("streaming after an error")
	}
}
