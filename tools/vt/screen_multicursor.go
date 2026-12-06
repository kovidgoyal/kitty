// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"slices"
	"strings"
)

var _ = fmt.Print

// Dynamic color types, as in kitty/colors.h
type DynamicColorType uint8

const (
	COLOR_NOT_SET DynamicColorType = iota
	COLOR_IS_SPECIAL
	COLOR_IS_INDEX
	COLOR_IS_RGB
)

type DynamicColor struct {
	Type DynamicColorType
	RGB  uint32
}

type ExtraCursor struct {
	// The row * columns + column of the cell the cursor is in
	cell  uint
	shape uint8
}

// The cursors in addition to the main cursor, see the multiple cursors protocol
type extra_cursors_state struct {
	locations []ExtraCursor
	// The colors of the text under the extra cursors and of the cursors
	color struct{ cursor, text DynamicColor }
}

func (self *Screen) ExtraCursors() []ExtraCursor { return self.extra_cursors.locations }

func (self *Screen) clear_extra_cursors() {
	self.extra_cursors.locations = self.extra_cursors.locations[:0]
}

func (c DynamicColor) as_multi_cursor_param() string {
	switch c.Type {
	case COLOR_IS_SPECIAL:
		return "1"
	case COLOR_IS_INDEX:
		return fmt.Sprintf("5:%d", c.RGB&0xff)
	case COLOR_IS_RGB:
		return fmt.Sprintf("2:%d:%d:%d", (c.RGB>>16)&0xff, (c.RGB>>8)&0xff, c.RGB&0xff)
	}
	return "0"
}

// CSI > SP q. As the C Screen, a first of 0 with no params is a query for the
// supported shapes, which a query of the shape 0 with no params cannot be told apart from.
func (self *Screen) MultiCursor(queried_shape int32, params []int32) {
	if len(params) == 0 {
		switch queried_shape {
		case 0:
			self.write_csi(">1;2;3;29;30;40;100;101 q")
		case 100:
			var sb strings.Builder
			sb.WriteString(">100;")
			for _, c := range self.extra_cursors.locations {
				y := c.cell / self.columns
				x := c.cell - y*self.columns
				shape := int(c.shape)
				if shape > 3 {
					shape = 29
				}
				fmt.Fprintf(&sb, "%d:2:%d:%d;", shape, y+1, x+1)
			}
			ans := strings.TrimSuffix(sb.String(), ";")
			self.write_csi(ans + " q")
		case 101:
			self.write_csi(">101;30:" + self.extra_cursors.color.text.as_multi_cursor_param() + ";40:" +
				self.extra_cursors.color.cursor.as_multi_cursor_param() + " q")
		}
		return
	}
	if queried_shape == 30 || queried_shape == 40 {
		ecc := &self.extra_cursors.color.text
		if queried_shape == 40 {
			ecc = &self.extra_cursors.color.cursor
		}
		switch params[0] {
		case 0:
			ecc.Type = COLOR_NOT_SET
		case 1:
			ecc.Type = COLOR_IS_SPECIAL
		case 2:
			if len(params) > 3 {
				ecc.Type = COLOR_IS_RGB
				ecc.RGB = uint32(((params[1] & 0xff) << 16) | ((params[2] & 0xff) << 8) | (params[3] & 0xff))
			}
		case 5:
			if len(params) > 1 {
				ecc.Type = COLOR_IS_INDEX
				ecc.RGB = uint32(params[1] & 0xff)
			}
		}
		return
	}
	var shape uint8
	switch queried_shape {
	case 29:
		shape = 4
	case 0, 1, 2, 3:
		shape = uint8(queried_shape)
	default:
		return
	}
	typ := params[0]
	params = params[1:]
	switch typ {
	case 0, 2:
		if typ == 0 {
			params = []int32{int32(min(self.Cursor.Y, self.lines-1)) + 1, int32(min(self.Cursor.X, self.columns-1)) + 1}
		}
		cursors := make(map[uint]uint8, len(self.extra_cursors.locations))
		for _, c := range self.extra_cursors.locations {
			cursors[c.cell] = c.shape
		}
		for i := 0; i+1 < len(params); i += 2 {
			y, x := uint(params[i])-1, uint(params[i+1])-1
			if shape == 0 {
				delete(cursors, y*self.columns+x)
			} else if y < self.lines && x < self.columns {
				cursors[y*self.columns+x] = shape
			}
		}
		self.clear_extra_cursors()
		for cell, shape := range cursors {
			self.extra_cursors.locations = append(self.extra_cursors.locations, ExtraCursor{cell: cell, shape: shape})
		}
		slices.SortFunc(self.extra_cursors.locations, func(a, b ExtraCursor) int { return int(a.cell) - int(b.cell) })
	case 4:
		if len(params) < 4 { // full screen
			self.clear_extra_cursors()
			if shape >= 1 && shape <= 4 {
				for cell := uint(0); cell < self.lines*self.columns; cell++ {
					self.extra_cursors.locations = append(self.extra_cursors.locations, ExtraCursor{cell: cell, shape: shape})
				}
			}
			return
		}
		kept := self.extra_cursors.locations[:0]
		for _, c := range self.extra_cursors.locations {
			y := c.cell / self.columns
			x := c.cell - self.columns*y
			in_some_region := false
			for i := 0; i+3 < len(params) && !in_some_region; i += 4 {
				top, left, bottom, right := uint(params[i])-1, uint(params[i+1])-1, uint(params[i+2])-1, uint(params[i+3])-1
				in_some_region = top <= y && y <= bottom && left <= x && x <= right
			}
			if !in_some_region {
				kept = append(kept, c)
			}
		}
		self.extra_cursors.locations = kept
		if shape != 0 {
			for i := 0; i+3 < len(params); i += 4 {
				top, left, bottom, right := uint(params[i])-1, uint(params[i+1])-1, uint(params[i+2])-1, uint(params[i+3])-1
				bottom = min(bottom, self.lines-1)
				right = min(right, self.columns-1)
				if right < left || bottom < top {
					continue
				}
				for y := top; y <= bottom; y++ {
					for x := left; x <= right; x++ {
						self.extra_cursors.locations = append(self.extra_cursors.locations, ExtraCursor{cell: y*self.columns + x, shape: shape})
					}
				}
			}
		}
	}
}
