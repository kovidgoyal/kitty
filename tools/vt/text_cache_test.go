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

// Entries keep their indices when the hash table grows, and are found again afterwards
func TestTextCacheGrowth(t *testing.T) {
	tc := NewTextCache()
	const n = 50000
	for i := range n {
		if idx := tc.GetOrInsertChars([]rune{'a', rune(0x300 + i%0x70), rune(0x300 + i/0x70)}); idx != uint32(i) {
			t.Fatalf("Entry %d got index %d", i, idx)
		}
	}
	for i := range n {
		if idx := tc.GetOrInsertChars([]rune{'a', rune(0x300 + i%0x70), rune(0x300 + i/0x70)}); idx != uint32(i) {
			t.Fatalf("Entry %d found at index %d", i, idx)
		}
	}
	if tc.NumEntries() != n {
		t.Fatalf("Wrong number of entries: %d", tc.NumEntries())
	}
	// Texts that are prefixes of each other are different entries
	a, b := tc.GetOrInsertChars([]rune{'x'}), tc.GetOrInsertChars([]rune{'x', 0x301})
	if a == b || tc.NumCodepoints(a) != 1 || tc.NumCodepoints(b) != 2 {
		t.Fatal("Prefixes were confused")
	}
}

// Entries bound to glyphs are kept out of the hash table, also when it grows, so that the same text without a glyph is
// a different entry. Only the Go cache has this table, C keeps bound entries in a map of their own.
func TestTextCacheBoundEntries(t *testing.T) {
	placement := GlyphPlacement{ViewBox: [4]float32{0, 0, 24, 24}, Fit: GlyphFitContain, AlignH: GlyphAlignCenter, AlignV: GlyphAlignCenter}
	g, _, msg := vg_parse([]byte("fill=nonzero,fg:M0 0H24V24Z"), &placement)
	if g == nil {
		t.Fatal(msg)
	}
	defer g.decref()
	tc := NewTextCache()
	// release the bound glyph now, not at garbage collection, as other tests check the global glyph memory
	defer tc.ReleaseGlyphs()
	text := []rune("\U00100000́")
	bound := tc.GetOrInsertCharsWithGlyph(text, g)
	if tc.GetOrInsertCharsWithGlyph(text, g) != bound || tc.GlyphAtIndex(bound) != g {
		t.Fatal("bound entry not interned")
	}
	check := func(when string) {
		t.Helper()
		if idx := tc.GetOrInsertChars(text); idx == bound || tc.GlyphAtIndex(idx) != nil {
			t.Fatalf("%s: the text without a glyph is the bound entry", when)
		}
	}
	check("before growing")
	// grow the hash table
	for i := range 4 * initial_text_cache_table_size {
		tc.GetOrInsertChars([]rune{'a', rune(0x300 + i)})
	}
	check("after growing")
	if count, memory := tc.bound_glyph_usage(); count != 1 || memory != g.memory_size {
		t.Fatalf("bound usage: %d %d", count, memory)
	}
}

// The buffers of the cache are reused by the collection after the next one, which must not mix up the entries
func TestTextCacheReusesBuffers(t *testing.T) {
	tc := NewTextCache()
	live := map[string]uint32{}
	for round := range 6 {
		for i := range 700 * (1 + round%3) {
			key := []rune{'a', rune(0x300 + round), rune(0x1000 + i)}
			live[string(key)] = tc.GetOrInsertChars(key)
		}
		gc := tc.GCBegin()
		for key, idx := range live {
			if []rune(key)[2]%3 == 0 {
				delete(live, key)
				continue
			}
			new_idx, ok := tc.GCMapIndex(gc, idx)
			if !ok {
				t.Fatalf("round %d: entry %q is lost", round, key)
			}
			live[key] = new_idx
		}
		tc.GCEnd(gc)
		if int(tc.NumEntries()) != len(live) {
			t.Fatalf("round %d: %d entries instead of %d", round, tc.NumEntries(), len(live))
		}
		for key, idx := range live {
			if got := string(tc.CharsAtIndex(idx)); got != key || tc.GetOrInsertChars([]rune(key)) != idx {
				t.Fatalf("round %d: entry %d is %q instead of %q", round, idx, got, key)
			}
		}
	}
}
