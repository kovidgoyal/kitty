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
		s.find_matches_in_lines(tc.lines, tc.origin, func(screen_line, offset, size int) {
			if size > 0 {
				actual = append(actual, [3]int{screen_line, offset, size})
			}
		})
		if diff := cmp.Diff(tc.expected, actual); diff != "" {
			t.Errorf("Unexpected matches for %#v in %#v:\n%s", tc.pat, tc.lines, diff)
		}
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
