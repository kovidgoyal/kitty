// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"testing"
)

var _ = fmt.Print

func TestTextCache(t *testing.T) {
	tc := NewTextCache()
	a, b := tc.GetOrInsertChars([]rune("é")), tc.GetOrInsertChars([]rune("à́"))
	if a != 0 || b != 1 || tc.GetOrInsertChars([]rune("é")) != a || tc.NumEntries() != 2 {
		t.Fatalf("Unexpected indices: %d %d", a, b)
	}
	if string(tc.CharsAtIndex(b)) != "à́" || tc.NumCodepoints(b) != 3 || tc.FirstCharAtIndex(b) != 'a' || tc.LastCharAtIndex(b) != 0x301 {
		t.Fatal("Wrong text at index")
	}
	if tc.CharsAtIndex(77) != nil || tc.NumCodepoints(77) != 0 || tc.FirstCharAtIndex(77) != 0 || tc.LastCharAtIndex(77) != 0 {
		t.Fatal("Invalid index not handled")
	}
	if got := string(tc.AppendCharsAtIndex(a, []rune("x"))); got != "xé" {
		t.Fatalf("Append gives %q", got)
	}
	// only b is live
	if !tc.HasAddsSinceLastGC() || tc.ShouldGC() {
		t.Fatal("Unexpected GC state")
	}
	gc := tc.GCBegin()
	nb, ok := tc.GCMapIndex(gc, b)
	if _, bad := tc.GCMapIndex(gc, 99); !ok || bad {
		t.Fatal("GCMapIndex() validity wrong")
	}
	if nb2, _ := tc.GCMapIndex(gc, b); nb2 != nb {
		t.Fatal("GCMapIndex() is not stable")
	}
	tc.GCEnd(gc)
	if nb != 0 || tc.NumEntries() != 1 || tc.HasAddsSinceLastGC() || string(tc.CharsAtIndex(nb)) != "à́" || tc.GetOrInsertChars([]rune("à́")) != nb {
		t.Fatal("Unexpected state after GC")
	}
	for i := range 9000 {
		tc.GetOrInsertChars([]rune{'a', rune(0x300 + i)})
	}
	if !tc.ShouldGC() {
		t.Fatal("Many adds did not trigger a GC")
	}
}
