// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

// The longest escape code that is skipped, well below the limits of the parser
const max_skipped_escape_code = 2048

// The most parameters of a CSI code the parser accepts, what follows them is drawn as text
const max_csi_params = 256

// The number of printable ASCII bytes at the start of data
func printable_ascii_prefix(data []byte) int {
	const ones, high = 0x0101010101010101, 0x8080808080808080
	i := 0
	for ; i+8 <= len(data); i += 8 {
		x := binary.LittleEndian.Uint64(data[i:])
		// the lowest high bit set is that of the first byte < 0x20 or > 0x7e
		if x = ((x - ones*0x20) | (x + ones) | x) & high; x != 0 {
			return i + bits.TrailingZeros64(x)/8
		}
	}
	for ; i < len(data) && ' ' <= data[i] && data[i] <= '~'; i++ {
	}
	return i
}

// The length of the escape code at the start of data if it is for formatting,
// hyperlinks or shell prompts, otherwise zero
func skippable_escape_code(data []byte) int {
	data = data[:min(len(data), max_skipped_escape_code)]
	if len(data) < 3 {
		return 0
	}
	switch data[1] {
	case '[':
		// the parser draws what follows a colon at the start as text
		if data[2] == ':' {
			return 0
		}
		// there is at most one more parameter than there are separators
		separators := 0
		for i := 2; i < len(data); i++ {
			switch c := data[i]; {
			case c == 'm':
				return i + 1
			case c == ';' || c == ':':
				if separators++; separators >= max_csi_params {
					return 0
				}
			case c < '0' || c > '9':
				return 0
			}
		}
	case ']':
		if !bytes.HasPrefix(data[2:], []byte("8;")) && !bytes.HasPrefix(data[2:], []byte("133;")) {
			return 0
		}
		i := 2 + printable_ascii_prefix(data[2:])
		if i < len(data) && data[i] == 7 {
			return i + 1
		}
		if bytes.HasPrefix(data[i:], []byte("\x1b\\")) {
			return i + 2
		}
	}
	return 0
}

// Whether the char is always drawn in cells of its own, whatever is next to it
func stands_alone(ch rune) bool {
	p := wcswidth.CharPropsFor(ch)
	return p.Grapheme_break() == uint8(wcswidth.GBP_None) &&
		p.Indic_conjunct_break() == uint8(wcswidth.ICB_None) && p.Is_invalid() == 0 && p.Width() != 0
}

// The text of a line, see line_text, without laying it out. Not ok if the line has more than
// chars drawn one after the other and skippable escape codes. The text can be in buf.
func unstyled_text(data, buf []byte) (text, new_buf []byte, ascii, ok bool) {
	// a carriage return at the end of the line changes nothing
	data = bytes.TrimSuffix(data, []byte{'\r'})
	n := printable_ascii_prefix(data)
	if n == len(data) {
		return data, buf, true, true
	}
	buf, ascii = buf[:0], true
	tabs := 0
	for {
		buf = append(buf, data[:n]...)
		if data = data[n:]; len(data) == 0 {
			return buf, buf, ascii, true
		}
		switch data[0] {
		case 0x1b:
			if n = skippable_escape_code(data); n == 0 {
				return nil, buf, false, false
			}
			data = data[n:]
		case '\t':
			// other chars take up at most one column for each byte
			if tabs++; len(buf)+8*tabs >= search_columns {
				return nil, buf, false, false
			}
			buf, data = append(buf, '\t'), data[1:]
		default:
			// invalid UTF-8 is a RuneError one byte long
			ch, size := utf8.DecodeRune(data)
			if size < 2 || !stands_alone(ch) {
				return nil, buf, false, false
			}
			ascii = false
			buf = append(buf, data[:size]...)
			data = data[size:]
		}
		n = printable_ascii_prefix(data)
	}
}

// Whether backspaces can move the cursor to the row above, true if that is not known
func can_move_to_row_above(data []byte) bool {
	if bytes.IndexByte(data, '\b') < 0 {
		return false
	}
	// the column the cursor is in is at least and at most these
	least, most := 0, 0
	for len(data) > 0 && most <= search_columns {
		if n := printable_ascii_prefix(data); n > 0 {
			least, most = least+n, most+n
			data = data[n:]
			continue
		}
		n := 1
		switch data[0] {
		case '\b':
			if least == 0 {
				return true
			}
			least, most = least-1, most-1
		case '\r':
			least, most = 0, 0
		case '\t':
			most += 8
		case 0x1b:
			if n = skippable_escape_code(data); n == 0 {
				return true
			}
		default:
			var ch rune
			if ch, n = utf8.DecodeRune(data); n < 2 || !stands_alone(ch) {
				return true
			}
			least, most = least+1, most+2
		}
		data = data[n:]
	}
	return most > search_columns
}
