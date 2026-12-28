// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"fmt"
)

var _ = fmt.Print

type kitty_dcs_prefix struct {
	prefix []byte
	kind   KittyDCSKind
}

// The @kitty-<kind>| DCS codes, with the | in the prefix, @kitty-cmd{ is
// handled separately
var kitty_dcs_prefixes = func() (ans []kitty_dcs_prefix) {
	for _, kind := range []KittyDCSKind{
		KittyDCSOverlayReady, KittyDCSKittenResult, KittyDCSPrint, KittyDCSEcho, KittyDCSSSH, KittyDCSAsk,
		KittyDCSClone, KittyDCSEdit, KittyDCSEdit2, KittyDCSColorScheme, KittyDCSRestoreCursorAppearance,
		KittyDCSDomain,
	} {
		ans = append(ans, kitty_dcs_prefix{[]byte(string(kind) + "|"), kind})
	}
	return
}()

func (self *Parser) parse_kitty_dcs(buf []byte) bool {
	buf, found := bytes.CutPrefix(buf, []byte("kitty-"))
	if !found {
		return false
	}
	if bytes.HasPrefix(buf, []byte("cmd{")) {
		// the { is part of the command
		self.h.HandleKittyDCS(KittyDCSCmd, buf[3:])
		return true
	}
	for _, k := range kitty_dcs_prefixes {
		if data, found := bytes.CutPrefix(buf, k.prefix); found {
			self.h.HandleKittyDCS(k.kind, data)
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
