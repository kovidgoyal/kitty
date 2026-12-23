package choose_fonts

import (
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
