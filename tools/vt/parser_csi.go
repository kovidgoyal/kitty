// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// Returns the one parameter of the code or defval if there is none, and false
// after reporting an error if it has more or the parameter is negative
func (self *Parser) one_param(defval int32) (uint, bool) {
	c := &self.csi
	if c.num_params > 1 {
		self.errorf("CSI code %s has %d > 1 parameters", csi_letter(c.trailer), c.num_params)
		return 0, false
	}
	v := defval
	if c.num_params > 0 {
		v = c.params[0]
	}
	if v < 0 {
		self.errorf("CSI code %s is not allowed to have negative parameter (%d)", csi_letter(c.trailer), v)
		return 0, false
	}
	return uint(v), true
}

// The same for up to two parameters
func (self *Parser) two_params(def1, def2 int32) (uint, uint, bool) {
	c := &self.csi
	if c.num_params > 2 {
		self.errorf("CSI code %s has %d > 2 parameters", csi_letter(c.trailer), c.num_params)
		return 0, 0, false
	}
	v1, v2 := def1, def2
	if c.num_params > 0 {
		v1 = c.params[0]
	}
	if c.num_params > 1 {
		v2 = c.params[1]
	}
	for _, v := range [...]int32{v1, v2} {
		if v < 0 {
			self.errorf("CSI code %s is not allowed to have negative parameter (%d)", csi_letter(c.trailer), v)
			return 0, 0, false
		}
	}
	return uint(v1), uint(v2), true
}

// Returns false after reporting an error if the code has a start or end
// modifier, special_msg is the error if modifier is special, which is not 0
func (self *Parser) no_modifiers(modifier, special byte, special_msg string) bool {
	c := &self.csi
	if c.primary == 0 && c.secondary == 0 {
		return true
	}
	if special != 0 && modifier == special {
		self.h.Error(special_msg)
	} else {
		self.errorf("CSI code %s has unsupported start modifier: %s or end modifier: %s", csi_letter(c.trailer), csi_letter(c.primary), csi_letter(c.secondary))
	}
	return false
}

func (self *Parser) dispatch_csi() {
	c := &self.csi
	switch c.trailer {
	case '@': // ICH
		if self.no_modifiers(c.secondary, ' ', "Shift left escape code not implemented") {
			if n, ok := self.one_param(1); ok {
				self.h.InsertCharacters(n)
			}
		}
	case 'b': // REP
		if n, ok := self.one_param(1); ok {
			self.h.RepeatCharacter(n)
		}
	case 'A': // CUU
		if self.no_modifiers(c.secondary, ' ', "Shift right escape code not implemented") {
			if n, ok := self.one_param(1); ok {
				self.h.CursorUp(n)
			}
		}
	case 'B', 'e': // CUD, VPR
		if n, ok := self.one_param(1); ok {
			self.h.CursorDown(n)
		}
	case 'C', 'a': // CUF, HPR
		if n, ok := self.one_param(1); ok {
			self.h.CursorForward(n)
		}
	case 'D': // CUB
		if n, ok := self.one_param(1); ok {
			self.h.CursorBack(n)
		}
	case 'E': // CNL
		if n, ok := self.one_param(1); ok {
			self.h.CursorNextLine(n)
		}
	case 'F': // CPL
		if n, ok := self.one_param(1); ok {
			self.h.CursorPrevLine(n)
		}
	case 'G', '`': // CHA, HPA
		if n, ok := self.one_param(1); ok {
			self.h.CursorToColumn(n)
		}
	case 'd': // VPA
		if n, ok := self.one_param(1); ok {
			self.h.CursorToLine(n)
		}
	case 'Z': // CBT
		if n, ok := self.one_param(1); ok {
			self.h.BackTab(n)
		}
	case 'I': // CHT
		if n, ok := self.one_param(1); ok {
			self.h.TabN(n)
		}
	case 'H', 'f': // CUP, HVP
		if y, x, ok := self.two_params(1, 1); ok {
			self.h.CursorPosition(y, x)
		}
	case 'J': // ED
		if n, ok := self.one_param(0); ok {
			self.h.EraseInDisplay(n, c.primary == '?')
		}
	case 'K': // EL
		if n, ok := self.one_param(0); ok {
			self.h.EraseInLine(n, c.primary == '?')
		}
	case 'L': // IL
		if n, ok := self.one_param(1); ok {
			self.h.InsertLines(n)
		}
	case 'M': // DL
		if n, ok := self.one_param(1); ok {
			self.h.DeleteLines(n)
		}
	case 'P': // DCH
		if c.secondary == '#' && c.primary == 0 {
			if n, ok := self.one_param(0); ok {
				self.h.PushColors(n)
			}
		} else if n, ok := self.one_param(1); ok {
			self.h.DeleteCharacters(n)
		}
	case 'X': // ECH
		if n, ok := self.one_param(1); ok {
			self.h.EraseCharacters(n)
		}
	case 'g': // TBC
		if n, ok := self.one_param(0); ok {
			self.h.ClearTabStop(n)
		}
	case 'S': // SU
		if self.no_modifiers(c.secondary, ' ', "Select presentation directions escape code not implemented") {
			if n, ok := self.one_param(1); ok {
				self.h.Scroll(n)
			}
		}
	case 'T': // SD
		if c.primary == 0 && c.secondary == '+' {
			if n, ok := self.one_param(1); ok {
				self.h.ReverseScrollAndFillFromScrollback(n)
			}
		} else if self.no_modifiers(c.primary, 0, "") {
			if n, ok := self.one_param(1); ok {
				self.h.ReverseScroll(n)
			}
		}
	default:
		self.undispatched++
	}
}
