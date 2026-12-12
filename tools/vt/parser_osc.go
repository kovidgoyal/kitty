// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"fmt"
	"sync/atomic"
)

var _ = fmt.Print

const (
	text_size_code        = 66
	dnd_code              = 72
	smooth_scroll_code    = 2254
	file_transfer_code    = 5113
	activation_token_code = 5524
	open_url_code         = 5525
)

// OSC 6 is reported only once for the process, as in C
var reported_osc_6 atomic.Bool

// The part of data before the first NUL
func c_string(data []byte) []byte {
	if i := bytes.IndexByte(data, 0); i > -1 {
		return data[:i]
	}
	return data
}

// OSC 8 params;url. The id is the first id=... in the params, which are
// separated by :
func parse_osc_8(data []byte) (id, url []byte, ok bool) {
	boundary := bytes.IndexByte(data, ';')
	if boundary < 0 {
		return nil, nil, false
	}
	if boundary+1 < len(data) {
		url = data[boundary+1:]
	}
	for params := data[:boundary]; len(params) > 0; {
		var token []byte
		token, params, _ = bytes.Cut(params, []byte{':'})
		if len(token) > 3 && token[0] == 'i' && token[1] == 'd' && token[2] == '=' {
			id = token[3:]
			break
		}
	}
	return id, url, true
}

func is_osc_52(code []byte) bool {
	return bytes.HasPrefix(code, []byte("52;"))
}

func (self *Parser) dispatch_osc(buf []byte, is_extended_osc bool) {
	// As in C, the code ends at the first NUL in the hyperlinks and the message for unknown codes
	code := uint(0)
	i := 0
	for ; i < min(len(buf), 5); i++ {
		num := buf[i] - '0'
		if num > 9 {
			break
		}
		code = code*10 + uint(num)
	}
	if i < len(buf) && buf[i] == ';' {
		i++
	}
	data := buf[i:]
	h := self.h
	switch code {
	case 0:
		h.SetTitle(data)
		h.SetIcon(data)
	case 1:
		h.SetIcon(data)
	case 2:
		h.SetTitle(data)
	case 5, 105:
		h.Error("Ignoring OSC 5/105, used by XTerm to change special colors used for rendering bold/italic/underline")
	case 6, 106:
		// reported only once as this is used by the benchmark kitten, causing log spam
		if reported_osc_6.CompareAndSwap(false, true) {
			h.Error("Ignoring OSC 6/106, used by XTerm to enable/disable special colors used for rendering bold/italic/underline")
		}
	case 4, 104:
		h.SetColorTableColor(code, data)
	case 7:
		h.ProcessCwdNotification(code, data)
	case 8:
		if id, url, ok := parse_osc_8(c_string(data)); ok {
			h.SetActiveHyperlink(id, url)
		} else {
			h.Error("Ignoring malformed OSC 8 code")
		}
	case 9:
		if len(data) >= 2 && data[0] == '9' && data[1] == ';' {
			// ConEmu cwd reporting: OSC 9;9;path
			h.ProcessCwdNotification(code, data[2:])
		} else {
			h.DesktopNotify(code, data)
		}
	case 99, 777, 1337:
		h.DesktopNotify(code, data)
	case 13, 14, 15, 16, 18:
		h.Error("Ignoring OSC 13,14,15,16 and 18 used for pointer and Textronic colors by XTerm")
	case 10, 11, 12, 17, 19, 22, 110, 111, 112, 117, 119:
		h.SetDynamicColor(code, data)
	case 21:
		h.ColorControl(code, data)
	case 52, 5522:
		if is_extended_osc && code == 52 {
			h.ClipboardControl(-52, data)
		} else {
			h.ClipboardControl(int(code), data)
		}
	case 46:
		h.Error("Ignoring OSC 46 used for file logging in XTerm")
	case 50:
		h.Error("Ignoring OSC 50 used for font changing in XTerm")
	case 51:
		h.Error("Ignoring OSC 51 used by emacs shell")
	case 60, 61:
		h.Error("Ignoring OSC 60/61 used for query control in XTerm")
	case text_size_code:
		self.parse_multicell_code(data)
	case dnd_code:
		self.parse_dnd_code(data)
	case smooth_scroll_code:
		self.parse_smooth_scroll_code(data)
	case 133:
		h.ShellPromptMarking(data)
	case file_transfer_code:
		h.FileTransmission(data)
	case 30001:
		h.PushDynamicColors()
	case 30101:
		h.PopDynamicColors()
	case 440:
		h.Error("Ignoring OSC 440 used for audio by mintty")
	case 633:
		h.Error("Ignoring OSC 633, use by Windows Terminal for VSCode actions")
	case 666:
		h.Error("Ignoring OSC 666, typically used by VTE terminals for shell integration")
	case 697:
		h.Error("Ignoring OSC 697, typically used by Fig for shell integration")
	case 701:
		h.Error("Ignoring OSC 701, used by mintty for locale")
	case 3008:
		h.OscContext(data)
	case 7501:
		h.ProgramStatusReport(data)
	case activation_token_code:
		h.ActivationTokenRequest(data)
	case open_url_code:
		h.OpenUrlRequest(data)
	case 7704:
		h.Error("Ignoring OSC 7704, used by mintty for ANSI colors")
	case 7750:
		h.Error("Ignoring OSC 7750, used by mintty for Emoji style")
	case 7770:
		h.Error("Ignoring OSC 7770, used by mintty for font size")
	case 7721:
		h.Error("Ignoring OSC 7721, used by mintty for copy window title")
	case 7771:
		h.Error("Ignoring OSC 7771, used by mintty for glyph coverage")
	case 7777:
		h.Error("Ignoring OSC 7777, used by mintty for window size")
	case 77119:
		h.Error("Ignoring OSC 7777, used by mintty for wide chars")
	case 9001:
		h.Error("Ignoring OSC 9001, used by windows terminal")
	default:
		self.unknown_escape_code("OSC", c_string(buf))
	}
}

// Only the first 64 bytes of the code are in the message
func (self *Parser) unknown_escape_code(name string, code []byte) {
	if len(code) < 64 {
		self.errorf("Unknown %s escape code: %s", name, code)
	} else {
		self.errorf("Unknown %s escape code: %s...", name, code[:64])
	}
}
