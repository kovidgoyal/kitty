// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

var _ = fmt.Print

// The contents of the screen and its history, with the text of cells instead of its index in the text cache, as text drawn
// in different ways can be added to the cache in a different order
func cells_with_text(s *Screen) string {
	var ans strings.Builder
	line := func(l Line) {
		for i := range l.Cells {
			c := &l.Cells[i]
			fmt.Fprintf(&ans, "%q %x %x|", string(s.text_of_cell(c)), c.W1, c.W2)
		}
		fmt.Fprintf(&ans, "%x\n", l.Attrs)
	}
	for y := range s.lines {
		line(s.linebuf.Line(y))
	}
	for i := range s.historybuf.Count() {
		line(s.historybuf.Line(i))
	}
	fmt.Fprintf(&ans, "cursor: %d %d last char: %x", s.Cursor.X, s.Cursor.Y, s.last_graphic_char)
	return ans.String()
}

func first_difference(expected, got string) string {
	a, b := strings.Split(expected, "|"), strings.Split(got, "|")
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return fmt.Sprintf("item %d is %q instead of %q", i, b[i], a[i])
		}
	}
	return "the number of cells is different"
}

// Text that is drawn in runs, using SIMD, must give the same result as drawing its chars one at a time, whatever is
// already in the cells
func TestDrawTextInRuns(t *testing.T) {
	in_blocks := draw_ascii_in_blocks
	defer func() { draw_ascii_in_blocks, batched_non_ascii_draw = in_blocks, true }()
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(items ...string) string { return items[r.IntN(len(items))] }
	ascii := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(' ' + r.IntN(0x7f-' '))
		}
		return string(b)
	}
	// Without flags, as how these are split into cells depends on whether their chars are drawn together, also in C
	text := func() string {
		var b strings.Builder
		for range 1 + r.IntN(5) {
			switch r.IntN(8) {
			case 0, 1, 2:
				b.WriteString(ascii(r.IntN(50)))
			case 3:
				b.WriteString(pick("世界世界é", "éàü", "▀▀▄", "é世é世", "😀"))
			case 4:
				b.WriteString(pick("a\u0301", "\u0301\u0302", "\u093e\u0903", "क\u093e\u0903\u0903", "a\u094dक\u0301", "世\u0301\u093e", "x"+strings.Repeat("\u0301", 26), "क\u094dष\u093f", "👨\u200d👩", "❤\ufe0f", "각"))
			case 5:
				b.WriteString(pick("\r", "\n", "\t", "\b", "\r\n", "\x7f", "\x00"))
			default:
				b.WriteString(ascii(7 + r.IntN(3)))
			}
		}
		return b.String()
	}
	code := func() string {
		switch r.IntN(10) {
		case 0, 1, 2:
			return fmt.Sprintf("\x1b[%d;%dH", 1+r.IntN(5), 1+r.IntN(37))
		case 3:
			return pick("\x1b[41m", "\x1b[m", "\x1b[38;2;1;2;3m")
		case 4:
			return fmt.Sprintf("\x1b[%dK", r.IntN(3))
		case 5:
			return fmt.Sprintf("\x1b[%dX", 1+r.IntN(40))
		case 6:
			return pick("\x1b[4h", "\x1b[4l", "\x1b[4l", "\x1b[?7l", "\x1b[?7h", "\x1b[?7h")
		case 7:
			return "\x1b]66;" + pick("s=2", "w=3", "s=3:w=1") + ";" + pick("x", "ab") + "\x07"
		case 8:
			return pick("\x1b[3b", "\x1b(0", "\x1b(B", "\x1b(B")
		default:
			return pick("\x1b]8;;http://a\x07", "\x1b]8;;\x07", "\x1b[2J")
		}
	}
	type variant struct {
		name          string
		simd, batched bool
		one_at_a_time bool
		s             *Screen
		p             *Parser
	}
	for round := range 15 {
		variants := []*variant{
			{name: "runs", simd: in_blocks, batched: true},
			{name: "runs without SIMD", batched: true},
			{name: "unbatched"},
			{name: "one at a time", one_at_a_time: true},
		}
		for _, v := range variants {
			var err error
			if v.s, err = NewScreen(37, 5, 20); err != nil {
				t.Fatal(err)
			}
			v.p = new_test_parser(v.s)
		}
		var history []string
		for range 40 {
			esc_code, chars := code(), text()
			history = append(history, esc_code, chars)
			expected := ""
			for i := len(variants) - 1; i >= 0; i-- {
				v := variants[i]
				draw_ascii_in_blocks, batched_non_ascii_draw = v.simd, v.batched
				v.p.Parse([]byte(esc_code))
				if v.one_at_a_time {
					for _, ch := range chars {
						v.s.Draw([]rune{ch})
					}
				} else {
					v.s.Draw([]rune(chars))
				}
				check_used_cells(t, v.s.linebuf, v.name, "main", fmt.Sprintf("%q", history))
				check_used_history_cells(t, v.s.historybuf, v.name, fmt.Sprintf("%q", history))
				if got := cells_with_text(v.s); expected == "" {
					expected = got
				} else if got != expected {
					t.Fatalf("round %d: drawing %s differs after %q\n%s", round, v.name, history, first_difference(expected, got))
				}
			}
		}
	}
}

