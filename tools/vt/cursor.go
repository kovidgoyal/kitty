// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The position and formatting of the cursor. The shape and blinking of the
// cursor are added with the Screen.
type Cursor struct {
	X, Y  uint
	Style CellStyle
	// A cache of the index of Style in the CellStyleTable of the screen, see
	// CellStyleTable.InternCached(). It needs no invalidation.
	style_idx uint32
}

// The index of the style of the cursor in t. Uses the cache in the cursor
// without updating it.
func (self *Cursor) style_idx_in(t *CellStyleTable) uint32 {
	idx := self.style_idx
	return t.InternCached(&self.Style, &idx)
}
