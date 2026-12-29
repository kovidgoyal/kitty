// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/simdstring"
)

var _ = fmt.Print

// The limits of kitty/vt-parser.c, where the length of an escape code is
// limited to a quarter of the input buffer
const (
	max_csi_params         = 256
	max_csi_digits         = 16
	max_escape_code_length = 1024 * 1024 / 4
	// The most input given to the UTF-8 decoder at once, which allocates
	// output for all of it, C parses at most 1MB at a time
	max_decode_size = 64 * 1024
)

const (
	bel = 0x07
	si  = 0x0f
	esc = 0x1b
)

type vte_state uint8

const (
	state_normal vte_state = iota
	state_esc
	state_csi
	state_osc
	state_dcs
	state_apc
	state_pm
	state_sos
)

// As in the error messages of kitty/vt-parser.c
func (s vte_state) String() string {
	switch s {
	case state_normal:
		return "VTE_NORMAL"
	case state_esc:
		return "VTE_ESC"
	case state_csi:
		return "VTE_CSI"
	case state_osc:
		return "VTE_OSC"
	case state_dcs:
		return "VTE_DCS"
	case state_apc:
		return "VTE_APC"
	case state_pm:
		return "VTE_PM"
	case state_sos:
		return "VTE_SOS"
	}
	return fmt.Sprintf("VTE_0x%x", uint8(s))
}

type csi_parse_state uint8

const (
	csi_start csi_parse_state = iota
	csi_body
	csi_post_secondary
)

type parsed_csi struct {
	primary, secondary, trailer byte
	state                       csi_parse_state
	num_params, num_digits      uint
	is_valid                    bool
	accumulator                 uint64
	mult                        int64
	// The number of bytes of the code seen so far
	length       int
	params       [max_csi_params]int32
	is_sub_param [max_csi_params / 64]uint64
}

func (c *parsed_csi) reset() {
	// params only has to be valid up to num_params
	c.primary, c.secondary, c.trailer = 0, 0, 0
	c.state = csi_start
	c.num_params, c.num_digits = 0, 0
	c.is_valid = false
	c.accumulator = 0
	c.mult = 1
	c.length = 0
	c.is_sub_param = [max_csi_params / 64]uint64{}
}

func (c *parsed_csi) set_sub_param(idx uint, val bool) {
	if idx >= max_csi_params {
		return
	}
	if val {
		c.is_sub_param[idx/64] |= 1 << (idx % 64)
	} else {
		c.is_sub_param[idx/64] &^= 1 << (idx % 64)
	}
}

func (c *parsed_csi) add_digit(ch byte) {
	if c.num_digits >= max_csi_digits {
		return
	}
	c.num_digits++
	c.accumulator = c.accumulator*10 + uint64(ch-'0')
}

// The most parameters of the codes parse_simple() handles, one word of is_sub_param
const max_simple_csi_params = 64

// Parse a complete CSI code at the start of data that is an optional start modifier, parameters made of only digits,
// separated by ; or :, and a trailer, which is nearly all of them, without going through the states of consume_csi().
// Returns the number of bytes in the code, having set all of c that dispatching it needs. Returns zero for anything
// else, after which c must be reset and the code parsed with consume_csi(), which also reports the errors. Matches
// csi_parse_simple() in kitty/vt-parser.c
func (c *parsed_csi) parse_simple(data []byte) int {
	var primary byte
	pos := 0
	if len(data) == 0 {
		return 0
	}
	if ch := data[0]; '<' <= ch && ch <= '?' {
		primary, pos = ch, 1
	}
	num_params, sub_params := uint(0), uint64(0)
	for pos < len(data) {
		ch := data[pos]
		if digit := ch - '0'; digit <= 9 {
			accumulator, start := uint64(digit), pos
			for {
				if pos++; pos >= len(data) {
					return 0
				}
				ch = data[pos]
				if digit = ch - '0'; digit > 9 {
					break
				}
				accumulator = accumulator*10 + uint64(digit)
			}
			if pos-start > max_csi_digits || num_params >= max_simple_csi_params {
				return 0
			}
			c.params[num_params] = int32(accumulator)
			num_params++
			if ch == ';' || ch == ':' {
				// an empty parameter is not of this form
				if pos++; pos >= len(data) || data[pos]-'0' > 9 {
					return 0
				}
				if ch == ':' {
					sub_params |= 1 << (num_params % 64)
				}
				if num_params >= max_simple_csi_params {
					return 0
				}
				continue
			}
		} else if num_params > 0 {
			return 0
		}
		if !is_csi_trailer(ch) {
			return 0
		}
		c.primary, c.secondary, c.trailer = primary, 0, ch
		c.num_params, c.is_valid = num_params, true
		c.is_sub_param = [max_csi_params / 64]uint64{sub_params}
		return pos + 1
	}
	return 0
}

