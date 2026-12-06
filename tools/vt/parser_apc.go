// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

const base64_alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

var base64_values = func() (ans [256]uint8) {
	for i := range ans {
		ans[i] = 255
	}
	for i := 0; i < len(base64_alphabet); i++ {
		ans[base64_alphabet[i]] = uint8(i)
	}
	return
}()

// Decode base64 as the C parser does, the data is decoded up to the first char
// that is not in the base64 alphabet, which includes padding, so invalid data
// is truncated and not an error. The result is valid until the next call.
func (self *Parser) decode_base64_payload(src []byte) []byte {
	if n := len(src)/4*3 + 3; cap(self.base64_buf) < n {
		self.base64_buf = make([]byte, 0, n)
	}
	dst := self.base64_buf[:0]
	var acc uint32
	var num_chars int
	for _, ch := range src {
		v := base64_values[ch]
		if v > 63 {
			break
		}
		// bits of earlier groups that are shifted up do not affect the bytes
		acc = acc<<6 | uint32(v)
		num_chars++
		switch num_chars {
		case 2:
			dst = append(dst, byte(acc>>4))
		case 3:
			dst = append(dst, byte(acc>>2))
		case 4:
			dst = append(dst, byte(acc))
			num_chars = 0
		}
	}
	return dst
}

func (self *Parser) dispatch_apc(buf []byte) {
	if len(buf) < 2 {
		return
	}
	switch buf[0] {
	case 'G':
		self.parse_graphics_code(buf)
	case '2':
		self.dispatch_glyph_code(buf)
	default:
		self.errorf("Unrecognized APC code: 0x%x", buf[0])
	}
}
