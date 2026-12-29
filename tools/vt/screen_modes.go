// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The modes that can be set with SM and RM, as in kitty/modes.h. The private
// modes are shifted left by 5, so they can be told apart from the public ones.
const (
	LNM                           = 20
	IRM                           = 4
	BDSM                          = 8
	DECCKM                        = 1 << 5
	DECCOLM                       = 3 << 5
	DECSCLM                       = 4 << 5
	DECSCNM                       = 5 << 5
	DECARM                        = 8 << 5
	DECOM                         = 6 << 5
	DECAWM                        = 7 << 5
	CONTROL_CURSOR_BLINK          = 12 << 5
	DECTCEM                       = 25 << 5
	DECNRCM                       = 42 << 5
	MOUSE_BUTTON_TRACKING         = 1000 << 5
	MOUSE_MOTION_TRACKING         = 1002 << 5
	MOUSE_MOVE_TRACKING           = 1003 << 5
	FOCUS_TRACKING                = 1004 << 5
	MOUSE_UTF8_MODE               = 1005 << 5
	MOUSE_SGR_MODE                = 1006 << 5
	MOUSE_URXVT_MODE              = 1015 << 5
	MOUSE_SGR_PIXEL_MODE          = 1016 << 5
	SAVE_CURSOR                   = 1048 << 5
	TOGGLE_ALT_SCREEN_1           = 47 << 5
	TOGGLE_ALT_SCREEN_2           = 1047 << 5
	ALTERNATE_SCREEN              = 1049 << 5
	BRACKETED_PASTE               = 2004 << 5
	PENDING_UPDATE                = 2026 << 5
	COLOR_PREFERENCE_NOTIFICATION = 2031 << 5
	VISIBILITY_REPORTS            = 2033 << 5
	BIDI_AUTODETECT               = 2501 << 5
	INBAND_RESIZE_NOTIFICATION    = 2048 << 5
	PASTE_EVENTS                  = 5522 << 5
	DETAILED_MOUSE_EVENTS         = 5523 << 5
	HANDLE_TERMIOS_SIGNALS        = 19997 << 5
	// Enable/disable the input method (IME), compatible with the foot terminal
	IME_INPUT = 737769 << 5
	// The same mode as IME_INPUT, the IME open/close mode of RLogin, used by
	// terminals whose parameters cannot hold 737769, such as Ghostty
	IME_OPEN_CLOSE = 8441 << 5
)

type MouseTrackingMode uint8

const (
	NO_TRACKING MouseTrackingMode = iota
	BUTTON_MODE
	MOTION_MODE
	ANY_MODE
)

type MouseTrackingProtocol uint8

const (
	NORMAL_PROTOCOL MouseTrackingProtocol = iota
	UTF8_PROTOCOL
	SGR_PROTOCOL
	URXVT_PROTOCOL
	SGR_PIXEL_PROTOCOL
)

type ScreenModes struct {
	LNM, IRM, DECTCEM, DECSCNM, DECOM, DECAWM, DECCOLM, DECARM, DECCKM, COLOR_PREFERENCE_NOTIFICATION, BRACKETED_PASTE, FOCUS_TRACKING bool
	DECSACE, HANDLE_TERMIOS_SIGNALS, INBAND_RESIZE_NOTIFICATION, PASTE_EVENTS, VISIBILITY_REPORTS, DETAILED_MOUSE_EVENTS, BDSM         bool
	BIDI_AUTODETECT, IME_INPUT                                                                                                         bool
	MouseTrackingMode                                                                                                                  MouseTrackingMode
	MouseTrackingProtocol                                                                                                              MouseTrackingProtocol
}

// The modes of a new screen
func default_screen_modes() ScreenModes {
	return ScreenModes{DECAWM: true, DECTCEM: true, DECARM: true, IME_INPUT: true}
}

func mode_const(mode uint, private bool) uint {
	if private {
		return mode << 5
	}
	return mode
}

func (self *Screen) write_csi(data string) {
	self.write_escape_code("\x1b[" + data)
}

// Replies are read by whatever is running in the window, so a newline or other
// control code in one could submit what has been typed at a shell prompt
func is_safe_reply(data string) bool {
	for i := range len(data) {
		if data[i] < ' ' && data[i] != 0x1b {
			return false
		}
	}
	return true
}

