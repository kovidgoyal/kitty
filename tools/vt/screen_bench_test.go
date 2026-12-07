// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"strings"
	"testing"
)

func benchmark_screen_parse(b *testing.B, data string, columns, lines uint) {
	s, err := NewScreen(columns, lines, 1000)
	if err != nil {
		b.Fatal(err)
	}
	p := NewParser(s)
	raw := []byte(data)
	b.SetBytes(int64(len(raw)))
	b.ResetTimer()
	for b.Loop() {
		p.Parse(raw)
	}
}

func BenchmarkScreenASCIIText(b *testing.B) {
	benchmark_screen_parse(b, strings.Repeat("The quick brown fox jumps over the lazy dog. 0123456789\r\n", 2000), 120, 50)
}

func BenchmarkScreenUnicodeText(b *testing.B) {
	benchmark_screen_parse(b, strings.Repeat("Ünïcödé tëxt 日本語のテキスト and some emoji 😀 mixed in\r\n", 2000), 120, 50)
}

func BenchmarkScreenFormattedText(b *testing.B) {
	benchmark_screen_parse(b, strings.Repeat("\x1b[1;31mred bold\x1b[0m plain \x1b[38;2;10;20;30mtruecolor\x1b[m text here\r\n", 2000), 120, 50)
}
