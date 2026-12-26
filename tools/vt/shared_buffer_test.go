// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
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
var skipped_buffer_tests = map[string]string{}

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

// The line or history buffer of a test or step
type buffer_spec struct {
	Columns uint `json:"columns"`
	Lines   uint `json:"lines"`
}

// A color of the test data: null for the default, an index or #rrggbb. Absent
// colors are not given.
type test_color struct {
	given bool
	color CellColor
}

func (self *test_color) UnmarshalJSON(data []byte) error {
	self.given = true
	if string(data) == "null" {
		self.color = 0
		return nil
	}
	var idx uint8
	if err := json.Unmarshal(data, &idx); err == nil {
		self.color = IndexColor(idx)
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("invalid color: %s", data)
	}
	if len(s) != 7 || s[0] != '#' {
		return fmt.Errorf("invalid color: %s", s)
	}
	v, err := strconv.ParseUint(s[1:], 16, 24)
	if err != nil {
		return fmt.Errorf("invalid color: %s", s)
	}
	self.color = RGBColor(uint8(v>>16), uint8(v>>8), uint8(v))
	return nil
}

// The attributes of a cell in the test data, which are also those of a cursor,
// see cursor_from_test_value() in kitty_tests/base.py. Attributes that are
// absent are not given.
type test_style struct {
	Bold          *bool `json:"bold"`
	Italic        *bool `json:"italic"`
	Reverse       *bool `json:"reverse"`
	Strikethrough *bool `json:"strikethrough"`
	Dim           *bool `json:"dim"`
	Text_blink    *bool `json:"text_blink"`
	// The same as text_blink, as in the cells of the Python tests
	Blink         *bool      `json:"blink"`
	Decoration    *uint8     `json:"decoration"`
	Fg            test_color `json:"fg"`
	Bg            test_color `json:"bg"`
	Decoration_fg test_color `json:"decoration_fg"`
	// Only for cursors
	X *uint `json:"x"`
	Y *uint `json:"y"`
}

func (self *test_style) cursor() *Cursor {
	ans := &Cursor{}
	a := &ans.Style.Attrs
	flag := func(val *bool, set func(uint8)) {
		if val != nil {
			set(b2u8(*val))
		}
	}
	flag(self.Bold, a.Set_bold)
	flag(self.Italic, a.Set_italic)
	flag(self.Reverse, a.Set_reverse)
	flag(self.Strikethrough, a.Set_strike)
	flag(self.Dim, a.Set_dim)
	flag(self.Text_blink, a.Set_blink)
	flag(self.Blink, a.Set_blink)
	if self.Decoration != nil {
		a.Set_decoration(*self.Decoration)
	}
	ans.Style.Fg, ans.Style.Bg, ans.Style.Decoration_fg = self.Fg.color, self.Bg.color, self.Decoration_fg.color
	if self.X != nil {
		ans.X = *self.X
	}
	if self.Y != nil {
		ans.Y = *self.Y
	}
	return ans
}

// The descriptions of the given attributes of the style that differ from s
func (self *test_style) mismatches(s *CellStyle) (ans []string) {
	flag := func(name string, want *bool, got uint8) {
		if want != nil && *want != (got != 0) {
			ans = append(ans, fmt.Sprintf("%s: expected %v got %v", name, *want, got != 0))
		}
	}
	color := func(name string, want test_color, got CellColor) {
		if want.given && want.color != got {
			ans = append(ans, fmt.Sprintf("%s: expected %#x got %#x", name, uint32(want.color), uint32(got)))
		}
	}
	flag("bold", self.Bold, s.Attrs.Bold())
	flag("italic", self.Italic, s.Attrs.Italic())
	flag("reverse", self.Reverse, s.Attrs.Reverse())
	flag("strikethrough", self.Strikethrough, s.Attrs.Strike())
	flag("dim", self.Dim, s.Attrs.Dim())
	flag("text_blink", self.Text_blink, s.Attrs.Blink())
	flag("blink", self.Blink, s.Attrs.Blink())
	if self.Decoration != nil && *self.Decoration != s.Attrs.Decoration() {
		ans = append(ans, fmt.Sprintf("decoration: expected %d got %d", *self.Decoration, s.Attrs.Decoration()))
	}
	color("fg", self.Fg, s.Fg)
	color("bg", self.Bg, s.Bg)
	color("decoration_fg", self.Decoration_fg, s.Decoration_fg)
	if self.X != nil || self.Y != nil {
		ans = append(ans, "cells have no position")
	}
	return
}

// A cells check: [x, y] or [x1, y1, x2, y2] and then the attributes
// The y of a cell is negative for the lines of the history of a screen.
type test_cells struct {
	x1, y1, x2, y2 int
	style          test_style
}

