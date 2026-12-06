// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var _ = fmt.Print

// Runs the tests of the Screen in screen_tests.json, see the description in
// parser_tests.json. Tests that use something the Go Screen does not have yet
// are skipped, see unsupported_screen_features. That list must end empty.

type unsupported struct{ what string }

func unsupported_feature(what string) { panic(unsupported{what}) }

var mode_names = map[string]struct {
	mode    uint
	private bool
}{
	"IRM": {IRM_MODE, false}, "LNM": {LNM_MODE, false}, "DECAWM": {DECAWM, true}, "DECOM": {DECOM, true},
	"DECCOLM": {DECCOLM, true}, "DECTCEM": {DECTCEM, true},
}

type screen_test_state struct {
	t     *testing.T
	s     *Screen
	p     *Parser
	msg   string
	lines uint
}

func parse_int(t testing.TB, s string) int {
	t.Helper()
	ans, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("Invalid number: %s", s)
	}
	return ans
}

func (st *screen_test_state) screen_line(y int) Line {
	st.t.Helper()
	if y >= 0 {
		return st.s.Line(uint(y))
	}
	return st.s.historybuf.Line(uint(-y - 1))
}

func (st *screen_test_state) run_op(name string, args []any) any {
	t, s := st.t, st.s
	t.Helper()
	count := func(i int, def uint) uint {
		if i < len(args) {
			return as_uint(t, args[i])
		}
		return def
	}
	switch name {
	case "draw":
		s.Draw([]rune(as_string(t, args[0])))
	case "carriage_return":
		s.CarriageReturn()
	case "linefeed":
		s.Linefeed()
	case "index":
		s.Index()
	case "reverse_index":
		s.ReverseIndex()
	case "backspace":
		s.Backspace()
	case "tab":
		s.Tab()
	case "reset":
		s.Reset()
	case "set_tab_stop":
		s.SetTabStop()
	case "clear_tab_stop":
		s.ClearTabStop(count(0, 0))
	case "reset_tab_stops":
		s.ResetTabStops()
	case "cursor_position":
		s.CursorPosition(count(0, 1), count(1, 1))
	case "cursor_move":
		s.cursor_move(count(0, 1), false, true)
	case "cursor_forward":
		s.CursorForward(count(0, 1))
	case "cursor_up":
		s.CursorUp(count(0, 1))
	case "cursor_up1":
		s.CursorPrevLine(count(0, 1))
	case "cursor_down":
		s.CursorDown(count(0, 1))
	case "cursor_down1":
		s.CursorNextLine(count(0, 1))
	case "insert_characters":
		s.InsertCharacters(count(0, 1))
	case "delete_characters":
		s.DeleteCharacters(count(0, 1))
	case "erase_characters":
		s.EraseCharacters(count(0, 1))
	case "erase_in_line":
		s.EraseInLine(count(0, 0), len(args) > 1 && args[1] == true)
	case "erase_in_display":
		s.EraseInDisplay(count(0, 0), len(args) > 1 && args[1] == true)
	case "set_margins":
		s.SetMargins(count(0, 0), count(1, 0))
	case "set_mode", "reset_mode":
		m, found := mode_names[as_string(t, args[0])]
		if !found {
			unsupported_feature("mode " + as_string(t, args[0]))
		}
		if name == "set_mode" {
			s.set_mode(m.mode, m.private, true)
		} else {
			s.set_mode(m.mode, m.private, false)
		}
	case "toggle_alt_screen":
		s.toggle_screen_buffer(true, true)
	case "is_main_linebuf":
		return s.IsMainLineBuf()
	case "select_graphic_rendition":
		params := make([]int32, len(args))
		for i, a := range args {
			params[i] = int32(as_uint(t, a))
		}
		s.SelectGraphicRendition(params, false)
	case "set":
		path, val := as_string(t, args[0]), args[1]
		switch path {
		case "cursor.x":
			s.Cursor.X = as_uint(t, val)
		case "cursor.y":
			s.Cursor.Y = as_uint(t, val)
		case "cursor.bold":
			s.Cursor.Style.Attrs.Set_bold(b2u8(val == true))
		default:
			unsupported_feature("set " + path)
		}
	default:
		unsupported_feature("op " + name)
	}
	return nil
}

