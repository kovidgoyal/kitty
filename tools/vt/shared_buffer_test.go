// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

var _ = fmt.Print

// Runs the tests of lines and history buffers in the shared test data, see
// the description in kitty_tests/parser_tests.json and run_shared_buffer_test()
// in kitty_tests/base.py.

// A test of a line or history buffer is given by the test or its first step
func is_buffer_test(test shared_test) bool {
	if test.line != nil || test.historybuf != nil {
		return true
	}
	if len(test.steps) == 0 {
		return false
	}
	_, has_line := test.steps[0]["line"]
	_, has_historybuf := test.steps[0]["historybuf"]
	return has_line || has_historybuf
}

// Tests that need things that are not yet ported. This must end up empty.
var skipped_buffer_tests = map[string]string{
	"line_url_start_at":                    "URL detection is not yet ported",
	"line_url_end_at":                      "URL detection is not yet ported",
	"line_url_end_at_trailing_punctuation": "URL detection is not yet ported",
	"line_url_end_at_trailing_url_chars":   "URL detection is not yet ported",
	"historybuf_rewrap":                    "rewrapping is not yet ported",
}

// The name in skipped_buffer_tests of the test, which is that of the test with
// combinations, not of a single combination
func skip_name(test shared_test) (string, bool) {
	for name := range skipped_buffer_tests {
		if test.name == name || strings.HasPrefix(test.name, name+" combination ") {
			return name, true
		}
	}
	return "", false
}

func as_uint(t testing.TB, x any) uint {
	t.Helper()
	f, ok := x.(float64)
	if !ok || f < 0 || f != float64(uint(f)) {
		t.Fatalf("Expected a non-negative integer, got: %v", x)
	}
	return uint(f)
}

func as_string(t testing.TB, x any) string {
	t.Helper()
	s, ok := x.(string)
	if !ok {
		t.Fatalf("Expected a string, got: %v", x)
	}
	return s
}

// The colors of the test data: None for the default, an index or #rrggbb
func color_from_test_value(t testing.TB, x any) CellColor {
	t.Helper()
	switch x := x.(type) {
	case nil:
		return 0
	case string:
		if len(x) == 0 || x[0] != '#' {
			t.Fatalf("Invalid color: %s", x)
		}
		v, err := strconv.ParseUint(x[1:], 16, 24)
		if err != nil {
			t.Fatalf("Invalid color: %s", x)
		}
		return RGBColor(uint8(v>>16), uint8(v>>8), uint8(v))
	case float64:
		return IndexColor(uint8(x))
	}
	t.Fatalf("Invalid color: %v", x)
	return 0
}

func color_as_test_value(c CellColor) any {
	switch c.Kind() {
	case COLOR_INDEX:
		return float64(c.Value())
	case COLOR_RGB:
		return fmt.Sprintf("#%06x", c.Value())
	}
	return nil
}

// The attributes of a cell as in the test data, which are also those of a Cursor
func style_attr_as_test_value(t testing.TB, s *CellStyle, attr string) any {
	t.Helper()
	switch attr {
	case "bold":
		return s.Attrs.Bold() != 0
	case "italic":
		return s.Attrs.Italic() != 0
	case "reverse":
		return s.Attrs.Reverse() != 0
	case "strikethrough":
		return s.Attrs.Strike() != 0
	case "dim":
		return s.Attrs.Dim() != 0
	case "text_blink":
		return s.Attrs.Blink() != 0
	case "decoration":
		return float64(s.Attrs.Decoration())
	case "fg":
		return color_as_test_value(s.Fg)
	case "bg":
		return color_as_test_value(s.Bg)
	case "decoration_fg":
		return color_as_test_value(s.Decoration_fg)
	}
	t.Fatalf("Unknown cell attribute: %s", attr)
	return nil
}

// A cursor given by its attributes, see cursor_from_test_value() in kitty_tests/base.py
func cursor_from_test_value(t testing.TB, x any) *Cursor {
	t.Helper()
	attrs := as_map(t, "cursor", x)
	ans := &Cursor{}
	flag := func(val any) uint8 {
		b, ok := val.(bool)
		if !ok {
			t.Fatalf("Expected a boolean, got: %v", val)
		}
		return b2u8(b)
	}
	for attr, val := range attrs {
		a := &ans.Style.Attrs
		switch attr {
		case "bold":
			a.Set_bold(flag(val))
		case "italic":
			a.Set_italic(flag(val))
		case "reverse":
			a.Set_reverse(flag(val))
		case "strikethrough":
			a.Set_strike(flag(val))
		case "dim":
			a.Set_dim(flag(val))
		case "text_blink":
			a.Set_blink(flag(val))
		case "decoration":
			a.Set_decoration(uint8(as_uint(t, val)))
		case "fg":
			ans.Style.Fg = color_from_test_value(t, val)
		case "bg":
			ans.Style.Bg = color_from_test_value(t, val)
		case "decoration_fg":
			ans.Style.Decoration_fg = color_from_test_value(t, val)
		case "x":
			ans.X = as_uint(t, val)
		case "y":
			ans.Y = as_uint(t, val)
		default:
			t.Fatalf("Unknown cursor attribute: %s", attr)
		}
	}
	return ans
}

