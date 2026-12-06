// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var _ = fmt.Print

// The test data shared with the tests of the C parser in kitty_tests, see the
// description in kitty_tests/parser_tests.json. For now only the input of the
// steps and the events it causes are run, the rest is for Screen.

var shared_test_files = []string{"parser_tests.json", "screen_tests.json", "multicell_tests.json", "linebuf_tests.json"}

var test_keys = []string{"name", "screen", "line", "historybuf", "steps", "combinations"}

var step_keys = []string{
	"comment", "screen", "line", "historybuf", "ops", "raises", "result", "input", "events", "lines", "chars",
	"url_start_at", "ansi", "visual_lines", "cmd_output", "cmd_output_ansi", "continued", "hyperlink_ids",
	"selections", "widths", "state", "linebuf", "history", "cursor", "cells", "cpu_cells", "wcswidth", "written",
	"written_params", "callbacks", "clear_callbacks", "multiline_chars",
}

func check_keys(t testing.TB, what string, x map[string]any, allowed []string) {
	t.Helper()
	for k := range x {
		if !slices.Contains(allowed, k) {
			t.Fatalf("%s has unknown key: %s", what, k)
		}
	}
}

// {"repeat": text or [text, ...], "times": n} is the concatenated text n times
// and can be used in place of any string, repeated strings can be nested
func expand_repeated(t testing.TB, x any) any {
	switch x := x.(type) {
	case []any:
		for i, v := range x {
			x[i] = expand_repeated(t, v)
		}
	case map[string]any:
		for k, v := range x {
			x[k] = expand_repeated(t, v)
		}
		if text, found := x["repeat"]; found {
			check_keys(t, "repeated string", x, []string{"repeat", "times"})
			var parts []any
			if l, is_list := text.([]any); is_list {
				parts = l
			} else {
				parts = []any{text}
			}
			var sb strings.Builder
			for _, p := range parts {
				s, is_str := p.(string)
				if !is_str {
					t.Fatalf("repeated string must repeat a string or a list of strings, got: %v", text)
				}
				sb.WriteString(s)
			}
			times, is_num := x["times"].(float64)
			if len(parts) == 0 || !is_num || times < 1 || times != float64(int(times)) {
				t.Fatalf("repeated string must repeat non-empty text a positive integer times: %v", x)
			}
			return strings.Repeat(sb.String(), int(times))
		}
	}
	return x
}

type shared_test struct {
	name  string
	steps []map[string]any
}

func as_map(t testing.TB, what string, x any) map[string]any {
	t.Helper()
	ans, ok := x.(map[string]any)
	if !ok {
		t.Fatalf("%s must be an object, got: %v", what, x)
	}
	return ans
}

func as_list(t testing.TB, what string, x any) []any {
	t.Helper()
	ans, ok := x.([]any)
	if !ok {
		t.Fatalf("%s must be a list, got: %v", what, x)
	}
	return ans
}

// Load the tests of a file, with those that have combinations run for every combination
func load_shared_tests(t testing.TB, name string) (ans []shared_test) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "kitty_tests", name))
	if err != nil {
		t.Fatal(err)
	}
	var data any
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("Failed to parse %s: %s", name, err)
	}
	file := as_map(t, name, expand_repeated(t, data))
	check_keys(t, name, file, []string{"description", "tests"})
	for i, x := range as_list(t, name+" tests", file["tests"]) {
		test := as_map(t, "test", x)
		check_keys(t, fmt.Sprintf("%s test %d", name, i), test, test_keys)
		test_name, _ := test["name"].(string)
		what := name + " test " + test_name
		steps := func(x any) (ans []map[string]any) {
			for j, s := range as_list(t, what+" steps", x) {
				step := as_map(t, what+" step", s)
				check_keys(t, fmt.Sprintf("%s step %d", what, j), step, step_keys)
				ans = append(ans, step)
			}
			return
		}
		// the steps of the chosen alternative of each axis, before the steps of the test
		prefixes := [][]map[string]any{nil}
		if c, found := test["combinations"]; found {
			for _, axis := range as_list(t, what+" combinations", c) {
				var next [][]map[string]any
				for _, prefix := range prefixes {
					for _, alt := range as_list(t, what+" axis", axis) {
						if _, is_list := alt.([]any); !is_list {
							alt = []any{alt}
						}
						next = append(next, append(slices.Clone(prefix), steps(alt)...))
					}
				}
				prefixes = next
			}
		}
		for j, prefix := range prefixes {
			n := test_name
			if len(prefixes) > 1 {
				n += fmt.Sprintf(" combination %d", j)
			}
			ans = append(ans, shared_test{n, append(prefix, steps(test["steps"])...)})
		}
	}
	return
}

// Byte strings are the contents of a Go string literal
func unescape_bytes(t testing.TB, x any) []byte {
	t.Helper()
	s, ok := x.(string)
	if !ok {
		t.Fatalf("Expected an escaped byte string, got: %v", x)
	}
	ans, err := strconv.Unquote(`"` + s + `"`)
	if err != nil {
		t.Fatalf("Invalid escaped byte string %#v: %s", s, err)
	}
	return []byte(ans)
}

// Records the calls of the parser as the events of the shared tests, which
// have the C0 controls in the text as separate events, as the Python
// EventDump does.
type recorder struct {
	events []any
	// The text drawn since the last event that is not text
	text []rune
}

func (r *recorder) flush_text() {
	if len(r.text) > 0 {
		r.events = append(r.events, string(r.text))
		r.text = r.text[:0]
	}
}

// The events so far, which are then cleared
func (r *recorder) take() []any {
	r.flush_text()
	ans := r.events
	r.events = []any{}
	return ans
}