func (self *Screen) write_escape_code(data string) {
	if self.Output != nil && is_safe_reply(data) {
		_, _ = self.Output.Write([]byte(data)) // documented on Output
	}
}

func (self *Screen) SetMode(mode uint, private bool) {
	self.set_mode_from_const(mode_const(mode, private), true)
}

func (self *Screen) ResetMode(mode uint, private bool) {
	self.set_mode_from_const(mode_const(mode, private), false)
}

func (self *Screen) set_mouse_mode(val bool, v MouseTrackingMode) {
	self.Modes.MouseTrackingMode = NO_TRACKING
	if val {
		self.Modes.MouseTrackingMode = v
	}
}

func (self *Screen) set_mouse_protocol(val bool, v MouseTrackingProtocol) {
	self.Modes.MouseTrackingProtocol = NORMAL_PROTOCOL
	if val {
		self.Modes.MouseTrackingProtocol = v
	}
}

func (self *Screen) set_mode_from_const(mode uint, val bool) {
	m := &self.Modes
	switch mode {
	case LNM:
		m.LNM = val
	case PASTE_EVENTS:
		m.PASTE_EVENTS = val
	case IRM:
		m.IRM = val
	case DECARM:
		m.DECARM = val
	case BRACKETED_PASTE:
		m.BRACKETED_PASTE = val
	case FOCUS_TRACKING:
		m.FOCUS_TRACKING = val
	case COLOR_PREFERENCE_NOTIFICATION:
		m.COLOR_PREFERENCE_NOTIFICATION = val
	case HANDLE_TERMIOS_SIGNALS:
		m.HANDLE_TERMIOS_SIGNALS = val
	case MOUSE_BUTTON_TRACKING:
		self.set_mouse_mode(val, BUTTON_MODE)
	case MOUSE_MOTION_TRACKING:
		self.set_mouse_mode(val, MOTION_MODE)
	case MOUSE_MOVE_TRACKING:
		self.set_mouse_mode(val, ANY_MODE)
	case MOUSE_UTF8_MODE:
		self.set_mouse_protocol(val, UTF8_PROTOCOL)
	case MOUSE_SGR_MODE:
		self.set_mouse_protocol(val, SGR_PROTOCOL)
	case MOUSE_SGR_PIXEL_MODE:
		self.set_mouse_protocol(val, SGR_PIXEL_PROTOCOL)
	case MOUSE_URXVT_MODE:
		self.set_mouse_protocol(val, URXVT_PROTOCOL)
	case DETAILED_MOUSE_EVENTS:
		m.DETAILED_MOUSE_EVENTS = val
	case DECSCLM, DECNRCM: // we ignore these modes
	case BDSM:
		m.BDSM = val
	case BIDI_AUTODETECT:
		m.BIDI_AUTODETECT = val
	case IME_INPUT, IME_OPEN_CLOSE:
		m.IME_INPUT = val
	case DECCKM:
		m.DECCKM = val
	case DECTCEM:
		m.DECTCEM = val
	case DECSCNM:
		// Render screen in reverse video
		if m.DECSCNM != val {
			m.DECSCNM = val
			self.IsDirty = true
		}
	case DECOM:
		m.DECOM = val
		// According to `vttest`, DECOM should also home the cursor, see
		// vttest/main.c:369.
		self.CursorPosition(1, 1)
	case DECAWM:
		m.DECAWM = val
	case DECCOLM:
		m.DECCOLM = val
		if val {
			// When DECCOLM mode is set, the screen is erased and the cursor
			// moves to the home position.
			self.EraseInDisplay(2, false)
			self.CursorPosition(1, 1)
		}
	case CONTROL_CURSOR_BLINK:
		self.Cursor.NonBlinking = !val
	case SAVE_CURSOR:
		if val {
			self.SaveCursor()
		} else {
			self.RestoreCursor()
		}
	case TOGGLE_ALT_SCREEN_1, TOGGLE_ALT_SCREEN_2, ALTERNATE_SCREEN:
		if val == self.IsMainLineBuf() {
			if !val && mode == TOGGLE_ALT_SCREEN_2 { // xterm clears the alternate screen when leaving it with 1047
				self.clear_alt_screen()
			}
			self.toggle_screen_buffer(mode == ALTERNATE_SCREEN, mode == ALTERNATE_SCREEN)
		}
	case PENDING_UPDATE:
		self.pause_rendering(val)
	case INBAND_RESIZE_NOTIFICATION:
		m.INBAND_RESIZE_NOTIFICATION = val
	case VISIBILITY_REPORTS:
		m.VISIBILITY_REPORTS = val
		if val {
			self.send_visibility_report()
		}
	}
}

