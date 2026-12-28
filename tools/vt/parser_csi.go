// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"math"
	"strconv"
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

const decoration_fg_code = 58

func (c *parsed_csi) is_sub(idx int) bool {
	return c.is_sub_param[idx/64]&(1<<(idx%64)) != 0
}

// The rectangle of DECCARA from the first four parameters, returns how many it used
func (c *parsed_csi) parse_region(r *Region) int {
	n := min(c.num_params, 4)
	switch n {
	case 4:
		r.Right = uint32(c.params[3])
		fallthrough
	case 3:
		r.Bottom = uint32(c.params[2])
		fallthrough
	case 2:
		r.Left = uint32(c.params[1])
		fallthrough
	case 1:
		r.Top = uint32(c.params[0])
	}
	return int(n)
}

// parse_sgr() for SGR codes without sub-parameters, by far the most common, makes the same calls
func (self *Parser) parse_simple_sgr(params []int32) {
	first := 0 // the start of the attributes that have not been sent
	for i := 0; i < len(params); {
		if p := params[i]; p != 38 && p != 48 && p != decoration_fg_code {
			i++
			continue
		}
		if i > first {
			self.h.SelectGraphicRendition(params[first:i], false)
		}
		end := i + 1
		if end < len(params) {
			switch params[end] {
			case 2:
				end = min(i+5, len(params))
			case 5:
				end = min(i+3, len(params))
			default:
				self.errorf("SGR escape code has unknown color type: %d ignoring the full code", params[end])
				return
			}
		}
		self.h.SelectGraphicRendition(params[i:end], true)
		i, first = end, end
	}
	if first < len(params) {
		self.h.SelectGraphicRendition(params[first:], false)
	}
}

type sgr_state uint8

const (
	sgr_normal sgr_state = iota
	sgr_sub_params
	sgr_color
	sgr_color1
	sgr_color3
)

func (self *Parser) send_sgr(region *Region, first_param, num_params int, is_group bool) {
	params := self.csi.params[first_param : first_param+num_params]
	if self.csi.trailer == 'r' {
		self.h.DECCARA(*region, params, is_group)
	} else {
		self.h.SelectGraphicRendition(params, is_group)
	}
}

// SGR and DECCARA, the handler is called once for each SGR code, a color or an
// attribute with sub-parameters being one code
func (self *Parser) parse_sgr() {
	c := &self.csi
	var region Region
	pos := 0
	if c.trailer == 'r' {
		if c.num_params == 0 {
			for ; c.num_params < 5; c.num_params++ {
				c.params[c.num_params] = 0
			}
		}
		pos = c.parse_region(&region)
	} else if c.num_params == 0 {
		c.params[0] = 0
		c.num_params++
	}
	if c.trailer == 'm' && c.is_sub_param == ([max_csi_params / 64]uint64{}) {
		self.parse_simple_sgr(c.params[:c.num_params])
		return
	}
	state := sgr_normal
	first_param, num_params, total := pos, 0, int(c.num_params)
	for ; pos < total; pos++ {
		switch state {
		case sgr_normal:
			if c.is_sub(pos) {
				if num_params == 0 || pos == 0 {
					self.h.Error("SGR escape code has an unexpected sub-parameter ignoring the full code")
					return
				}
				if num_params--; num_params > 0 {
					self.send_sgr(&region, first_param, num_params, false)
				}
				state = sgr_sub_params
				first_param = pos - 1
				num_params = 1
			}
			switch c.params[pos] {
			case 38, 48, decoration_fg_code:
				if num_params > 0 {
					self.send_sgr(&region, first_param, num_params, state != sgr_normal)
				}
				state = sgr_color
				first_param = pos
				num_params = 1
			default:
				num_params++
			}
		case sgr_sub_params:
			if c.is_sub(pos) {
				num_params++
			} else {
				self.send_sgr(&region, first_param, num_params, true)
				state, first_param, num_params = sgr_normal, pos, 0
				pos--
			}
		case sgr_color:
			switch c.params[pos] {
			case 2:
				state = sgr_color3
				if c.is_sub(pos) {
					state = sgr_sub_params
				}
				num_params++
			case 5:
				state = sgr_color1
				if c.is_sub(pos) {
					state = sgr_sub_params
				}
				num_params++
			default:
				self.errorf("SGR escape code has unknown color type: %d ignoring the full code", c.params[pos])
				return
			}
		case sgr_color1:
			num_params++
			self.send_sgr(&region, first_param, num_params, true)
			state, first_param, num_params = sgr_normal, pos+1, 0
		case sgr_color3:
			num_params++
			if num_params >= 5 {
				self.send_sgr(&region, first_param, num_params, true)
				state, first_param, num_params = sgr_normal, pos+1, 0
			}
		}
	}
	if num_params > 0 {
		self.send_sgr(&region, first_param, num_params, state != sgr_normal)
	}
}

