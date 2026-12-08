// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package style

import (
	"testing"
)

// The expected values were obtained from kitty.fast_data_types.Color.parse_color
func TestParseColorMatchesC(t *testing.T) {
	for spec, expected := range map[string]*[3]uint8{
		"rgbi:0.5/0.5/0.5":         {128, 128, 128},
		"rgbi:0.25/0.75/1.5":       {64, 191, 255},
		"rgbi:nan/0/0":             nil,
		"rgb:ff/00/00/":            {255, 0, 0},
		"rgb:1/2/3/4":              {17, 34, 51},
		"rgb://ff/00/00":           {255, 0, 0},
		"rgb:ff/00":                nil,
		"rgbi:1/1":                 nil,
		"oklch(50% 0.1 120)":       {92, 107, 33},
		"oklch(0.5 0.1 120)":       {92, 107, 33},
		"oklch(0.5 0.1 120 / 0.5)": {92, 107, 33},
		"oklch(0.5 0.1 120":        nil,
		"lab(50% 20 -30)":          nil, // checked below, must equal lab(50 20 -30)
		"#ffff":                    nil,
		"#fffffffffffffff":         nil,
	} {
		got, err := ParseColor(spec)
		switch {
		case expected == nil && spec == "lab(50% 20 -30)":
			if want, _ := ParseColor("lab(50 20 -30)"); err != nil || got != want {
				t.Errorf("%q: %v %v", spec, got, err)
			}
		case expected == nil:
			if err == nil {
				t.Errorf("%q: unexpectedly parsed as %v", spec, got)
			}
		case err != nil:
			t.Errorf("%q: failed to parse: %v", spec, err)
		case got.Red != expected[0] || got.Green != expected[1] || got.Blue != expected[2]:
			t.Errorf("%q: got %v, expected %v", spec, got, *expected)
		}
	}
}
