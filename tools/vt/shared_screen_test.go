// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/kovidgoyal/go-shm/v3"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/tools/utils/machine_id"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/wcswidth"

	"github.com/kovidgoyal/kitty"
)

var _ = fmt.Print

// Runs the tests of the Screen in screen_tests.json, see the description in
// parser_tests.json.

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
	titlebuf, printbuf, program_status_reports, activation_token_requests, open_url_requests []string
	iconbuf                                                                                  string
	notifications                                                                            [][]any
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
func (h *test_host) DesktopNotify(code uint, data []byte) {
	h.notifications = append(h.notifications, []any{float64(code), string(data)})
}
func (h *test_host) ProgramStatusReport(data []byte) {
	h.program_status_reports = append(h.program_status_reports, string(data))
}
func (h *test_host) ActivationTokenRequest(data []byte) {
	h.activation_token_requests = append(h.activation_token_requests, string(data))
}
func (h *test_host) OpenUrlRequest(data []byte) {
	h.open_url_requests = append(h.open_url_requests, string(data))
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
	h.Screen.ReportDeviceAttributes(which, start_modifier)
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
	h.titlebuf, h.printbuf, h.program_status_reports, h.activation_token_requests, h.open_url_requests = nil, nil, nil, nil, nil
	h.iconbuf, h.notifications = "", nil
}

type screen_test_state struct {
	t     *testing.T
	s     *Screen
	p     *Parser
	host  *test_host
	out   bytes.Buffer
	msg   string
	lines uint
	// for detect_url, from the detect_url_regex option of the screen
	url_config *URLConfig
}

func (st *screen_test_state) screen_line(y int) Line {
	st.t.Helper()
	if y >= 0 {
		return st.s.Line(uint(y))
	}
	return st.s.historybuf.Line(uint(-y - 1))
}

// The size and options of a screen. Values that are absent are not given, so
// that those of a step override those of the test.
type screen_spec struct {
	Cols       *uint `json:"cols"`
	Lines      *uint `json:"lines"`
	Scrollback *uint `json:"scrollback"`
	// The size of a cell in pixels, 10x20 by default
	Cell_width  *uint `json:"cell_width"`
	Cell_height *uint `json:"cell_height"`
	Options     *struct {
		Scrollback_fill_enlarged_window *bool    `json:"scrollback_fill_enlarged_window"`
		Scrollback_pager_history_size   *uint    `json:"scrollback_pager_history_size"`
		Force_ltr                       *bool    `json:"force_ltr"`
		Clipboard_control               *string  `json:"clipboard_control"`
		Harden_graphics_protocol        *string  `json:"harden_graphics_protocol"`
		Background_opacity              *float32 `json:"background_opacity"`
		Palette_generate                *string  `json:"palette_generate"`
		// The Go Screen does not scroll by pixels, tests with true are skipped
		Pixel_scroll     *bool    `json:"pixel_scroll"`
		Detect_url_regex []string `json:"detect_url_regex"`
	} `json:"options"`
	// The colors configured by the user, by the names of the options of kitty, as color specifications
	Colors map[string]string `json:"colors"`
}

// The spec with the values that are given in other, which can be nil, replacing its own
func (self screen_spec) overridden_by(other *screen_spec) screen_spec {
	if other == nil {
		return self
	}
	self.Cols, self.Lines, self.Scrollback = cmp.Or(other.Cols, self.Cols), cmp.Or(other.Lines, self.Lines), cmp.Or(other.Scrollback, self.Scrollback)
	self.Cell_width, self.Cell_height = cmp.Or(other.Cell_width, self.Cell_width), cmp.Or(other.Cell_height, self.Cell_height)
	self.Options = cmp.Or(other.Options, self.Options)
	if other.Colors != nil {
		self.Colors = other.Colors
	}
	return self
}

// The amount of the scroll op: a number of lines or the name of a constant
type test_scroll_amount int

func (self *test_scroll_amount) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err != nil {
		var n int
		if err = json.Unmarshal(data, &n); err != nil {
			return fmt.Errorf("invalid scroll amount: %s", data)
		}
		*self = test_scroll_amount(n)
		return nil
	}
	switch name {
	case "SCROLL_LINE":
		*self = SCROLL_LINE
	case "SCROLL_PAGE":
		*self = SCROLL_PAGE
	case "SCROLL_FULL":
		*self = SCROLL_FULL
	default:
		return fmt.Errorf("unknown scroll amount: %s", name)
	}
	return nil
}

// The extend mode of a selection: the name of a constant or its value
type test_extend_mode SelectionExtendMode

func (self *test_extend_mode) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err != nil {
		var n uint
		if err = json.Unmarshal(data, &n); err != nil {
			return fmt.Errorf("invalid selection extend mode: %s", data)
		}
		*self = test_extend_mode(n)
		return nil
	}
	for mode, n := range []string{"EXTEND_CELL", "EXTEND_WORD", "EXTEND_LINE", "EXTEND_LINE_FROM_BEGIN", "EXTEND_LINE_FROM_POINT", "EXTEND_WORD_AND_LINE_FROM_POINT"} {
		if n == name {
			*self = test_extend_mode(mode)
			return nil
		}
	}
	return fmt.Errorf("unknown selection extend mode: %s", name)
}

// The attributes of a cursor: those of a cell, its position, blink and shape.
type test_cursor struct {
	test_style
	Blink *bool `json:"blink"`
	// null for no shape, absent if not given
	Shape json.RawMessage `json:"shape"`
}

// The values of Screen.cpu_cells(y, x) of the test data. Absent values are not
// given.
type test_cpu_cell struct {
	Text *string `json:"text"`
	// null if the cell has no hyperlink
	Hyperlink json.RawMessage `json:"hyperlink"`
	X         *uint           `json:"x"`
	Y         *uint           `json:"y"`
	// null if the cell is not a multicell char
	Mcd                   json.RawMessage `json:"mcd"`
	Next_char_was_wrapped *bool           `json:"next_char_was_wrapped"`
}

type test_mcd struct {
	Scale            *uint `json:"scale"`
	Width            *uint `json:"width"`
	Subscale_n       *uint `json:"subscale_n"`
	Subscale_d       *uint `json:"subscale_d"`
	Natural_width    *bool `json:"natural_width"`
	Vertical_align   *uint `json:"vertical_align"`
	Horizontal_align *uint `json:"horizontal_align"`
}

