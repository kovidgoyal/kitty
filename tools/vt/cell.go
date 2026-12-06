// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The kinds of CellColor
const (
	COLOR_DEFAULT uint8 = iota
	COLOR_INDEX
	COLOR_RGB
)

func IndexColor(idx uint8) (c CellColor) {
	c.Set_kind(COLOR_INDEX)
	c.Set_value(uint32(idx))
	return
}

func RGBColor(r, g, b uint8) (c CellColor) {
	c.Set_kind(COLOR_RGB)
	c.Set_value(uint32(r)<<16 | uint32(g)<<8 | uint32(b))
	return
}

func (c CellColor) RGB() (r, g, b uint8) {
	v := c.Value()
	return uint8(v >> 16), uint8(v >> 8), uint8(v)
}

// The formatting of a cell. The zero value is the default style. Styles are
// interned in a CellStyleTable and cells store only the index of their style.
type CellStyle struct {
	Fg, Bg, Decoration_fg CellColor
	Attrs                 CellAttrs // the mark bits are always zero
}

// A cell is 12 bytes, laid out the same as CPUCell in kitty/line.h. The
// style_idx in W2 is an index into the CellStyleTable of the screen.
type Cell struct {
	Ch Ch
	W1 CellWord1
	W2 CellWord2
}
