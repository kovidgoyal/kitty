// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// Parse the color after 38, 48 or 58 at params[i:], returns the index after it
// and false if there is no valid color
func parse_sgr_color(params []int32, i int) (CellColor, int, bool) {
	if i >= len(params) {
		return 0, i, false
	}
	attr := params[i]
	i++
	switch attr {
	case 5:
		if i < len(params) {
			return IndexColor(uint8(params[i])), i + 1, true
		}
	case 2:
		if i+2 < len(params) {
			// Ignore the first parameter in a four parameter RGB sequence (unused color space id)
			if i+3 < len(params) {
				i++
			}
			return RGBColor(uint8(params[i]), uint8(params[i+1]), uint8(params[i+2])), i + 3, true
		}
	}
	return 0, i, false
}

// Apply the params of a SGR code to the style, as the Screen does to the style of its cursor
func (st *CellStyle) ApplySGR(params []int32, is_group bool) { st.apply_sgr(params, is_group) }

// Set dest to the color at params[i:], returns the index after it, or i if there is no valid color
func set_sgr_color(dest *CellColor, params []int32, i int) int {
	if c, j, ok := parse_sgr_color(params, i); ok {
		*dest = c
		return j
	}
	return i
}

// Apply SGR params to a style
func (st *CellStyle) apply_sgr(params []int32, is_group bool) {
	if len(params) == 0 {
		*st = CellStyle{}
		return
	}
	for i := 0; i < len(params); {
		attr := params[i]
		i++
		// constant cases, unlike ranges, are compiled to a jump table
		switch attr {
		case 0:
			*st = CellStyle{}
		case 1:
			st.Attrs.Set_bold(1)
		case 2:
			st.Attrs.Set_dim(1)
		case 3:
			st.Attrs.Set_italic(1)
		case 4:
			val := uint8(1)
			if is_group && i < len(params) {
				val = uint8(min(5, params[i]))
				i++
			}
			st.Attrs.Set_decoration(val)
		case 5:
			st.Attrs.Set_blink(1)
		case 7:
			st.Attrs.Set_reverse(1)
		case 9:
			st.Attrs.Set_strike(1)
		case 21:
			st.Attrs.Set_decoration(2)
		case 221:
			st.Attrs.Set_bold(0)
		case 222:
			st.Attrs.Set_dim(0)
		case 22:
			st.Attrs.Set_bold(0)
			st.Attrs.Set_dim(0)
		case 23:
			st.Attrs.Set_italic(0)
		case 24:
			st.Attrs.Set_decoration(0)
		case 25:
			st.Attrs.Set_blink(0)
		case 27:
			st.Attrs.Set_reverse(0)
		case 29:
			st.Attrs.Set_strike(0)
		case 30, 31, 32, 33, 34, 35, 36, 37:
			st.Fg = IndexColor(uint8(attr - 30))
		case 38:
			i = set_sgr_color(&st.Fg, params, i)
		case 39:
			st.Fg = 0
		case 40, 41, 42, 43, 44, 45, 46, 47:
			st.Bg = IndexColor(uint8(attr - 40))
		case 48:
			i = set_sgr_color(&st.Bg, params, i)
		case 49:
			st.Bg = 0
		case 90, 91, 92, 93, 94, 95, 96, 97:
			st.Fg = IndexColor(uint8(attr - 90 + 8))
		case 100, 101, 102, 103, 104, 105, 106, 107:
			st.Bg = IndexColor(uint8(attr - 100 + 8))
		case decoration_fg_code:
			i = set_sgr_color(&st.Decoration_fg, params, i)
		case decoration_fg_code + 1:
			st.Decoration_fg = 0
		}
		if is_group {
			break
		}
	}
}

func (self *Screen) SelectGraphicRendition(params []int32, is_group bool) {
	self.Cursor.Style.apply_sgr(params, is_group)
}