// The cells of a cells check: [x, y] or [x1, y1, x2, y2] and then the attributes
func cells_in(t testing.TB, pos []any) (x1, y1, x2, y2 uint) {
	t.Helper()
	if len(pos) != 2 && len(pos) != 4 {
		t.Fatalf("Invalid cell position: %v", pos)
	}
	p := make([]uint, 0, 4)
	for _, x := range pos {
		p = append(p, as_uint(t, x))
	}
	if len(p) == 2 {
		p = append(p, p...)
	}
	return p[0], p[1], p[2], p[3]
}

func run_shared_buffer_test(t *testing.T, test shared_test) {
	t.Helper()
	var line Line
	var hb *HistoryBuf
	line_of := func(msg string, y uint) Line {
		t.Helper()
		if hb != nil {
			if y >= hb.Count() {
				t.Fatalf("%s: line %d is out of bounds", msg, y)
			}
			return hb.Line(y)
		}
		if y != 0 {
			t.Fatalf("%s: only line 0 of a line: %d", msg, y)
		}
		return line
	}
	for i, step := range test.steps {
		msg := fmt.Sprintf("%s step %d", test.name, i)
		_, has_line := step["line"]
		_, has_historybuf := step["historybuf"]
		no_subject_yet := line.Cells == nil && hb == nil
		if no_subject_yet || has_line || has_historybuf {
			if has_historybuf || (test.historybuf != nil && !has_line) {
				spec := test.historybuf
				if has_historybuf {
					spec = as_map(t, msg+" historybuf", step["historybuf"])
				}
				var err error
				hb, err = NewHistoryBuf(as_uint(t, spec["columns"]), as_uint(t, spec["lines"]), nil)
				if err != nil {
					t.Fatalf("%s: %s", msg, err)
				}
				line = Line{}
			} else {
				spec := test.line
				if has_line {
					spec = as_map(t, msg+" line", step["line"])
				}
				line, hb = NewLineBuf(as_uint(t, spec["columns"]), 1, nil).Line(0), nil
			}
		}
		var result any
		ops, _ := step["ops"].([]any)
		for _, o := range ops {
			op := as_list(t, msg+" op", o)
			name, args := as_string(t, op[0]), op[1:]
			var err error
			if hb != nil {
				result, err = run_historybuf_op(t, msg, hb, name, args)
			} else {
				result, err = run_line_op(t, msg, line, name, args)
			}
			if err != nil {
				t.Fatalf("%s: %s failed: %s", msg, name, err)
			}
		}
		if expected, found := step["result"]; found {
			if got, want := as_json(t, result), as_json(t, expected); got != want {
				t.Errorf("%s: result is %s expected %s", msg, got, want)
			}
		}
		for y, text := range as_map(t, msg+" lines", or_empty(step["lines"])) {
			if got := line_of(msg, parse_uint(t, y)).String(); got != as_string(t, text) {
				t.Errorf("%s line %s: expected %q got %q", msg, y, text, got)
			}
		}
		for x, text := range as_map(t, msg+" chars", or_empty(step["chars"])) {
			if got := string(line_of(msg, 0).TextAt(parse_uint(t, x))); got != as_string(t, text) {
				t.Errorf("%s char %s: expected %q got %q", msg, x, text, got)
			}
		}
		for _, c := range as_list(t, msg+" cells", or_empty_list(step["cells"])) {
			cell := as_list(t, msg+" cell", c)
			attrs := as_map(t, msg+" cell attributes", cell[len(cell)-1])
			x1, y1, x2, y2 := cells_in(t, cell[:len(cell)-1])
			for y := y1; y <= y2; y++ {
				for x := x1; x <= x2; x++ {
					style := line_of(msg, y).Style(x)
					for attr, want := range attrs {
						if got := style_attr_as_test_value(t, style, attr); !reflect.DeepEqual(got, want) {
							t.Errorf("%s cell %d, %d %s: expected %v got %v", msg, x, y, attr, want, got)
						}
					}
				}
			}
		}
		for path, want := range as_map(t, msg+" state", or_empty(step["state"])) {
			var got uint
			switch {
			case hb != nil && path == "count":
				got = hb.Count()
			default:
				t.Fatalf("%s: unknown state: %s", msg, path)
			}
			if float64(got) != want {
				t.Errorf("%s state %s: expected %v got %d", msg, path, want, got)
			}
		}
	}
}