func run_shared_screen_test(t *testing.T, test shared_test) (unsupported_what string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			if u, ok := r.(unsupported); ok {
				unsupported_what = u.what
				return
			}
			panic(r)
		}
	}()
	var st screen_test_state
	st.t = t
	for i, step := range test.steps {
		st.msg = fmt.Sprintf("%s step %d", test.name, i)
		msg := st.msg
		if st.s == nil || step["screen"] != nil {
			spec := map[string]any{}
			for k, v := range test.screen {
				spec[k] = v
			}
			if x, ok := step["screen"].(map[string]any); ok {
				for k, v := range x {
					spec[k] = v
				}
			}
			if _, has_options := spec["options"]; has_options {
				unsupported_feature("screen options")
			}
			dim := func(key string, def uint) uint {
				if v, found := spec[key]; found {
					return as_uint(t, v)
				}
				return def
			}
			var err error
			st.s, err = NewScreen(dim("cols", 5), dim("lines", 5), dim("scrollback", 5))
			if err != nil {
				t.Fatal(err)
			}
			st.p = NewParser(st.s)
		}
		s := st.s
		var result any
		for _, o := range as_list(t, msg+" ops", or_empty_list(step["ops"])) {
			op := as_list(t, msg+" op", o)
			result = st.run_op(as_string(t, op[0]), op[1:])
		}
		if expected, found := step["result"]; found {
			if got, want := as_json(t, result), as_json(t, expected); got != want {
				t.Errorf("%s: result is %s expected %s", msg, got, want)
			}
		}
		if input, found := step["input"]; found {
			data := unescape_bytes(t, input)
			if bytes.Contains(data, []byte("\x1b]66;")) {
				unsupported_feature("OSC 66")
			}
			st.p.Parse(data)
		}
		for key := range step {
			switch key {
			case "comment", "screen", "ops", "result", "input", "events", "lines", "continued", "cursor", "cells", "widths", "linebuf", "history":
			default:
				unsupported_feature("check " + key)
			}
		}
		for y, text := range as_map(t, msg+" lines", or_empty(step["lines"])) {
			if got := st.screen_line(int(parse_int(t, y))).String(); got != as_string(t, text) {
				t.Errorf("%s line %s: expected %q got %q", msg, y, text, got)
			}
		}
		for y, want := range as_map(t, msg+" continued", or_empty(step["continued"])) {
			if got := s.linebuf.IsContinued(parse_uint(t, y)); got != want {
				t.Errorf("%s continued %s: expected %v got %v", msg, y, want, got)
			}
		}
		for y, widths := range as_map(t, msg+" widths", or_empty(step["widths"])) {
			line := st.screen_line(int(parse_int(t, y)))
			got := make([]any, s.columns)
			for x := range got {
				got[x] = float64(line.Width(uint(x)))
			}
			if g, w := as_json(t, got), as_json(t, widths); g != w {
				t.Errorf("%s widths %s: expected %s got %s", msg, y, w, g)
			}
		}
		for attr, want := range as_map(t, msg+" cursor", or_empty(step["cursor"])) {
			var got any
			switch attr {
			case "x":
				got = float64(s.Cursor.X)
			case "y":
				got = float64(s.Cursor.Y)
			default:
				got = style_attr_as_test_value(t, &s.Cursor.Style, attr)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s cursor %s: expected %v got %v", msg, attr, want, got)
			}
		}
		for _, c := range as_list(t, msg+" cells", or_empty_list(step["cells"])) {
			cell := as_list(t, msg+" cell", c)
			attrs := as_map(t, msg+" cell attributes", cell[len(cell)-1])
			x1, y1, x2, y2 := cells_in(t, cell[:len(cell)-1])
			for y := y1; y <= y2; y++ {
				for x := x1; x <= x2; x++ {
					style := s.Line(y).Style(x)
					for attr, want := range attrs {
						if got := style_attr_as_test_value(t, style, attr); !reflect.DeepEqual(got, want) {
							t.Errorf("%s cell %d, %d %s: expected %v got %v", msg, x, y, attr, want, got)
						}
					}
				}
			}
		}
		if want, found := step["linebuf"]; found {
			lines := make([]string, s.lines)
			for y := range lines {
				lines[y] = s.Line(uint(y)).String()
			}
			if got := strings.Join(lines, "\n"); got != as_string(t, want) {
				t.Errorf("%s linebuf: expected %q got %q", msg, want, got)
			}
		}
		if want, found := step["history"]; found {
			if got := s.historybuf.String(); got != as_string(t, want) {
				t.Errorf("%s history: expected %q got %q", msg, want, got)
			}
		}
	}
	return ""
}

func TestSharedScreenTests(t *testing.T) {
	ran := 0
	skipped := map[string][]string{}
	for _, test := range load_shared_tests(t, "screen_tests.json") {
		if is_buffer_test(test) {
			continue
		}
		t.Run(test.name, func(t *testing.T) {
			if what := run_shared_screen_test(t, test); what != "" {
				skipped[what] = append(skipped[what], test.name)
				t.Skip(what)
			} else {
				ran++
			}
		})
	}
	var features []string
	for f, names := range skipped {
		features = append(features, fmt.Sprintf("%s (%d)", f, len(names)))
	}
	slices.Sort(features)
	t.Logf("Ran %d tests, skipped for: %s", ran, strings.Join(features, ", "))
}
