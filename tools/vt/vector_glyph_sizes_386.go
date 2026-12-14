// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

// The sizes of VGGlyph and VGLayer in C on i386, where pointers and size_t are 4 bytes and doubles in structs are
// aligned to 4 bytes, see vg_parse(). Measured with sizeof.
const (
	vg_c_glyph_size = 84
	vg_c_layer_size = 584
)
