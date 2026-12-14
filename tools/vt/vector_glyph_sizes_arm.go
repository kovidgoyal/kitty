// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

// The sizes of VGGlyph and VGLayer in C on 32 bit ARM, where pointers and size_t are 4 bytes and doubles in structs
// are aligned to 8 bytes, see vg_parse(). Measured with sizeof.
const (
	vg_c_glyph_size = 88
	vg_c_layer_size = 592
)