// A cpu_cells check: [x, y] or [x1, y1, x2, y2] and then the values, y is
// negative for the history
type test_cpu_cells struct {
	x1, y1, x2, y2 int
	want           test_cpu_cell
}

func (self *test_cpu_cells) UnmarshalJSON(data []byte) error {
	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	if len(items) != 3 && len(items) != 5 {
		return fmt.Errorf("invalid cpu_cells: %s", data)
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
	return strict_unmarshal(items[len(items)-1], &self.want)
}

// The values of the written_params check: the text before the parameters, the
// parameters, in any order, and the text after them
type test_written_params struct {
	prefix, suffix string
	params         []string
}

func (self *test_written_params) UnmarshalJSON(data []byte) error {
	var parts [3]json.RawMessage
	if err := json.Unmarshal(data, &parts); err != nil {
		return fmt.Errorf("invalid written_params: %s", data)
	}
	var params []any
	if err := json.Unmarshal(parts[1], &params); err != nil {
		return fmt.Errorf("invalid written_params: %s", data)
	}
	for _, i := range []int{0, 2} {
		var s string
		if err := json.Unmarshal(parts[i], &s); err != nil {
			return fmt.Errorf("invalid written_params: %s", data)
		}
		b, err := strconv.Unquote(`"` + s + `"`)
		if err != nil {
			return fmt.Errorf("invalid escaped byte string %q: %w", s, err)
		}
		if i == 0 {
			self.prefix = b
		} else {
			self.suffix = b
		}
	}
	for _, p := range params {
		self.params = append(self.params, fmt.Sprint(p))
	}
	return nil
}

// A step of a test of a screen, see the description in parser_tests.json.
// Checks that are absent are not done.
type screen_test_step struct {
	Comment string          `json:"comment"`
	Screen  *screen_spec    `json:"screen"`
	Ops     []test_op       `json:"ops"`
	Result  json.RawMessage `json:"result"`
	Input   *string         `json:"input"`
	// The keys and payload of a graphics command, which are an alternative to the input
	Graphics *string `json:"graphics"`
	Payload  *string `json:"payload"`
	// The contents of a file, whose name is then the payload
	File          *string `json:"file"`
	File_name     *string `json:"file_name"`
	File_removed  *bool   `json:"file_removed"`
	File_metadata *string `json:"file_metadata"`
	Shm           *string `json:"shm"`
	Token         *string `json:"token"`
	// The code of the response to a graphics command, null if there is none
	Response_code json.RawMessage `json:"response_code"`
	// The images by their client id or number, see check_image()
	Images          map[string]json.RawMessage `json:"images"`
	Numbered_images map[string]json.RawMessage `json:"numbered_images"`
	// The number of images to draw for the screen as it is shown
	Layer_count *int                         `json:"layer_count"`
	Layers      []map[string]json.RawMessage `json:"layers"`
	// The layers as if the screen was scrolled back by this many lines
	Layers_scrolled_by *uint `json:"layers_scrolled_by"`
	// The layers as they are drawn, with the smooth scroll regions
	Drawn_layers []map[string]json.RawMessage `json:"drawn_layers"`
	// The smooth scroll regions by id, compared for the given attributes only
	Smooth_scroll_regions      map[string]map[string]json.RawMessage `json:"smooth_scroll_regions"`
	Smooth_scroll_region_count *int                                  `json:"smooth_scroll_region_count"`
	// The text in the overflow buffers of the smooth scroll regions by id, before and after them
	Smooth_scroll_overflow map[string]map[string][]string `json:"smooth_scroll_overflow"`
	// The events of the parser, checked by the parser tests
	Events          json.RawMessage `json:"events"`
	Lines           map[int]string  `json:"lines"`
	Ansi            map[int]string  `json:"ansi"`
	Visual_lines    map[uint]string `json:"visual_lines"`
	Cmd_output      map[int]string  `json:"cmd_output"`
	Cmd_output_ansi map[int]string  `json:"cmd_output_ansi"`
	// The ANSI text of the output, placing the images in it
	Cmd_output_ansi_placements map[int]string `json:"cmd_output_ansi_placements"`
	// The first row of the output, negative in the history, and the number of its rows, empty if there is none
	Cmd_output_range map[int][]int `json:"cmd_output_range"`
	// The options of AsText(), as the names of the arguments of as_text() in kitty/window.py separated by commas
	As_text         map[string]string `json:"as_text"`
	Continued       map[uint]bool     `json:"continued"`
	Dirty_lines     *[]uint           `json:"dirty_lines"`
	Hyperlink_ids   map[int][]uint16  `json:"hyperlink_ids"`
	Selections      map[uint][]uint8  `json:"selections"`
	Widths          map[int][]uint    `json:"widths"`
	Wcswidth        map[string]int    `json:"wcswidth"`
	Linebuf         *string           `json:"linebuf"`
	History         *string           `json:"history"`
	Cursor          *test_cursor      `json:"cursor"`
	Cells           []test_cells      `json:"cells"`
	Cpu_cells       []test_cpu_cells  `json:"cpu_cells"`
	Multiline_chars string            `json:"multiline_chars"`
	Written         *string           `json:"written"`
	// written with {primary}, {secondary} and {version} replaced by the version of kitty
	Written_template *string `json:"written_template"`
	// The colors, by the names of kitty options, that the program running in the terminal currently sees, null for no color
	Current_colors  map[string]*string   `json:"current_colors"`
	Written_params  *test_written_params `json:"written_params"`
	Clear_callbacks bool                 `json:"clear_callbacks"`
	// {y: [stamp, rtl, auto]} of the bidi records of screen lines
	Bidi_records map[int]test_bidi_record `json:"bidi_records"`
	// [[x, y, payload], ...] of the glyphs bound to cells, null for none
	Bound_glyphs [][3]json.RawMessage `json:"bound_glyphs"`
	Glyph_usage  map[string]int       `json:"glyph_usage"`
	State        *struct {
		Historybuf_count *uint `json:"historybuf.count"`
		Is_dirty         *bool `json:"is_dirty"`
		Cursor_visible   *bool `json:"cursor_visible"`
		Cursor_key_mode  *bool `json:"cursor_key_mode"`
		Margin_top       *uint `json:"margin_top"`
		Margin_bottom    *uint `json:"margin_bottom"`
		Scrolled_by      *uint `json:"scrolled_by"`
		// The number of images, and the size in bytes of the data of their frames
		Grman_image_count           *uint `json:"grman.image_count"`
		Grman_disk_cache_total_size *uint `json:"grman.disk_cache.total_size"`
		// A string, or null for none
		Last_reported_cwd json.RawMessage `json:"last_reported_cwd"`
	} `json:"state"`
	Style_table *struct {
		Count      *uint `json:"count"`
		Max_count  *uint `json:"max_count"`
		Generation *uint `json:"generation"`
		Gc_count   *uint `json:"gc_count"`
		Degraded   *bool `json:"degraded"`
	} `json:"style_table"`
	Callbacks *struct {
		Da1                       *[]string       `json:"da1"`
		Cc_buf                    json.RawMessage `json:"cc_buf"`
		Num_of_resize_events      *int            `json:"num_of_resize_events"`
		Titlebuf                  *[]string       `json:"titlebuf"`
		Printbuf                  *[]string       `json:"printbuf"`
		Iconbuf                   *string         `json:"iconbuf"`
		Notifications             json.RawMessage `json:"notifications"`
		Program_status_reports    *[]string       `json:"program_status_reports"`
		Activation_token_requests *[]string       `json:"activation_token_requests"`
		Open_url_requests         *[]string       `json:"open_url_requests"`
	} `json:"callbacks"`
}

// Whether the value, which is encoded as JSON, is that of the expected JSON
func json_equal(t testing.TB, got any, want json.RawMessage) bool {
	t.Helper()
	var w, g any
	data, err := json.Marshal(got)
	if err == nil {
		err = json.Unmarshal(data, &g)
	}
	if err == nil {
		err = json.Unmarshal(want, &w)
	}
	if err != nil {
		t.Fatalf("Invalid value: %s", err)
	}
	return reflect.DeepEqual(g, w)
}

func (st *screen_test_state) run_op(op test_op) any {
	t, s := st.t, st.s
	t.Helper()
	count := func(i int, def uint) uint { return op_arg(t, op, i, def) }
	if result, handled := glyph_test_op(t, op); handled {
		return result
	}
	switch op.name {
	case "draw":
		s.Draw([]rune(op_arg[string](t, op, 0)))
	case "update_only_line_graphics_data":
		s.UpdateLineGraphics()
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
	case "unverified_image_media_blocked":
		return s.UnverifiedImageMediaBlocked()
	case "allow_unverified_image_media":
		s.AllowUnverifiedImageMedia()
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
		s.EraseInLine(count(0, 0), op_arg(t, op, 1, false))
	case "erase_in_display":
		s.EraseInDisplay(count(0, 0), op_arg(t, op, 1, false))
	case "test_set_style_table_limit":
		s.text_cache.Styles.SetMaxCount(uint32(count(0, 0)))
	case "test_gc_style_table":
		s.garbage_collect_style_table(count(0, 0), false)
	case "test_large_cursor_extent":
		if rows, columns, ok := s.LargeCursorExtent(count(0, 0), count(1, 0)); ok {
			return []uint{rows, columns}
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
		name := op_arg[string](t, op, 0)
		m, found := mode_names[name]
		if !found {
			t.Fatalf("%s: unknown mode: %s", st.msg, name)
		}
		if op.name == "set_mode" {
			s.SetMode(m.mode, m.private)
		} else {
			s.ResetMode(m.mode, m.private)
		}
	case "toggle_alt_screen":
		s.toggle_screen_buffer(true, true)
	case "is_main_linebuf":
		return s.IsMainLineBuf()
	case "scroll":
		return s.HistoryScroll(int(op_arg[test_scroll_amount](t, op, 0)), op_arg[bool](t, op, 1))
	case "scroll_to_absolute":
		s.ScrollToAbsolute(count(0, 0))
	case "reverse_scroll":
		s.reverse_scroll(count(0, 1), op_arg(t, op, 1, false))
	case "resize":
		if err := s.Resize(count(0, 1), count(1, 1)); err != nil {
			t.Fatal(err)
		}
	case "rescale_images":
		s.SetCellSize(count(0, 1), count(1, 1))
	case "set_last_visited_prompt":
		return s.SetLastVisitedPrompt(count(0, 0))
	case "scroll_to_prompt":
		return s.ScrollToPrompt(op_arg(t, op, 0, -1), op_arg(t, op, 1, 0))
	case "start_selection":
		// the y can be negative, for the scrollback, as the index_type it is in C wraps
		s.StartSelection(count(0, 0), uint(op_arg[int](t, op, 1)), op_arg(t, op, 4, true), op_arg(t, op, 2, false), SelectionExtendMode(op_arg(t, op, 3, test_extend_mode(EXTEND_CELL))))
	case "update_selection":
		s.UpdateSelection(count(0, 0), uint(op_arg[int](t, op, 1)), op_arg(t, op, 2, false), SelectionUpdate{Ended: op_arg(t, op, 3, true), Set_as_nearest_extend: op_arg(t, op, 4, false)})
	case "text_for_selection":
		return s.TextForSelection(op_arg(t, op, 0, false), op_arg(t, op, 1, false))
	case "has_selection":
		return s.HasSelection()
	case "smooth_scroll_define":
		return s.SmoothScrollDefine(uint32(count(0, 0)), count(1, 0), count(2, 0), count(3, 0), count(4, 0), count(5, 1),
			op_arg(t, op, 6, false), op_arg(t, op, 7, false), position_arg(t, op, 8, 0))
	case "smooth_scroll", "smooth_scroll_to":
		var n int
		var ok bool
		if op.name == "smooth_scroll" {
			n, ok = s.SmoothScroll(uint32(count(0, 0)), int32(op_arg[int](t, op, 1)))
		} else {
			n, ok = s.SmoothScrollTo(uint32(count(0, 0)), position_arg(t, op, 1, 0))
		}
		if !ok {
			return nil
		}
		return n
	case "smooth_scroll_remove":
		return s.SmoothScrollRemove(uint32(count(0, 0)))
	case "erase_last_command":
		return s.EraseLastCommand()
	case "clear_scrollback":
		s.ClearScrollback()
	case "garbage_collect_hyperlink_pool":
		s.GarbageCollectHyperlinkPool()
	case "garbage_collect_text_cache":
		s.GarbageCollectTextCache()
	case "text_cache_count":
		return s.text_cache.NumEntries()
	case "hyperlink_for_id":
		return s.Hyperlinks.Get(uint16(count(0, 0)), true)
	case "hyperlinks_as_set":
		type key_and_id struct {
			key string
			id  uint16
		}
		var all []key_and_id
		for key, id := range s.Hyperlinks.All() {
			all = append(all, key_and_id{key, id})
		}
		slices.SortFunc(all, func(a, b key_and_id) int { return strings.Compare(a.key, b.key) })
		ans := make([][]any, len(all))
		for i, x := range all {
			ans[i] = []any{x.key, x.id}
		}
		return ans
	case "select_graphic_rendition":
		params := make([]int32, len(op.args))
		for i := range params {
			params[i] = int32(op_arg[uint](t, op, i))
		}
		s.SelectGraphicRendition(params, false)
	case "detect_url":
		s.DetectURL(cmp.Or(st.url_config, DefaultURLConfig), op_arg[uint](t, op, 0), op_arg[uint](t, op, 1), true)
	case "hyperlink_at":
		if url := s.HyperlinkAt(op_arg[uint](t, op, 0), op_arg[uint](t, op, 1)); url != "" {
			return url
		}
		return nil
	case "current_url_text":
		if text, found := s.CurrentURLText(); found {
			return text
		}
		return nil
	case "grant_image_read_token":
		if err := s.GrantImageReadToken([]byte(op_arg[string](t, op, 0))); err != nil {
			t.Fatalf("%s: %s", st.msg, err)
		}
	case "historybuf.pagerhist_as_text":
		return s.historybuf.PagerHistoryAsText(false)
	case "historybuf.pagerhist_write":
		s.historybuf.PagerHistoryWrite(op_arg[string](t, op, 0))
	case "historybuf.pagerhist_rewrap":
		s.historybuf.PagerHistoryRewrap(op_arg[uint](t, op, 0))
	case "set":
		switch path := op_arg[string](t, op, 0); path {
		case "cursor.x":
			s.Cursor.X = op_arg[uint](t, op, 1)
		case "cursor.y":
			s.Cursor.Y = op_arg[uint](t, op, 1)
		case "cursor_visible":
			s.Modes.DECTCEM = op_arg[bool](t, op, 1)
		case "cursor_key_mode":
			s.Modes.DECCKM = op_arg[bool](t, op, 1)
		case "cursor.bold":
			s.Cursor.Style.Attrs.Set_bold(b2u8(op_arg[bool](t, op, 1)))
		case "grman.storage_limit":
			s.grman.storage_limit = uint64(op_arg[uint](t, op, 1))
		default:
			t.Fatalf("%s: unknown attribute to set: %s", st.msg, path)
		}
	default:
		t.Fatalf("%s: unknown op: %s", st.msg, op.name)
	}
	return nil
}

// Create the screen and the parser of a step, which are replaced when it gives a screen
func (st *screen_test_state) new_screen(spec screen_spec) {
	t := st.t
	t.Helper()
	var err error
	st.url_config = nil
	if st.s != nil {
		st.s.Close()
	}
	st.s, err = NewScreen(deref_or(spec.Cols, 5), deref_or(spec.Lines, 5), deref_or(spec.Scrollback, 5))
	if err != nil {
		t.Fatal(err)
	}
	st.out.Reset()
	st.s.Output = &st.out
	st.s.CellWidth, st.s.CellHeight = deref_or(spec.Cell_width, 10), deref_or(spec.Cell_height, 20)
	st.host = &test_host{Screen: st.s, clipboard_control: "write-clipboard write-primary read-clipboard-ask read-primary-ask"}
	// The Python tests create their screens with a pager history of 1024 bytes unless the options give another size
	pagerhist_size := uint(1024)
	if o := spec.Options; o != nil {
		if o.Scrollback_fill_enlarged_window != nil {
			st.s.ScrollbackFillEnlargedWindow = *o.Scrollback_fill_enlarged_window
		}
		if o.Scrollback_pager_history_size != nil {
			pagerhist_size = *o.Scrollback_pager_history_size
		}
		if o.Force_ltr != nil {
			st.s.ForceLTR = *o.Force_ltr
		}
		if o.Clipboard_control != nil {
			st.host.clipboard_control = *o.Clipboard_control
		}
		if o.Harden_graphics_protocol != nil {
			st.s.ImageFilePolicy.RequireVerified = slices.Contains([]string{"yes", "warn-and-block"}, *o.Harden_graphics_protocol)
		}
		if o.Background_opacity != nil {
			st.s.ColorProfile.BackgroundOpacity = *o.Background_opacity
		}
		if o.Pixel_scroll != nil && *o.Pixel_scroll {
			t.Skip("pixel_scroll is not supported by the Go Screen")
		}
		if o.Palette_generate != nil {
			st.s.ColorProfile.PaletteGeneration = parse_palette_generation(t, *o.Palette_generate)
		}
		if o.Detect_url_regex != nil {
			// invalid expressions are ignored, as in C, which logs them
			cfg := *DefaultURLConfig
			cfg.Regexes, _ = CompileDetectURLRegex(o.Detect_url_regex...)
			st.url_config = &cfg
		}
	}
	st.configure_colors(spec.Colors)
	st.s.historybuf.SetPagerHistorySize(pagerhist_size)
	st.p = new_test_parser(st.host)
}

// The value of the pointer, or the default if it is nil
func deref_or[T any](x *T, def T) T {
	if x == nil {
		return def
	}
	return *x
}

func (st *screen_test_state) check_cpu_cell(x uint, y int, want *test_cpu_cell) {
	t := st.t
	t.Helper()
	line := st.screen_line(y)
	c := &line.Cells[x]
	where := fmt.Sprintf("%s cpu_cell %d, %d", st.msg, x, y)
	if want.Text != nil {
		text := string(line.append_cell_text(nil, c))
		if (c.W2.Is_multicell() != 0 && (c.W2.X() != 0 || c.W2.Y() != 0)) || text == "\x00" {
			text = ""
		}
		if text != *want.Text {
			t.Errorf("%s text: expected %q got %q", where, *want.Text, text)
		}
	}
	if want.Hyperlink != nil {
		var got any
		if id := c.W1.Hyperlink_id(); id != 0 {
			got = st.s.Hyperlinks.Get(id, true)
		}
		if !json_equal(t, got, want.Hyperlink) {
			t.Errorf("%s hyperlink: expected %s got %v", where, want.Hyperlink, got)
		}
	}
	check := func(name string, want *uint, got uint) {
		if want != nil && *want != got {
			t.Errorf("%s %s: expected %d got %d", where, name, *want, got)
		}
	}
	check("x", want.X, uint(c.W2.X()))
	check("y", want.Y, uint(c.W2.Y()))
	if want.Next_char_was_wrapped != nil && *want.Next_char_was_wrapped != (c.W1.Next_char_was_wrapped() != 0) {
		t.Errorf("%s next_char_was_wrapped: expected %v", where, *want.Next_char_was_wrapped)
	}
	if want.Mcd == nil {
		return
	}
	if string(want.Mcd) == "null" {
		if c.W2.Is_multicell() != 0 {
			t.Errorf("%s mcd: expected none", where)
		}
		return
	}
	if c.W2.Is_multicell() == 0 {
		t.Errorf("%s mcd: expected %s got none", where, want.Mcd)
		return
	}
	var m test_mcd
	if err := strict_unmarshal(want.Mcd, &m); err != nil {
		t.Fatalf("%s: invalid mcd: %s", where, err)
	}
	check("mcd scale", m.Scale, uint(c.W1.Scale()))
	check("mcd width", m.Width, uint(c.W2.Width()))
	check("mcd subscale_n", m.Subscale_n, uint(c.W1.Subscale_n()))
	check("mcd subscale_d", m.Subscale_d, uint(c.W1.Subscale_d()))
	check("mcd vertical_align", m.Vertical_align, uint(c.W1.Valign()))
	check("mcd horizontal_align", m.Horizontal_align, uint(c.W1.Halign()))
	if m.Natural_width != nil && *m.Natural_width != (c.W2.Natural_width() != 0) {
		t.Errorf("%s mcd natural_width: expected %v", where, *m.Natural_width)
	}
}

// Check that the cells after the used ones of every line of the screen and history are blank
func (st *screen_test_state) check_used_cells(when string) {
	st.t.Helper()
	// the message is only formatted on failure, as this runs after every op
	check_used_cells(st.t, st.s.main_linebuf, st.msg, "main", when)
	check_used_cells(st.t, st.s.alt_linebuf, st.msg, "alt", when)
	check_used_history_cells(st.t, st.s.historybuf, st.msg, when)
}

func run_shared_screen_test(t *testing.T, test shared_test) {
	t.Helper()
	defer reset_glyph_test_state()
	var test_spec screen_spec
	if test.screen != nil {
		test_spec = decode_test_data[screen_spec](t, test.name+" screen", test.screen)
	}
	var st screen_test_state
	st.t = t
	// release the glyphs of the screen now, as C does, rather than when it is garbage collected, so that they do not
	// count towards the global glyph memory of later tests
	defer func() {
		if st.s != nil {
			st.s.Close()
		}
	}()
	for i, raw_step := range test.steps {
		st.msg = fmt.Sprintf("%s step %d", test.name, i)
		msg := st.msg
		step := decode_test_data[screen_test_step](t, msg, raw_step)
		if st.s == nil || step.Screen != nil {
			st.new_screen(test_spec.overridden_by(step.Screen))
		}
		s := st.s
		var result any
		file_path := ""
		for _, op := range step.Ops {
			result = st.run_op(op)
			st.check_used_cells("after op")
		}
		if step.Result != nil && !json_equal(t, result, step.Result) {
			t.Errorf("%s: result is %v expected %s", msg, result, step.Result)
		}
		if step.File != nil {
			if step.Payload != nil {
				t.Fatalf("%s: file and payload are alternatives", msg)
			}
			file_path = filepath.Join(t.TempDir(), deref_or(step.File_name, "image"))
			contents, payload := unescape_bytes(t, *step.File), file_path
			if step.Token != nil {
				contents, payload = token_contents(contents, *step.Token), token_payload(t, file_path, *step.Token)
			}
			if err := os.WriteFile(file_path, contents, 0o600); err != nil {
				t.Fatal(err)
			}
			if step.File_metadata != nil {
				payload = with_file_metadata(t, file_path, *step.File_metadata)
			}
			step.Payload = &payload
		}
		shm_name := ""
		if step.Shm != nil {
			if step.Payload != nil {
				t.Fatalf("%s: shm, file and payload are alternatives", msg)
			}
			token := deref_or(step.Token, "")
			shm_name = new_json_shm(t, token_contents(unescape_bytes(t, *step.Shm), token))
			payload := token_payload(t, shm_name, token)
			step.Payload = &payload
		}
		if step.Graphics != nil || step.Payload != nil {
			if step.Graphics == nil || step.Input != nil {
				t.Fatalf("%s: payload and input need a graphics command, and are alternatives", msg)
			}
			input := "\x1b_G" + *step.Graphics
			if payload := unescape_bytes(t, deref_or(step.Payload, "")); len(payload) > 0 {
				input += ";" + base64.StdEncoding.EncodeToString(payload)
			}
			// so that written is the response to the command
			st.out.Reset()
			st.host.clear()
			st.p.Parse([]byte(input + "\x1b\\"))
		}
		if step.Input != nil {
			st.p.Parse(unescape_bytes(t, *step.Input))
			st.check_used_cells("after input")
		}
		if step.File_removed != nil && file_path != "" && file_exists(file_path) == *step.File_removed {
			t.Errorf("%s: the file was removed: %v expected %v", msg, !file_exists(file_path), *step.File_removed)
		}
		if step.File_removed != nil && shm_name != "" {
			if r, err := shm.OpenReader(shm_name); (err != nil) != *step.File_removed {
				t.Errorf("%s: opening the shared memory object failed with: %v expected removal: %v", msg, err, *step.File_removed)
			} else if err == nil {
				_ = r.Close()
			}
		}
		st.check(step)
		_ = s
	}
}

// The contents of a file or shared memory object for t=T or t=S, the header followed by data. Matches
// token_contents() in kitty_tests/base.py
func token_contents(data []byte, wrong string) []byte {
	marker := "tty-graphics-protocol" + strings.Repeat("\x00", 48-len("tty-graphics-protocol"))
	token := string(test_token_bytes())
	switch wrong {
	case "marker":
		marker = strings.ToUpper(marker)
	case "short":
		return []byte(marker + token[:len(token)-1])
	}
	return []byte(marker + token + string(data))
}

func test_token_bytes() []byte {
	token := make([]byte, 16)
	for i := range token {
		token[i] = 0xa0 + byte(i)
	}
	return token
}

// The payload of t=T or t=S for the file or shared memory object name. Matches token_payload() in kitty_tests/base.py
func token_payload(t *testing.T, name, wrong string) string {
	t.Helper()
	hex_token := hex.EncodeToString(test_token_bytes())
	switch wrong {
	case "wrong":
		hex_token = hex_token[:len(hex_token)-1] + "0"
	case "uppercase":
		hex_token = strings.ToUpper(hex_token)
	case "none":
		return name
	case "nul":
		name += "\x00junk"
	case "ok", "marker", "short":
	default:
		t.Fatalf("Unknown token: %s", wrong)
	}
	return hex_token + ":" + name
}

func new_json_shm(t *testing.T, contents []byte) string {
	t.Helper()
	m, err := shm.CreateTemp("kitty-json-*", uint64(len(contents)))
	if err != nil {
		t.Fatal(err)
	}
	name := m.Name()
	copy(m.Slice(), contents)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shm.ShmUnlink(name) })
	return name
}