// Codes parsed by the fast path must give what the state machine does
func TestParseSimpleCSI(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	codes := []string{"m", "5m", "1;2:3m", "?2026h", ">1u", "=5;1u", "1;m", ";1m", "-1m", "1 q", "?5$p", "1\x0a2m", "12", "", "?", "1;", "_",
		strings.Repeat("7", max_csi_digits) + "m", strings.Repeat("7", max_csi_digits+1) + "m", strings.Repeat("1;", max_simple_csi_params-1) + "1m",
		strings.Repeat("1:", max_simple_csi_params) + "1m", strings.Repeat("1;", max_csi_params) + "1m"}
	for range 3000 {
		b := make([]byte, 1+r.IntN(8))
		for i := range b {
			b[i] = "0123456789;;:?>-$ mHr\x1b\x07"[r.IntN(23)]
		}
		codes = append(codes, string(b)+"m")
	}
	num_simple := 0
	for _, code := range codes {
		var c parsed_csi
		if c.parse_simple([]byte(code)) > 0 {
			num_simple++
		}
		fast := parse_to_events("\x1b["+code+"x", 0)
		// only a code whose start is followed by data in the same call is parsed by the fast path
		rec := &recorder{events: []any{}}
		p := new_test_parser(rec)
		p.Parse([]byte("\x1b["))
		p.Parse([]byte(code + "x"))
		if got, want := as_json(t, fast), as_json(t, rec.take()); got != want {
			t.Fatalf("Parsing %q\nexpected: %s\n     got: %s", code, want, got)
		}
	}
	if num_simple < 100 {
		t.Fatalf("Only %d codes were parsed by the fast path", num_simple)
	}
}

// The functions that draw blocks must draw all the text that they can, and nothing else
func TestDrawASCIIBlocks(t *testing.T) {
	if !draw_ascii_in_blocks {
		t.Skip("No SIMD")
	}
	const size = 40
	template := Cell{W1: 0x1234, W2: 0x560000}
	multicell := Cell{Ch: 'm'}
	multicell.W2.Set_is_multicell(1)
	for stop := range size + 1 { // the position of the char or cell that cannot be drawn, if any
		for _, in_the_way := range []rune{0, 0x1f, 0x7f, 0xe9, 0x10ffff, -1} { // zero for a multicell char
			var cells, blank, before [size]Cell
			text := make([]rune, size)
			for i := range text {
				text[i] = ' ' + rune(i*7%95)
				cells[i] = Cell{Ch: 0x80000000 | Ch(i), W1: ^CellWord1(0)}
			}
			if stop < size {
				if in_the_way == 0 {
					cells[stop] = multicell
				} else {
					text[stop] = in_the_way
				}
			}
			before = cells
			check := func(which string, got, before []Cell, n int, done bool) {
				t.Helper()
				if n > stop || (n < stop && done) || n+8 <= stop {
					t.Fatalf("%s drew %d cells (done: %v) when the cell in the way is %d (0x%x)", which, n, done, stop, in_the_way)
				}
				for i, c := range got {
					expected := before[i]
					if i < n {
						expected = template
						expected.SetChar(text[i])
					}
					if c != expected {
						t.Fatalf("%s: wrong cell %d: %v != %v when the cell in the way is %d (0x%x)", which, i, c, expected, stop, in_the_way)
					}
				}
			}
			n, done := draw_ascii_blocks(cells[:], text, &template)
			check("draw_ascii_blocks", cells[:], before[:], n, done)
			if in_the_way != 0 {
				n, done = draw_ascii_blocks_on_blank(blank[:], text, &template)
				check("draw_ascii_blocks_on_blank", blank[:], make([]Cell, size), n, done)
			}
		}
	}
}
