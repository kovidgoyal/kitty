package choose_fonts

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestApplySearch(t *testing.T) {
	families := []string{"Fira Code", "源ノ角ゴシック JP", "Noto Sans"}
	for q, expected := range map[string][]string{
		"fira": {"[F][i][r][a] Code"},
		"ゴシ":   {"源ノ角[ゴ][シ]ック JP"},
	} {
		_, display := apply_search(families, q, "[", "]")
		if diff := cmp.Diff(expected, display); diff != "" {
			t.Fatalf("Unexpected result for search: %#v\n%s", q, diff)
		}
	}
}

func TestLimitLengthsOfSearchMatches(t *testing.T) {
	prefix := strings.Repeat("a", 30)
	_, display := apply_search([]string{prefix + "xyz"}, "xyz")
	if diff := cmp.Diff(prefix+MARK_BEFORE+"x"+MARK_AFTER+"…", limit_lengths(display[0])); diff != "" {
		t.Fatalf("Unexpected truncation:\n%s", diff)
	}
}

func TestClickingTruncatedFamilyName(t *testing.T) {
	name := strings.Repeat("a", 40)
	for _, query := range []string{"", "aaa"} {
		f := FamilyList{current_search: query}
		f.UpdateFamilies([]string{name})
		if expected := "family-chosen:" + name + "\x1b\\"; !strings.Contains(f.display_strings[0], expected) {
			t.Fatalf("Click id is not the full family name with search: %#v\n%#v", query, f.display_strings[0])
		}
	}
}

func TestFamilyListNext(t *testing.T) {
	for _, tc := range []struct {
		start, delta   int
		allow_wrapping bool
		expected       int
		moved          bool
	}{
		{0, 2, false, 2, true},
		{0, 3, false, 0, false},
		{1, 2, false, 1, false},
		{1, 3, false, 1, false},
		{1, -2, false, 1, false},
		{2, 1, true, 0, true},
		{0, -1, true, 2, true},
	} {
		f := FamilyList{}
		f.UpdateFamilies([]string{"a", "b", "c"})
		f.current_idx = tc.start
		if moved := f.Next(tc.delta, tc.allow_wrapping); moved != tc.moved || f.current_idx != tc.expected {
			t.Fatalf("Next(%d, %v) from %d: moved: %v index: %d", tc.delta, tc.allow_wrapping, tc.start, moved, f.current_idx)
		}
	}
}

func TestFamilyListLines(t *testing.T) {
	l := FamilyList{display_strings: []string{"a", "bb", "ccc"}, widths: []int{1, 2, 3}, current_idx: 2}
	lines := l.Lines(2)
	want := []Line{{"bb", 2, false}, {"ccc", 3, true}}
	if !slices.Equal(lines, want) || cap(lines) != len(want) {
		t.Fatalf("Expected just the visible rows, got %#v with capacity %d", lines, cap(lines))
	}
	if lines = l.Lines(100); len(lines) != 3 || cap(lines) != 3 {
		t.Fatalf("Expected just three entries, got %d with capacity %d", len(lines), cap(lines))
	}
}
