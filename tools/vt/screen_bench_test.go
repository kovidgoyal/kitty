// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func benchmark_screen_parse(b *testing.B, data string, columns, lines uint) {
	s, err := NewScreen(columns, lines, 1000)
	if err != nil {
		b.Fatal(err)
	}
	p := new_test_parser(s)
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

// Lines that leave the history go to the pager history, as in kitty with scrollback_pager_history_size set
func BenchmarkScreenASCIITextWithPagerHistory(b *testing.B) {
	s, err := NewScreen(120, 50, 1000)
	if err != nil {
		b.Fatal(err)
	}
	s.SetScrollbackPagerHistorySize(1024 * 1024)
	p := new_test_parser(s)
	raw := []byte(strings.Repeat("The quick brown fox jumps over the lazy dog. 0123456789\r\n", 2000))
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		p.Parse(raw)
	}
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

// Text mixed with many CSI escape codes, like the csi benchmark of the benchmark kitten
func BenchmarkScreenCSI(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	var data strings.Builder
	for data.Len() < 1024*1024 {
		switch q := r.IntN(100); {
		case q < 10:
			for range r.IntN(72) + 1 {
				data.WriteByte(byte(' ' + r.IntN(95)))
			}
		case q < 30:
			data.WriteString("\x1b[m\x1b[?1h\x1b[H")
		case q < 40:
			data.WriteString("\x1b[1;2;3;4:3;31m")
		case q < 50:
			data.WriteString("\x1b[38:5:24;48:2:125:136:147m")
		case q < 60:
			data.WriteString("\x1b[58;5;44;2m")
		case q < 80:
			data.WriteString("\x1b[m\x1b[10A\x1b[3E\x1b[2K")
		default:
			data.WriteString("\x1b[39m\x1b[10`a\x1b[100b\x1b[?1l")
		}
	}
	data.WriteString("\x1b[m")
	benchmark_screen_parse(b, data.String(), 80, 25)
}

// Resizing a screen with a full history of 100,000 lines, changing the
// number of lines, then the number of columns, which rewraps the history
func BenchmarkScreenResize(b *testing.B) {
	s, err := NewScreen(120, 50, 100000)
	if err != nil {
		b.Fatal(err)
	}
	new_test_parser(s).Parse([]byte(strings.Repeat("The quick brown fox jumps over the lazy dog. 0123456789\r\n", 100050)))
	for _, c := range []struct {
		name  string
		sizes [2][2]uint
	}{{"lines", [2][2]uint{{51, 120}, {50, 120}}}, {"columns", [2][2]uint{{50, 80}, {50, 120}}}} {
		b.Run(c.name, func(b *testing.B) {
			i := 0
			for b.Loop() {
				sz := c.sizes[i%2]
				i++
				if err := s.Resize(sz[0], sz[1]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Collecting the garbage of the text cache and of the style table of a screen
// with a full history of 100,000 lines, most of them shorter than the screen
func BenchmarkScreenGarbageCollect(b *testing.B) {
	s, err := NewScreen(120, 50, 100000)
	if err != nil {
		b.Fatal(err)
	}
	new_test_parser(s).Parse([]byte(strings.Repeat("The \x1b[31mquick\x1b[m brown fox jumps over the lazy dog. é\r\n", 100050)))
	b.Run("text", func(b *testing.B) {
		for b.Loop() {
			s.GarbageCollectTextCache()
		}
	})
	b.Run("styles", func(b *testing.B) {
		for b.Loop() {
			s.GarbageCollectStyleTable()
		}
	})
}
