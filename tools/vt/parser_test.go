// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

var _ = fmt.Print

func parse_to_events(data string, chunk_size int) []any {
	r := &recorder{events: []any{}}
	parse_in_chunks(new_test_parser(r), []byte(data), chunk_size)
	return r.take()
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

// An OSC 52 that is too long is sent in parts, as C does. Each is the code, the length of
// the data and its end, the results of kitty/vt-parser.c
func TestOSC52TooLong(t *testing.T) {
	type part struct {
		code, size int
		end        string
	}
	check := func(what string, chunks []string, expected ...part) {
		t.Helper()
		r := &recorder{events: []any{}}
		p := new_test_parser(r)
		for _, c := range chunks {
			p.Parse([]byte(c))
		}
		var got []part
		for _, e := range r.events {
			if l, is_list := e.([]any); is_list && l[0] == "clipboard_control" {
				data := l[2].(string)
				got = append(got, part{l[1].(int), len(data), data[max(0, len(data)-6):]})
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(expected) {
			t.Errorf("%s:\nexpected: %v\n     got: %v", what, expected, got)
		}
	}
	a := func(n int) string { return strings.Repeat("A", n) }
	const start = "\x1b]52;c;"
	check("Complete", []string{start + a(300000) + "\x07"}, part{52, 300002, "AAAAAA"})
	check("Too long", []string{start + a(300000)}, part{-52, 300001, "AAAAAA"})
	check("Too long and then the end", []string{start + a(300000), "BBB\x07"}, part{-52, 300001, "AAAAAA"}, part{52, 5, ";ABBB"})
	check("Too long twice", []string{start + a(600000), strings.Repeat("B", 600000), "\x07"},
		part{-52, 600001, "AAAAAA"}, part{-52, 600001, "BBBBBB"}, part{52, 2, ";B"})
	check("At the limit", []string{start + a(max_escape_code_length-5)})
	check("Over the limit", []string{start + a(max_escape_code_length-4), "xyz\x07"}, part{-52, 262141, "AAAAAA"}, part{52, 5, ";Axyz"})
	check("Split", []string{start + a(100000), strings.Repeat("B", 100000), strings.Repeat("C", 100000), strings.Repeat("D", 100000), "\x07"},
		part{-52, 300001, "CCCCCC"}, part{52, 100002, "DDDDDD"})
	// only OSC 52 is sent in parts
	expect_events(t, "OSC 5522 too long", "\x1b]5522;c;"+a(300000), 0, []any{"error", "VTE_OSC escape code too long (300007 bytes), ignoring it"})
	expect_events(t, "OSC 2 too long", "\x1b]2;"+a(300000), 0, []any{"error", "VTE_OSC escape code too long (300002 bytes), ignoring it"})
}

// As in C, this is reported once for the process
func TestOSC6ReportedOnce(t *testing.T) {
	reported_osc_6.Store(false)
	defer reported_osc_6.Store(false)
	msg := "Ignoring OSC 6/106, used by XTerm to enable/disable special colors used for rendering bold/italic/underline"
	expect_events(t, "OSC 6 and 106", "\x1b]6;x\x07\x1b]106;x\x07\x1b]6;x\x07", 0, []any{"error", msg})
	expect_events(t, "OSC 106 in another Parser", "\x1b]106;x\x07", 0)
}

// The numbers of glyph protocol viewBoxes, the results are those of the C
// glyph_parse_number(). The shared test data has the ones that fit in a viewBox.
func TestGlyphParseNumber(t *testing.T) {
	zeros := strings.Repeat("0", 200000)
	for _, tc := range []struct {
		input string
		want  float32
		end   int
	}{
		{"0.1", 0.1, 3},
		{"-0", float32(math.Copysign(0, -1)), 2},
		{".5e1x", 5, 4},
		{"1ex", 1, 1},
		{"1e+", 1, 1},
		{"1234567890123456789012", math.Float32frombits(0x6285da24), 22},
		{"0." + zeros + "1e200001", 1, 200010},
		{"1" + zeros + "e-200000", 1, 200009},
		{"1" + zeros + "e-2000000", 0, 200010},
		{"3.4e38", 3.4e38, 6},
		// not a number, or one that does not fit in a float32
		{"1.", 0, -1},
		{".", 0, -1},
		{"e5", 0, -1},
		{"", 0, -1},
		{"3.4028236e38", 0, -1},
		{"1e39", 0, -1},
		{"1e18446744073709551617", 0, -1},
		{"0." + zeros + "1e2000000", 0, -1},
	} {
		// parse after a prefix, the position is unchanged on failure
		got, end, ok := glyph_parse_number([]byte(","+tc.input), 1)
		end--
		if ok != (tc.end >= 0) || (ok && (got != tc.want || end != tc.end || math.Signbit(float64(got)) != math.Signbit(float64(tc.want)))) || (!ok && end != 0) {
			t.Errorf("Parsing %.30q: got %v, %d, %v expected %v, %d", tc.input, got, end, ok, tc.want, tc.end)
		}
	}
}

// An invalid viewBox is zero, even when some of its numbers were parsed
func TestGlyphInvalidViewBoxIsZero(t *testing.T) {
	for _, input := range []string{"25a1;r;vb=5,6,0,24;x", "25a1;r;vb=0,0,24,24;vb=5,6,7;x"} {
		cmd, _, err := parse_glyph_command([]byte(input))
		if err != nil || !cmd.HasViewBox || cmd.PlacementValid || cmd.Placement.ViewBox != [4]float32{} {
			t.Errorf("Parsing %q: got %+v, %v", input, cmd, err)
		}
	}
}

type payload_handler struct {
	NoopHandler
	payloads [][]byte
}

func (h *payload_handler) HandleGraphicsCommand(cmd *GraphicsCommand, payload []byte) {
	h.payloads = append(h.payloads, bytes.Clone(payload))
}

// Binary data of every length, with and without padding, split at every size
func TestGraphicsPayload(t *testing.T) {
	data := make([]byte, 5000)
	for i := range data {
		data[i] = byte(i * 7)
	}
	for _, n := range []int{0, 1, 2, 3, 4, 5, 6, 7, 100, 4999, 5000} {
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
			for _, chunk_size := range []int{0, 1, 3, 1000} {
				h := &payload_handler{}
				parse_in_chunks(new_test_parser(h), []byte("\x1b_Ga=t;"+enc.EncodeToString(data[:n])+"\x1b\\"), chunk_size)
				if len(h.payloads) != 1 || !bytes.Equal(h.payloads[0], data[:n]) {
					t.Fatalf("Payload of %d bytes with chunks of %d not as expected, got %d payloads", n, chunk_size, len(h.payloads))
				}
			}
		}
	}
}

// The text given to the decoder, which allocates for all of it, is bounded
func TestLargeInput(t *testing.T) {
	const size = 32 * 1024 * 1024
	data := []byte(strings.Repeat("é", size/2))
	var count, longest int
	h := &counting_handler{count: &count, longest: &longest}
	p := new_test_parser(h)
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
		// OSC 6 is reported once per process, but both parses must report it
		reported_osc_6.Store(false)
		whole := parse_to_events(input, 0)
		reported_osc_6.Store(false)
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