func is_csi_trailer(ch byte) bool {
	// @, A-Z, a-z, `, {, |, }, ~
	return ch >= '@' && ch <= '~' && (ch < '[' || ch > '_')
}

func is_csi_secondary(ch byte) bool {
	return ch >= ' ' && ch <= '/'
}

// BEL, BS, HT, LF, VT, FF, CR, SO and SI in a CSI code are drawn as text
// without ending the code
func is_csi_embedded_control(ch byte) bool {
	return bel <= ch && ch <= si
}

func csi_letter(ch byte) string {
	if 33 <= ch && ch <= 126 {
		return string(rune(ch))
	}
	return fmt.Sprintf("0x%x", ch)
}

// A port of the VT parser in kitty/vt-parser.c. UTF-8 is decoded and invalid
// UTF-8 replaced by U+FFFD. Escape codes can be split across calls to Parse().
// Not safe for concurrent use.
type Parser struct {
	h Handler
	// Of the private command being parsed, see parse_kitty_image_dcs()
	handle_verb  byte
	image_handle uint64
	decoder      simdstring.UTF8Decoder
	state        vte_state
	// The first char of an ESC code that has two chars after the ESC, 0 if
	// none has been seen
	esc_intermediate byte
	csi              parsed_csi
	// The bytes so far of an OSC, DCS, APC, PM or SOS code, that was split
	// across calls to Parse()
	pending []byte
	one     [1]rune
	// The decoded payload of a graphics command
	base64_buf []byte
	// The commands that are passed to the handler, they are kept here as
	// passing local variables to an interface allocates them
	graphics      GraphicsCommand
	multicell     MultiCellCommand
	dnd           DnDCommand
	smooth_scroll SmoothScrollCommand
	glyph         GlyphCommand
	// When set, Unfinished() is kept up to date
	KeepUnfinished bool
	unfinished     []byte
	// When set, is told about graphics commands. start is where the code starts
	// in the data given to Parse(), -1 if it started before it, and end is where
	// it ends. command is without the ESC _ and the ST, only valid during the
	// call. Called before the handler is.
	Observer func(start, end int, command []byte)
	// Of the data being parsed, for Observer
	data_size, code_start int
	// Private commands must have it, see parse_kitty_image_dcs(). Empty to
	// reject them all.
	ImageCommandToken string
}

func NewParser(h Handler) *Parser {
	return &Parser{h: h}
}

// Whether the parser is outside of any escape code, so that the next byte
// starts text or a new escape code. A parser that is in ground state before a
// newline behaves after it like a new parser would.
func (self *Parser) InGroundState() bool { return self.state == state_normal }

// Whether the bytes parsed so far end with a complete escape code or
// character, so that nothing is waiting for the bytes after them
func (self *Parser) Idle() bool { return self.state == state_normal && !self.decoder.InCharacter() }

// The bytes parsed since the parser was last Idle(), those of an escape code
// or char that it has not finished, if KeepUnfinished is set. Giving them to a
// new parser puts it in the same state, so that it can parse what comes next
// as this one would. Valid until the next call to Parse(). They are at most
// max_escape_code_length bytes and a few more, as the parser drops longer
// codes, after which it is Idle(), except an OSC 52, which it dispatches in
// parts, then they are the part it has not dispatched, see send_part_of_osc_52().
func (self *Parser) Unfinished() []byte {
	if intro := string_intro(self.state); intro != 0 && self.KeepUnfinished {
		// the bytes of a string are those the parser keeps, see consume_string()
		self.unfinished = append(append(self.unfinished[:0], esc, intro), self.pending...)
	}
	return self.unfinished
}

