// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package unicode_input

import (
	"fmt"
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
