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
		"lab(50% 20 -30)":          {127, 109, 170},
		"lab(50 20 -30)":           {127, 109, 170},
		"#ffff":                    nil,
		"#fffffffffffffff":         nil,
	} {
		got, err := ParseColor(spec)
		switch {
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

func TestParseColorOrIndex(t *testing.T) {
	for spec, expected := range map[string]*ColorOrIndex{
		"0":       {IsIndex: true},
		"255":     {IsIndex: true, Index: 255},
		" 12 ":    {IsIndex: true, Index: 12},
		"256":     nil,
		"-1":      nil,
		"#102030": {Color: RGBA{Red: 0x10, Green: 0x20, Blue: 0x30}},
		"white":   {Color: RGBA{Red: 255, Green: 255, Blue: 255}},
		"nope":    nil,
	} {
		got, err := ParseColorOrIndex(spec)
		switch {
		case expected == nil:
			if err == nil {
				t.Errorf("%q: unexpectedly parsed as %v", spec, got)
			}
		case err != nil:
			t.Errorf("%q: failed to parse: %v", spec, err)
		case got != *expected:
			t.Errorf("%q: got %v, expected %v", spec, got, *expected)
		}
	}
}