// Whether the unfinished escape code can turn out to be a graphics command. If
// it is known to be one, command has what there is of it.
func (self *Parser) UnfinishedGraphicsCommand() (possible bool, command []byte) {
	switch self.state {
	case state_esc:
		return self.esc_intermediate == 0, nil
	case state_apc:
		if len(self.pending) == 0 {
			return true, nil
		}
		if self.pending[0] == 'G' {
			return true, self.pending
		}
	}
	return false, nil
}

// The byte after the ESC that starts a string in state s, or zero if s is not
// the state of a string
func string_intro(s vte_state) byte {
	switch s {
	case state_osc:
		return ']'
	case state_dcs:
		return 'P'
	case state_apc:
		return '_'
	case state_pm:
		return '^'
	case state_sos:
		return 'X'
	}
	return 0
}

// Keep the bytes since the parser was last idle, data was parsed, starting
// with the ESC at seq_start, or -1 if none started an escape code in it
func (self *Parser) keep_unfinished(data []byte, seq_start int) {
	switch {
	case self.Idle() || string_intro(self.state) != 0:
		// those of a string are made from the bytes the parser keeps, by Unfinished()
		self.unfinished = self.unfinished[:0]
	case self.state == state_normal:
		// a char cut in the middle, of at most four bytes, which started in data or before it
		i := len(data) - 1
		for i >= 0 && len(data)-i < 4 && data[i]&0xc0 == 0x80 {
			i--
		}
		if i < 0 {
			self.unfinished = append(self.unfinished, data...)
		} else {
			self.unfinished = append(self.unfinished[:0], data[i:]...)
		}
	case seq_start > -1:
		self.unfinished = append(self.unfinished[:0], data[seq_start:]...)
	default:
		// an ESC code or a CSI, which the parser drops when it is longer than max_escape_code_length
		self.unfinished = append(self.unfinished, data...)
	}
}

func (self *Parser) errorf(format string, args ...any) {
	self.h.Error(fmt.Sprintf(format, args...))
}

// Parse data, which is not retained, and call the handler. Escape codes and
// UTF-8 sequences cut off at the end of data are completed by the next call.
func (self *Parser) Parse(data []byte) {
	all, seq_start := data, -1
	self.data_size = len(data)
	for len(data) > 0 {
		switch self.state {
		case state_normal:
			// Escape codes often follow each other directly, avoid decoding no text. This is what the decoder does on
			// seeing an ESC.
			if data[0] == esc && !self.decoder.InCharacter() {
				seq_start = len(all) - len(data)
				data = self.start_escape_code(data[1:])
				continue
			}
			found_esc := self.decoder.DecodeToEsc(data[:min(len(data), max_decode_size)])
			if len(self.decoder.Output) > 0 {
				self.h.Draw(self.decoder.Output)
			}
			data = data[self.decoder.NumConsumed:]
			if found_esc {
				seq_start = len(all) - len(data) - 1
				data = self.start_escape_code(data)
			}
		case state_esc:
			self.consume_esc(data[0])
			data = data[1:]
		case state_csi:
			data = self.consume_csi(data)
		default:
			self.code_start = seq_start
			data = self.consume_string(data)
		}
	}
	if self.KeepUnfinished {
		self.keep_unfinished(all, seq_start)
	}
	finish_history_writes()
}

// Called with the data after an ESC, returns the data after what it consumed
func (self *Parser) start_escape_code(data []byte) []byte {
	// CSI is the most common code, skip the trip through consume_esc()
	if len(data) > 0 && data[0] == '[' {
		data = data[1:]
		if n := self.csi.parse_simple(data); n > 0 {
			self.state = state_normal
			self.dispatch_csi()
			return data[n:]
		}
		self.state = state_csi
		self.csi.reset()
		return data
	}
	self.state, self.esc_intermediate = state_esc, 0
	return data
}

