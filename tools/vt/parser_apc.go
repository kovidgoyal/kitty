// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"errors"
	"fmt"

	"github.com/kovidgoyal/kitty/3rdparty/go/base64"
	"github.com/kovidgoyal/kitty/tools/simdstring"
)

var _ = fmt.Print

// Decode base64 as the C parser does, the data is decoded up to the first char
// that is not in the base64 alphabet, which includes padding, so invalid data
// is truncated and not an error. The result is valid until the next call.
func (self *Parser) decode_base64_payload(src []byte) []byte {
	if n := base64.RawStdEncoding.DecodedLen(len(src)); cap(self.base64_buf) < n {
		self.base64_buf = make([]byte, n)
	}
	dst := self.base64_buf[:cap(self.base64_buf)]
	for {
		if len(src)%4 == 1 {
			src = src[:len(src)-1] // a single char does not make a byte
		}
		n, err := base64.RawStdEncoding.Decode(dst, src)
		if n < base64.RawStdEncoding.DecodedLen(len(src)) {
			// The decoder skips newlines, but they end the data here
			if i := simdstring.IndexByte2(src, '\r', '\n'); i > -1 {
				src = src[:i]
				continue
			}
		}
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

type error_recorder struct {
	NoopHandler
	failed bool
}

func (r *error_recorder) Error(string) { r.failed = true }

// Whether Parser accepts a graphics command with these keys, others are ignored
func ValidGraphicsKeys(keys []byte) bool {
	r := error_recorder{}
	NewParser(&r).Parse(append(append([]byte("\x1b_G"), keys...), '\x1b', '\\'))
	return !r.failed
}
