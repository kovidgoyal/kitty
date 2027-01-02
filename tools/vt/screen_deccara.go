// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// Apply SGR params to the style of a cell, as DECCARA does
func (self *Screen) apply_sgr_to_cells(cells []Cell, params []int32, is_group bool) {
	if len(params) == 0 {
		params = []int32{0}
	}
	// Cells in a region usually have only a few distinct styles, remember the last mapping
	last_old, last_new := ^uint32(0), uint32(0)
	for i := range cells {
		old := cells[i].W2.Style_idx()
		if old != last_old {
			st := *self.text_cache.Styles.Get(old)
			st.apply_sgr(params, is_group)
			last_old, last_new = old, self.text_cache.Styles.Intern(&st)
		}
		cells[i].W2.Set_style_idx(last_new)
	}
}

// CSI Pt;Pl;Pb;Pr;Ps $ r
func (self *Screen) DECCARA(region Region, params []int32, is_group bool) {
	top, left, bottom, right := region.Top, region.Left, region.Bottom, region.Right
	if top == 0 {
		top = 1
	}
	if left == 0 {
		left = 1
	}
	if bottom == 0 {
		bottom = uint32(self.lines)
	}
	if right == 0 {
		right = uint32(self.columns)
	}
	if self.Modes.DECOM {
		top += uint32(self.margin_top)
		bottom += uint32(self.margin_top)
	}
	// switch to zero based indexing
	top, left, bottom, right = top-1, left-1, bottom-1, right-1
	cells_of := func(y uint, x uint, num uint) []Cell {
		return self.linebuf.Line(y).Cells[x : x+num]
	}
	columns := uint(self.columns)
	if self.Modes.DECSACE || top != bottom {
		for y := uint(top); y < min(uint(bottom)+1, self.lines); y++ {
			x, num := uint(0), columns
			if self.Modes.DECSACE {
				// a rectangle
				x = min(uint(left), columns-1)
				num = 0
				if uint(right) >= x {
					num = min(uint(right)-x+1, columns-x)
				}
			} else if y == uint(top) {
				x = min(uint(left), columns-1)
				num = columns - x
			} else if y == uint(bottom) {
				num = min(uint(right)+1, columns)
			}
			if num == 0 {
				continue
			}
			self.apply_sgr_to_cells(cells_of(y, x, num), params, is_group)
			self.linebuf.MarkLineDirty(y)
			self.IsDirty = true
		}
	} else if uint(top) < self.lines {
		x := min(uint(left), columns-1)
		num := uint(0)
		if uint(right) >= x {
			num = min(columns-x, uint(right)-x+1)
		}
		if num > 0 {
			self.apply_sgr_to_cells(cells_of(uint(top), x, num), params, is_group)
			self.linebuf.MarkLineDirty(uint(top))
			self.IsDirty = true
		}
	}
}

// DCS $ q, the DECRQSS requests for the state of the screen. DCS + q requests
// are for the host to handle as they need its terminfo.
func (self *Screen) RequestCapabilities(kind byte, query []byte) {
	if kind != '$' {
		return
	}
	var ans string
	switch string(query) {
	case " q": // cursor shape DECSCUSR
		shape, nb := 1, self.Cursor.NonBlinking
		switch self.Cursor.Shape {
		case CURSOR_BLOCK:
			shape = 1
		case CURSOR_UNDERLINE:
			shape = 3
		case CURSOR_BEAM:
			shape = 5
		default:
			nb = false
		}
		if nb {
			shape++
		}
		ans = fmt.Sprintf("1$r%d q", shape)
	case "m": // SGR
		if s := style_as_sgr(&self.Cursor.Style, &CellStyle{}); s != "" {
			ans = "1$r0;" + s + "m"
		} else {
			ans = "1$rm"
		}
	case "r": // DECSTBM
		ans = fmt.Sprintf("1$r%d;%dr", self.margin_top+1, self.margin_bottom+1)
	case "*x": // DECSACE
		n := 0
		if self.Modes.DECSACE {
			n = 2
		}
		ans = fmt.Sprintf("1$r%d*x", n)
	default:
		ans = "0$r"
	}
	self.write_escape_code("\x1bP" + ans + "\x1b\\")
}
