// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/emmansun/base64"
)

var _ = fmt.Print

// Decode base64 as the C parser does, the data is decoded up to the first char
// that is not in the base64 alphabet, which includes padding, so invalid data
// is truncated and not an error. The result is valid until the next call.
func (self *Parser) decode_base64_payload(src []byte) []byte {
	// The decoder skips these, but they end the data here
	for _, newline := range []byte{'\r', '\n'} {
		if i := bytes.IndexByte(src, newline); i > -1 {
			src = src[:i]
		}
	}
	if n := base64.RawStdEncoding.DecodedLen(len(src)); cap(self.base64_buf) < n {
		self.base64_buf = make([]byte, n)
	}
	dst := self.base64_buf[:cap(self.base64_buf)]
	for {
		if len(src)%4 == 1 {
			src = src[:len(src)-1] // a single char does not make a byte
		}
		n, err := base64.RawStdEncoding.Decode(dst, src)
		if err == nil {
			return dst[:n]
		}
		// decode again, only what is before the invalid char
		var invalid_at base64.CorruptInputError
		if !errors.As(err, &invalid_at) || int(invalid_at) >= len(src) {
			return dst[:n]
		}
		src = src[:invalid_at]
	}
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
