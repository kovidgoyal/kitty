// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"strings"
	"testing"
)

// Any payload is either parsed or refused as malformed or too large, and glyphs are released, as in
// test_vg_parsing_robustness in kitty_tests/glyph_protocol.py. Run with go test -fuzz FuzzVGParse for random payloads.
func FuzzVGParse(f *testing.F) {
	for _, x := range []string{
		"fill=nonzero,fg:M0 0H24V24Z",
		"stroke=2/butt/miter10,lin(0 0 24 0 reflect m 1 0 0 1 0 0 / 0 fg / 1 #ff000080):M2 2a10 10 0 0 1 20 0c1 1 2 2 3 3s1 1 2 2q1 1 2 2t2 2",
		"clip=1,evenodd,m 1 0 0 1 0 0:M0 0h24v24h-24z|fill=nonzero,rad(1 2 0 12 12 10 / 0 fg@0.5 / 1 #00ff00):M12 2A10 10 0 1 1 11.99 2Z",
		"fill=nonzero,fg:M0 0L1e39 0", "fill=nonzero,fg:M0 0A0 0 0 1 1 1 1", "",
	} {
		f.Add(x)
	}
	base := vg_live_glyph_memory()
	f.Fuzz(func(t *testing.T, payload string) {
		placement := GlyphPlacement{ViewBox: [4]float32{0, 0, 24, 24}, Fit: GlyphFitContain, AlignH: GlyphAlignCenter, AlignV: GlyphAlignCenter}
		g, err, msg := vg_parse([]byte(payload), &placement)
		if g == nil {
			if (err != vg_malformed && err != vg_too_large) || msg == "" {
				t.Fatalf("%q: invalid error %d %q", payload, err, msg)
			}
			return
		}
		if len(g.layers) == 0 || strings.Count(payload, "|")+1 != len(g.layers) {
			t.Fatalf("%q: %d layers", payload, len(g.layers))
		}
		for _, l := range g.layers {
			if int(l.first_verb+l.num_verbs) > len(g.verbs) || int(l.first_point) > len(g.points)/2 {
				t.Fatalf("%q: layer out of bounds", payload)
			}
		}
		g.decref()
		if m := vg_live_glyph_memory(); m != base {
			t.Fatalf("%q: live glyph memory %d after release, was %d", payload, m, base)
		}
	})
}

// Glyphs are interned by their payload and placement, so parsing the same glyph again gives the same object, counted
// once in the live memory, as in C
func TestVGInterning(t *testing.T) {
	base := vg_live_glyph_memory()
	const payload = "fill=nonzero,fg:M0 0H12V12Z"
	placement := GlyphPlacement{ViewBox: [4]float32{0, 0, 24, 24}, Fit: GlyphFitContain, AlignH: GlyphAlignCenter, AlignV: GlyphAlignCenter}
	parse := func(p GlyphPlacement) *vg_glyph {
		t.Helper()
		g, _, msg := vg_parse([]byte(payload), &p)
		if g == nil {
			t.Fatalf("failed to parse %q: %s", payload, msg)
		}
		return g
	}
	a, b := parse(placement), parse(placement)
	if a != b || a.refcnt != 2 {
		t.Fatalf("the same glyph parsed twice is not shared: %p %p refcnt: %d", a, b, a.refcnt)
	}
	if m := vg_live_glyph_memory(); m != base+a.memory_size {
		t.Fatalf("live glyph memory %d, expected %d", m, base+a.memory_size)
	}
	other_vb, other_fit := placement, placement
	other_vb.ViewBox[2] = 25
	other_fit.Fit = GlyphFitStretch
	c, d := parse(other_vb), parse(other_fit)
	if c == a || d == a || c == d {
		t.Fatal("glyphs with different placements are shared")
	}
	if m := vg_live_glyph_memory(); m != base+a.memory_size+c.memory_size+d.memory_size {
		t.Fatalf("live glyph memory %d, expected %d", m, base+a.memory_size+c.memory_size+d.memory_size)
	}
	for _, g := range []*vg_glyph{a, b, c, d} {
		g.decref()
	}
	if m := vg_live_glyph_memory(); m != base {
		t.Fatalf("live glyph memory %d after release, was %d", m, base)
	}
	// a glyph that is no longer referenced is forgotten
	if e := parse(placement); e.refcnt != 1 {
		t.Fatalf("a released glyph is reused, refcnt: %d", e.refcnt)
	} else {
		e.decref()
	}
}

// Screens share the glyphs they register, and release them when closed
func TestScreenCloseReleasesGlyphs(t *testing.T) {
	base := vg_live_glyph_memory()
	register := "\x1b_25a1;r;cp=100000;fmt=vg;vb=0 0 24 24;fill=nonzero,fg:M0 0H12V12Z\x1b\\"
	var screens [2]*Screen
	for i := range screens {
		s, err := NewScreen(8, 4, 10)
		if err != nil {
			t.Fatal(err)
		}
		// registered and bound to a cell
		new_test_parser(s).Parse([]byte(register + "\U00100000"))
		if s.glyph_registry().num_registered != 1 || s.cell_registered_glyph(&s.linebuf.cells_for_line_readonly(0)[0]) == nil {
			t.Fatalf("screen %d: the glyph is not registered and bound", i)
		}
		screens[i] = s
	}
	g := screens[0].glyph_registry().get(0x100000)
	if g != screens[1].glyph_registry().get(0x100000) || g.refcnt != 4 {
		t.Fatalf("the glyph is not shared by the screens, refcnt: %d", g.refcnt)
	}
	live := vg_live_glyph_memory()
	if live != base+g.memory_size {
		t.Fatalf("live glyph memory %d, expected %d", live, base+g.memory_size)
	}
	screens[0].Close()
	screens[0].Close() // harmless
	if g.refcnt != 2 || vg_live_glyph_memory() != live {
		t.Fatalf("after closing one screen: refcnt: %d live glyph memory: %d", g.refcnt, vg_live_glyph_memory())
	}
	screens[1].Close()
	if m := vg_live_glyph_memory(); m != base {
		t.Fatalf("live glyph memory %d after closing the screens, was %d", m, base)
	}
}
