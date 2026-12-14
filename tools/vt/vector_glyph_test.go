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