// SM, RM and the saving and restoring of modes, once for each mode
func (self *Parser) handle_mode() {
	c := &self.csi
	private := c.primary == '?'
	for _, v := range c.params[:c.num_params] {
		if v < 0 {
			continue
		}
		switch c.trailer {
		case 'h':
			self.h.SetMode(uint(v), private)
		case 'l':
			self.h.ResetMode(uint(v), private)
		case 's':
			self.h.SaveMode(uint(v), private)
		case 'r':
			self.h.RestoreMode(uint(v), private)
		}
	}
}

func (self *Parser) unknown_csi_with_modifiers() {
	c := &self.csi
	self.errorf("Unknown CSI %c sequence with start and end modifiers: '%c' '%c' and %d parameters", c.trailer, c.primary, c.secondary, c.num_params)
}

// The parameters as in the message for unknown CSI codes, which stops when it gets to 200 chars
func repr_csi_params(params []int32) string {
	buf := make([]byte, 0, 256)
	for i := 0; i < len(params) && len(buf) < 200; i++ {
		buf = strconv.AppendInt(buf, int64(params[i]), 10)
		if i+1 < len(params) {
			buf = append(buf, ", "...)
		}
	}
	return string(buf)
}

func (self *Parser) unknown_csi() {
	c := &self.csi
	self.errorf("Unknown CSI code: '%c' with start_modifier: '%c' and end_modifier: '%c' and parameters: '%s'", c.trailer, c.primary, c.secondary, repr_csi_params(c.params[:c.num_params]))
}

func (self *Parser) unknown_csi_with_modifiers_only() {
	c := &self.csi
	self.errorf("Unknown CSI %c sequence with start and end modifiers: '%c' '%c'", c.trailer, c.primary, c.secondary)
}

// CSI > Ps ; Ps : Ps ... SP q, the parameters after the first are in groups
func (self *Parser) multi_cursors() {
	c := &self.csi
	switch c.num_params {
	case 0:
		self.h.MultiCursor(0, nil)
	case 1:
		self.h.MultiCursor(c.params[0], c.params[:0])
	default:
		pos, first_param := 1, 1
		for ; pos < int(c.num_params); pos++ {
			if pos > first_param && !c.is_sub(pos) {
				self.h.MultiCursor(c.params[0], c.params[first_param:pos])
				first_param = pos
			}
		}
		if pos > first_param {
			self.h.MultiCursor(c.params[0], c.params[first_param:pos])
		}
	}
}

