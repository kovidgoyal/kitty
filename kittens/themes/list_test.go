package themes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kovidgoyal/kitty/tools/themes"
)

func TestLimitLengthsOfSearchMatches(t *testing.T) {
	prefix := strings.Repeat("a", 30)
	highlighted := func(ch string) string { return themes.MARK_BEFORE + ch + themes.MARK_AFTER }
	text := prefix + highlighted("x") + highlighted("y") + highlighted("z")
	if diff := cmp.Diff(prefix+highlighted("x")+"…", limit_lengths(text)); diff != "" {
		t.Fatalf("Unexpected truncation:\n%s", diff)
	}
}

func TestThemesListNext(t *testing.T) {
	coll := (&themes.Themes{}).Copy()
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(t.TempDir(), name+".conf")
		if err := os.WriteFile(path, []byte("## name: "+name+"\nbackground #000000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := coll.AddFromFile(path); err != nil {
			t.Fatal(err)
		}
	}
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
		l := ThemesList{}
		l.UpdateThemes(coll.Filtered(func(*themes.Theme) bool { return true }))
		l.current_idx = tc.start
		if moved := l.Next(tc.delta, tc.allow_wrapping); moved != tc.moved || l.current_idx != tc.expected {
			t.Fatalf("Next(%d, %v) from %d: moved: %v index: %d", tc.delta, tc.allow_wrapping, tc.start, moved, l.current_idx)
		}
	}
}
