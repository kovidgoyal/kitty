// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !386 && !arm

package vt

// The sizes of VGGlyph and VGLayer in C on 64 bit systems, see vg_parse(). Measured with sizeof on x86_64 and arm64.
const (
	vg_c_glyph_size = 120
	vg_c_layer_size = 592
)
