// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"testing"
)

var _ = fmt.Print

func TestLineBufAddLines(t *testing.T) {
	lb := NewLineBuf(3, 2, nil)
	for range 3 {
		lb.AddLines(1)
		for y := range lb.ynum {
			if lb.line_map[y] != y {
				t.Fatalf("line_map after adding lines: %v", lb.line_map)
			}
		}
	}
	// the added lines are separate from the existing ones
	lb.Line(4).SetText([]rune("xyz"), 0, 3, &Cursor{})
	if got := lb.Line(0).String(); got != "" {
		t.Fatalf("line 0 is %q", got)
	}
	if got := lb.Line(4).String(); got != "xyz" {
		t.Fatalf("line 4 is %q", got)
	}
}
