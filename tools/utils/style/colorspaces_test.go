// License: GPLv3 Copyright: 2025, Kovid Goyal, <kovid at kovidgoyal.net>

package style

import (
	"testing"
)

func TestParseColor(t *testing.T) {
	type tr struct {
		input    string
		expected RGBA
	}
	c := func(t string, r, g, b uint8) tr { return tr{t, RGBA{r, g, b, 0}} }
	tests := []tr{
		c(`#eee # comment`, 0xee, 0xee, 0xee),
		c(`#234567`, 0x23, 0x45, 0x67),
		c(`#abcabcdef`, 0xab, 0xab, 0xde),
		c(`rgb:e/e/e # comment`, 0xee, 0xee, 0xee),
		c(`rgb:23/45/67`, 0x23, 0x45, 0x67),
		c(`rgb:abc/abc/def`, 0xab, 0xab, 0xde),
		c(`rgb:12/3/4`, 0x12, 0x33, 0x44),
		c(`rgb:1/23/456`, 0x11, 0x23, 0x45),
		c(`red`, 0xff, 0, 0),
		c(`alice blue # comment`, 240, 248, 255),
		c(`oklch(1,0,0)`, 255, 255, 255),
		c(`oklch(0,0,0)`, 0, 0, 0),
		c(`oklch(0.5,0.1,180)`, 0, 117, 101),
		c(`oklch(0.7 0.15 140) # comment`, 0x68, 0xb4, 0x57),
		c(`oklch(0.9 0.05 265)`, 0xce, 0xde, 0xff),
		c(`lab(70 50 -30)`, 0xee, 0x86, 0xe3),
		c(`lab(50,0,0)`, 0x77, 0x77, 0x77),
		c(`lab(10 0 0)`, 0x1b, 0x1b, 0x1b),
		c(`lab(90 0 0)`, 0xe2, 0xe2, 0xe2),
		c(`oklch(0.5 0 180)`, 0x63, 0x63, 0x63),
		c(`oklch(0.25 0 90)`, 0x22, 0x22, 0x22),
		c(`oklch(0.5 0.00002 0)`, 0x63, 0x63, 0x63),
		c(`lab(100,0,0)`, 255, 255, 255),
		c(`lab(0,0,0)`, 0, 0, 0),
		// out of gamut, must give the same colors as in kitty_tests/datatypes.py
		c(`oklch(0.5 0.5 0)`, 0xbb, 0, 0x5e),
		c(`oklch(0.5 0.5 180)`, 0, 0x77, 0x66),
		c(`oklch(0.9 0.3 120)`, 0xcc, 0xf2, 0),
		c(`oklch(0.7 0.25 25)`, 0xff, 0x56, 0x55),
		c(`oklch(0.7 0.4 25)`, 0xff, 0x56, 0x55),
		c(`oklch(0.28155 1.01341 258.994)`, 0, 0x04, 0x89),
		c(`oklch(0.36 0.36 260)`, 0, 0x14, 0xb9),
		c(`lab(50 -50 -50)`, 0, 0x84, 0x9f),
		c(`lab(54.29 80.81 69.89)`, 0xff, 0, 0),
		c(`lab(29.57 68.3 -112.03)`, 0, 0, 0xff),
		c(`lab(0 0 100)`, 0, 0, 0),
		c(`lab(100 -100 0)`, 0xff, 0xff, 0xff),
		c(`lab(87 -111 -99)`, 0, 0xed, 0xff),
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			actual, err := ParseColor(tt.input)
			if actual != tt.expected {
				t.Errorf("ParseColor(%#v) error = %v, got %v wanted %v", tt.input, err, actual, tt.expected)
			}
		})
	}
	for _, bad := range []string{`rgb:12//34`, `rgb:1/2`, `rgb:1/2/g`, `#12345`} {
		t.Run(bad, func(t *testing.T) {
			if actual, err := ParseColor(bad); err == nil {
				t.Errorf("ParseColor(%#v) did not fail, got %v", bad, actual)
			}
		})
	}
}
