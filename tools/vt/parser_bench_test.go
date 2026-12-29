// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

var _ = fmt.Print

// At least 64KB of what next() returns for i = 0, 1, 2, ...
func benchmark_data(next func(i int) string) (ans []byte) {
	for i := 0; len(ans) < 64*1024; i++ {
		ans = append(ans, next(i)...)
	}
	return
}

type parser_benchmark struct {
	name string
	data []byte
	// Whether parsing this data allocates even once the buffers of the parser are large enough
	allocates bool
}

func parser_benchmarks() []parser_benchmark {
	repeat := func(line string) []byte { return benchmark_data(func(int) string { return line }) }
	sgr := func(text func(i int) string) []byte {
		return benchmark_data(func(i int) string { return fmt.Sprintf("\x1b[3%dm%s", i%8, text(i)) })
	}
	cjk := []rune("日本語の文字列、中文字符串。")
	image := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}, 1024))
	return []parser_benchmark{
		{name: "ascii", data: repeat("The quick brown fox jumps over the lazy dog.\r\n")},
		// syntax highlighting like output, short runs of text between SGR codes
		{name: "sgr", data: sgr(func(i int) string { return strings.Repeat(string(rune('a'+i%26)), 1+i%15) })},
		// colored output, such as from ls or a logger, longer runs of text between SGR codes
		{name: "sgr_long", data: sgr(func(i int) string { return strings.Repeat(string(rune('a'+i%26)), 16+(i*37)%85) })},
		{name: "sgr_cjk", data: sgr(func(i int) string { return strings.Repeat(string(cjk[i%len(cjk)]), 6+(i*37)%60) })},
		// half block characters with truecolor, one char per SGR code
		{name: "half_blocks", data: benchmark_data(func(i int) string {
			return fmt.Sprintf("\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dm▀", i%256, i*7%256, i*13%256, i*3%256, i*5%256, i*11%256)
		})},
		{name: "mixed", data: repeat("Hello, мир! 你好世界 😀 café naïve ß → ∞\r\n")},
		// what a full screen program redraws with, cursor movement, erasing and scrolling between short runs of text
		{name: "cursor_movement", data: benchmark_data(func(i int) string {
			return fmt.Sprintf("\x1b[%d;%dH\x1b[2K\x1b[%dm%s\x1b[0m\x1b[%dA\x1b[%dC\x1b[%d;%dr", i%50+1, i%80+1, 30+i%8, strings.Repeat("x", i%12), i%5, i%7, i%10+1, i%40+10)
		})},
		// titles, hyperlinks and shell integration
		{name: "osc", data: benchmark_data(func(i int) string {
			return fmt.Sprintf("\x1b]2;title %d\x07\x1b]8;id=%d;https://example.com/%d\x1b\\link\x1b]8;;\x1b\\\x1b]133;A\x1b\\prompt\x1b]133;C\x1b\\", i, i%5, i)
		})},
		// text sized with OSC 66, a short command with a payload for every few chars
		{name: "multicell", data: benchmark_data(func(i int) string {
			return fmt.Sprintf("\x1b]66;s=%d:w=%d;%s\x07", i%7+1, i%3, strings.Repeat("a", i%5+1))
		})},
		// graphics commands, with a payload of base64 that is decoded
		{name: "graphics", data: benchmark_data(func(i int) string {
			return fmt.Sprintf("\x1b_Ga=T,f=24,s=10,v=10,i=%d,m=0;%s\x1b\\", i, image)
		})},
		// copying a large selection to the clipboard, an OSC 52 longer than the limit. It is sent in
		// parts only when it arrives in chunks, parsed in one call the BEL is found first and it is sent whole.
		{name: "osc_52", data: []byte("\x1b]52;c;" + strings.Repeat(image, 1+max_escape_code_length/len(image)) + "\x07")},
		// bytes that are mostly not valid escape codes, so the parser reports errors, allocates the error messages
		{name: "binary", allocates: true, data: benchmark_data(func(i int) string { return string([]byte{byte(i * 167 % 251), byte(i * 31)}) })},
	}
}

// The size of a read from a pty is a few KB, 0 is all the data at once
var parser_benchmark_chunk_sizes = []int{0, 4096}

func BenchmarkParser(b *testing.B) {
	for _, bm := range parser_benchmarks() {
		for _, chunk_size := range parser_benchmark_chunk_sizes {
			b.Run(fmt.Sprintf("%s_chunk=%d", bm.name, chunk_size), func(b *testing.B) {
				p := new_test_parser(NoopHandler{})
				b.SetBytes(int64(len(bm.data)))
				for b.Loop() {
					parse_in_chunks(p, bm.data, chunk_size)
				}
			})
		}
	}
}

// Parsing must not allocate once the buffers of the parser are large enough
func TestParserDoesNotAllocate(t *testing.T) {
	for _, bm := range parser_benchmarks() {
		if bm.allocates {
			continue
		}
		for _, chunk_size := range parser_benchmark_chunk_sizes {
			p := new_test_parser(NoopHandler{})
			parse_in_chunks(p, bm.data, chunk_size)
			if allocs := testing.AllocsPerRun(3, func() { parse_in_chunks(p, bm.data, chunk_size) }); allocs != 0 {
				t.Errorf("Parsing %s in chunks of %d allocated %v times", bm.name, chunk_size, allocs)
			}
		}
	}
}