// The payload of t=F for the file at path, with the field named wrong changed
func with_file_metadata(t *testing.T, path, wrong string) string {
	t.Helper()
	var s unix.Stat_t
	if err := unix.Stat(path, &s); err != nil {
		t.Fatal(err)
	}
	system_id, err := machine_id.SystemId()
	if err != nil {
		t.Fatal(err)
	}
	switch wrong {
	case "system_id":
		system_id, wrong = strings.Repeat("0", len(system_id)), "ok"
	case "no_system_id":
		system_id, wrong = "", "ok"
	}
	fields := map[string]int64{"size": s.Size, "mtime": unix.TimespecToNsec(s.Mtim), "ctime": unix.TimespecToNsec(s.Ctim), "file_id": int64(s.Ino)}
	if wrong != "ok" {
		if _, found := fields[wrong]; !found {
			t.Fatalf("Unknown file metadata field: %s", wrong)
		}
		fields[wrong]++
	}
	return fmt.Sprintf("%d:%d:%d:%d:%s:%s", fields["size"], fields["mtime"], fields["ctime"], uint64(fields["file_id"]), system_id, path)
}

// The dynamic colors, by the names of the options of kitty, in the colors of the spec of tests and the checks of colors
var test_color_ids = map[string]dynamic_color_id{
	"foreground": dc_default_fg, "background": dc_default_bg, "cursor": dc_cursor_color, "cursor_text_color": dc_cursor_text_color,
	"selection_foreground": dc_highlight_fg, "selection_background": dc_highlight_bg, "visual_bell_color": dc_visual_bell_color,
}

