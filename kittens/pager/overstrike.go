// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// Decodes the overstriking of chars with backspaces, which man pages, nroff
// and other programs written for printers use for formatting, into SGR
// codes, as less does. A char overstruck with itself, X\bX, is bold, and with
// an underscore, _\bX or X\b_, is underlined, both can be combined, as in
// _\bX\bX, and +\bo is a bullet. Wide chars can be followed by one or two
// backspaces. Other overstruck chars are replaced by the last one, as
// a terminal does. The input is decoded as it is read, in pieces that can
// split an overstruck char, the end of a piece that can be the start of one
// is kept until the next piece, or the end of the input.
type overstrike_decoder struct {
	pending         []byte
	bold, underline bool
	out             []byte
}

func new_overstrike_decoder() *overstrike_decoder { return &overstrike_decoder{} }

// Printable chars that can be overstruck, not control chars nor invalid UTF-8
func is_overstrikable(r rune) bool {
	return r >= ' ' && r != 0x7f && (r < 0x80 || r >= 0xa0) && r != utf8.RuneError
}

func (d *overstrike_decoder) set_format(bold, underline bool) {
	if d.bold != bold {
		if bold {
			d.out = append(d.out, "\x1b[1m"...)
		} else {
			d.out = append(d.out, "\x1b[22m"...)
		}
		d.bold = bold
	}
	if d.underline != underline {
		if underline {
			d.out = append(d.out, "\x1b[4m"...)
		} else {
			d.out = append(d.out, "\x1b[24m"...)
		}
		d.underline = underline
	}
}

// The overstruck char starting at in[i], if there is one: the char, its
// formatting and the end of its bytes in in. incomplete is set if in ends
// before it is known whether there is one, or where it ends, and more input
// is to come.
func overstruck_char(in []byte, i int, eof bool) (ch rune, bold, underline bool, end int, found, incomplete bool) {
	if !eof && !utf8.FullRune(in[i:]) {
		incomplete = true
		return
	}
	ch, size := utf8.DecodeRune(in[i:])
	end = i + size
	if !is_overstrikable(ch) {
		return
	}
	wide := wcswidth.Runewidth(ch) == 2
	for {
		k := end
		if k == len(in) {
			// the char, or the last one overstriking it, can be overstruck by the next input
			incomplete = !eof
			return
		}
		if in[k] != '\b' {
			return
		}
		k++
		if wide && k < len(in) && in[k] == '\b' {
			k++
		}
		if k == len(in) || !utf8.FullRune(in[k:]) {
			incomplete = !eof
			return
		}
		next, nsize := utf8.DecodeRune(in[k:])
		if !is_overstrikable(next) {
			return
		}
		switch {
		case next == ch:
			bold = true
		case ch == '_':
			underline, ch = true, next
		case next == '_':
			underline = true
		case (ch == '+' && next == 'o') || (ch == 'o' && next == '+'):
			ch = '•'
		default:
			ch = next
		}
		found, end, wide = true, k+nsize, wcswidth.Runewidth(ch) == 2
	}
}

// Decode the next piece of the input, eof is set for the last one. The data
// returned is valid until the next call.
func (d *overstrike_decoder) decode(data []byte, eof bool) []byte {
	if len(d.pending) == 0 && !d.bold && !d.underline && bytes.IndexByte(data, '\b') < 0 {
		// the common case of input with no overstruck chars, only its
		// last char can be the start of one
		if eof || len(data) == 0 {
			return data
		}
		start := len(data) - 1
		for start > 0 && !utf8.RuneStart(data[start]) {
			start--
		}
		if r, _ := utf8.DecodeRune(data[start:]); !is_overstrikable(r) && utf8.FullRune(data[start:]) {
			return data
		}
		d.pending = append(d.pending[:0], data[start:]...)
		return data[:start]
	}
	in := data
	if len(d.pending) > 0 {
		in = append(d.pending, data...)
	}
	d.out = d.out[:0]
	i := 0
	for i < len(in) {
		ch, bold, underline, end, found, incomplete := overstruck_char(in, i, eof)
		if incomplete {
			break
		}
		if found {
			d.set_format(bold, underline)
			d.out = utf8.AppendRune(d.out, ch)
		} else {
			d.set_format(false, false)
			d.out = append(d.out, in[i:end]...)
		}
		i = end
	}
	if eof {
		d.set_format(false, false)
	}
	// in can share the memory of pending
	rest := in[i:]
	if len(rest) > 0 {
		d.pending = append(make([]byte, 0, len(rest)+8), rest...)
	} else {
		d.pending = d.pending[:0]
	}
	return d.out
}
