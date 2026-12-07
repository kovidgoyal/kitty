// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"testing"
)

// A hard reset forgets the changed mark colors, as it does in C
func TestColorProfileResetForgetsMarkColors(t *testing.T) {
	s, err := NewScreen(5, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	s.ColorProfile.MarkColors.BG[1] = DynamicColor{Type: COLOR_IS_RGB, RGB: 0x123456}
	NewParser(s).Parse([]byte("\x1bc"))
	if s.ColorProfile.MarkColors != (MarkColors{}) {
		t.Fatalf("the mark colors survived a reset: %+v", s.ColorProfile.MarkColors)
	}
}
