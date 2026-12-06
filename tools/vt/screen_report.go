// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// CSI 14 t, CSI 16 t, CSI 18 t. The size of the OS window, CSI 14;2 t, is only
// known to the host, which should override this to report it.
func (self *Screen) ReportSize(which uint, modifier uint) {
	var code, width, height uint
	switch which {
	case 14:
		code, width, height = 4, self.CellWidth*self.columns, self.CellHeight*self.lines
	case 16:
		code, width, height = 6, self.CellWidth, self.CellHeight
	case 18:
		code, width, height = 8, self.columns, self.lines
	default:
		return
	}
	self.write_csi(fmt.Sprintf("%d;%d;%dt", code, height, width))
}
