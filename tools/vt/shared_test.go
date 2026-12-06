// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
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

// For the events whose strings are the bytes of the escape code: one with a
// string that is not valid UTF-8 is not recorded, as in the Python EventDump
// the conversion of the argument fails
func (r *recorder) add_if_utf8(name string, args ...any) {
	for _, a := range args {
		if s, is_str := a.(string); is_str && !utf8.ValidString(s) {
			return
		}
		if m, is_map := a.(map[string]any); is_map {
			if s, is_str := m["payload"].(string); is_str && !utf8.ValidString(s) {
				return
			}
		}
	}
	r.add(name, args...)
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

func (r *recorder) Error(msg string)     { r.add_if_utf8("error", msg) }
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

func (r *recorder) InsertCharacters(n uint)       { r.add("screen_insert_characters", n) }
func (r *recorder) RepeatCharacter(n uint)        { r.add("screen_repeat_character", n) }
func (r *recorder) CursorUp(n uint)               { r.add("screen_cursor_up2", n) }
func (r *recorder) CursorDown(n uint)             { r.add("screen_cursor_down", n) }
func (r *recorder) CursorForward(n uint)          { r.add("screen_cursor_forward", n) }
func (r *recorder) CursorBack(n uint)             { r.add("screen_cursor_back1", n) }
func (r *recorder) CursorNextLine(n uint)         { r.add("screen_cursor_down1", n) }
func (r *recorder) CursorPrevLine(n uint)         { r.add("screen_cursor_up1", n) }
func (r *recorder) CursorToColumn(n uint)         { r.add("screen_cursor_to_column", n) }
func (r *recorder) CursorToLine(n uint)           { r.add("screen_cursor_to_line", n) }
func (r *recorder) BackTab(n uint)                { r.add("screen_backtab", n) }
func (r *recorder) TabN(n uint)                   { r.add("screen_tabn", n) }
func (r *recorder) CursorPosition(y uint, x uint) { r.add("screen_cursor_position", y, x) }
func (r *recorder) EraseInDisplay(how uint, private bool) {
	r.add("screen_erase_in_display", how, b2i(private))
}
func (r *recorder) EraseInLine(how uint, private bool) {
	r.add("screen_erase_in_line", how, b2i(private))
}
func (r *recorder) InsertLines(n uint)      { r.add("screen_insert_lines", n) }
func (r *recorder) DeleteLines(n uint)      { r.add("screen_delete_lines", n) }
func (r *recorder) DeleteCharacters(n uint) { r.add("screen_delete_characters", n) }
func (r *recorder) EraseCharacters(n uint)  { r.add("screen_erase_characters", n) }
func (r *recorder) PushColors(n uint)       { r.add("screen_push_colors", n) }
func (r *recorder) PopColors(n uint)        { r.add("screen_pop_colors", n) }
func (r *recorder) ReportColorStack()       { r.add("screen_report_color_stack") }
func (r *recorder) ReportDeviceAttributes(which uint, start_modifier byte) {
	r.add("report_device_attributes", which, start_modifier)
}
func (r *recorder) ClearTabStop(how uint) { r.add("screen_clear_tab_stop", how) }
func (r *recorder) ResetTabStops()        { r.add("screen_reset_tab_stops") }
func (r *recorder) ReportDeviceStatus(which uint, private bool) {
	r.add("report_device_status", which, b2i(private))
}
func (r *recorder) SetMode(mode uint, private bool)   { r.add("screen_set_mode", mode, b2i(private)) }
func (r *recorder) ResetMode(mode uint, private bool) { r.add("screen_reset_mode", mode, b2i(private)) }
func (r *recorder) SaveMode(mode uint, private bool)  { r.add("screen_save_mode", mode, b2i(private)) }
func (r *recorder) RestoreMode(mode uint, private bool) {
	r.add("screen_restore_mode", mode, b2i(private))
}
func (r *recorder) SaveModes()                         { r.add("screen_save_modes") }
func (r *recorder) RestoreModes()                      { r.add("screen_restore_modes") }
func (r *recorder) ReportSize(which uint, unused uint) { r.add("screen_report_size", which, unused) }
func (r *recorder) ManipulateTitleStack(op uint, which uint) {
	r.add("screen_manipulate_title_stack", op, which)
}
func (r *recorder) ReportKeyEncodingFlags() { r.add("screen_report_key_encoding_flags") }
func (r *recorder) SetKeyEncodingFlags(flags uint, how uint) {
	r.add("screen_set_key_encoding_flags", flags, how)
}
func (r *recorder) PushKeyEncodingFlags(flags uint)  { r.add("screen_push_key_encoding_flags", flags) }
func (r *recorder) PopKeyEncodingFlags(count uint)   { r.add("screen_pop_key_encoding_flags", count) }
func (r *recorder) SetMargins(top uint, bottom uint) { r.add("screen_set_margins", top, bottom) }
func (r *recorder) DECSACE(n uint)                   { r.add("screen_decsace", n) }
func (r *recorder) SetBidiDirection(direction uint, flags uint) {
	r.add("screen_set_bidi_direction", direction, flags)
}
func (r *recorder) SetCursorShape(shape uint, end_modifier byte) {
	r.add("screen_set_cursor", shape, end_modifier)
}
func (r *recorder) XTVersion(n uint)     { r.add("screen_xtversion", n) }
func (r *recorder) Scroll(n uint)        { r.add("screen_scroll", n) }
func (r *recorder) ReverseScroll(n uint) { r.add("screen_reverse_scroll", n) }
func (r *recorder) ReverseScrollAndFillFromScrollback(n uint) {
	r.add("screen_reverse_scroll_and_fill_from_scrollback", n)
}
func (r *recorder) ReportModeStatus(mode uint, private bool) {
	r.add("report_mode_status", mode, b2i(private))
}
func (r *recorder) SoftReset() { r.add("screen_soft_reset") }
func (r *recorder) ModifyOtherKeys(level uint, flags uint) {
	r.add("screen_modify_other_keys", level, flags)
}

func b2i(x bool) int {
	if x {
		return 1
	}
	return 0
}

func join_params(params []int32, sep string) string {
	parts := make([]string, len(params))
	for i, p := range params {
		parts[i] = strconv.Itoa(int(p))
	}
	return strings.Join(parts, sep)
}

func sgr_separator(is_group bool) string {
	if is_group {
		return ":"
	}
	return ";"
}

func (r *recorder) SelectGraphicRendition(params []int32, is_group bool) {
	r.add("select_graphic_rendition", join_params(params, sgr_separator(is_group)))
}

func (r *recorder) DECCARA(region Region, params []int32, is_group bool) {
	r.add("deccara", fmt.Sprintf("%d;%d;%d;%d;", region.Top, region.Left, region.Bottom, region.Right)+join_params(params, sgr_separator(is_group)))
}

func (r *recorder) MultiCursor(first int32, params []int32) {
	text := fmt.Sprintf("%d;", first) + join_params(params, ":")
	r.add("screen_multi_cursor", text)
}

func (r *recorder) SetTitle(title []byte) { r.add_if_utf8("set_title", string(title)) }
func (r *recorder) SetIcon(icon []byte)   { r.add_if_utf8("set_icon", string(icon)) }
func (r *recorder) SetColorTableColor(code uint, data []byte) {
	r.add_if_utf8("set_color_table_color", code, string(data))
}
func (r *recorder) ProcessCwdNotification(code uint, data []byte) {
	r.add_if_utf8("process_cwd_notification", code, string(data))
}
func (r *recorder) DesktopNotify(code uint, data []byte) {
	r.add_if_utf8("desktop_notify", code, string(data))
}
func (r *recorder) SetDynamicColor(code uint, data []byte) {
	r.add_if_utf8("set_dynamic_color", code, string(data))
}
func (r *recorder) ColorControl(code uint, data []byte) {
	r.add_if_utf8("color_control", code, string(data))
}
func (r *recorder) ClipboardControl(code int, data []byte) {
	r.add_if_utf8("clipboard_control", code, string(data))
}
func (r *recorder) ShellPromptMarking(data []byte) {
	r.add_if_utf8("shell_prompt_marking", 133, string(data))
}
func (r *recorder) FileTransmission(data []byte) { r.add_if_utf8("file_transmission", string(data)) }
func (r *recorder) PushDynamicColors()           { r.add_if_utf8("screen_push_dynamic_colors") }
func (r *recorder) PopDynamicColors()            { r.add_if_utf8("screen_pop_dynamic_colors") }
func (r *recorder) OscContext(data []byte)       { r.add_if_utf8("osc_context", string(data)) }
func (r *recorder) ProgramStatusReport(data []byte) {
	r.add_if_utf8("program_status_report", string(data))
}
func (r *recorder) ActivationTokenRequest(data []byte) {
	r.add_if_utf8("activation_token_request", string(data))
}

// The fields of OSC 8 are decoded with the invalid UTF-8 replaced, as the
// Python EventDump gets them
func (r *recorder) SetActiveHyperlink(id []byte, url []byte) {
	field := func(x []byte) any {
		if x == nil {
			return nil
		}
		return decode_utf8_replacing(x)
	}
	r.add("set_active_hyperlink", field(id), field(url))
}

// The fields of a command as in the Python EventDump: the fields that are not
// zero, with flags as strings, except for the position of smooth scroll
// commands, for which zero is a valid position. The payload is a field too, it
// has to be UTF-8 as for the strings of the other events.
func (r *recorder) add_command(name string, cmd any, payload []byte) {
	v := reflect.ValueOf(cmd).Elem()
	fields := map[string]any{}
	for i := 0; i < v.NumField(); i++ {
		key := strings.ToLower(v.Type().Field(i).Name)
		switch f := v.Field(i); f.Kind() {
		case reflect.Uint8:
			if f.Uint() != 0 {
				fields[key] = string(rune(f.Uint()))
			}
		case reflect.Uint32:
			if f.Uint() != 0 {
				fields[key] = f.Uint()
			}
		case reflect.Int32:
			keep := f.Int() != 0
			if key == "position" {
				keep = f.Int() != SmoothScrollNoPosition
			}
			if keep {
				fields[key] = f.Int()
			}
		}
	}
	// the Python EventDump leaves out the payload if it is a single NUL, as for the other fields
	if len(payload) > 0 && string(payload) != "\x00" {
		if !utf8.Valid(payload) {
			return
		}
		fields["payload"] = string(payload)
	}
	r.add(name, fields)
}

func (r *recorder) HandleMultiCellCommand(cmd *MultiCellCommand, payload []byte) {
	r.add_command("multicell_command", cmd, payload)
}

func (r *recorder) HandleGraphicsCommand(cmd *GraphicsCommand, payload []byte) {
	r.add_command("graphics_command", cmd, payload)
}

// The fields of glyph_command_as_dict(), all that were parsed
func (r *recorder) HandleGlyphCommand(cmd *GlyphCommand, payload []byte) {
	fields := map[string]any{"verb": string(rune(cmd.Verb)), "fmt": string(cmd.Format), "reply": int(cmd.Reply)}
	if cmd.HasCP {
		fields["cp"] = nil
		if cmd.CPValid {
			fields["cp"] = int(cmd.CP)
		}
	}
	if cmd.HasGrapheme {
		fields["grapheme"] = nil
		if cmd.GraphemeValid {
			fields["grapheme"] = cmd.Grapheme
		}
	}
	if p := cmd.Placement; !cmd.PlacementValid {
		fields["placement_invalid"] = true
	} else {
		if cmd.HasViewBox {
			fields["vb"] = []float64{float64(p.ViewBox[0]), float64(p.ViewBox[1]), float64(p.ViewBox[2]), float64(p.ViewBox[3])}
		}
		fields["fit"] = string(p.Fit)
		fields["align"] = []string{string(p.AlignH), string(p.AlignV)}
	}
	if cmd.HasPayload {
		if !utf8.Valid(payload) {
			return
		}
		fields["payload"] = string(payload)
	}
	r.add("glyph_command", fields)
}

func (r *recorder) HandleDnDCommand(cmd *DnDCommand, payload []byte) {
	r.add_command("dnd_command", cmd, payload)
}

func (r *recorder) HandleSmoothScrollCommand(cmd *SmoothScrollCommand) {
	r.add_command("smooth_scroll_command", cmd, nil)
}

func (r *recorder) RequestCapabilities(kind byte, query []byte) {
	r.add_if_utf8("screen_request_capabilities", int(kind), string(query))
}
func (r *recorder) StartPendingMode() { r.add("screen_start_pending_mode") }
func (r *recorder) StopPendingMode()  { r.add("screen_stop_pending_mode") }

var kitty_dcs_events = map[KittyDCSKind]string{
	KittyDCSCmd: "handle_remote_cmd", KittyDCSOverlayReady: "handle_overlay_ready", KittyDCSKittenResult: "handle_kitten_result",
	KittyDCSPrint: "handle_remote_print", KittyDCSEcho: "handle_remote_echo", KittyDCSSSH: "handle_remote_ssh",
	KittyDCSAsk: "handle_remote_askpass", KittyDCSClone: "handle_remote_clone", KittyDCSEdit: "handle_remote_edit",
	KittyDCSColorScheme: "handle_remote_color_scheme", KittyDCSRestoreCursorAppearance: "handle_restore_cursor_appearance",
}

func (r *recorder) HandleKittyDCS(kind KittyDCSKind, data []byte) {
	r.add_if_utf8(kitty_dcs_events[kind], string(data))
}

var _ Handler = (*recorder)(nil)

// The events the parser dispatches so far
var supported_events = []string{
	"error", "screen_bell", "screen_backspace", "screen_tab", "screen_change_charset", "screen_linefeed", "screen_carriage_return",
	"screen_index", "screen_nel", "screen_reverse_index", "screen_set_tab_stop", "screen_save_cursor", "screen_restore_cursor",
	"screen_normal_keypad_mode", "screen_alternate_keypad_mode", "screen_align", "screen_reset", "screen_designate_charset",
	"screen_insert_characters", "screen_repeat_character", "screen_cursor_up2", "screen_cursor_down", "screen_cursor_forward",
	"screen_cursor_back1", "screen_cursor_down1", "screen_cursor_up1", "screen_cursor_to_column", "screen_cursor_to_line",
	"screen_backtab", "screen_tabn", "screen_cursor_position", "screen_erase_in_display", "screen_erase_in_line",
	"screen_insert_lines", "screen_delete_lines", "screen_delete_characters", "screen_push_colors", "screen_erase_characters",
	"screen_clear_tab_stop", "screen_scroll", "select_graphic_rendition", "deccara", "screen_set_mode", "screen_reset_mode",
	"screen_save_mode", "screen_restore_mode", "screen_save_modes", "screen_restore_modes", "screen_set_margins", "screen_reverse_scroll", "screen_reverse_scroll_and_fill_from_scrollback",
	"screen_modify_other_keys", "screen_pop_colors", "screen_report_color_stack", "screen_reset_tab_stops", "report_device_attributes",
	"report_device_status", "screen_report_size", "screen_manipulate_title_stack", "screen_report_key_encoding_flags",
	"screen_set_key_encoding_flags", "screen_push_key_encoding_flags", "screen_pop_key_encoding_flags", "screen_decsace",
	"screen_set_bidi_direction", "screen_set_cursor", "screen_multi_cursor", "set_title", "set_icon", "set_color_table_color", "process_cwd_notification",
	"set_active_hyperlink", "desktop_notify", "set_dynamic_color", "color_control", "clipboard_control", "shell_prompt_marking",
	"file_transmission", "screen_push_dynamic_colors", "screen_pop_dynamic_colors", "osc_context", "program_status_report",
	"activation_token_request", "screen_xtversion", "report_mode_status", "screen_soft_reset",
	"multicell_command", "dnd_command", "smooth_scroll_command", "graphics_command", "glyph_command",
	"screen_request_capabilities", "screen_start_pending_mode", "screen_stop_pending_mode",
	"handle_remote_cmd", "handle_overlay_ready", "handle_kitten_result", "handle_remote_print", "handle_remote_echo",
	"handle_remote_ssh", "handle_remote_askpass", "handle_remote_clone", "handle_remote_edit", "handle_remote_color_scheme",
	"handle_restore_cursor_appearance",
}

// The messages of the errors the parser reports so far
var supported_error_prefixes = []string{
	"Unknown char after ESC", "Ignoring attempt to", "Unhandled Esc", "Unhandled ESC SP", "Unknown charset",
	"Unhandled charset related escape code", "Invalid character in CSI", "CSI escape code has too many parameters",
	"CSI escape too long", "CSI code", "SGR escape code", "Unknown CSI", "Unknown OSC escape code", "Unknown DCS escape code", "Ignoring OSC", "Ignoring malformed OSC 8",
	"DECSTR escape code", "Escape codes to resize", "Unrecognized APC code", "Ignoring APC escape code", "Unrecognized PM code", "Unrecognized SOS code",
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

// Python decodes with errors="replace", so each maximal subpart of an invalid
// sequence is replaced with one U+FFFD
func decode_utf8_replacing(b []byte) string {
	var sb strings.Builder
	for len(b) > 0 {
		r, sz := utf8.DecodeRune(b)
		if r != utf8.RuneError || sz > 1 {
			sb.WriteRune(r)
			b = b[sz:]
			continue
		}
		// the number of bytes of the longest prefix that can start a valid sequence
		n := 1
		lead := b[0]
		var need int
		lo, hi := byte(0x80), byte(0xbf)
		switch {
		case lead >= 0xc2 && lead <= 0xdf:
			need = 1
		case lead >= 0xe0 && lead <= 0xef:
			need = 2
			if lead == 0xe0 {
				lo = 0xa0
			} else if lead == 0xed {
				hi = 0x9f
			}
		case lead >= 0xf0 && lead <= 0xf4:
			need = 3
			if lead == 0xf0 {
				lo = 0x90
			} else if lead == 0xf4 {
				hi = 0x8f
			}
		}
		for n <= need && n < len(b) && b[n] >= lo && b[n] <= hi {
			n++
			lo, hi = 0x80, 0xbf
		}
		sb.WriteRune(utf8.RuneError)
		b = b[n:]
	}
	return sb.String()
}
