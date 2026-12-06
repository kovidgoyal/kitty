// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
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

// The values of Screen.cpu_cells(y, x)
func (st *screen_test_state) cpu_cell_as_dict(y int, x uint) map[string]any {
	line := st.screen_line(y)
	c := &line.Cells[x]
	text := string(line.append_cell_text(nil, c))
	if (c.W2.Is_multicell() != 0 && (c.W2.X() != 0 || c.W2.Y() != 0)) || text == "\x00" {
		text = ""
	}
	var mcd any
	if c.W2.Is_multicell() != 0 {
		mcd = map[string]any{
			"scale": float64(c.W1.Scale()), "width": float64(c.W2.Width()), "subscale_n": float64(c.W1.Subscale_n()),
			"subscale_d": float64(c.W1.Subscale_d()), "natural_width": c.W2.Natural_width() != 0,
			"vertical_align": float64(c.W1.Valign()), "horizontal_align": float64(c.W1.Halign()),
		}
	}
	var hyperlink any
	if id := c.W1.Hyperlink_id(); id != 0 {
		hyperlink = st.s.Hyperlinks.Get(id, true)
	}
	return map[string]any{
		"text": text, "hyperlink": hyperlink, "x": float64(c.W2.X()), "y": float64(c.W2.Y()), "mcd": mcd,
		"next_char_was_wrapped": c.W1.Next_char_was_wrapped() != 0,
	}
}