func (self *test_cells) UnmarshalJSON(data []byte) error {
	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	if len(items) != 3 && len(items) != 5 {
		return fmt.Errorf("invalid cells: %s", data)
	}
	pos := make([]int, len(items)-1)
	for i := range pos {
		if err := json.Unmarshal(items[i], &pos[i]); err != nil {
			return fmt.Errorf("invalid cell position in %s: %w", data, err)
		}
	}
	if len(pos) == 2 {
		pos = append(pos, pos...)
	}
	self.x1, self.y1, self.x2, self.y2 = pos[0], pos[1], pos[2], pos[3]
	return strict_unmarshal(items[len(items)-1], &self.style)
}

// An op: [name, args...]
type test_op struct {
	name string
	args []json.RawMessage
}

func (self *test_op) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &self.args); err != nil {
		return err
	}
	if len(self.args) == 0 {
		return fmt.Errorf("empty op")
	}
	if err := json.Unmarshal(self.args[0], &self.name); err != nil {
		return fmt.Errorf("invalid op name in %s: %w", data, err)
	}
	self.args = self.args[1:]
	return nil
}

type test_op_arg interface {
	uint | uint8 | uint16 | int | bool | string | test_style | test_scroll_amount | test_extend_mode
}

// The argument i of op, the default if it is optional and absent
func op_arg[T test_op_arg](t testing.TB, op test_op, i int, def ...T) (ans T) {
	t.Helper()
	if i >= len(op.args) {
		if len(def) == 0 {
			t.Fatalf("%s: missing argument %d", op.name, i)
		}
		return def[0]
	}
	if err := strict_unmarshal(op.args[i], &ans); err != nil {
		t.Fatalf("%s: invalid argument %d: %s", op.name, i, err)
	}
	return
}

func op_rune_arg(t testing.TB, op test_op, i int, def ...rune) rune {
	t.Helper()
	if i >= len(op.args) && len(def) > 0 {
		return def[0]
	}
	text := []rune(op_arg[string](t, op, i))
	if len(text) == 0 {
		t.Fatalf("%s: argument %d must not be empty", op.name, i)
	}
	return text[0]
}

func op_cursor_arg(t testing.TB, op test_op, i int) *Cursor {
	t.Helper()
	s := op_arg(t, op, i, test_style{})
	return s.cursor()
}

type buffer_test_step struct {
	Comment    string          `json:"comment"`
	Line       *buffer_spec    `json:"line"`
	Historybuf *buffer_spec    `json:"historybuf"`
	Ops        []test_op       `json:"ops"`
	Result     json.RawMessage `json:"result"`
	URLStartAt []uint          `json:"url_start_at"`
	Lines      map[uint]string `json:"lines"`
	Chars      map[uint]string `json:"chars"`
	Cells      []test_cells    `json:"cells"`
	State      struct {
		Count *uint `json:"count"`
	} `json:"state"`
}

// Decode data rejecting unknown fields, so that typos in the test data are caught
func strict_unmarshal[T any](data []byte, dest *T) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(dest)
}

// Convert part of the test data as loaded by load_shared_tests() to its type
func decode_test_data[T any](t testing.TB, what string, x map[string]any) (ans T) {
	t.Helper()
	data, err := json.Marshal(x)
	if err == nil {
		err = strict_unmarshal(data, &ans)
	}
	if err != nil {
		t.Fatalf("Invalid %s: %s", what, err)
	}
	return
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
	var test_line, test_historybuf *buffer_spec
	if test.line != nil {
		s := decode_test_data[buffer_spec](t, test.name+" line", test.line)
		test_line = &s
	}
	if test.historybuf != nil {
		s := decode_test_data[buffer_spec](t, test.name+" historybuf", test.historybuf)
		test_historybuf = &s
	}
	for i, raw_step := range test.steps {
		msg := fmt.Sprintf("%s step %d", test.name, i)
		step := decode_test_data[buffer_test_step](t, msg, raw_step)
		if (line.Cells == nil && hb == nil) || step.Line != nil || step.Historybuf != nil {
			if step.Historybuf != nil || (test_historybuf != nil && step.Line == nil) {
				spec := cmp.Or(step.Historybuf, test_historybuf)
				var err error
				if hb, err = NewHistoryBuf(spec.Columns, spec.Lines, nil); err != nil {
					t.Fatalf("%s: %s", msg, err)
				}
				line = Line{}
			} else {
				spec := cmp.Or(step.Line, test_line)
				if spec == nil {
					t.Fatalf("%s: no line or history buffer", msg)
				}
				line, hb = NewLineBuf(spec.Columns, 1, nil).Line(0), nil
			}
		}
		var result any
		for _, op := range step.Ops {
			var err error
			if hb != nil && op.name == "rewrap" {
				// replaces the history buffer with one of the lines rewrapped to the new width
				var r resize_result
				r, err = resize_screen_buffers(NewLineBuf(hb.Xnum(), 4, hb.TextCache()), hb, 8, op_arg[uint](t, op, 0), nil, nil)
				hb = r.hb
			} else if hb != nil {
				err = run_historybuf_op(t, msg, hb, op)
			} else {
				result, err = run_line_op(t, msg, line, op)
			}
			if err != nil {
				t.Fatalf("%s: %s failed: %s", msg, op.name, err)
			}
		}
		if step.Result != nil {
			var want any
			if err := json.Unmarshal(step.Result, &want); err != nil {
				t.Fatalf("%s: invalid result: %s", msg, err)
			}
			if got, want := fmt.Sprint(result), fmt.Sprint(want); got != want {
				t.Errorf("%s: result is %s expected %s", msg, got, want)
			}
		}
		if step.URLStartAt != nil {
			got := make([]uint, len(line.Cells))
			for x := range got {
				got[x] = line.URLStartAt(uint(x), DefaultURLConfig)
			}
			if !slices.Equal(got, step.URLStartAt) {
				t.Errorf("%s: url_start_at is %v expected %v", msg, got, step.URLStartAt)
			}
		}
		for y, text := range step.Lines {
			if got := line_of(msg, y).String(); got != text {
				t.Errorf("%s line %d: expected %q got %q", msg, y, text, got)
			}
		}
		for x, text := range step.Chars {
			if got := string(line_of(msg, 0).TextAt(x)); got != text {
				t.Errorf("%s char %d: expected %q got %q", msg, x, text, got)
			}
		}
		for _, c := range step.Cells {
			if min(c.x1, c.y1) < 0 {
				t.Fatalf("%s: cells of a buffer have no negative position", msg)
			}
			for y := c.y1; y <= c.y2; y++ {
				for x := c.x1; x <= c.x2; x++ {
					for _, m := range c.style.mismatches(line_of(msg, uint(y)).Style(uint(x))) {
						t.Errorf("%s cell %d, %d %s", msg, x, y, m)
					}
				}
			}
		}
		if step.State.Count != nil {
			if hb == nil {
				t.Fatalf("%s: count is only a state of history buffers", msg)
			}
			if got := hb.Count(); got != *step.State.Count {
				t.Errorf("%s state count: expected %d got %d", msg, *step.State.Count, got)
			}
		}
	}
}

