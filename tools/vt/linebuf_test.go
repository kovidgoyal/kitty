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
	if err := lb.Line(4).SetText([]rune("xyz"), 0, 3, &Cursor{}); err != nil {
		t.Fatal(err)
	}
	if got := lb.Line(0).String(); got != "" {
		t.Fatalf("line 0 is %q", got)
	}
	if got := lb.Line(4).String(); got != "xyz" {
		t.Fatalf("line 4 is %q", got)
	}
}

func TestLineBufSetLine(t *testing.T) {
	lb := NewLineBuf(3, 2, nil)
	if err := lb.Line(0).SetText([]rune("abc"), 0, 3, &Cursor{}); err != nil {
		t.Fatal(err)
	}
	cp, err := lb.CreateLineCopy(0)
	if err != nil {
		t.Fatal(err)
	}
	if err = lb.SetLine(1, cp); err != nil {
		t.Fatal(err)
	}
	if got := lb.Line(1).String(); got != "abc" {
		t.Fatalf("line 1 is %q", got)
	}
	if err = lb.SetLine(2, cp); err == nil {
		t.Fatal("SetLine() did not fail for an out of bounds line")
	}
	st := lb.TextCache().Styles
	st.GCEnd(st.GCBegin(0), false)
	if err = lb.SetLine(1, cp); err != ErrStaleStyles {
		t.Fatalf("SetLine() with a stale copy returned: %v", err)
	}
}