func (r *recorder) add(name string, args ...any) {
	r.flush_text()
	r.events = append(r.events, append([]any{name}, args...))
}

func (r *recorder) Draw(text []rune) {
	for _, ch := range text {
		switch ch {
		case bel:
			r.add("screen_bell")
		case 0x08:
			r.add("screen_backspace")
		case 0x09:
			r.add("screen_tab")
		case 0x0f:
			r.add("screen_change_charset", 0)
		case 0x0e:
			r.add("screen_change_charset", 1)
		case 0x0a, 0x0b, 0x0c:
			r.add("screen_linefeed")
		case 0x0d:
			r.add("screen_carriage_return")
		default:
			if ch >= ' ' {
				r.text = append(r.text, ch)
			}
		}
	}
}

func (r *recorder) Error(msg string)     { r.add("error", msg) }
func (r *recorder) Index()               { r.add("screen_index") }
func (r *recorder) NextLine()            { r.add("screen_nel") }
func (r *recorder) ReverseIndex()        { r.add("screen_reverse_index") }
func (r *recorder) SetTabStop()          { r.add("screen_set_tab_stop") }
func (r *recorder) SaveCursor()          { r.add("screen_save_cursor") }
func (r *recorder) RestoreCursor()       { r.add("screen_restore_cursor") }
func (r *recorder) NormalKeypadMode()    { r.add("screen_normal_keypad_mode") }
func (r *recorder) AlternateKeypadMode() { r.add("screen_alternate_keypad_mode") }
func (r *recorder) Align()               { r.add("screen_align") }
func (r *recorder) Reset()               { r.add("screen_reset") }
func (r *recorder) DesignateCharset(which uint8, charset byte) {
	r.add("screen_designate_charset", which, charset)
}

var _ Handler = (*recorder)(nil)

// The events the parser dispatches so far
var supported_events = []string{
	"error", "screen_bell", "screen_backspace", "screen_tab", "screen_change_charset", "screen_linefeed", "screen_carriage_return",
	"screen_index", "screen_nel", "screen_reverse_index", "screen_set_tab_stop", "screen_save_cursor", "screen_restore_cursor",
	"screen_normal_keypad_mode", "screen_alternate_keypad_mode", "screen_align", "screen_reset", "screen_designate_charset",
}

// The messages of the errors the parser reports so far
var supported_error_prefixes = []string{
	"Unknown char after ESC", "Ignoring attempt to", "Unhandled Esc", "Unhandled ESC SP", "Unknown charset",
	"Unhandled charset related escape code", "Invalid character in CSI", "CSI escape code has too many parameters",
	"CSI escape too long", "Unrecognized APC code", "Unrecognized PM code", "Unrecognized SOS code",
}

func has_unsupported_event(t testing.TB, events any) bool {
	for _, e := range as_list(t, "events", events) {
		l, is_list := e.([]any)
		if !is_list {
			continue
		}
		name := l[0].(string)
		if !slices.Contains(supported_events, name) {
			return true
		}
		if name == "error" {
			msg := l[1].(string)
			if !slices.ContainsFunc(supported_error_prefixes, func(prefix string) bool { return strings.HasPrefix(msg, prefix) }) {
				return true
			}
		}
	}
	return false
}

func as_json(t testing.TB, x any) string {
	t.Helper()
	b, err := json.Marshal(x)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Splits data into chunks of chunk_size, all of it if that is 0
func parse_in_chunks(p *Parser, data []byte, chunk_size int) {
	if chunk_size == 0 {
		p.Parse(data)
		return
	}
	for len(data) > 0 {
		n := min(chunk_size, len(data))
		p.Parse(data[:n])
		data = data[n:]
	}
}

type shared_stats struct{ checked, skipped, parsed int }

// Run the steps of a test, checking the events of the steps that have them
// unless they include the results of codes the parser does not dispatch yet
func run_shared_test(t *testing.T, test shared_test, chunk_size int, stats *shared_stats) {
	var p *Parser
	var r *recorder
	for i, step := range test.steps {
		if p == nil || step["screen"] != nil {
			r = &recorder{}
			p = NewParser(r)
		}
		input, has_input := step["input"]
		if !has_input {
			continue
		}
		r.take()
		undispatched := p.undispatched
		parse_in_chunks(p, unescape_bytes(t, input), chunk_size)
		stats.parsed++
		expected, has_events := step["events"]
		if !has_events {
			continue
		}
		if p.undispatched != undispatched && has_unsupported_event(t, expected) {
			stats.skipped++
			continue
		}
		stats.checked++
		if got, want := as_json(t, r.take()), as_json(t, expected); got != want {
			t.Errorf("%s step %d: events not as expected with chunks of %d\nexpected: %s\n     got: %s", test.name, i, chunk_size, want, got)
		}
	}
}

func TestSharedParserTests(t *testing.T) {
	// Escape codes and UTF-8 sequences cut at every possible place must not
	// change the events, except for the lengths in the messages about codes that
	// are too long
	for _, chunk_size := range []int{0, 1, 2, 7} {
		t.Run(fmt.Sprintf("chunk_size=%d", chunk_size), func(t *testing.T) {
			var stats shared_stats
			for _, name := range shared_test_files {
				for _, test := range load_shared_tests(t, name) {
					run_shared_test(t, test, chunk_size, &stats)
				}
			}
			if stats.checked == 0 {
				t.Fatal("No steps with events were checked")
			}
			t.Logf("Parsed the input of %d steps, checked the events of %d and skipped %d that have codes the parser does not dispatch yet", stats.parsed, stats.checked, stats.skipped)
		})
	}
}