func (self *Parser) draw_control(ch byte) {
	self.one[0] = rune(ch)
	self.h.Draw(self.one[:])
}

func (self *Parser) start_string(s vte_state) {
	self.state = s
	self.pending = self.pending[:0]
}

func (self *Parser) consume_esc(ch byte) {
	if self.esc_intermediate == 0 {
		self.state = state_normal
		switch ch {
		case 'P':
			self.start_string(state_dcs)
		case ']':
			self.start_string(state_osc)
		case '[':
			self.state = state_csi
			self.csi.reset()
		case '_':
			self.start_string(state_apc)
		case 'X':
			self.start_string(state_sos)
		case '^':
			self.start_string(state_pm)
		case '%', '(', ')', '*', '+', '-', '.', '/', ' ', '#':
			self.state, self.esc_intermediate = state_esc, ch
		case 'c':
			self.h.Reset()
		case 'D':
			self.h.Index()
		case 'E':
			self.h.NextLine()
		case 'M':
			self.h.ReverseIndex()
		case 'H':
			self.h.SetTabStop()
		case '7':
			self.h.SaveCursor()
		case '8':
			self.h.RestoreCursor()
		case '>':
			self.h.NormalKeypadMode()
		case '=':
			self.h.AlternateKeypadMode()
		default:
			self.errorf("Unknown char after ESC: 0x%x", ch)
		}
		return
	}
	prev := self.esc_intermediate
	self.state = state_normal
	switch prev {
	case '%':
		switch ch {
		case '@':
			self.h.Error("Ignoring attempt to switch to non-utf8 encoding")
		case 'G':
			self.h.Error("Ignoring attempt to switch to utf8 encoding as we are always utf-8")
		default:
			self.errorf("Unhandled Esc %% code: 0x%x", ch)
		}
	case '#':
		if ch == '8' {
			self.h.Align()
		} else {
			self.errorf("Unhandled Esc # code: 0x%x", ch)
		}
	case '(', ')':
		switch ch {
		case 'A', 'B', '0', 'U', 'V':
			self.h.DesignateCharset(prev-'(', ch)
		default:
			self.errorf("Unknown charset: 0x%x", ch)
		}
	case ' ':
		switch ch {
		case 'F', 'G':
			self.h.Error("Ignoring attempt to turn on/off C1 controls as we only support C0 controls")
		default:
			self.errorf("Unhandled ESC SP escape code: 0x%x", ch)
		}
	default:
		self.errorf("Unhandled charset related escape code: 0x%x 0x%x", prev, ch)
	}
}

// Consume the bytes of an OSC, DCS, APC, PM or SOS code up to its ST, which is
// ESC \ or BEL. A \ that does not follow an ESC is part of the code.
//
// A code longer than max_escape_code_length is ignored. Only the first
// max_escape_code_length + 1 bytes of it are part of it, what follows is parsed
// as if outside it. This must not depend on where the input is split, as other
// parsers of the same output, such as that of kitty, must agree on where every
// code ends.
func (self *Parser) consume_string(data []byte) []byte {
	for pos := 0; pos < len(data); {
		n := simdstring.IndexByte2(data[pos:], bel, '\\')
		if n < 0 {
			break
		}
		i := pos + n
		pos = i + 1
		// The size of the code, if it ends here
		size, ends := len(self.pending)+i, data[i] == bel
		if !ends {
			if i > 0 && data[i-1] == esc {
				size, ends = size-1, true
				i--
			} else if p := len(self.pending); i == 0 && p > 0 && self.pending[p-1] == esc {
				self.pending = self.pending[:p-1]
				self.finish_string(nil, data[1:])
				return data[1:]
			}
		}
		if ends {
			if size > max_escape_code_length && !self.in_osc_52(data) {
				return self.drop_string(data)
			}
			self.finish_string(data[:i], data[pos:])
			return data[pos:]
		}
		// C checks the length at a backslash that does not end the code,
		// as well as at the end of the input
		if size+1 > max_escape_code_length {
			if !self.in_osc_52(data) {
				return self.drop_string(data)
			}
			self.pending = append(self.pending, data[:pos]...)
			self.send_part_of_osc_52()
			return data[pos:]
		}
	}
	// An ESC at the end of the input can be the start of an ST that is not
	// here yet, so it does not count, as in C
	size := len(self.pending) + len(data)
	if len(data) > 0 && data[len(data)-1] == esc {
		size--
	}
	if size > max_escape_code_length {
		if !self.in_osc_52(data) {
			return self.drop_string(data)
		}
		self.pending = append(self.pending, data...)
		self.send_part_of_osc_52()
		return nil
	}
	self.pending = append(self.pending, data...)
	return nil
}

