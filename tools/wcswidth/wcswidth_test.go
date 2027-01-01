// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package wcswidth

import (
	"math/rand"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestNonZeroWidthSpacingMarks(t *testing.T) {
	// The cell a SpacingMark with non-zero width combines into is widened, both here and
	// in kitty's C code. Only U+0E33 and U+0EB3 have that combination of properties, which
	// docs/text-sizing-protocol.rst specifies, so guard against a Unicode data refresh
	// silently changing the set.
	expected := map[rune]bool{0x0e33: true, 0x0eb3: true}
	for r := rune(0); r <= MAX_UNICODE; r++ {
		cp := CharPropsFor(r)
		if cp.Grapheme_break() == uint8(GBP_SpacingMark) && cp.Width() > 0 {
			if !expected[r] {
				t.Fatalf("U+%04X is an unexpected non-zero width SpacingMark of width: %d", r, cp.Width())
			}
			delete(expected, r)
		}
	}
	for r := range expected {
		t.Fatalf("U+%04X is no longer a non-zero width SpacingMark", r)
	}
}

func TestWCSWidth(t *testing.T) {

	wcswidth := func(text string, expected int) {
		if w := Stringwidth(text); w != expected {
			t.Fatalf("The width for %#v was %d instead of %d", text, w, expected)
		}
	}
	wcwidth := func(text string, widths ...int) {
		for i, q := range []rune(text) {
			if w := Runewidth(q); w != widths[i] {
				t.Fatalf("The width of the char: U+%x was %d instead of %d", q, w, widths[i])
			}
		}
	}

	wcwidth("a1\000コニチ ✔", 1, 1, 0, 2, 2, 2, 1, 1)
	wcswidth("a\033[2mb", 2)
	wcswidth("\033a\033[2mb", 2)
	wcswidth("a\033]8;id=moo;https://foo\033\\a", 2)
	wcswidth("a\033x", 2)
	wcswidth("\u2716\u2716\ufe0f\U0001f337", 5)
	wcswidth("\u25b6\ufe0f", 2)
	wcswidth("\U0001f610\ufe0e", 1)
	wcswidth("\U0001f1e6a", 3)
	wcswidth("\U0001F1E6a\U0001F1E8a", 6)
	wcswidth("\U0001F1E6\U0001F1E8a", 3)
	wcswidth("\U0001F1E6\U0001F1E8\U0001F1E6", 4)
	// a flag is part of the same grapheme as the prepended char before it
	wcswidth("\u0600\U0001F1E6\U0001F1E8a", 1)
	wcswidth("a\u00adb", 2)
	// Spacing marks widen the cell they are added to, see the Spacing marks section of the text sizing protocol
	// Thai SARA AM
	wcswidth("\u0e08\u0e33", 2)
	wcswidth("\u0e33", 1)
	// a nonspacing mark adds no width
	wcswidth("\u0e01\u0e34", 1)
	wcswidth("\u0e08\u0e33\u0e33", 3)
	// Lao AM
	wcswidth("\u0e81\u0eb3", 2)
	// Devanagari vowel sign I, which is to the left of its base
	wcswidth("\u0915\u093f", 2)
	// visarga
	wcswidth("\u0937\u0903", 2)
	wcswidth("\u0937\u0903\u0903", 3)
	// Tamil AA, a spacing mark with Grapheme_Cluster_Break=Extend
	wcswidth("\u0b95\u0bbe", 2)
	// Tamil O, a two part vowel, has a spacing width of two
	wcswidth("\u0b9f\u0bca", 3)
	// and its decomposed form has the same width
	wcswidth("\u0b9f\u0bc6\u0bbe", 3)
	// Myanmar AA follows a grapheme break, it is added to the previous cell
	wcswidth("\u1000\u1031\u102c", 3)
	wcswidth("\u1019\u1039\u1018\u102c\u1037", 2)
	// Bengali: consonant, two part vowel and anusvara
	wcswidth("\u0995\u09cb\u0982", 4)
	// the width is capped at four
	wcswidth("\u0937\u0903\u0903\u0903\u0903\u0903\u0903", 4)
	// halfwidth katakana voiced sound mark
	wcswidth("\uff76\uff9e", 2)
	// a letter that decomposes into a letter and a spacing mark
	wcswidth("\u0b94", 2)
	// spacing marks with combining classes other than 0 and 9 add no width
	wcswidth("\U0001d158\U0001d165\U0001d16e", 1)
	wcswidth("\uac00\u302e", 2)
	// regardless of the base
	wcswidth("\U0001f600\u093e", 3)
	// VS16 after a spacing mark has no effect
	wcswidth("\u0915\u0903\ufe0f", 2)
	// a spacing mark after VS15 widens the narrowed emoji
	wcswidth("\u231a\ufe0e\u093e", 2)
	// a spacing mark with no base is in a cell of its own
	wcswidth("\u093f", 1)
	wcswidth("\u0bca", 2)
	wcswidth("\u094d\u0903", 1)
	wcswidth("a\x1b[22bcd", 25)
	// control chars have no width and, unless they move the cursor, do not
	// affect the cell before them, as in the terminal
	wcswidth("a\tb", 2)
	wcswidth("a\u200b\x01", 1)
	wcswidth("\u0937\u0903\u0903\u0903\x07\u0903\u0903", 4)
	wcswidth("\u0915\n\u093f", 2)
	// Flags individually and together
	wcwidth("\U0001f1ee\U0001f1f3", 2, 2)
	wcswidth("\U0001f1ee\U0001f1f3", 2)

	truncate := func(text string, length int, expected string, expected_width int) {
		actual, actual_width := TruncateToVisualLengthWithWidth(text, length)
		if actual != expected {
			t.Fatalf("Failed to truncate \"%s\" to %d\nExpected: %#v\nActual:   %#v", text, length, expected, actual)
		}
		if actual_width != expected_width {
			t.Fatalf("Failed to truncate with width \"%s\" to %d\nExpected: %d\nActual:   %d", text, length, expected_width, actual_width)
		}
	}
	truncate("abc", 4, "abc", 3)
	truncate("abc", 3, "abc", 3)
	truncate("abc", 2, "ab", 2)
	truncate("abc", 0, "", 0)
	truncate("a🌷", 2, "a", 1)
	truncate("a🌷", 3, "a🌷", 3)
	truncate("a🌷b", 3, "a🌷", 3)
	truncate("a🌷b", 4, "a🌷b", 4)
	truncate("a🌷\ufe0e", 2, "a🌷\ufe0e", 2)
	truncate("a🌷\ufe0eb", 3, "a🌷\ufe0eb", 3)
	truncate("a\x1b[31mb", 2, "a\x1b[31mb", 2)
	truncate("a\x1b[7bb", 2, "a", 1)
	truncate("a\x1b[3bbc", 5, "a\x1b[3bb", 5)
}

func TestTruncateEscapeCodeOffsets(t *testing.T) {
	for _, tc := range []struct {
		text           string
		limit          int
		expected       string
		expected_width int
	}{
		{"\x1b]8;;https://example.com\x07ab", 1, "\x1b]8;;https://example.com\x07a", 1},
		{"\xc2\x9d8;;https://example.com\x07ab", 1, "\xc2\x9d8;;https://example.com\x07a", 1},
		{"\x1b]8;;https://example.com\x1b\\ab", 1, "\x1b]8;;https://example.com\x1b\\a", 1},
		{"\xc2\x9d8;;https://example.com\xc2\x9cab", 1, "\xc2\x9d8;;https://example.com\xc2\x9ca", 1},
		{"a\x1b_b\x1b\x1b\x1bc\x1b\\de", 2, "a\x1b_b\x1b\x1b\x1bc\x1b\\d", 2},
		{"\x1b7ab", 1, "\x1b7a", 1},
		{"a\x1b\x1b[7bb", 2, "a\x1b", 1},
		{"a\xc2\x9b7bb", 2, "a", 1},
		{"\x1b]8;;x\x07a\x1b[1bb", 1, "\x1b]8;;x\x07a", 1},
		{"\xffab", 1, "\xffa", 1},
		{"\x1b]8;;https://example.com\x07a🌷\ufe0eb", 2, "\x1b]8;;https://example.com\x07a🌷\ufe0e", 2},
		{"\x1b]8;;https://example.com\x07a🌷b", 2, "\x1b]8;;https://example.com\x07a", 1},
		{"a\x1b]8;;\x07\x1b]8;;\x07\x1b]8;;\x07bc", 2, "a\x1b]8;;\x07\x1b]8;;\x07\x1b]8;;\x07b", 2},
		{"日\x1b[2b", 1, "", 0},
		// runes held back as they could be the end of a bracketed paste
		{"\x1b[200~ab\x1b[31mcd", 2, "\x1b[200~ab\x1b", 2},
		{"\x1b[200~a\x1b\xff[b", 1, "\x1b[200~a\x1b\xff", 1},
		{"\x1b[200~\\\x1b[🌷", 1, "\x1b[200~\\\x1b", 1},
		// runes do not combine across escape codes
		{"🌷\x1b[m\ufe0ex", 1, "", 0},
		{"a🌷\x1b]8;;\x07\ufe0eb", 2, "a", 1},
		{"©\x1b[m\ufe0fx", 1, "©\x1b[m\ufe0f", 1},
	} {
		actual, actual_width := TruncateToVisualLengthWithWidth(tc.text, tc.limit)
		if actual != tc.expected || actual_width != tc.expected_width {
			t.Errorf("TruncateToVisualLengthWithWidth(%q, %d) = (%q, %d), want (%q, %d)",
				tc.text, tc.limit, actual, actual_width, tc.expected, tc.expected_width)
		}
	}
}

func TestCellIterator(t *testing.T) {
	f := func(text string, expected ...string) {
		ci := NewCellIterator(text)
		actual := make([]string, 0, len(expected))
		for ci.Forward() {
			actual = append(actual, ci.Current())
		}
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("Failed forward iteration for string: %#v\n%s", text, diff)
		}
	}

	f("abc", "a", "b", "c")
	f("a🌷ò", "a", "🌷", "ò")
	f("a🌷\ufe0eò", "a", "🌷\ufe0e", "ò")
	f("òne", "ò", "n", "e")
	// chars added to the current cell that widen it do not start a new cell
	f("\u0915\u093fa", "\u0915\u093f", "a")
	f("\u0b9f\u0bca\u0b95", "\u0b9f\u0bca", "\u0b95")
	f("\u1000\u1031\u102cx", "\u1000\u1031\u102c", "x")
	f("\u2764\ufe0fa", "\u2764\ufe0f", "a")
	f("\u0e08\u0e33a", "\u0e08\u0e33", "a")

	r := func(text string, expected ...string) {
		ci := NewCellIterator(text).GotoEnd()
		actual := make([]string, 0, len(expected))
		for ci.Backward() {
			actual = append(actual, ci.Current())
		}
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("Failed reverse iteration for string: %#v\n%s", text, diff)
		}
	}

	r("abc", "c", "b", "a")
	r("a🌷ò", "ò", "🌷", "a")
	r("òne", "e", "n", "ò")
	r("\u0915\u093fa", "a", "\u0915\u093f")

	ci := NewCellIterator("123")
	ci.Forward()
	ci.Forward()
	ci.Forward()
	ci.Backward()
	if ci.Current() != "2" {
		t.Fatalf("switching to backward failed, %#v != %#v", "2", ci.Current())
	}
	ci.Backward()
	if ci.Current() != "1" {
		t.Fatalf("switching to backward failed, %#v != %#v", "1", ci.Current())
	}
	ci.Forward()
	if ci.Current() != "2" {
		t.Fatalf("switching to forward failed, %#v != %#v", "2", ci.Current())
	}
}

