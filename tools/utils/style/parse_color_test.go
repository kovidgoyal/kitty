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
		"lab(50% 20 -30)":          {133, 108, 170},
		"lab(50 20 -30)":           {133, 108, 170},
		"oklch(inf 0.1 120)":       nil,
		"oklch(0.5 nan 120)":       nil,
		"oklch(0.5 0.1 -inf)":      nil,
		"lab(nan 20 -30)":          nil,
		"lab(50 inf -30)":          nil,
		"lab(50 20 -inf)":          nil,
		"lab(50% 16% -24%)":        {133, 108, 170},
		"oklch(50% 25% 120)":       {92, 107, 33},
		"oklch(0.5 0.1 50%)":       nil,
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

func TestParseAutoColorOrIndex(t *testing.T) {
	for spec, expected := range map[string]*AutoColorOrIndex{
		"auto":  {IsAuto: true},
		" AUTO": {IsAuto: true},
		"3":     {ColorOrIndex: ColorOrIndex{IsIndex: true, Index: 3}},
		"red":   {ColorOrIndex: ColorOrIndex{Color: RGBA{Red: 255}}},
		"autox": nil,
	} {
		got, err := ParseAutoColorOrIndex(spec)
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

func TestColorMetrics(t *testing.T) {
	black, white := RGBA{}, RGBA{Red: 255, Green: 255, Blue: 255}
	if c := black.Contrast(white); c < 20.99 || c > 21.01 || white.Contrast(black) != c {
		t.Fatalf("the contrast of black and white: %v", c)
	}
	if c := black.Contrast(black); c != 1 {
		t.Fatalf("the contrast of black with itself: %v", c)
	}
	if d := black.DeltaE(white); d < 0.99 || d > 1.01 {
		t.Fatalf("the difference of black and white: %v", d)
	}
	if c := (RGBA{Red: 128, Green: 128, Blue: 128}).Chroma(); c > 1e-3 {
		t.Fatalf("the chroma of gray: %v", c)
	}
	if c := (RGBA{Red: 255, Green: 255}).Chroma(); c < 0.2 {
		t.Fatalf("the chroma of yellow: %v", c)
	}
	if m := white.Mix(black, 0.25); m != (RGBA{Red: 64, Green: 64, Blue: 64}) {
		t.Fatalf("a quarter of white: %v", m)
	}
}