func (self *Screen) send_visibility_report() {
	if self.visibility_state != 2 {
		self.write_csi("?999;1n")
	} else {
		self.write_csi("?999;2n")
	}
}

// Tell the Screen whether it is visible, which is reported to the child when
// it has asked for visibility reports
func (self *Screen) SetVisible(potentially_visible bool) {
	state := uint8(2)
	if potentially_visible {
		state = 1
	}
	if self.visibility_state != state {
		self.visibility_state = state
		if self.Modes.VISIBILITY_REPORTS {
			self.send_visibility_report()
		}
	}
}

func (self *Screen) DECSACE(n uint) {
	self.Modes.DECSACE = n == 2
}

func (self *Screen) ReportModeStatus(which uint, private bool) {
	q := mode_const(which, private)
	m := &self.Modes
	var ans uint
	known := func(on bool) {
		ans = 2
		if on {
			ans = 1
		}
	}
	switch q {
	case LNM:
		known(m.LNM)
	case IRM:
		known(m.IRM)
	case DECTCEM:
		known(m.DECTCEM)
	case DECSCNM:
		known(m.DECSCNM)
	case DECOM:
		known(m.DECOM)
	case DECAWM:
		known(m.DECAWM)
	case DECCOLM:
		known(m.DECCOLM)
	case DECARM:
		known(m.DECARM)
	case DECCKM:
		known(m.DECCKM)
	case BRACKETED_PASTE:
		known(m.BRACKETED_PASTE)
	case FOCUS_TRACKING:
		known(m.FOCUS_TRACKING)
	case COLOR_PREFERENCE_NOTIFICATION:
		known(m.COLOR_PREFERENCE_NOTIFICATION)
	case VISIBILITY_REPORTS:
		known(m.VISIBILITY_REPORTS)
	case INBAND_RESIZE_NOTIFICATION:
		known(m.INBAND_RESIZE_NOTIFICATION)
	case PASTE_EVENTS:
		known(m.PASTE_EVENTS)
	case DETAILED_MOUSE_EVENTS:
		known(m.DETAILED_MOUSE_EVENTS)
	case IME_INPUT, IME_OPEN_CLOSE:
		known(m.IME_INPUT)
	case TOGGLE_ALT_SCREEN_1, TOGGLE_ALT_SCREEN_2, ALTERNATE_SCREEN:
		known(!self.IsMainLineBuf())
	case MOUSE_BUTTON_TRACKING:
		known(m.MouseTrackingMode == BUTTON_MODE)
	case MOUSE_MOTION_TRACKING:
		known(m.MouseTrackingMode == MOTION_MODE)
	case MOUSE_MOVE_TRACKING:
		known(m.MouseTrackingMode == ANY_MODE)
	case MOUSE_SGR_MODE:
		known(m.MouseTrackingProtocol == SGR_PROTOCOL)
	case MOUSE_UTF8_MODE:
		known(m.MouseTrackingProtocol == UTF8_PROTOCOL)
	case MOUSE_SGR_PIXEL_MODE:
		known(m.MouseTrackingProtocol == SGR_PIXEL_PROTOCOL)
	case PENDING_UPDATE:
		known(self.RenderingPaused)
	case BDSM:
		if self.ForceLTR {
			ans = 4
		} else {
			known(m.BDSM)
		}
	case BIDI_AUTODETECT:
		if self.ForceLTR {
			ans = 4
		} else {
			known(m.BIDI_AUTODETECT)
		}
	}
	prefix := ""
	if private {
		prefix = "?"
	}
	self.write_csi(fmt.Sprintf("%s%d;%d$y", prefix, which, ans))
}