// The name of palette colors is color and the index
func palette_index_from_test_color_name(name string) (uint8, bool) {
	if n, found := strings.CutPrefix(name, "color"); found {
		if i, err := strconv.ParseUint(n, 10, 8); err == nil {
			return uint8(i), true
		}
	}
	return 0, false
}

// The PaletteGeneration for a value of the palette_generate option of kitty
func parse_palette_generation(t *testing.T, name string) PaletteGeneration {
	switch name {
	case "fixed":
		return PaletteGenerationFixed
	case "legacy":
		return PaletteGenerationLegacy
	case "semantic":
		return PaletteGenerationSemantic
	}
	t.Fatalf("unknown palette_generate: %s", name)
	return PaletteGenerationFixed
}

// Configure the colors of the screen like the options of kitty in Python tests
func (st *screen_test_state) configure_colors(colors map[string]string) {
	t, cp := st.t, &st.s.ColorProfile
	for name, spec := range colors {
		c, err := style.ParseColor(spec)
		if err != nil {
			t.Fatalf("invalid color for %s: %s", name, spec)
		}
		if id, found := test_color_ids[name]; found {
			*cp.Configured.get(id) = DynamicColor{Type: COLOR_IS_RGB, RGB: c.AsRGB()}
		} else if i, found := palette_index_from_test_color_name(name); found {
			cp.OrigColorTable[i] = c.AsRGB()
		} else {
			t.Fatalf("unknown color name: %s", name)
		}
	}
	cp.Resolve()
}

