// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tui

import (
	"testing"
)

func TestVisibleInput(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		available     int
		text          string
		width, cursor int
	}{
		{"", "", 10, "", 0, 0},
		{"abc", "def", 6, "abcdef", 6, 3},
		{"abcdefgh", "", 5, "…efgh", 5, 5},
		{"", "abcdefgh", 5, "abcd…", 5, 0},
		{"abcdef", "ghijkl", 6, "…efgh…", 6, 3},
		{"中文", "x", 10, "中文x", 5, 4},
	} {
		text, width, cursor := visible_input(tc.before, tc.after, tc.available)
		if text != tc.text || width != tc.width || cursor != tc.cursor {
			t.Errorf("Incorrect visible part of %#v|%#v in %d cells: %#v %d %d", tc.before, tc.after, tc.available, text, width, cursor)
		}
	}
}