// CSI t
func (self *Parser) window_manipulation() {
	c := &self.csi
	if c.num_params == 0 {
		self.errorf("Unknown CSI t sequence with start and end modifiers: '%c' '%c' and no parameters", c.primary, c.secondary)
		return
	}
	if c.primary != 0 || c.secondary != 0 {
		self.errorf("Unknown CSI t sequence with start and end modifiers: '%c' '%c', %d parameters and first parameter: %d", c.primary, c.secondary, c.num_params, c.params[0])
		return
	}
	switch c.params[0] {
	case 4, 8:
		self.h.Error("Escape codes to resize text area are not supported")
	case 14, 16, 18:
		if which, unused, ok := self.two_params(0, 0); ok {
			self.h.ReportSize(which, unused)
		}
	case 22, 23:
		if c.num_params == 3 && c.params[2] == 0 {
			c.num_params = 2 // generated by weechat or ncurses
		}
		if op, which, ok := self.two_params(22, 0); ok {
			self.h.ManipulateTitleStack(op, which)
		}
	default:
		self.errorf("Unknown CSI t window manipulation sequence with %d parameters and first parameter: %d", c.num_params, c.params[0])
	}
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
	case 'B': // CUD
		if n, ok := self.one_param(1); ok {
			self.h.CursorDown(n)
		}
	case 'e': // VPR
		if n, ok := self.one_param(1); ok {
			self.h.VerticalPositionRelative(n)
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
	case 'h', 'l': // SM, RM
		self.handle_mode()
	case 's':
		if c.primary == 0 && c.secondary == 0 && c.num_params == 0 {
			self.h.SaveCursor()
		} else if c.primary == '?' && c.secondary == 0 {
			if c.num_params == 0 {
				self.h.SaveModes()
			} else {
				self.handle_mode()
			}
		} else {
			self.unknown_csi_with_modifiers()
		}
	case 'r':
		if c.primary == 0 && c.secondary == 0 { // DECSTBM
			if top, bottom, ok := self.two_params(0, 0); ok {
				self.h.SetMargins(top, bottom)
			}
		} else if c.primary == '?' && c.secondary == 0 {
			if c.num_params == 0 {
				self.h.RestoreModes()
			} else {
				self.handle_mode()
			}
		} else if c.primary == 0 && c.secondary == '$' { // DECCARA
			self.parse_sgr()
		} else {
			self.unknown_csi_with_modifiers()
		}
	case 'm':
		if c.primary == 0 && c.secondary == 0 {
			self.parse_sgr()
		} else if c.primary == '>' && c.secondary == 0 {
			if level, flags, ok := self.two_params(0, math.MaxInt32); ok {
				self.h.ModifyOtherKeys(level, flags)
			}
		} else {
			self.unknown_csi()
		}
	case 'Q':
		if c.secondary == '#' && c.primary == 0 {
			if n, ok := self.one_param(0); ok {
				self.h.PopColors(n)
			}
		} else {
			self.unknown_csi_with_modifiers()
		}
	case 'R':
		if c.secondary == '#' && c.primary == 0 {
			self.h.ReportColorStack()
		} else {
			self.unknown_csi_with_modifiers()
		}
	case 'W':
		if c.primary == '?' && c.secondary == 0 && c.num_params == 1 && c.params[0] == 5 {
			self.h.ResetTabStops()
		} else {
			self.unknown_csi_with_modifiers()
		}
	case 'c': // DA
		if n, ok := self.one_param(0); ok {
			self.h.ReportDeviceAttributes(n, c.primary)
		}
	case 'n': // DSR
		if n, ok := self.one_param(0); ok {
			self.h.ReportDeviceStatus(n, c.primary == '?')
		}
	case 't':
		self.window_manipulation()
	case 'u':
		if c.secondary != 0 || (c.primary == 0 && c.num_params != 0) {
			self.unknown_csi_with_modifiers()
		} else {
			switch c.primary {
			case 0:
				self.h.RestoreCursor()
			case '?':
				self.h.ReportKeyEncodingFlags()
			case '=':
				if flags, how, ok := self.two_params(0, 1); ok {
					self.h.SetKeyEncodingFlags(flags, how)
				}
			case '>':
				if flags, ok := self.one_param(0); ok {
					self.h.PushKeyEncodingFlags(flags)
				}
			case '<':
				if count, ok := self.one_param(1); ok {
					self.h.PopKeyEncodingFlags(count)
				}
			default:
				self.unknown_csi_with_modifiers()
			}
		}
	case 'w':
		if c.primary == '=' && c.secondary == 0 {
			if count, tab, ok := self.two_params(0, 0); ok {
				self.h.MarkTabCells(count, tab)
			}
		} else {
			self.unknown_csi_with_modifiers_only()
		}
	case 'x':
		if c.primary == 0 && c.secondary == '*' { // DECSACE
			if n, ok := self.one_param(0); ok {
				self.h.DECSACE(n)
			}
		} else {
			self.unknown_csi_with_modifiers_only()
		}
	case 'k':
		if c.secondary == ' ' && c.primary == 0 {
			if direction, flags, ok := self.two_params(0, 0); ok {
				self.h.SetBidiDirection(direction, flags)
			}
		} else {
			self.unknown_csi_with_modifiers_only()
		}
	case 'q': // DECSCUSR
		if c.secondary == ' ' && c.primary == 0 {
			if shape, ok := self.one_param(1); ok {
				self.h.SetCursorShape(shape, c.secondary)
			}
		} else if c.secondary == ' ' && c.primary == '>' {
			self.multi_cursors()
		} else if c.secondary == 0 && c.primary == '>' { // XTVERSION
			if n, ok := self.one_param(0); ok {
				self.h.XTVersion(n)
			}
		} else {
			self.unknown_csi_with_modifiers_only()
		}
	case 'p': // DECSTR
		switch c.secondary {
		case '$': // DECRQM
			if mode, ok := self.one_param(0); ok {
				self.h.ReportModeStatus(mode, c.primary == '?')
			}
		case '!':
			if c.num_params != 0 {
				self.h.Error("DECSTR escape code with parameters is invalid")
			} else {
				self.h.SoftReset()
			}
		default:
			self.unknown_csi_with_modifiers_only()
		}
	default:
		self.unknown_csi()
	}
}
