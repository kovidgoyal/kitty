// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

package simdstring

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

var _ = fmt.Print

func haystack(filler, needle byte, pos int) []byte {
	var data []byte
	if pos > 0 {
		data = append(bytes.Repeat([]byte{filler}, pos-1), needle)
	} else {
		data = []byte{needle}
	}
	return data
}

var sizes = []int{6, 15, 40, 327, 9875, 1198673}

func BenchmarkIndexByte(b *testing.B) {
	t := func(pos int, which string) {
		data := haystack('a', 'q', pos)
		f := IndexByte
		switch which {
		case "scalar":
			f = index_byte_scalar
		case "stdlib":
			f = bytes.IndexByte
		}
		b.Run(fmt.Sprintf("%s_sz=%d", which, pos), func(b *testing.B) {
			for b.Loop() {
				f(data, 'q')
			}
		})
	}
	for _, pos := range sizes {
		t(pos, "simdstring")
		t(pos, "scalar")
		t(pos, "stdlib")
	}
}

func BenchmarkIndexByte2(b *testing.B) {
	t := func(pos int, which string) {
		data := haystack('a', 'q', pos)
		f := IndexByte2
		switch which {
		case "scalar":
			f = index_byte2_scalar
		}
		b.Run(fmt.Sprintf("%s_sz=%d", which, pos), func(b *testing.B) {
			for b.Loop() {
				f(data, 'q', 'x')
			}
		})
	}
	for _, pos := range sizes {
		t(pos, "simdstring")
		t(pos, "scalar")
	}
}

func BenchmarkNotIndexByte(b *testing.B) {
	t := func(pos int, which string) {
		// Fill with 'a' and place 'q' (a non-matching byte) at the target position
		data := haystack('a', 'q', pos)
		f := NotIndexByte
		switch which {
		case "scalar":
			f = not_index_byte_scalar
		}
		b.Run(fmt.Sprintf("%s_sz=%d", which, pos), func(b *testing.B) {
			for b.Loop() {
				f(data, 'a')
			}
		})
	}
	for _, pos := range sizes {
		t(pos, "simdstring")
		t(pos, "scalar")
	}
}

func BenchmarkNotIndexByte2(b *testing.B) {
	t := func(pos int, which string) {
		// Fill with 'a' and place 'q' (neither 'a' nor 'x') at the target position
		data := haystack('a', 'q', pos)
		f := NotIndexByte2
		switch which {
		case "scalar":
			f = not_index_byte2_scalar
		}
		b.Run(fmt.Sprintf("%s_sz=%d", which, pos), func(b *testing.B) {
			for b.Loop() {
				f(data, 'a', 'x')
			}
		})
	}
	for _, pos := range sizes {
		t(pos, "simdstring")
		t(pos, "scalar")
	}
}

func utf8_benchmark_data() map[string][]byte {
	sgr := func(text func(i int) string) (ans []byte) {
		for i := 0; len(ans) < 64*1024; i++ {
			ans = fmt.Appendf(ans, "\x1b[3%dm%s", i%8, text(i))
		}
		return
	}
	cjk := []rune("日本語の文字列、中文字符串。")
	binary := make([]byte, 64*1024)
	for i := range binary {
		binary[i] = byte(i * 167 % 251)
	}
	return map[string][]byte{
		"ascii": bytes.Repeat([]byte("The quick brown fox jumps over the lazy dog.\n"), 64*1024/45),
		// syntax highlighting like output, short runs of text between SGR codes
		"sgr": sgr(func(i int) string { return strings.Repeat(string(rune('a'+i%26)), 1+i%15) }),
		// colored output, such as from ls or a logger, longer runs of text between SGR codes
		"sgr_long": sgr(func(i int) string { return strings.Repeat(string(rune('a'+i%26)), 16+(i*37)%85) }),
		"sgr_cjk":  sgr(func(i int) string { return strings.Repeat(string(cjk[i%len(cjk)]), 6+(i*37)%60) }),
		// half block characters with truecolor, one char per SGR code
		"sgr_half_block": sgr(func(i int) string { return "▀" }),
		"two_byte":       bytes.Repeat([]byte("Съешь же ещё этих мягких французских булок.\n"), 64*1024/77),
		"three_byte":     bytes.Repeat([]byte("日本語の文字列、中文字符串。"), 64*1024/42),
		"four_byte":      bytes.Repeat([]byte("😀😛😇😈🎉🐱"), 64*1024/24),
		"mixed":          bytes.Repeat([]byte("Hello, мир! 你好世界 😀 café naïve ß → ∞\n"), 64*1024/56),
		"latin1":         bytes.Repeat([]byte("Fa\xe7ade na\xefve caf\xe9 \xfcber Stra\xdfe, se\xf1or.\n"), 64*1024/36),
		"binary":         binary,
	}
}

func BenchmarkUTF8DecodeToEsc(b *testing.B) {
	data := utf8_benchmark_data()
	t := func(name, which string) {
		src := data[name]
		b.Run(fmt.Sprintf("%s_%s", which, name), func(b *testing.B) {
			impl := utf8_decode_to_esc_impl
			defer func() { utf8_decode_to_esc_impl = impl }()
			if which == "scalar" {
				utf8_decode_to_esc_impl = (*UTF8Decoder).decode_to_esc_scalar
			}
			var d UTF8Decoder
			b.SetBytes(int64(len(src)))
			for b.Loop() {
				for s := src; len(s) > 0; {
					found_esc := d.DecodeToEsc(s)
					if s = s[d.NumConsumed:]; found_esc {
						// skip the SGR code, as the escape code parser would
						s = s[len("[30m"):]
					}
				}
			}
		})
	}
	for _, name := range []string{"ascii", "sgr", "sgr_long", "sgr_cjk", "sgr_half_block", "two_byte", "three_byte", "four_byte", "mixed", "latin1", "binary"} {
		t(name, "simd")
		t(name, "scalar")
	}
}

func BenchmarkIndexBytePair(b *testing.B) {
	for _, pos := range sizes {
		// lone first bytes of the pair must not slow it down
		data := haystack('q', 'x', pos+1)
		for which, f := range map[string]func([]byte, byte, byte) int{"simdstring": IndexBytePair, "scalar": index_byte_pair_scalar} {
			b.Run(fmt.Sprintf("%s_sz=%d", which, pos), func(b *testing.B) {
				for b.Loop() {
					f(data, 'q', 'x')
				}
			})
		}
	}
}
