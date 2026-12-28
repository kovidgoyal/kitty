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

func IndexColor(idx uint8) CellColor {
	var c CellColor
	c.Set_kind(COLOR_INDEX)
	c.Set_value(uint32(idx))
	return c
}

func RGBColor(r, g, b uint8) CellColor {
	var c CellColor
	c.Set_kind(COLOR_RGB)
	c.Set_value(uint32(r)<<16 | uint32(g)<<8 | uint32(b))
	return c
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

func (c *Cell) HasText() bool { return c.Ch != 0 }

// Whether the cell has only the character ch
func (c *Cell) IsChar(ch rune) bool { return c.Ch == Ch(ch) }

func (c *Cell) SetChar(ch rune) { c.Ch = Ch(ch) & 0x7fffffff }

// Whether the cell is a space written by a tab, rather than one that is part of
// the text. They are marked with natural_width, which only multicell chars use.
func (c *Cell) is_tab_filler() bool {
	return c.W2.Is_multicell() == 0 && c.W2.Natural_width() != 0 && c.IsChar(' ')
}

// Whether the cell has no text and is not part of a multicell char
func (c *Cell) is_blank() bool {
	return c.Ch == 0 && c.W2.Is_multicell() == 0
}

// Whether the cell is the one in row y of the same multicell char as ref in the
// same column. Use this rather than trusting the y and scale of a cell when
// walking the rows of a multiline char, as the char may be partial or torn.
func (c *Cell) continues_multicell_char(ref *Cell, y uint8) bool {
	return c.W2.Is_multicell() == 1 && c.W2.Y() == y && c.W2.X() == ref.W2.X() && c.has_same_multicell_params_as(ref)
}

// Whether the cell is the one in column x of the same multicell char as ref in the same row.
func (c *Cell) continues_multicell_char_horizontally(ref *Cell, x uint8) bool {
	return c.W2.Is_multicell() == 1 && c.W2.X() == x && c.W2.Y() == ref.W2.Y() && c.has_same_multicell_params_as(ref)
}

func (c *Cell) has_same_multicell_params_as(ref *Cell) bool {
	return c.W1.Scale() == ref.W1.Scale() && c.W2.Width() == ref.W2.Width() && c.W1.Subscale_n() == ref.W1.Subscale_n() &&
		c.W1.Subscale_d() == ref.W1.Subscale_d() && c.W1.Valign() == ref.W1.Valign() && c.W1.Halign() == ref.W1.Halign() && c.Ch == ref.Ch
}

// The number of columns of the multicell char of which c is a cell, which is
// its width times its scale
func (c *Cell) multicell_x_limit() uint {
	return uint(c.W1.Scale()) * uint(c.W2.Width())
}

// The columns [start, limit) of the cells of the multicell char whose cell is
// at x in cells. Only the cells that actually continue the char are included,
// rather than trusting the x and width of cells, as the char may be split, with
// some of its cells elsewhere, by a horizontally scrolled smooth scroll
// region, or cut off by the end of the line.
func multicell_char_columns(cells []Cell, x uint) (start, limit uint) {
	ref := &cells[x]
	start, limit = x, x+1
	if ref.W2.Is_multicell() == 0 {
		return start, limit
	}
	for start > 0 && cells[start].W2.X() != 0 && cells[start-1].continues_multicell_char_horizontally(ref, cells[start].W2.X()-1) {
		start--
	}
	for limit < uint(len(cells)) && uint(cells[limit-1].W2.X())+1 < ref.multicell_x_limit() &&
		cells[limit].continues_multicell_char_horizontally(ref, cells[limit-1].W2.X()+1) {
		limit++
	}
	return start, limit
}
