// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package wcswidth

import "testing"

func TestNumberOfScreenLines(t *testing.T) {
	for _, tc := range []struct {
		text            string
		width, expected int
	}{
		{"", 4, 1}, {"abcd", 4, 1}, {"abcde", 4, 2}, {"abcdefghi", 4, 3},
		{"\x1b[31mabcd\x1b[m", 4, 1}, {"\x1b[31mabcde\x1b[m", 4, 2},
		{"\x1b]8;;https://example.com\x07abcde\x1b]8;;\x07", 4, 2},
		{"\x1b]8;;\x07\x1b]8;;\x07\x1b]8;;\x07ab", 1, 2},
		{"a日本", 4, 2}, // a wide character is not split across lines
		{"abc", 0, 1},
	} {
		if actual := NumberOfScreenLines(tc.text, tc.width); actual != tc.expected {
			t.Fatalf("%q at width %d: %d lines instead of %d", tc.text, tc.width, actual, tc.expected)
		}
	}
}
