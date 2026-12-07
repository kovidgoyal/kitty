// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// Runs the tests of the Screen in screen_tests.json, see the description in
// parser_tests.json. A test that uses something the Go Screen does not
// support fails.

type unsupported string

func unsupported_feature(what string) { panic(unsupported("Unsupported by the Go Screen: " + what)) }

var mode_names = map[string]struct {
	mode    uint
	private bool
}{
	"IRM": {IRM, false}, "LNM": {LNM, false}, "DECAWM": {DECAWM >> 5, true}, "DECOM": {DECOM >> 5, true},
	"DECCOLM": {DECCOLM >> 5, true}, "DECTCEM": {DECTCEM >> 5, true},
}

// The handler that gets the parsed input in tests. Like the Callbacks of the
// Python tests it records what the host of a Screen is told about
type test_host struct {
	*Screen
	clipboard_control    string
	da1                  []string
	cc_buf               [][]any
	num_of_resize_events int
	// what the host of kitty does with the callbacks that need it
	titlebuf, printbuf, program_status_reports, activation_token_requests []string
	iconbuf, colorbuf                                                     string
	notifications                                                         [][]any
}

// as sanitize_title() in kitty/utils.py
func sanitize_title(x string) string {
	var sb strings.Builder
	for _, r := range x {
		if r <= 0x19 || (0x80 <= r && r <= 0x9f) {
			continue
		}
		sb.WriteRune(r)
	}
	return strings.Join(strings.Fields(sb.String()), " ")
}

func (h *test_host) SetTitle(title []byte) {
	h.titlebuf = append(h.titlebuf, sanitize_title(string(title)))
}
func (h *test_host) SetIcon(icon []byte) { h.iconbuf += string(icon) }
func (h *test_host) SetDynamicColor(code uint, data []byte) {
	if code != 22 { // the pointer shape
		h.colorbuf += string(data)
	}
}
func (h *test_host) DesktopNotify(code uint, data []byte) {
	h.notifications = append(h.notifications, []any{float64(code), string(data)})
}
func (h *test_host) ProgramStatusReport(data []byte) {
	h.program_status_reports = append(h.program_status_reports, string(data))
}
func (h *test_host) ActivationTokenRequest(data []byte) {
	h.activation_token_requests = append(h.activation_token_requests, string(data))
}

// as replace_c0_codes_except_nl_space_tab() and process_remote_print() in kitty
func (h *test_host) HandleKittyDCS(kind KittyDCSKind, data []byte) {
	if kind != KittyDCSPrint {
		return
	}
	raw, err := base64.StdEncoding.DecodeString(string(data))
	if err != nil {
		return
	}
	text := []rune(decode_utf8_replacing(raw))
	for i, r := range text {
		if r < ' ' && r != '\n' && r != '\t' {
			text[i] = '\uFFFD'
		}
	}
	h.printbuf = append(h.printbuf, string(text))
}

// DCS + q, with only the capabilities that the tests use
func (h *test_host) RequestCapabilities(kind byte, query []byte) {
	if kind != '+' {
		h.Screen.RequestCapabilities(kind, query)
		return
	}
	known := map[string]string{"kind": "\x1b[1;2B"}
	for _, name := range strings.Split(string(query), ";") {
		raw, err := hex.DecodeString(name)
		if err != nil {
			continue
		}
		if val, found := known[string(raw)]; found {
			h.Screen.write_escape_code(fmt.Sprintf("1+r%s=%s", name, hex.EncodeToString([]byte(val))))
		}
	}
}

func (h *test_host) ReportDeviceAttributes(which uint, start_modifier byte) {
	if which == 0 && start_modifier == 0 {
		payload := "?62;"
		if strings.Contains(h.clipboard_control, "write-clipboard") {
			// see https://github.com/contour-terminal/vt-extensions/blob/master/clipboard-extension.md
			payload += "52;"
		}
		h.da1 = append(h.da1, payload+"c")
	}
}

func (h *test_host) ClipboardControl(code int, data []byte) {
	h.cc_buf = append(h.cc_buf, []any{string(data), code == -52})
}

func (h *test_host) SetMode(mode uint, private bool) {
	h.Screen.SetMode(mode, private)
	if private && mode == INBAND_RESIZE_NOTIFICATION>>5 {
		h.num_of_resize_events++
	}
}

func (h *test_host) clear() {
	h.da1, h.cc_buf, h.num_of_resize_events = nil, nil, 0
	h.titlebuf, h.printbuf, h.program_status_reports, h.activation_token_requests = nil, nil, nil, nil
	h.iconbuf, h.colorbuf, h.notifications = "", "", nil
}