func or_empty(x any) any {
	if x == nil {
		return map[string]any{}
	}
	return x
}

func or_empty_list(x any) any {
	if x == nil {
		return []any{}
	}
	return x
}

func parse_uint(t testing.TB, s string) uint {
	t.Helper()
	ans, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		t.Fatalf("Invalid number: %s", s)
	}
	return uint(ans)
}

// The optional argument at index i of args, or the default
func opt_arg[T any](args []any, i int, def T, conv func(any) T) T {
	if i < len(args) {
		return conv(args[i])
	}
	return def
}

func run_line_op(t *testing.T, msg string, line Line, name string, args []any) (result any, err error) {
	t.Helper()
	uarg := func(i int) uint { return as_uint(t, args[i]) }
	cursor_arg := func(i int) *Cursor {
		return opt_arg(args, i, &Cursor{}, func(x any) *Cursor { return cursor_from_test_value(t, x) })
	}
	switch name {
	case "set_text":
		text := []rune(as_string(t, args[0]))
		return nil, line.SetText(text, uarg(1), uarg(2), cursor_arg(3))
	case "add_combining_char":
		return nil, line.AddCombiningChar(uarg(0), []rune(as_string(t, args[1]))[0])
	case "clear_text":
		ch := opt_arg(args, 2, rune(0), func(x any) rune { return []rune(as_string(t, x))[0] })
		line.ClearText(uarg(0), uarg(1), ch)
	case "set_char":
		// the width, which must be 1, is the third argument
		if opt_arg(args, 2, 1, func(x any) int { return int(as_uint(t, x)) }) != 1 {
			t.Fatalf("%s: set_char only supports a width of 1", msg)
		}
		var cursor *Cursor
		if len(args) > 3 {
			cursor = cursor_arg(3)
		}
		hyperlink_id := opt_arg(args, 4, uint16(0), func(x any) uint16 { return uint16(as_uint(t, x)) })
		return nil, line.SetChar(uarg(0), []rune(as_string(t, args[1]))[0], cursor, hyperlink_id)
	case "copy_char":
		return nil, line.CopyChar(uarg(0), line, uarg(1))
	case "apply_cursor":
		at := opt_arg(args, 1, uint(0), func(x any) uint { return as_uint(t, x) })
		num := opt_arg(args, 2, uint(1), func(x any) uint { return as_uint(t, x) })
		clear_char := opt_arg(args, 3, false, func(x any) bool { return x.(bool) })
		return nil, line.ApplyCursor(cursor_arg(0), at, num, clear_char)
	case "set_wrapped_flag":
		line.SetWrappedFlag(args[0].(bool))
	default:
		t.Fatalf("%s: unknown line op: %s", msg, name)
	}
	return nil, nil
}

func run_historybuf_op(t *testing.T, msg string, hb *HistoryBuf, name string, args []any) (result any, err error) {
	t.Helper()
	switch name {
	case "push":
		// a line of the text, written with the cursor if given
		text := []rune(as_string(t, args[0]))
		line := NewLineBuf(hb.Xnum(), 1, nil).Line(0)
		cursor := &Cursor{}
		if len(args) > 1 {
			cursor = cursor_from_test_value(t, args[1])
		}
		if err = line.SetText(text, 0, uint(len(text)), cursor); err != nil {
			return
		}
		return nil, hb.Push(line)
	case "set_wrapped_flag":
		hb.Line(as_uint(t, args[0])).SetWrappedFlag(args[1].(bool))
	default:
		t.Fatalf("%s: unknown history buffer op: %s", msg, name)
	}
	return nil, nil
}

func TestSharedBufferTests(t *testing.T) {
	ran, skipped := 0, map[string]bool{}
	for _, test := range load_shared_tests(t, "linebuf_tests.json") {
		if !is_buffer_test(test) {
			continue
		}
		if name, found := skip_name(test); found {
			skipped[name] = true
			continue
		}
		ran++
		t.Run(test.name, func(t *testing.T) { run_shared_buffer_test(t, test) })
	}
	if ran == 0 {
		t.Fatal("No tests were run")
	}
	for name := range skipped_buffer_tests {
		if !skipped[name] {
			t.Errorf("The skipped test %s does not exist", name)
		}
	}
	t.Logf("Ran %d tests, skipped %d", ran, len(skipped))
}