// Like cells_in() but y can be negative, for lines of the history
func signed_cells_in(t testing.TB, pos []any) (x1 uint, y1 int, x2 uint, y2 int) {
	t.Helper()
	if len(pos) != 2 && len(pos) != 4 {
		t.Fatalf("Invalid cell position: %v", pos)
	}
	p := make([]int, 0, 4)
	for _, x := range pos {
		f, ok := x.(float64)
		if !ok {
			t.Fatalf("Invalid cell position: %v", pos)
		}
		p = append(p, int(f))
	}
	if len(p) == 2 {
		p = append(p, p...)
	}
	return uint(p[0]), p[1], uint(p[2]), p[3]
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
	case "scroll":
		amt := 0
		switch x := args[0].(type) {
		case string:
			amt = map[string]int{"SCROLL_LINE": SCROLL_LINE, "SCROLL_PAGE": SCROLL_PAGE, "SCROLL_FULL": SCROLL_FULL}[x]
		default:
			amt = int(as_uint(t, x))
		}
		return s.HistoryScroll(amt, args[1] == true)
	case "scroll_to_absolute":
		s.ScrollToAbsolute(as_uint(t, args[0]))
	case "reverse_scroll":
		s.reverse_scroll(count(0, 1), len(args) > 1 && args[1] == true)
	case "resize":
		if err := s.Resize(count(0, 1), count(1, 1)); err != nil {
			t.Fatal(err)
		}
	case "set_last_visited_prompt":
		return s.SetLastVisitedPrompt(count(0, 0))
	case "scroll_to_prompt":
		num, offset := -1, 0
		if len(args) > 0 {
			num = int(args[0].(float64))
		}
		if len(args) > 1 {
			offset = int(args[1].(float64))
		}
		return s.ScrollToPrompt(num, offset)
	case "start_selection":
		self_x, self_y := count(0, 0), count(1, 0)
		rect, mode, left := false, EXTEND_CELL, true
		if len(args) > 2 {
			rect = args[2] == true
		}
		if len(args) > 3 {
			mode = SelectionExtendMode(args[3].(float64))
		}
		if len(args) > 4 {
			left = args[4] == true
		}
		s.StartSelection(self_x, self_y, left, rect, mode)
		return nil
	case "update_selection":
		left, ended, nearest := false, true, false
		if len(args) > 2 {
			left = args[2] == true
		}
		if len(args) > 3 {
			ended = args[3] == true
		}
		if len(args) > 4 {
			nearest = args[4] == true
		}
		s.UpdateSelection(count(0, 0), count(1, 0), left, SelectionUpdate{Ended: ended, Set_as_nearest_extend: nearest})
		return nil
	case "text_for_selection":
		return s.TextForSelection(len(args) > 0 && args[0] == true, len(args) > 1 && args[1] == true)
	case "erase_last_command":
		return s.EraseLastCommand()
	case "clear_scrollback":
		s.ClearScrollback()
	case "garbage_collect_hyperlink_pool":
		s.GarbageCollectHyperlinkPool()
	case "garbage_collect_text_cache":
		s.GarbageCollectTextCache()
	case "text_cache_count":
		return float64(s.text_cache.NumEntries())
	case "hyperlink_for_id":
		return s.Hyperlinks.Get(uint16(count(0, 0)), true)
	case "hyperlinks_as_set":
		ans := []any{}
		for key, id := range s.Hyperlinks.All() {
			ans = append(ans, []any{key, float64(id)})
		}
		slices.SortFunc(ans, func(a, b any) int { return strings.Compare(a.([]any)[0].(string), b.([]any)[0].(string)) })
		return ans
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
		case "cursor_visible":
			s.Modes.DECTCEM = val == true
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
			if options, ok := spec["options"].(map[string]any); ok {
				for name, val := range options {
					switch name {
					case "scrollback_fill_enlarged_window":
						st.s.ScrollbackFillEnlargedWindow = val == true
					default:
						unsupported_feature("option " + name)
					}
				}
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
			st.p.Parse(data)
		}
		for key := range step {
			switch key {
			case "comment", "screen", "ops", "result", "input", "events", "lines", "continued", "cursor", "cells", "widths", "linebuf", "history", "hyperlink_ids", "cpu_cells", "state", "wcswidth", "visual_lines", "ansi", "cmd_output", "cmd_output_ansi", "multiline_chars":
			default:
				unsupported_feature("check " + key)
			}
		}
		for y, text := range as_map(t, msg+" lines", or_empty(step["lines"])) {
			if got := st.screen_line(int(parse_int(t, y))).String(); got != as_string(t, text) {
				t.Errorf("%s line %s: expected %q got %q", msg, y, text, got)
			}
		}
		for y, text := range as_map(t, msg+" ansi", or_empty(step["ansi"])) {
			if got := st.screen_line(int(parse_int(t, y))).AsANSI(); got != as_string(t, text) {
				t.Errorf("%s ansi %s: expected %q got %q", msg, y, text, got)
			}
		}
		if mode, found := step["multiline_chars"]; found {
			check_multiline_chars(t, st.s, mode == "not_torn", msg)
		}
		for _, as_ansi := range []bool{false, true} {
			key := "cmd_output"
			if as_ansi {
				key += "_ansi"
			}
			for which, text := range as_map(t, msg+" "+key, or_empty(step[key])) {
				got, _, _ := st.s.CmdOutput(int(parse_int(t, which)), as_ansi)
				if got != as_string(t, text) {
					t.Errorf("%s %s %s: expected %q got %q", msg, key, which, text, got)
				}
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
			x1, y1, x2, y2 := signed_cells_in(t, cell[:len(cell)-1])
			for y := y1; y <= y2; y++ {
				for x := x1; x <= x2; x++ {
					style := st.screen_line(y).Style(x)
					for attr, want := range attrs {
						if got := style_attr_as_test_value(t, style, attr); !reflect.DeepEqual(got, want) {
							t.Errorf("%s cell %d, %d %s: expected %v got %v", msg, x, y, attr, want, got)
						}
					}
				}
			}
		}
		for y, text := range as_map(t, msg+" visual_lines", or_empty(step["visual_lines"])) {
			row := parse_uint(t, y)
			if row >= s.lines {
				t.Fatalf("%s visual line out of bounds: %d", msg, row)
			}
			if got := s.VisualLine(row).String(); got != as_string(t, text) {
				t.Errorf("%s visual line %s: expected %q got %q", msg, y, text, got)
			}
		}
		for y, want := range as_map(t, msg+" hyperlink_ids", or_empty(step["hyperlink_ids"])) {
			line := st.screen_line(int(parse_int(t, y)))
			got := make([]any, s.columns)
			for x := range got {
				got[x] = float64(line.Cells[x].W1.Hyperlink_id())
			}
			if g, w := as_json(t, got), as_json(t, want); g != w {
				t.Errorf("%s hyperlink_ids %s: expected %s got %s", msg, y, w, g)
			}
		}
		for text, want := range as_map(t, msg+" wcswidth", or_empty(step["wcswidth"])) {
			if got := wcswidth.Stringwidth(text); float64(got) != want {
				t.Errorf("%s wcswidth of %q: expected %v got %d", msg, text, want, got)
			}
		}
		for path, want := range as_map(t, msg+" state", or_empty(step["state"])) {
			var got any
			switch path {
			case "historybuf.count":
				got = float64(s.historybuf.Count())
			case "cursor_visible":
				got = s.Modes.DECTCEM
			case "scrolled_by":
				got = float64(s.scrolled_by)
			default:
				unsupported_feature("state " + path)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s state %s: expected %v got %v", msg, path, want, got)
			}
		}
		for _, c := range as_list(t, msg+" cpu_cells", or_empty_list(step["cpu_cells"])) {
			cell := as_list(t, msg+" cpu_cell", c)
			attrs := as_map(t, msg+" cpu_cell attributes", cell[len(cell)-1])
			x1, y1, x2, y2 := signed_cells_in(t, cell[:len(cell)-1])
			for y := y1; y <= y2; y++ {
				for x := x1; x <= x2; x++ {
					d := st.cpu_cell_as_dict(y, x)
					for key, want := range attrs {
						got := d[key]
						if m, ok := want.(map[string]any); ok && got != nil {
							// mcd is compared for the given keys only
							sub := map[string]any{}
							for k := range m {
								sub[k] = got.(map[string]any)[k]
							}
							got = sub
						}
						if g, w := as_json(t, got), as_json(t, want); g != w {
							t.Errorf("%s cpu_cell %d, %d %s: expected %s got %s", msg, x, y, key, w, g)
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

// The multiline_chars check of the shared tests, see kitty_tests/parser_tests.json
func check_multiline_chars(t *testing.T, s *Screen, not_torn bool, msg string) {
	t.Helper()
	first := 0
	if s.IsMainLineBuf() {
		first = -int(s.historybuf.Count())
	}
	type mc struct{ x, y, scale int }
	cell := func(x uint, y int) *mc {
		c := &s.range_line(y).Cells[x]
		if c.W2.Is_multicell() == 0 || c.W1.Scale() <= 1 {
			return nil
		}
		return &mc{int(c.W2.X()), int(c.W2.Y()), int(c.W1.Scale())}
	}
	continues := func(above, below *mc) bool {
		return above != nil && below != nil && *below == mc{above.x, above.y + 1, above.scale}
	}
	for y := first; y < int(s.lines); y++ {
		for x := uint(0); x < s.columns; x++ {
			c := cell(x, y)
			if c == nil || (y > first && continues(cell(x, y-1), c)) {
				continue
			}
			last, n := c, 1
			for y+n < int(s.lines) {
				below := cell(x, y+n)
				if !continues(last, below) {
					break
				}
				last = below
				n++
			}
			where := fmt.Sprintf("%s multiline char run at (%d, %d): y=%d rows=%d scale=%d", msg, x, y, c.y, n, c.scale)
			if c.y+n > c.scale {
				t.Errorf("%s: run too long", where)
			}
			if not_torn {
				if c.y > 0 && y != first {
					t.Errorf("%s has its top rows removed", where)
				}
				if c.y+n < c.scale && y+n != int(s.lines) {
					t.Errorf("%s has its bottom rows removed", where)
				}
			}
		}
	}
}
