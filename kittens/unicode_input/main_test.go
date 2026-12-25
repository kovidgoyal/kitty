// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package unicode_input

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kovidgoyal/kitty/tools/unicode_names"
)

var _ = fmt.Print

func TestParseFavorites(t *testing.T) {
	for raw, expected := range map[string][]rune{
		"":                              {},
		"# 2716\n\n  \t\n":              {},
		"2716":                          {0x2716},
		"2716 # ✖ heavy":                {0x2716},
		"2716# ✖ heavy":                 {0x2716},
		"2716\t# ✖ heavy":               {0x2716},
		"\t2716 \t ✖ heavy":             {0x2716},
		"2716\r\n1f600\t#\r\nxyz\n41\n": {0x2716, 0x1f600, 0x41},
	} {
		if actual := parse_favorites(raw); !slices.Equal(expected, actual) {
			t.Fatalf("Incorrect favorites parsed from: %#v\n%x != %x", raw, expected, actual)
		}
	}
	unicode_names.Initialize()
	build_sets()
	if actual := parse_favorites(serialize_favorites(DEFAULT_SET)); !slices.Equal(DEFAULT_SET, actual) {
		t.Fatalf("Favorites did not roundtrip:\n%x != %x", DEFAULT_SET, actual)
	}
}

func TestEnsureFavoritesFile(t *testing.T) {
	unicode_names.Initialize()
	build_sets()
	path := filepath.Join(t.TempDir(), "sub", "favorites.conf")
	check := func(expected string) {
		t.Helper()
		if err := ensure_favorites_file(path); err != nil {
			t.Fatal(err)
		}
		if actual, err := os.ReadFile(path); err != nil {
			t.Fatal(err)
		} else if string(actual) != expected {
			t.Fatalf("Incorrect favorites file contents: %#v != %#v", expected, string(actual))
		}
	}
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check(serialize_favorites(DEFAULT_SET))
	for _, user_data := range []string{"U+2716\n", "# 2716\n", "2716\n"} {
		write(user_data)
		check(user_data)
	}
	for _, blank := range []string{"", " \n\t\n"} {
		write(blank)
		check(serialize_favorites(nil))
	}
	// a file that cannot be read must be reported, not replaced
	path = t.TempDir()
	if err := ensure_favorites_file(path); err == nil {
		t.Fatalf("No error for an unreadable favorites file")
	}
}