// Whether the code in self.pending followed by data is an OSC 52, which can be
// any length, as it is sent in parts
func (self *Parser) in_osc_52(data []byte) bool {
	if self.state != state_osc {
		return false
	}
	var start [3]byte
	n := copy(start[:], self.pending)
	n += copy(start[n:], data)
	return is_osc_52(start[:n])
}

// Ignore the code that is too long, returning what is after the part of it in
// data
func (self *Parser) drop_string(data []byte) []byte {
	rest := data[max_escape_code_length+1-len(self.pending):]
	self.errorf("%s escape code too long (%d bytes), ignoring it", self.state, max_escape_code_length+1)
	self.state = state_normal
	self.pending = nil
	return rest
}

// An OSC 52 that is too long is sent in parts, the rest is a new OSC 52 with an
// empty first field
func (self *Parser) send_part_of_osc_52() {
	n := len(self.pending)
	last := self.pending[n-1]
	self.dispatch_osc(self.pending[:n-1], true)
	// The buffer is reused, as C does, so that the parts of a large
	// paste do not each grow a new one
	self.pending = append(self.pending[:0], '5', '2', ';', ';', last)
}

// code is the end of the code, the start is in self.pending, if the code was
// split across calls. rest is what follows the code in the data being parsed.
func (self *Parser) finish_string(code, rest []byte) {
	if len(self.pending) > 0 {
		self.pending = append(self.pending, code...)
		code = self.pending
	}
	s := self.state
	self.state = state_normal
	if self.Observer != nil && s == state_apc && len(code) > 1 && code[0] == 'G' { // as dispatch_apc()
		self.Observer(self.code_start, self.data_size-len(rest), code)
	}
	self.dispatch_string(s, code)
	self.pending = self.pending[:0]
}

func (self *Parser) dispatch_string(s vte_state, code []byte) {
	switch s {
	case state_pm:
		if len(code) >= 2 {
			self.errorf("Unrecognized PM code: 0x%x", code[0])
		}
	case state_sos:
		if len(code) >= 2 {
			self.errorf("Unrecognized SOS code: 0x%x", code[0])
		}
	case state_apc:
		self.dispatch_apc(code)
	case state_osc:
		self.dispatch_osc(code, false)
	case state_dcs:
		self.dispatch_dcs(code)
	}
}

// Add the parameter whose digits were parsed, if any. Returns false if there
// are too many, for the caller to report, so that this can be inlined.
func (c *parsed_csi) commit_param() bool {
	if c.num_digits == 0 {
		return true
	}
	if c.num_params >= max_csi_params {
		return false
	}
	c.params[c.num_params] = int32(c.mult * int64(c.accumulator))
	c.num_params++
	c.num_digits, c.mult, c.accumulator = 0, 1, 0
	return true
}

func (self *Parser) too_many_csi_params() {
	self.h.Error("CSI escape code has too many parameters, ignoring it")
}

func (self *Parser) invalid_csi_char(ch byte) {
	self.errorf("Invalid character in CSI: %s (0x%x), ignoring the sequence", csi_letter(ch), ch)
}

