// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"testing"
)

var _ = fmt.Print

func TestParseJumpTarget(t *testing.T) {
	// the row for a window of 10 rows
	for text, row := range map[string]int{
		"1": 0, "0": 0, "4": 3, "100": 9, "-1": 9, "-3": 7, "-100": 0,
		".5": 5, "0.3": 3, ".99": 9, "1.0": 9, "50%": 5, " 25 % ": 2, "0%": 0, "100%": 9,
	} {
		jt, err := parse_jump_target(text)
		if err != nil {
			t.Fatalf("%q: %s", text, err)
		}
		if r := jt.row(10); r != row {
			t.Fatalf("%q: the row is %d not %d", text, r, row)
		}
	}
	for _, text := range []string{"", "x", ".x", "1.5", "-.5", "101%", "-1%", "5%%"} {
		if _, err := parse_jump_target(text); err == nil {
			t.Fatalf("%q is not an error", text)
		}
	}
	if r := (jump_target{line: 3}).row(0); r != 0 {
		t.Fatalf("the row in an empty window is %d", r)
	}
	conf := NewConfig()
	if jt, err := parse_jump_target(conf.Jump_target); err != nil || jt.row(10) != 0 {
		t.Fatalf("the default is not the top row: %v %+v", err, jt)
	}
}

func TestJumpTarget(t *testing.T) {
	a := numbered_app(t, 100, 20, 10)
	var err error
	if a.view.jump_target, err = parse_jump_target(".5"); err != nil {
		t.Fatal(err)
	}
	check := func(line int, keys ...string) {
		t.Helper()
		press(t, a, keys...)
		if top_line(a) != line {
			t.Fatalf("%v: the first line shown is %d not %d", keys, top_line(a), line)
		}
	}
	// the line gone to is at the middle row, except near the start and end
	check(36, "4", "2", "g")
	check(0, "g")
	check(0, "5", "g")
	check(90, "9", "8", "g")
	check(45, "5", "0", "p")
	check(90, "shift+g")
	press(t, a, ":")
	if err := a.on_text("30", false, false); err != nil {
		t.Fatal(err)
	}
	check(24, "enter")

	search := func(line int, keys ...string) {
		t.Helper()
		press(t, a, keys...)
		wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
		if top_line(a) != line {
			t.Fatalf("%v: the first line shown is %d not %d", keys, top_line(a), line)
		}
	}
	// a new search is from the top of the rows shown
	press(t, a, "/")
	if err := a.on_text("line 6", false, false); err != nil {
		t.Fatal(err)
	}
	search(55, "enter")
	// a repeated search is from the match gone to, while it is shown
	search(56, "n")
	check(59, "3", "j")
	search(57, "n")
	check(0, "g")
	search(1, "n")
	// otherwise from after the line at the target, rather than from the top
	check(59, "5", "8", "j")
	search(60, "n")
	search(59, "shift+n")
	// or before it, rather than from the bottom, going backward
	check(54, "5", "k")
	search(1, "shift+n")

	// a target counted from the bottom
	if a.view.jump_target, err = parse_jump_target("-2"); err != nil {
		t.Fatal(err)
	}
	check(33, "4", "2", "g")
}