func run_line_op(t *testing.T, msg string, line Line, op test_op) (result any, err error) {
	t.Helper()
	switch op.name {
	case "url_end_at":
		sentinel := rune(op_arg(t, op, 1, uint(0)))
		next_line := op_arg(t, op, 2, false)
		return float64(line.URLEndAt(op_arg[uint](t, op, 0), true, sentinel, nil, next_line, false, uint(len(line.Cells)), DefaultURLConfig)), nil
	case "set_text":
		text := []rune(op_arg[string](t, op, 0))
		return nil, line.SetText(text, op_arg[uint](t, op, 1), op_arg[uint](t, op, 2), op_cursor_arg(t, op, 3))
	case "add_combining_char":
		return nil, line.AddCombiningChar(op_arg[uint](t, op, 0), op_rune_arg(t, op, 1))
	case "clear_text":
		line.ClearText(op_arg[uint](t, op, 0), op_arg[uint](t, op, 1), op_rune_arg(t, op, 2, 0))
	case "set_char":
		// the width, which must be 1, is the third argument
		if op_arg(t, op, 2, uint(1)) != 1 {
			t.Fatalf("%s: set_char only supports a width of 1", msg)
		}
		var cursor *Cursor
		if len(op.args) > 3 {
			cursor = op_cursor_arg(t, op, 3)
		}
		return nil, line.SetChar(op_arg[uint](t, op, 0), op_rune_arg(t, op, 1), cursor, op_arg(t, op, 4, uint16(0)))
	case "copy_char":
		return nil, line.CopyChar(op_arg[uint](t, op, 0), line, op_arg[uint](t, op, 1))
	case "apply_cursor":
		return nil, line.ApplyCursor(op_cursor_arg(t, op, 0), op_arg(t, op, 1, uint(0)), op_arg(t, op, 2, uint(1)), op_arg(t, op, 3, false))
	case "set_wrapped_flag":
		line.SetWrappedFlag(op_arg[bool](t, op, 0))
	default:
		t.Fatalf("%s: unknown line op: %s", msg, op.name)
	}
	return nil, nil
}

func run_historybuf_op(t *testing.T, msg string, hb *HistoryBuf, op test_op) error {
	t.Helper()
	switch op.name {
	case "push":
		// a line of the text, written with the cursor if given
		text := []rune(op_arg[string](t, op, 0))
		line := NewLineBuf(hb.Xnum(), 1, nil).Line(0)
		if err := line.SetText(text, 0, uint(len(text)), op_cursor_arg(t, op, 1)); err != nil {
			return err
		}
		return hb.Push(line)
	case "set_wrapped_flag":
		hb.Line(op_arg[uint](t, op, 0)).SetWrappedFlag(op_arg[bool](t, op, 1))
	default:
		t.Fatalf("%s: unknown history buffer op: %s", msg, op.name)
	}
	return nil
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
