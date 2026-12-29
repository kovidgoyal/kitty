// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"strings"
	"testing"
)

// Once the buffers have grown to their final size, parsing text must not allocate
func TestScreenDoesNotAllocate(t *testing.T) {
	for name, data := range map[string]string{
		"ascii":     strings.Repeat("The quick brown fox jumps over the lazy dog. 0123456789\r\n", 200),
		"unicode":   strings.Repeat("Ünïcödé tëxt 日本語のテキスト and some emoji 😀 mixed in\r\n", 200),
		"formatted": strings.Repeat("\x1b[1;31mred bold\x1b[0m plain \x1b[38;2;10;20;30mtruecolor\x1b[m text here\r\n", 200),
		"scrolling": strings.Repeat("line\n", 500) + strings.Repeat("\x1b[2Sx\x1b[2T\x1b[L\x1b[M", 100),
	} {
		s, err := NewScreen(120, 50, 100)
		if err != nil {
			t.Fatal(err)
		}
		p := new_test_parser(s)
		raw := []byte(data)
		for range 3 {
			p.Parse(raw) // fills the history and the style table
		}
		if n := testing.AllocsPerRun(5, func() { p.Parse(raw) }); n != 0 {
			t.Errorf("%s: parsing allocated %v times", name, n)
		}
	}
}