type screen_test_state struct {
	t     *testing.T
	s     *Screen
	p     *Parser
	host  *test_host
	out   bytes.Buffer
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
	// The y of a selection can be negative, for the scrollback, as the index_type it is in C wraps
	signed_count := func(i int) uint { return uint(int(args[i].(float64))) }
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
	case "test_set_style_table_limit":
		s.text_cache.Styles.SetMaxCount(uint32(count(0, 0)))
	case "test_gc_style_table":
		s.garbage_collect_style_table(count(0, 0), false)
	case "test_large_cursor_extent":
		if rows, columns, ok := s.LargeCursorExtent(count(0, 0), count(1, 0)); ok {
			return []any{float64(rows), float64(columns)}
		}
		return nil
	case "clear_selection":
		s.ClearSelection()
	case "insert_lines":
		s.InsertLines(count(0, 1))
	case "delete_lines":
		s.DeleteLines(count(0, 1))
	case "set_margins":
		s.SetMargins(count(0, 0), count(1, 0))
	case "set_mode", "reset_mode":
		m, found := mode_names[as_string(t, args[0])]
		if !found {
			unsupported_feature("mode " + as_string(t, args[0]))
		}
		if name == "set_mode" {
			s.SetMode(m.mode, m.private)
		} else {
			s.ResetMode(m.mode, m.private)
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
		self_x, self_y := count(0, 0), signed_count(1)
		rect, mode, left := false, EXTEND_CELL, true
		if len(args) > 2 {
			rect = args[2] == true
		}
		if len(args) > 3 {
			mode = extend_mode_from_test_value(t, args[3])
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
		s.UpdateSelection(count(0, 0), signed_count(1), left, SelectionUpdate{Ended: ended, Set_as_nearest_extend: nearest})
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
	case "detect_url":
		s.DetectURL(DefaultURLConfig, as_uint(t, args[0]), as_uint(t, args[1]), true)
	case "hyperlink_at":
		if url := s.HyperlinkAt(as_uint(t, args[0]), as_uint(t, args[1])); url != "" {
			return url
		}
		return nil
	case "current_url_text":
		if text, found := s.CurrentURLText(); found {
			return text
		}
		return nil
	case "historybuf.pagerhist_as_text":
		return s.historybuf.PagerHistoryAsText(false)
	case "historybuf.pagerhist_write":
		s.historybuf.PagerHistoryWrite(as_string(t, args[0]))
	case "historybuf.pagerhist_rewrap":
		s.historybuf.PagerHistoryRewrap(as_uint(t, args[0]))
	case "set":
		path, val := as_string(t, args[0]), args[1]
		switch path {
		case "cursor.x":
			s.Cursor.X = as_uint(t, val)
		case "cursor.y":
			s.Cursor.Y = as_uint(t, val)
		case "cursor_visible":
			s.Modes.DECTCEM = val == true
		case "cursor_key_mode":
			s.Modes.DECCKM = val == true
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

func extend_mode_from_test_value(t testing.TB, x any) SelectionExtendMode {
	if name, ok := x.(string); ok {
		for mode, n := range []string{"EXTEND_CELL", "EXTEND_WORD", "EXTEND_LINE", "EXTEND_LINE_FROM_BEGIN", "EXTEND_LINE_FROM_POINT", "EXTEND_WORD_AND_LINE_FROM_POINT"} {
			if n == name {
				return SelectionExtendMode(mode)
			}
		}
		t.Fatalf("Unknown selection extend mode: %s", name)
	}
	return SelectionExtendMode(as_uint(t, x))
}

func run_shared_screen_test(t *testing.T, test shared_test) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			if u, ok := r.(unsupported); ok {
				t.Fatal(string(u))
			}
			t.Fatalf("panic: %v\n%s", r, debug.Stack())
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
			st.out.Reset()
			st.s.Output = &st.out
			st.s.CellWidth, st.s.CellHeight = 10, 20
			st.host = &test_host{Screen: st.s, clipboard_control: "write-clipboard write-primary read-clipboard-ask read-primary-ask"}
			if options, ok := spec["options"].(map[string]any); ok {
				for name, val := range options {
					switch name {
					case "scrollback_fill_enlarged_window":
						st.s.ScrollbackFillEnlargedWindow = val == true
					case "scrollback_pager_history_size":
						st.s.historybuf.SetPagerHistorySize(as_uint(t, val))
					case "force_ltr":
						st.s.ForceLTR = val == true
					case "clipboard_control":
						st.host.clipboard_control = as_string(t, val)
					default:
						unsupported_feature("option " + name)
					}
				}
			}
			st.p = NewParser(st.host)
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
			case "comment", "screen", "ops", "result", "input", "events", "lines", "continued", "cursor", "cells", "style_table", "widths", "linebuf", "history", "hyperlink_ids", "cpu_cells", "state", "wcswidth", "visual_lines", "ansi", "cmd_output", "cmd_output_ansi", "multiline_chars", "written", "written_params", "callbacks", "clear_callbacks", "selections":
			default:
				unsupported_feature("check " + key)
			}
		}
		if want, found := step["selections"]; found {
			flags := s.SelectionFlags()
			for y, expected := range as_map(t, msg+" selections", want) {
				row := int(parse_int(t, y))
				if row < 0 || row >= int(s.lines) {
					t.Fatalf("%s selections line out of bounds: %d", msg, row)
				}
				var got []any
				for _, f := range flags[uint(row)*s.columns : uint(row+1)*s.columns] {
					got = append(got, float64(f))
				}
				if g, w := as_json(t, got), as_json(t, expected); g != w {
					t.Errorf("%s selections line %d: expected %s got %s", msg, row, w, g)
				}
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
		if want, found := step["written"]; found {
			if got, want := st.out.String(), string(unescape_bytes(t, want)); got != want {
				t.Errorf("%s written: expected %q got %q", msg, want, got)
			}
		}
		if params, found := step["written_params"]; found {
			parts := as_list(t, msg+" written_params", params)
			prefix, suffix := string(unescape_bytes(t, parts[0])), string(unescape_bytes(t, parts[2]))
			w := st.out.String()
			if !(strings.HasPrefix(w, prefix) && strings.HasSuffix(w, suffix) && len(w) >= len(prefix)+len(suffix)) {
				t.Errorf("%s written: %q", msg, w)
			} else {
				var got []string
				if middle := w[len(prefix) : len(w)-len(suffix)]; middle != "" {
					got = strings.Split(middle, ";")
				}
				want := []string{}
				for _, x := range as_list(t, msg+" written_params params", parts[1]) {
					want = append(want, fmt.Sprint(x))
				}
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
					t.Errorf("%s written params: expected %v got %v", msg, want, got)
				}
			}
		}
		for attr, want := range as_map(t, msg+" callbacks", or_empty(step["callbacks"])) {
			var got any
			switch attr {
			case "da1":
				got = st.host.da1
			case "cc_buf":
				got = st.host.cc_buf
			case "num_of_resize_events":
				got = st.host.num_of_resize_events
			case "titlebuf":
				got = st.host.titlebuf
			case "printbuf":
				got = st.host.printbuf
			case "iconbuf":
				got = st.host.iconbuf
			case "colorbuf":
				got = st.host.colorbuf
			case "notifications":
				got = st.host.notifications
			case "program_status_reports":
				got = st.host.program_status_reports
			case "activation_token_requests":
				got = st.host.activation_token_requests
			default:
				unsupported_feature("callback " + attr)
			}
			if g, w := as_json(t, got), as_json(t, want); g != w {
				t.Errorf("%s callbacks %s: expected %s got %s", msg, attr, w, g)
			}
		}
		if step["clear_callbacks"] == true {
			st.out.Reset()
			st.host.clear()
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
			case "blink": // of the cursor, text_blink is the SGR attribute
				got = !s.Cursor.NonBlinking
			case "shape":
				got = []any{nil, "block", "beam", "underline", "hollow"}[s.Cursor.Shape]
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
		if want, found := step["style_table"]; found {
			st := s.text_cache.Styles
			info := map[string]any{"count": float64(st.Count()), "max_count": float64(st.MaxCount()), "generation": float64(st.Generation()), "gc_count": float64(st.GCCount()), "degraded": st.IsDegraded()}
			for key, w := range as_map(t, msg+" style_table", want) {
				if g, found := info[key]; !found {
					t.Fatalf("%s: unknown style_table key: %s", msg, key)
				} else if !reflect.DeepEqual(g, w) {
					t.Errorf("%s style_table %s: expected %v got %v", msg, key, w, g)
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
			case "cursor_key_mode":
				got = s.Modes.DECCKM
			case "margin_top":
				got = float64(s.margin_top)
			case "margin_bottom":
				got = float64(s.margin_bottom)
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
}

func TestSharedScreenTests(t *testing.T) {
	for _, name := range []string{"parser_tests.json", "screen_tests.json", "multicell_tests.json"} {
		for _, test := range load_shared_tests(t, name) {
			if is_buffer_test(test) {
				continue
			}
			t.Run(test.name, func(t *testing.T) { run_shared_screen_test(t, test) })
		}
	}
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