func (st *screen_test_state) check(step screen_test_step) {
	t, s, msg := st.t, st.s, st.msg
	t.Helper()
	for y, expected := range step.Selections {
		if y >= s.lines {
			t.Fatalf("%s selections line out of bounds: %d", msg, y)
		}
		flags := s.SelectionFlags()[y*s.columns : (y+1)*s.columns]
		if !slices.Equal(flags, expected) {
			t.Errorf("%s selections line %d: expected %v got %v", msg, y, expected, flags)
		}
	}
	for y, text := range step.Lines {
		if got := st.screen_line(y).String(); got != text {
			t.Errorf("%s line %d: expected %q got %q", msg, y, text, got)
		}
	}
	for y, text := range step.Ansi {
		if got := st.screen_line(y).AsANSI(); got != text {
			t.Errorf("%s ansi %d: expected %q got %q", msg, y, text, got)
		}
	}
	for name, expected := range step.Current_colors {
		var rgb uint32
		is_set := true
		if id, found := test_color_ids[name]; found {
			rgb, is_set = s.ColorProfile.resolve(id)
		} else if i, found := palette_index_from_test_color_name(name); found {
			rgb = s.ColorProfile.PaletteColor(i)
		} else {
			t.Fatalf("%s: unknown color name: %s", msg, name)
		}
		var got *string
		if is_set {
			x := fmt.Sprintf("#%06x", rgb)
			got = &x
		}
		if !(got == nil && expected == nil || got != nil && expected != nil && *got == *expected) {
			str := func(c *string) string {
				if c == nil {
					return "null"
				}
				return *c
			}
			t.Errorf("%s current color %s: expected %s got %s", msg, name, str(expected), str(got))
		}
	}
	st.check_graphics(step)
	st.check_glyphs(step)
	if step.Written_template != nil {
		v := kitty.Version
		want := strings.NewReplacer("{primary}", strconv.Itoa(v.Major+4000), "{secondary}", strconv.Itoa(v.Minor),
			"{version}", fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)).Replace(*step.Written_template)
		if got := st.out.String(); got != string(unescape_bytes(t, want)) {
			t.Errorf("%s written_template: expected %q got %q", msg, want, got)
		}
	}
	if step.Written != nil {
		if got, want := st.out.String(), string(unescape_bytes(t, *step.Written)); got != want {
			t.Errorf("%s written: expected %q got %q", msg, want, got)
		}
	}
	if p := step.Written_params; p != nil {
		w := st.out.String()
		if !(strings.HasPrefix(w, p.prefix) && strings.HasSuffix(w, p.suffix) && len(w) >= len(p.prefix)+len(p.suffix)) {
			t.Errorf("%s written: %q", msg, w)
		} else {
			var got []string
			if middle := w[len(p.prefix) : len(w)-len(p.suffix)]; middle != "" {
				got = strings.Split(middle, ";")
			}
			want := slices.Clone(p.params)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s written params: expected %v got %v", msg, want, got)
			}
		}
	}
	if c := step.Callbacks; c != nil {
		h := st.host
		strings_equal := func(name string, want *[]string, got []string) {
			if want != nil && !slices.Equal(*want, got) {
				t.Errorf("%s callbacks %s: expected %q got %q", msg, name, *want, got)
			}
		}
		strings_equal("da1", c.Da1, h.da1)
		strings_equal("titlebuf", c.Titlebuf, h.titlebuf)
		strings_equal("printbuf", c.Printbuf, h.printbuf)
		strings_equal("program_status_reports", c.Program_status_reports, h.program_status_reports)
		strings_equal("activation_token_requests", c.Activation_token_requests, h.activation_token_requests)
		strings_equal("open_url_requests", c.Open_url_requests, h.open_url_requests)
		if c.Cc_buf != nil && !json_equal(t, h.cc_buf, c.Cc_buf) {
			t.Errorf("%s callbacks cc_buf: expected %s got %v", msg, c.Cc_buf, h.cc_buf)
		}
		if c.Notifications != nil && !json_equal(t, h.notifications, c.Notifications) {
			t.Errorf("%s callbacks notifications: expected %s got %v", msg, c.Notifications, h.notifications)
		}
		if c.Num_of_resize_events != nil && *c.Num_of_resize_events != h.num_of_resize_events {
			t.Errorf("%s callbacks num_of_resize_events: expected %d got %d", msg, *c.Num_of_resize_events, h.num_of_resize_events)
		}
		if c.Iconbuf != nil && *c.Iconbuf != h.iconbuf {
			t.Errorf("%s callbacks iconbuf: expected %q got %q", msg, *c.Iconbuf, h.iconbuf)
		}
	}
	if step.Clear_callbacks {
		st.out.Reset()
		st.host.clear()
	}
	switch step.Multiline_chars {
	case "":
	case "not_torn", "in_bounds":
		check_multiline_chars(t, s, step.Multiline_chars == "not_torn", msg)
	default:
		t.Fatalf("%s: unknown multiline_chars check: %s", msg, step.Multiline_chars)
	}
	for which, text := range step.Cmd_output {
		if got, _, _ := s.CmdOutput(which, false, false); got != text {
			t.Errorf("%s cmd_output %d: expected %q got %q", msg, which, text, got)
		}
	}
	for which, text := range step.Cmd_output_ansi {
		if got, _, _ := s.CmdOutput(which, true, false); got != text {
			t.Errorf("%s cmd_output_ansi %d: expected %q got %q", msg, which, text, got)
		}
	}
	for which, expected := range step.Cmd_output_range {
		got := []int{}
		if start, num_lines, ok := s.CmdOutputRange(which); ok {
			got = []int{start, int(num_lines)}
		}
		if !slices.Equal(got, expected) {
			t.Errorf("%s cmd_output_range %d: expected %v got %v", msg, which, expected, got)
		}
	}
	for which, text := range step.Cmd_output_ansi_placements {
		if got, _, _ := s.CmdOutput(which, true, true); got != text {
			t.Errorf("%s cmd_output_ansi_placements %d: expected %q got %q", msg, which, text, got)
		}
	}
	for flags, text := range step.As_text {
		var opts AsTextOptions
		for f := range strings.SplitSeq(flags, ",") {
			switch f {
			case "":
			case "as_ansi":
				opts.ANSI = true
			case "add_history":
				opts.History = true
			case "add_wrap_markers":
				opts.WrapMarkers = true
			case "alternate_screen":
				opts.AlternateScreen = true
			case "add_cursor":
				opts.Cursor = true
			case "add_placements":
				opts.Placements = true
			default:
				t.Fatalf("%s: unknown as_text option: %s", msg, f)
			}
		}
		if got := s.AsText(opts); got != text {
			t.Errorf("%s as_text %s:\nexpected %q\ngot      %q", msg, flags, text, got)
		}
	}
	for y, want := range step.Continued {
		if got := s.linebuf.IsContinued(y); got != want {
			t.Errorf("%s continued %d: expected %v got %v", msg, y, want, got)
		}
	}
	for y, want := range step.Widths {
		line := st.screen_line(y)
		got := make([]uint, s.columns)
		for x := range got {
			got[x] = uint(line.Width(uint(x)))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s widths %d: expected %v got %v", msg, y, want, got)
		}
	}
	if want := step.Cursor; want != nil {
		c := &s.Cursor
		if want.X != nil && *want.X != c.X {
			t.Errorf("%s cursor x: expected %d got %d", msg, *want.X, c.X)
		}
		if want.Y != nil && *want.Y != c.Y {
			t.Errorf("%s cursor y: expected %d got %d", msg, *want.Y, c.Y)
		}
		if want.Blink != nil && *want.Blink != !c.NonBlinking {
			t.Errorf("%s cursor blink: expected %v got %v", msg, *want.Blink, !c.NonBlinking)
		}
		if want.Shape != nil {
			// of the cursor, text_blink is the SGR attribute
			shape := []any{nil, "block", "beam", "underline", "hollow"}[c.Shape]
			if !json_equal(t, shape, want.Shape) {
				t.Errorf("%s cursor shape: expected %s got %v", msg, want.Shape, shape)
			}
		}
		style := want.test_style
		style.X, style.Y = nil, nil
		for _, m := range style.mismatches(&c.Style) {
			t.Errorf("%s cursor %s", msg, m)
		}
	}
	for _, c := range step.Cells {
		for y := c.y1; y <= c.y2; y++ {
			for x := c.x1; x <= c.x2; x++ {
				for _, m := range c.style.mismatches(st.screen_line(y).Style(uint(x))) {
					t.Errorf("%s cell %d, %d %s", msg, x, y, m)
				}
			}
		}
	}
	if want := step.Style_table; want != nil {
		table := s.text_cache.Styles
		check := func(name string, want *uint, got uint) {
			if want != nil && *want != got {
				t.Errorf("%s style_table %s: expected %d got %d", msg, name, *want, got)
			}
		}
		check("count", want.Count, uint(table.Count()))
		check("max_count", want.Max_count, uint(table.MaxCount()))
		check("generation", want.Generation, uint(table.Generation()))
		check("gc_count", want.Gc_count, uint(table.GCCount()))
		if want.Degraded != nil && *want.Degraded != table.IsDegraded() {
			t.Errorf("%s style_table degraded: expected %v", msg, *want.Degraded)
		}
	}
	for y, text := range step.Visual_lines {
		if y >= s.lines {
			t.Fatalf("%s visual line out of bounds: %d", msg, y)
		}
		if got := s.VisualLine(y).String(); got != text {
			t.Errorf("%s visual line %d: expected %q got %q", msg, y, text, got)
		}
	}
	for y, want := range step.Hyperlink_ids {
		line := st.screen_line(y)
		got := make([]uint16, s.columns)
		for x := range got {
			got[x] = line.Cells[x].W1.Hyperlink_id()
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s hyperlink_ids %d: expected %v got %v", msg, y, want, got)
		}
	}
	for text, want := range step.Wcswidth {
		if got := wcswidth.Stringwidth(text); got != want {
			t.Errorf("%s wcswidth of %q: expected %d got %d", msg, text, want, got)
		}
	}
	if want := step.State; want != nil {
		check := func(name string, want *uint, got uint) {
			if want != nil && *want != got {
				t.Errorf("%s state %s: expected %d got %d", msg, name, *want, got)
			}
		}
		check("historybuf.count", want.Historybuf_count, s.historybuf.Count())
		check("margin_top", want.Margin_top, s.margin_top)
		check("margin_bottom", want.Margin_bottom, s.margin_bottom)
		check("scrolled_by", want.Scrolled_by, s.scrolled_by)
		check("grman.image_count", want.Grman_image_count, uint(s.grman.image_count()))
		check("grman.disk_cache.total_size", want.Grman_disk_cache_total_size, uint(s.grman.stored_size()))
		if want.Is_dirty != nil && *want.Is_dirty != s.IsDirty {
			t.Errorf("%s state is_dirty: expected %v", msg, *want.Is_dirty)
		}
		if want.Cursor_visible != nil && *want.Cursor_visible != s.Modes.DECTCEM {
			t.Errorf("%s state cursor_visible: expected %v", msg, *want.Cursor_visible)
		}
		if want.Cursor_key_mode != nil && *want.Cursor_key_mode != s.Modes.DECCKM {
			t.Errorf("%s state cursor_key_mode: expected %v", msg, *want.Cursor_key_mode)
		}
		if want.Last_reported_cwd != nil {
			// a JSON null for none
			var expected *string
			if err := json.Unmarshal(want.Last_reported_cwd, &expected); err != nil {
				t.Fatal(err)
			}
			cwd, ok := s.LastReportedCwd()
			if ok != (expected != nil) || (ok && cwd != *expected) {
				t.Errorf("%s state last_reported_cwd: expected %s got %q (reported: %v)", msg, want.Last_reported_cwd, cwd, ok)
			}
		}
	}
	if step.Dirty_lines != nil {
		if got := s.linebuf.DirtyLines(); !slices.Equal(got, *step.Dirty_lines) {
			t.Errorf("%s dirty_lines: expected %v got %v", msg, *step.Dirty_lines, got)
		}
	}
	for y, want := range step.Bidi_records {
		if got := screen_bidi_record(s, uint(y)); got != want {
			t.Errorf("%s bidi_records: %d: expected %v got %v", msg, y, want, got)
		}
	}
	for _, c := range step.Cpu_cells {
		for y := c.y1; y <= c.y2; y++ {
			for x := c.x1; x <= c.x2; x++ {
				st.check_cpu_cell(uint(x), y, &c.want)
			}
		}
	}
	if step.Linebuf != nil {
		lines := make([]string, s.lines)
		for y := range lines {
			lines[y] = s.Line(uint(y)).String()
		}
		if got := strings.Join(lines, "\n"); got != *step.Linebuf {
			t.Errorf("%s linebuf: expected %q got %q", msg, *step.Linebuf, got)
		}
	}
	if step.History != nil {
		if got := s.historybuf.String(); got != *step.History {
			t.Errorf("%s history: expected %q got %q", msg, *step.History, got)
		}
	}
}

