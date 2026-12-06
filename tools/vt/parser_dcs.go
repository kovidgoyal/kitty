// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"fmt"
)

var _ = fmt.Print

// The kinds of @kitty-<kind>| DCS codes, @kitty-cmd{ is handled separately
var kitty_dcs_kinds = []string{
	"overlay-ready", "kitten-result", "print", "echo", "ssh", "ask", "clone", "edit", "color-scheme",
	"restore-cursor-appearance",
}

func (self *Parser) parse_kitty_dcs(buf []byte) bool {
	buf, found := bytes.CutPrefix(buf, []byte("kitty-"))
	if !found {
		return false
	}
	if bytes.HasPrefix(buf, []byte("cmd{")) {
		// the { is part of the command
		self.h.HandleKittyDCS("cmd", buf[3:])
		return true
	}
	for _, kind := range kitty_dcs_kinds {
		if data, found := bytes.CutPrefix(buf, []byte(kind+"|")); found {
			self.h.HandleKittyDCS(kind, data)
			return true
		}
	}
	return false
}

func (self *Parser) dispatch_dcs(buf []byte) {
	if len(buf) < 2 {
		return
	}
	switch buf[0] {
	case '+', '$':
		if buf[1] == 'q' {
			self.h.RequestCapabilities(buf[0], buf[2:])
		} else {
			self.unknown_escape_code("DCS", c_string(buf))
		}
	case '=':
		if len(buf) > 2 && (buf[1] == '1' || buf[1] == '2') && buf[2] == 's' {
			if buf[1] == '1' {
				self.h.StartPendingMode()
			} else {
				self.h.StopPendingMode()
			}
		} else {
			self.unknown_escape_code("DCS", c_string(buf))
		}
	case '@':
		if !self.parse_kitty_dcs(buf[1:]) {
			self.unknown_escape_code("DCS", c_string(buf))
		}
	default:
		self.unknown_escape_code("DCS", c_string(buf))
	}
}