// Copy the state of a mode between the current and the saved modes
func (self *Screen) copy_specific_mode(mode uint, src, dest *ScreenModes) {
	do_side_effects := dest == &self.Modes
	side_effects := func(on bool, current *bool) {
		if do_side_effects {
			self.set_mode_from_const(mode, on)
		} else {
			*current = on
		}
	}
	switch mode {
	case LNM:
		dest.LNM = src.LNM
	case IRM:
		dest.IRM = src.IRM
	case DECARM:
		dest.DECARM = src.DECARM
	case BRACKETED_PASTE:
		dest.BRACKETED_PASTE = src.BRACKETED_PASTE
	case FOCUS_TRACKING:
		dest.FOCUS_TRACKING = src.FOCUS_TRACKING
	case COLOR_PREFERENCE_NOTIFICATION:
		dest.COLOR_PREFERENCE_NOTIFICATION = src.COLOR_PREFERENCE_NOTIFICATION
	case PASTE_EVENTS:
		dest.PASTE_EVENTS = src.PASTE_EVENTS
	case DETAILED_MOUSE_EVENTS:
		side_effects(src.DETAILED_MOUSE_EVENTS, &dest.DETAILED_MOUSE_EVENTS)
	case IME_INPUT, IME_OPEN_CLOSE: // both are the same mode
		dest.IME_INPUT = src.IME_INPUT
	case INBAND_RESIZE_NOTIFICATION:
		dest.INBAND_RESIZE_NOTIFICATION = src.INBAND_RESIZE_NOTIFICATION
	case VISIBILITY_REPORTS:
		dest.VISIBILITY_REPORTS = src.VISIBILITY_REPORTS
	case DECCKM:
		dest.DECCKM = src.DECCKM
	case DECTCEM:
		dest.DECTCEM = src.DECTCEM
	case DECAWM:
		dest.DECAWM = src.DECAWM
	case MOUSE_BUTTON_TRACKING, MOUSE_MOTION_TRACKING, MOUSE_MOVE_TRACKING:
		dest.MouseTrackingMode = src.MouseTrackingMode
	case MOUSE_UTF8_MODE, MOUSE_SGR_MODE, MOUSE_URXVT_MODE:
		dest.MouseTrackingProtocol = src.MouseTrackingProtocol
	case DECSCLM, DECNRCM: // we ignore these modes
	case DECSCNM:
		if dest.DECSCNM != src.DECSCNM {
			dest.DECSCNM = src.DECSCNM
			if do_side_effects {
				self.IsDirty = true
			}
		}
	case DECOM:
		side_effects(src.DECOM, &dest.DECOM)
	case DECCOLM:
		side_effects(src.DECCOLM, &dest.DECCOLM)
	case BDSM: // kitty extension
		side_effects(src.BDSM, &dest.BDSM)
	case BIDI_AUTODETECT:
		side_effects(src.BIDI_AUTODETECT, &dest.BIDI_AUTODETECT)
	}
}

func (self *Screen) SaveMode(mode uint, private bool) { // XTSAVE
	self.copy_specific_mode(mode_const(mode, private), &self.Modes, &self.saved_modes)
}

func (self *Screen) RestoreMode(mode uint, private bool) { // XTRESTORE
	self.copy_specific_mode(mode_const(mode, private), &self.saved_modes, &self.Modes)
}

func (self *Screen) copy_specific_modes(src, dest *ScreenModes) {
	for _, mode := range []uint{
		LNM, IRM, DECARM, BRACKETED_PASTE, FOCUS_TRACKING, COLOR_PREFERENCE_NOTIFICATION, INBAND_RESIZE_NOTIFICATION, VISIBILITY_REPORTS,
		PASTE_EVENTS, DETAILED_MOUSE_EVENTS, DECCKM, DECTCEM, DECAWM, MOUSE_BUTTON_TRACKING, MOUSE_UTF8_MODE, DECSCNM, BDSM, BIDI_AUTODETECT,
		IME_INPUT,
	} {
		self.copy_specific_mode(mode, src, dest)
	}
}

