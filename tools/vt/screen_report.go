// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"

	"github.com/kovidgoyal/kitty"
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

// ESC # 8, DECALN
func (self *Screen) Align() {
	self.ssr_screen_erased()
	self.margin_top, self.margin_bottom = 0, self.lines-1
	self.CursorPosition(1, 1)
	self.linebuf.Clear()
	for y := uint(0); y < self.lines; y++ {
		self.linebuf.Line(y).ClearText(0, self.columns, 'E')
		self.linebuf.MarkLineDirty(y)
	}
}

// OSC 30001 and OSC 30101
func (self *Screen) PushDynamicColors() { self.PushColors(0) }
func (self *Screen) PopDynamicColors()  { self.PopColors(0) }

// CSI SP S, in the part of the screen that is not left to the host to render
func (self *Screen) SetBidiDirection(direction uint, flags uint) {
	if direction <= 2 {
		self.bidi_rtl = direction == 2
	}
}

// The version of kitty in the replies to CSI > c and XTVERSION. Matches PRIMARY_VERSION, SECONDARY_VERSION and
// XT_VERSION from setup.py
func kitty_primary_version() int   { return kitty.Version.Major + 4000 }
func kitty_secondary_version() int { return kitty.Version.Minor }
func kitty_xt_version() string {
	return fmt.Sprintf("%d.%d.%d", kitty.Version.Major, kitty.Version.Minor, kitty.Version.Patch)
}

// CSI > c, secondary device attributes: a VT-220 with the version of kitty. The primary device attributes, CSI c,
// depend on the clipboard settings, so the host replies to them, as kitty does in Python. Matches
// report_device_attributes()
func (self *Screen) ReportDeviceAttributes(which uint, start_modifier byte) {
	if which == 0 && start_modifier == '>' {
		self.write_csi(fmt.Sprintf(">1;%d;%dc", kitty_primary_version(), kitty_secondary_version()))
	}
}

// CSI > q, XTVERSION. Matches screen_xtversion()
func (self *Screen) XTVersion(n uint) {
	if n == 0 {
		self.write_escape_code("\x1bP>|kitty(" + kitty_xt_version() + ")\x1b\\")
	}
}
