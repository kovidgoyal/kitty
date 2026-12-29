// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"testing"
)

func TestLevenshteinDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b        string
		ignore_case bool
		expected    int
	}{
		{"", "", false, 0},
		{"", "切换", false, 2},
		{"切换", "", false, 2},
		{"kitten", "sitting", false, 3},
		{"café", "cafe", false, 1},
		{"切换标签", "切换标记", false, 1},
		{"a😀b", "ab", false, 1},
		{"École", "école", false, 1},
		{"ÉCOLE", "école", true, 0},
	} {
		if actual := LevenshteinDistance(tc.a, tc.b, tc.ignore_case); actual != tc.expected {
			t.Errorf("LevenshteinDistance(%q, %q, %v) = %d, want %d", tc.a, tc.b, tc.ignore_case, actual, tc.expected)
		}
	}
}