// Consume the digits and semicolons of the parameters of a CSI code, which
// are most of its bytes, starting at data[i], without going through the
// states of consume_csi() for each. Returns the index of the first byte that
// is neither, and false if the code has too many parameters.
func (self *Parser) consume_csi_params(data []byte, i int) (int, bool) {
	c := &self.csi
	for ; i < len(data); i++ {
		switch ch := data[i]; {
		case '0' <= ch && ch <= '9':
			c.add_digit(ch)
		case ch == ';':
			if c.num_digits == 0 {
				c.num_digits++ // Empty means zero
			}
			if !c.commit_param() {
				self.too_many_csi_params()
				return i + 1, false
			}
			c.set_sub_param(c.num_params, false)
		default:
			return i, true
		}
	}
	return i, true
}

// Consume the bytes of a CSI code, returns the data after it, if it ended
func (self *Parser) consume_csi(data []byte) []byte {
	c := &self.csi
	i := 0
	// parse no more than the byte that makes the code too long, see consume_string()
	n := min(len(data), max_escape_code_length+1-c.length)
	for i < n {
		ch := data[i]
		i++
		switch c.state {
		case csi_start:
			switch {
			case is_csi_embedded_control(ch):
				self.draw_control(ch)
			case ch == ';':
				c.params[0] = 0
				c.num_params = 1
				c.state = csi_body
			case '0' <= ch && ch <= '9':
				c.add_digit(ch)
				for i < n && '0' <= data[i] && data[i] <= '9' {
					c.add_digit(data[i])
					i++
				}
				c.state = csi_body
			case ch == '?' || ch == '>' || ch == '<' || ch == '=':
				c.state, c.primary = csi_body, ch
			case is_csi_secondary(ch):
				if ch == '-' {
					c.mult = -1
					c.num_digits++
					c.state = csi_body
				} else {
					c.secondary = ch
					c.state = csi_post_secondary
				}
			case is_csi_trailer(ch):
				c.is_valid, c.trailer = true, ch
				return self.finish_csi(data[i:])
			default:
				self.invalid_csi_char(ch)
				return self.finish_csi(data[i:])
			}
		case csi_post_secondary:
			switch {
			case is_csi_embedded_control(ch):
				self.draw_control(ch)
			case is_csi_trailer(ch):
				c.is_valid, c.trailer = true, ch
			default:
				self.invalid_csi_char(ch)
			}
			return self.finish_csi(data[i:])
		case csi_body:
			switch {
			case '0' <= ch && ch <= '9', ch == ';':
				// the digits and semicolons that follow are consumed in one go
				var ok bool
				if i, ok = self.consume_csi_params(data[:n], i-1); !ok {
					return self.finish_csi(data[i:])
				}
			case is_csi_embedded_control(ch):
				self.draw_control(ch)
			case is_csi_secondary(ch):
				if ch == '-' && c.num_digits == 0 {
					c.mult = -1
					c.num_digits = 1
				} else {
					if !c.commit_param() {
						self.too_many_csi_params()
						return self.finish_csi(data[i:])
					}
					c.secondary = ch
					c.state = csi_post_secondary
				}
			case is_csi_trailer(ch):
				if c.num_digits == 1 && c.secondary == 0 && c.mult == -1 {
					c.num_digits = 0
					c.secondary = '-'
				}
				if !c.commit_param() {
					self.too_many_csi_params()
					return self.finish_csi(data[i:])
				}
				c.is_valid, c.trailer = true, ch
				return self.finish_csi(data[i:])
			case ch == ':':
				if !c.commit_param() {
					self.too_many_csi_params()
					return self.finish_csi(data[i:])
				}
				c.set_sub_param(c.num_params, true)
			default:
				self.invalid_csi_char(ch)
				return self.finish_csi(data[i:])
			}
		}
	}
	if c.length += n; c.length > max_escape_code_length {
		self.h.Error("CSI escape too long ignoring and truncating")
		return self.finish_csi(data[n:])
	}
	return nil
}

func (self *Parser) finish_csi(rest []byte) []byte {
	self.state = state_normal
	if self.csi.is_valid {
		self.dispatch_csi()
	}
	return rest
}
