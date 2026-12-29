// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"regexp"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestDiffSearchFindMatches(t *testing.T) {
	wrapped := []string{"abc def ", "ghi rows"}
	for _, tc := range []struct {
		pat      string
		lines    []string
		origin   int
		expected [][3]int
	}{
		{"foo", []string{"x := foo"}, 0, [][3]int{{0, 5, 3}}},
		{"o", []string{"foo"}, 0, [][3]int{{0, 1, 1}, {0, 2, 1}}},
		{"rows", wrapped, 0, [][3]int{{1, 4, 4}}},
		{"def ghi", wrapped, 0, [][3]int{{0, 4, 4}, {1, 0, 3}}},
		{"def ", wrapped, 0, [][3]int{{0, 4, 4}}},
		{"foo", []string{"日本 foo"}, 0, [][3]int{{0, 5, 3}}},
		{"foo", []string{"x := foo"}, 7, [][3]int{{0, 12, 3}}},
	} {
		s := &Search{pat: regexp.MustCompile(tc.pat)}
		var actual [][3]int
		s.find_matches_in_lines(tc.lines, tc.origin, func(screen_line, offset, size int, _ bool) {
			actual = append(actual, [3]int{screen_line, offset, size})
		})
		if diff := cmp.Diff(tc.expected, actual); diff != "" {
			t.Errorf("Unexpected matches for %#v in %#v:\n%s", tc.pat, tc.lines, diff)
		}
	}
}

//kitty:race
func TestDiffSearchMatchCount(t *testing.T) {
	row := func(left, right string) *ScreenLine {
		return &ScreenLine{left: HalfScreenLine{marked_up_text: left}, right: HalfScreenLine{marked_up_text: right}}
	}
	s := &Search{pat: regexp.MustCompile("foo")}
	check := func(want, rows int, lines ...*ScreenLine) {
		t.Helper()
		s.search(&LogicalLines{columns: 80, lines: []*LogicalLine{{screen_lines: lines}}})
		if s.Len() != want || len(s.matches) != rows {
			t.Errorf("Got %d matches on %d rows, want %d on %d", s.Len(), len(s.matches), want, rows)
		}
	}
	check(2, 1, row("foo foo", ""))
	check(2, 1, row("foo", "foo"))
	check(1, 2, row("fo", ""), row("o", ""))
	check(1, 1, row("foo", "")) // the count is reset by each search
	check(0, 0, row("bar", ""))

	s.search(&LogicalLines{columns: 80, lines: []*LogicalLine{
		{screen_lines: []*ScreenLine{row("foo", "")}},
		{screen_lines: []*ScreenLine{row("", "foo foo")}},
	}})
	if s.Len() != 3 {
		t.Errorf("Got %d matches across two logical lines, want 3", s.Len())
	}
}

func TestDiffScrollToLastPageMatch(t *testing.T) {
	// Five screen lines in a three-row viewport. Only the first three
	// can be scrolled to the top, but all five can contain matches.
	h := Handler{
		logical_lines: &LogicalLines{lines: []*LogicalLine{
			{screen_lines: []*ScreenLine{{}, {}}},
			{screen_lines: []*ScreenLine{{}, {}, {}}},
		}},
		line_starts: []int{0, 2}, num_screen_lines: 5,
		current_search: &Search{matches: map[ScrollPos][]Span{{1, 2}: {{0, 3}}}},
	}
	h.scroller.Paint = func(int, int) {}
	h.scroller.SetNumLines(h.num_screen_lines)
	h.scroller.SetGeometry(0, 0, 80, 3, 1)
	h.scroller.Draw(nil)

	if !h.scroll_to_next_match(false, true) || h.scroller.FirstLine() != 2 {
		t.Fatalf("Did not scroll to the match on the last wrapped line, first line: %d", h.scroller.FirstLine())
	}
	if !h.scroll_to_next_match(false, true) {
		t.Error("Did not find a visible match when starting a new search")
	}
	if h.scroll_to_next_match(false, false) {
		t.Error("Found the same match again at the end of the diff")
	}
	h.current_search.matches[ScrollPos{0, 1}] = []Span{{0, 3}}
	if !h.scroll_to_next_match(true, false) || h.scroller.FirstLine() != 1 {
		t.Error("Did not scroll back to the preceding match")
	}
}

func TestDiffStartSearchArgs(t *testing.T) {
	check := func(args string, is_regex, is_backward bool) {
		t.Helper()
		r, b := parse_start_search_args(args)
		if r != is_regex || b != is_backward {
			t.Errorf("Wrong result for %#v: is_regex=%v is_backward=%v", args, r, b)
		}
	}
	// the default key bindings
	expected := map[string][2]bool{
		"/": {true, false}, "?": {true, true}, "f": {false, false}, "b": {false, true},
	}
	for _, ac := range NewConfig().KeyboardShortcuts {
		if ac.Name == "start_search" {
			key := ac.Normalized_keys[0]
			e, found := expected[key]
			if !found {
				t.Fatalf("Unexpected key bound to start_search: %#v", key)
			}
			delete(expected, key)
			check(ac.Args, e[0], e[1])
		}
	}
	if len(expected) > 0 {
		t.Fatalf("No start_search binding for: %v", expected)
	}
	check("Regex\t Backward", true, true)
	check("regex", true, false)
	check("", false, false)
}
