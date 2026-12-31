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
		KittyDCSDomain, KittyDCSDomainConnect,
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
	if data, found := bytes.CutPrefix(buf, []byte("image|")); found {
		self.parse_kitty_image_dcs(data)
		return true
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

// DCS @kitty-image|<token>|<verb><handle>|<graphics command>, the handle being 16
// hex digits. Matches parse_kitty_image_dcs()
func (self *Parser) parse_kitty_image_dcs(buf []byte) {
	const prefix_sz = 1 + 16
	token := self.ImageCommandToken
	if token == "" || len(buf) <= len(token) || buf[len(token)] != '|' || string(buf[:len(token)]) != token {
		self.h.Error("Invalid token in image command")
		return
	}
	buf = buf[len(token)+1:]
	if len(buf) <= prefix_sz || buf[prefix_sz] != '|' {
		self.h.Error("Invalid image command")
		return
	}
	var handle uint64
	for _, ch := range buf[1:prefix_sz] {
		switch {
		case '0' <= ch && ch <= '9':
			handle = handle<<4 | uint64(ch-'0')
		case 'a' <= ch && ch <= 'f':
			handle = handle<<4 | uint64(ch-'a'+10)
		default:
			self.h.Error("Invalid handle in image command")
			return
		}
	}
	self.handle_verb, self.image_handle = buf[0], handle
	// parsed as a graphics command, whose first byte is skipped
	self.parse_graphics_code(buf[prefix_sz:])
	self.handle_verb, self.image_handle = 0, 0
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