func TestSimpleText(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	simple := []string{"a", " ", "~", "word", "\x1b[31m", "\x1b[m", "\x1b[38:2:1:2:3m", "\x1b[0;1m"}
	all := append(simple, "\x1b[5", "\x1b[", "\x1b", "é", "\t", "\n", "宽", "\u0301", "👍", "\ufe0f", "\x1b[?1m", "\x7f", "\x1b[200~", "\x1b]8;;x\x1b\\", "\x9b", "\xc2")
	num_simple := 0
	for i := range 30000 {
		tokens := [][]string{simple, all}[i%2]
		text := ""
		for range r.Intn(9) {
			text += tokens[r.Intn(len(tokens))]
		}
		if _, ok := SimpleStringwidth(text, len(text)); ok {
			num_simple++
		}
		data := []byte(text)
		if expected, actual := CreateWCWidthIterator().Parse(data), Stringwidth(text); expected != actual {
			t.Fatalf("Incorrect width of %#v: %d != %d", text, expected, actual)
		}
		stripped := ""
		p := EscapeCodeParser{HandleRune: func(ch rune) error { stripped += string(ch); return nil }}
		_ = p.Parse(data)
		if actual := StripEscapeCodes(text); stripped != actual {
			t.Fatalf("Incorrect stripping of %#v: %#v != %#v", text, stripped, actual)
		}
		limit := 1 + r.Intn(12)
		ti := create_truncate_iterator()
		ti.limit = limit
		pos, width := ti.parse(data)
		if actual, actual_width := TruncateToVisualLengthWithWidth(text, limit); actual != text[:pos] || actual_width != width {
			t.Fatalf("Incorrect truncation of %#v to %d: %#v (%d) != %#v (%d)", text, limit, text[:pos], width, actual, actual_width)
		}
	}
	if num_simple < 15000 {
		t.Fatalf("Too few simple strings tested: %d", num_simple)
	}
}
