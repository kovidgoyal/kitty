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

// The cells of the unique_unicode benchmark of the benchmark kitten, every one a different text
func BenchmarkScreenUniqueUnicodeCells(b *testing.B) {
	const cell_count = 256 * 1024
	const combining_count = 0x70
	var data strings.Builder
	for i := range cell_count {
		q := i
		data.WriteByte('a')
		for range 3 {
			data.WriteRune(rune(0x300 + q%combining_count))
			q /= combining_count
		}
	}
	benchmark_screen_parse(b, data.String(), 80, 25)
}

// Words of Indic and Myanmar scripts, which have many spacing combining marks
func BenchmarkScreenIndicText(b *testing.B) {
	benchmark_screen_parse(b, strings.Repeat("हिन्दी भाषा ਪੰਜਾਬੀ ਭਾਸ਼ਾ मराठी မြန်မာဘာသာ தமிழ் தமிழ் தமிழ்\r\n", 1500), 120, 50)
}

// Repeating the previous char with CSI b, which the CSI benchmark of the benchmark kitten has a lot of
func BenchmarkScreenRepeatCharacter(b *testing.B) {
	benchmark_screen_parse(b, strings.Repeat("a\x1b[100bb\x1b[10b\r\n", 3000), 120, 50)
}
