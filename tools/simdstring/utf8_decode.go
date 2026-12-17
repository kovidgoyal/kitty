// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package simdstring

import (
	"encoding/binary"
	"math/bits"
)

// Returns a mask with the high bit of the first ESC byte in x set and no bits
// of the bytes before it set, the bits of the bytes after it are undefined
func esc_bits(x uint64) uint64 {
	x ^= 0x1b1b1b1b1b1b1b1b
	return (x - 0x0101010101010101) &^ x & 0x8080808080808080
}

// A port of the UTF-8 decoder in kitty/simd-string.c. Input is decoded up to
// the first ESC byte, incomplete sequences at the end of the input are kept in
// the decoder state and completed by the next call. Invalid UTF-8 is replaced
// by U+FFFD exactly as by the scalar decoder in kitty/simd-string.c.
type UTF8Decoder struct {
	// The code points decoded by the last call to DecodeToEsc(), overwritten
	// by the next call
	Output []rune
	// The number of bytes consumed by the last call to DecodeToEsc(),
	// including the ESC byte, if one was found
	NumConsumed int

	state, codep UTF8State
}

// The vector implementations write up to this many code points past the end
// of their output
const utf8_output_slack = 64

var utf8_decode_to_esc_impl = (*UTF8Decoder).decode_to_esc_scalar

// Converts the sixteen bytes of lo and hi to code points, set when there is a
// vector implementation
var copy_ascii16_simd func(dest *[16]rune, lo, hi uint64)

// Whether the bytes decoded so far end with an incomplete character
func (d *UTF8Decoder) InCharacter() bool { return d.state != UTF8_ACCEPT }

// Discard any incomplete sequence from the previous call
func (d *UTF8Decoder) Reset() {
	d.state, d.codep = UTF8_ACCEPT, 0
}

// Decode src until the first ESC byte, which is consumed but not output.
// Returns true if an ESC was found. If an incomplete sequence is cut off by
// the ESC, it is output as U+FFFD.
func (d *UTF8Decoder) DecodeToEsc(src []byte) (found_esc bool) {
	// Text between escape codes is often only a few bytes, for example, one
	// char per SGR code in colored text, too short for the SIMD decoder to
	// pay off. Copy short runs of ASCII directly, as the scalar decoder is
	// slower than the SIMD decoder for them, and use the scalar decoder for
	// the rest. As in utf8_decode_to_esc() in kitty/simd-string.c, but
	// without branches that depend on the length of the run, as it varies
	// from call to call.
	var lo, hi uint64
	if len(src) >= 16 {
		lo, hi = binary.LittleEndian.Uint64(src), binary.LittleEndian.Uint64(src[8:])
	} else {
		var padded [16]byte // zeros are not ESC
		copy(padded[:], src)
		lo, hi = binary.LittleEndian.Uint64(padded[:]), binary.LittleEndian.Uint64(padded[8:])
	}
	// The index of the first ESC, 16 if there is none, and the bytes before it
	var n int
	var before uint64
	if elo, ehi := esc_bits(lo), esc_bits(hi); elo != 0 {
		n, before = bits.TrailingZeros64(elo)/8, lo&(elo&-elo-1)
	} else {
		n, before = 8+bits.TrailingZeros64(ehi)/8, lo|hi&(ehi&-ehi-1)
	}
	if n == 16 {
		return utf8_decode_to_esc_impl(d, src)
	}
	if before&0x8080808080808080 != 0 || d.state != UTF8_ACCEPT {
		return d.decode_to_esc_scalar(src)
	}
	out := d.output_buffer(n)
	dest := (*[16]rune)(out)
	if copy_ascii16_simd != nil {
		copy_ascii16_simd(dest, lo, hi)
	} else {
		for i := range 8 {
			dest[i], dest[i+8] = rune(byte(lo)), rune(byte(hi))
			lo, hi = lo>>8, hi>>8
		}
	}
	d.Output, d.NumConsumed = out[:n], n+1
	return true
}

// Returns the output buffer with room for the code points decoded from
// src_sz bytes, which is at most src_sz + 1, as an incomplete sequence from
// the previous call can become U+FFFD, and utf8_output_slack more.
func (d *UTF8Decoder) output_buffer(src_sz int) []rune {
	if n := src_sz + utf8_output_slack; cap(d.Output) < n {
		d.Output = make([]rune, 2*n)
	}
	return d.Output[:cap(d.Output)]
}

func (d *UTF8Decoder) decode_to_esc_scalar(src []byte) (found_esc bool) {
	out := d.output_buffer(len(src))
	consumed, produced, found_esc := d.decode_scalar(out, src, len(src))
	d.Output, d.NumConsumed = out[:produced], consumed
	return found_esc
}

// Decodes at least limit bytes of src into out, continuing until the end of
// an incomplete sequence, stopping after the first ESC, which is consumed.
// Returns the number of bytes consumed, code points written and whether an
// ESC was found.
func (d *UTF8Decoder) decode_scalar(out []rune, src []byte, limit int) (consumed, produced int, found_esc bool) {
	state, codep := d.state, d.codep
	for consumed < len(src) && (consumed < limit || state != UTF8_ACCEPT) {
		ch := src[consumed]
		consumed++
		if ch == 0x1b {
			if state != UTF8_ACCEPT {
				out[produced] = 0xfffd
				produced++
			}
			state, codep = UTF8_ACCEPT, 0
			found_esc = true
			break
		}
		if ch < 0x80 && state == UTF8_ACCEPT {
			// No need for the DFA, ASCII decodes to itself
			out[produced] = rune(ch)
			produced++
			continue
		}
		prev := state
		switch state, codep = decode_utf8(state, codep, ch); state {
		case UTF8_ACCEPT:
			out[produced] = rune(codep)
			produced++
		case UTF8_REJECT:
			state, codep = UTF8_ACCEPT, 0
			out[produced] = 0xfffd
			produced++
			if prev != UTF8_ACCEPT {
				// Decode this byte again, as it can start a new sequence
				consumed--
			}
		}
	}
	d.state, d.codep = state, codep
	return
}