// kitty extension to XTSAVE that saves a bunch of no side-effect modes
func (self *Screen) SaveModes() {
	self.copy_specific_modes(&self.Modes, &self.saved_modes)
	self.saved_bidi_rtl = self.bidi_rtl
}

// kitty extension to XTRESTORE that saves a bunch of no side-effect modes
func (self *Screen) RestoreModes() {
	self.copy_specific_modes(&self.saved_modes, &self.Modes)
	self.bidi_rtl = self.saved_bidi_rtl
}

func (self *Screen) ReportDeviceStatus(which uint, private bool) {
	switch which {
	case 5: // device status
		self.write_csi("0n")
	case 6: // cursor position
		x, y := self.Cursor.X, self.Cursor.Y
		if x >= self.columns {
			// A wrap at the bottom margin scrolls the region, leaving the cursor on the same row
			if self.Modes.DECAWM && y < self.lines-1 && y != self.margin_bottom {
				x = 0
				y++
			} else {
				x--
			}
		}
		if self.Modes.DECOM {
			y -= min(y, self.margin_top)
		}
		prefix := ""
		if private {
			prefix = "?"
		}
		// 1-based indexing
		self.write_csi(fmt.Sprintf("%s%d;%dR", prefix, y+1, x+1))
	case 998: // https://rockorager.dev/misc/visibility-reports/
		if private {
			self.send_visibility_report()
		}
	}
}

// The flags of the kitty keyboard protocol, the stack has room for 8 entries,
// the 0x80 bit marks the entries that are in use
func (self *Screen) key_flags_index() (idx int, ok bool) {
	for i := len(self.key_encoding_flags) - 1; i >= 0; i-- {
		if self.key_encoding_flags[i]&0x80 != 0 {
			return i, true
		}
	}
	return 0, false
}

func (self *Screen) CurrentKeyEncodingFlags() uint8 {
	if idx, ok := self.key_flags_index(); ok {
		return self.key_encoding_flags[idx] & 0x7f
	}
	return 0
}

func (self *Screen) ReportKeyEncodingFlags() {
	self.write_csi(fmt.Sprintf("?%du", self.CurrentKeyEncodingFlags()))
}

func (self *Screen) SetKeyEncodingFlags(val, how uint) {
	idx, _ := self.key_flags_index()
	q := uint8(val & 0x7f)
	switch how {
	case 1:
		self.key_encoding_flags[idx] = q
	case 2:
		self.key_encoding_flags[idx] |= q
	case 3:
		self.key_encoding_flags[idx] &^= q
	}
	self.key_encoding_flags[idx] |= 0x80
}

func (self *Screen) PushKeyEncodingFlags(val uint) {
	q := uint8(val & 0x7f)
	sz := len(self.key_encoding_flags)
	current_idx, _ := self.key_flags_index()
	if current_idx == sz-1 {
		copy(self.key_encoding_flags[:sz-1], self.key_encoding_flags[1:])
	} else {
		self.key_encoding_flags[current_idx] |= 0x80
		current_idx++
	}
	self.key_encoding_flags[current_idx] = 0x80 | q
}

func (self *Screen) PopKeyEncodingFlags(num uint) {
	for i := len(self.key_encoding_flags) - 1; num > 0 && i >= 0; i-- {
		if self.key_encoding_flags[i]&0x80 != 0 {
			num--
			self.key_encoding_flags[i] = 0
		}
	}
}

func (self *Screen) ModifyOtherKeys(level uint, flags uint) {}

const (
	NO_CURSOR_SHAPE uint8 = iota
	CURSOR_BLOCK
	CURSOR_BEAM
	CURSOR_UNDERLINE
	CURSOR_HOLLOW
)

// DECSCUSR, CSI SP q
func (self *Screen) SetCursorShape(mode uint, end_modifier byte) {
	if end_modifier != ' ' {
		return
	}
	shape, blink := NO_CURSOR_SHAPE, true
	if mode > 0 {
		blink = mode%2 != 0
		switch {
		case mode < 3:
			shape = CURSOR_BLOCK
		case mode < 5:
			shape = CURSOR_UNDERLINE
		case mode < 7:
			shape = CURSOR_BEAM
		}
	}
	self.Cursor.Shape = shape
	self.Cursor.NonBlinking = !blink
}
