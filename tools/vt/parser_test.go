// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

var _ = fmt.Print

func parse_to_events(data string, chunk_size int) []any {
	r := &recorder{events: []any{}}
	parse_in_chunks(NewParser(r), []byte(data), chunk_size)
	return r.events
}

func expect_events(t *testing.T, what, input string, chunk_size int, expected ...any) {
	t.Helper()
	if expected == nil {
		expected = []any{}
	}
	if got, want := as_json(t, parse_to_events(input, chunk_size)), as_json(t, expected); got != want {
		t.Errorf("%s with chunks of %d:\nexpected: %.300s\n     got: %.300s", what, chunk_size, want, got)
	}
}

// The results of kitty/vt-parser.c for these inputs, parsed in one call
func TestLengthLimits(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a", n) }
	err := func(msg string) []any { return []any{"error", msg} }
	expect_events(t, "PM too long", "\x1b^"+a(max_escape_code_length+1), 0, err("VTE_PM escape code too long (262145 bytes), ignoring it"))
	expect_events(t, "PM of the longest allowed length", "\x1b^"+a(max_escape_code_length), 0)
	expect_events(t, "SOS too long", "\x1bX"+strings.Repeat("ab", 200000), 0, err("VTE_SOS escape code too long (400000 bytes), ignoring it"))
	// a code that is complete is not checked, however long it is
	expect_events(t, "Long PM ended by ST", "\x1b^"+a(300000)+"\x1b\\x", 0, err("Unrecognized PM code: 0x61"), "x")
	expect_events(t, "CSI too long", "\x1b["+strings.Repeat("1", max_escape_code_length+1), 0, err("CSI escape too long ignoring and truncating"))
	expect_events(t, "CSI of the longest allowed length", "\x1b["+strings.Repeat("1", max_escape_code_length), 0)
}

// The length of a code is only checked when the input ends, so the message
// depends on how the input is split and the rest of the code is drawn as text
func TestLengthLimitsOfSplitInput(t *testing.T) {
	text := "\x1b^" + strings.Repeat("a", 399998)
	expect_events(t, "Split PM too long", text, 100000,
		[]any{"error", "VTE_PM escape code too long (299998 bytes), ignoring it"}, strings.Repeat("a", 100000))
	// byte at a time
	expect_events(t, "PM too long", text, 1,
		[]any{"error", "VTE_PM escape code too long (262145 bytes), ignoring it"}, strings.Repeat("a", 399998-262145))
	expect_events(t, "CSI too long", "\x1b["+strings.Repeat("1", 399998), 1,
		[]any{"error", "CSI escape too long ignoring and truncating"}, strings.Repeat("1", 399998-262145))
}

// The text given to the decoder, which allocates for all of it, is bounded
func TestLargeInput(t *testing.T) {
	const size = 32 * 1024 * 1024
	data := []byte(strings.Repeat("é", size/2))
	var count, longest int
	h := &counting_handler{count: &count, longest: &longest}
	p := NewParser(h)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	p.Parse(data)
	runtime.ReadMemStats(&after)
	if count != size/2 {
		t.Fatalf("Drew %d chars, expected %d", count, size/2)
	}
	if longest > max_decode_size {
		t.Fatalf("Drew %d chars at once", longest)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 8*1024*1024 {
		t.Fatalf("Parsing %d bytes allocated %d bytes", size, allocated)
	}
}

type counting_handler struct {
	NoopHandler
	count, longest *int
}

func (h *counting_handler) Draw(text []rune) {
	*h.count += len(text)
	*h.longest = max(*h.longest, len(text))
}

// Whatever the input is split into must give the same events as the input at
// once, apart from the lengths in the messages about codes that are too long,
// and it must never panic.
func FuzzParserChunking(f *testing.F) {
	f.Add("a\x1b[1;2mb\x1b]0;title\x07c\x1b^x\x1b\\d\x1b(0\x1b#8\xc3\xa9\xe2\x82\xac\xf0\x9f\x98\x80\x1b[ \x07q", uint8(3))
	f.Add("\x1b[\x1b\x1b\x1b\x1b\\\x1b[-1;-\x1b[::;;m\x1bX\x1b\x1b\\", uint8(1))
	for _, file := range shared_test_files {
		for _, test := range load_shared_tests(f, file) {
			for _, step := range test.steps {
				if input, found := step["input"]; found {
					if b := unescape_bytes(f, input); len(b) < 1000 {
						f.Add(string(b), uint8(len(b)%5+1))
					}
				}
			}
		}
	}
	f.Fuzz(func(t *testing.T, input string, chunk_size uint8) {
		if chunk_size == 0 {
			return
		}
		whole := parse_to_events(input, 0)
		chunked := parse_to_events(input, int(chunk_size))
		if got, want := as_json(t, chunked), as_json(t, whole); got != want {
			t.Fatalf("Parsing %q in chunks of %d\nexpected: %s\n     got: %s", input, chunk_size, want, got)
		}
		// Text is never lost or invented
		var drawn strings.Builder
		for _, e := range whole {
			if s, is_str := e.(string); is_str {
				drawn.WriteString(s)
			}
		}
		if !utf8.ValidString(drawn.String()) {
			t.Fatalf("Drew invalid UTF-8 for %q", input)
		}
	})
}