// The bidi record of a line as [stamp, rtl, auto], see the bidi_records check
type test_bidi_record struct {
	stamp     uint8
	rtl, auto bool
}

func (self *test_bidi_record) UnmarshalJSON(data []byte) error {
	var v [3]json.RawMessage
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if err := json.Unmarshal(v[0], &self.stamp); err != nil {
		return err
	}
	if err := json.Unmarshal(v[1], &self.rtl); err != nil {
		return err
	}
	return json.Unmarshal(v[2], &self.auto)
}

// The record of screen line y, as test_bidi_line_record() in kitty/screen.c
// gives it: the record of a line without text is not used
func screen_bidi_record(s *Screen, y uint) test_bidi_record {
	a := s.linebuf.attrs[y]
	if a.Bidi_stamp() != 0 && line_is_empty(s.linebuf.Line(y)) {
		line_attrs_set_bidi(&a, 0)
	}
	return test_bidi_record{a.Bidi_stamp(), a.Bidi_rtl() != 0, a.Bidi_auto() != 0}
}

func TestSharedScreenTests(t *testing.T) {
	for _, name := range []string{"parser_tests.json", "screen_tests.json", "multicell_tests.json", "graphics_tests.json", "smooth_scroll_tests.json", "glyph_tests.json", "bidi_tests.json"} {
		for _, test := range load_shared_tests(t, name) {
			if is_buffer_test(test) {
				continue
			}
			t.Run(test.name, func(t *testing.T) {
				// with and without drawing runs of non-ASCII text in batches, which must give the same results
				defer func() { batched_non_ascii_draw = true }()
				for _, batched := range []bool{true, false} {
					batched_non_ascii_draw = batched
					t.Run(fmt.Sprintf("batched_non_ascii_draw=%v", batched), func(t *testing.T) { run_shared_screen_test(t, test) })
				}
			})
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

// A smooth scroll position argument of op. The test data is loaded with numbers as
// float64, so positions beyond the range of int64 saturate, as they do in Python
func position_arg(t testing.TB, op test_op, i int, def int64) int64 {
	t.Helper()
	if i >= len(op.args) {
		return def
	}
	var f float64
	if err := json.Unmarshal(op.args[i], &f); err != nil || f != math.Trunc(f) {
		t.Fatalf("%s: invalid position argument %d: %s", op.name, i, op.args[i])
	}
	switch {
	case f >= math.MaxInt64:
		return math.MaxInt64
	case f <= math.MinInt64:
		return math.MinInt64
	}
	return int64(f)
}
