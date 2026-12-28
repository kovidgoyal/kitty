// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/kovidgoyal/kitty/tools/pixelzstd"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// Writing the state of a screen as escape codes, so that a terminal with a new
// screen of the same size that parses them ends up in the same state. This is
// how the daemon catches up a client that attaches to a session. The
// configured colors and options of the terminal are assumed to be those of the
// screen.

func charset_designator(t *[256]rune) byte {
	for _, c := range []byte("0UVA") {
		if translation_table(c) == t {
			return c
		}
	}
	return 'B'
}

type state_writer struct {
	s  *Screen
	sb strings.Builder
	// Whether the lines of the alternate screen are being written
	alt bool
	// The ids that images without one, and their placements, have until they
	// are restored, see assign_temporary_ids()
	temporary_ids           map[*graphics_image]uint32
	temporary_placement_ids map[*image_ref]uint32
	// Images whose data is this large or larger are transmitted blank and filled
	// after everything else, see defers(). Negative to not do that.
	min_deferred_size int
	// The images that are yet to be filled, of the main and alternate screens
	main_deferred, alt_deferred []*graphics_image
	// The b key of the commands that fill images of the screen not in use
	fill_target string
	// The first frames of blank images, by their width, height and channels
	blank_frames map[[3]uint32]frame_transmission
}

// Images with less data than this are not worth transmitting blank first, which
// costs a few hundred bytes per image
const min_deferred_image_size = 4 * 1024

func (w *state_writer) grman() *graphics_manager {
	if w.alt {
		return w.s.alt_grman
	}
	return w.s.main_grman
}

func (w *state_writer) csi(format string, args ...any) {
	w.sb.WriteString("\x1b[")
	fmt.Fprintf(&w.sb, format, args...)
}

func (w *state_writer) osc(format string, args ...any) {
	w.sb.WriteString("\x1b]")
	fmt.Fprintf(&w.sb, format, args...)
	w.sb.WriteString("\x1b\\")
}

func (w *state_writer) private_mode(mode uint, on bool) {
	if on {
		w.csi("?%dh", mode)
	} else {
		w.csi("?%dl", mode)
	}
}

func (w *state_writer) ansi_mode(mode uint, on bool) {
	if on {
		w.csi("%dh", mode)
	} else {
		w.csi("%dl", mode)
	}
}

// The colors set by the program, from those of a new screen, as OSC 21
func (w *state_writer) colors(dynamic DynamicColors, table *[256]uint32, mask *[4]uint64, transparent *[8]TransparentDynamicColor) {
	var fields []string
	for key, id := range osc21_dynamic_colors {
		switch c := dynamic.get(id); c.Type {
		case COLOR_IS_RGB:
			fields = append(fields, key+"="+serialize_color(c.RGB, true))
		case COLOR_IS_SPECIAL:
			fields = append(fields, key+"=")
		}
	}
	for i := range 256 {
		if mask[i/64]&(1<<(i%64)) == 0 {
			continue
		}
		if c := table[i]; c == NULL_COLOR_VALUE || is_generated_color(c) {
			fields = append(fields, fmt.Sprintf("%d=", i))
		} else {
			fields = append(fields, fmt.Sprintf("%d=%s", i, serialize_color(c, true)))
		}
	}
	for i, t := range transparent[:7] {
		if t.IsSet {
			v := serialize_color(t.Color, true)
			if t.Opacity >= 0 {
				v += fmt.Sprintf("@%g", t.Opacity)
			}
			fields = append(fields, fmt.Sprintf("%s%d=%s", transparent_background_color_prefix, i+1, v))
		}
	}
	if len(fields) > 0 {
		w.osc("21;%s", strings.Join(fields, ";"))
	}
}

// The color stack, then the current colors
func (w *state_writer) color_profile() {
	cp := &w.s.ColorProfile
	reset_keys := "foreground;background;selection_background;selection_foreground;cursor;cursor_text;visual_bell"
	for i := range 7 {
		reset_keys += fmt.Sprintf(";%s%d", transparent_background_color_prefix, i+1)
	}
	reset := func() {
		w.osc("104")
		w.osc("21;%s", reset_keys)
	}
	for i := range cp.stack_idx {
		e := &cp.stack[i]
		reset()
		w.colors(e.dynamic_colors, &e.color_table, &e.color_table_mask, &e.transparent_colors)
		w.osc("30001")
	}
	if cp.stack_idx > 0 {
		reset()
	}
	w.colors(cp.Overridden, &cp.ColorTable, &cp.ColorTableMask, &cp.TransparentColors)
}

// The lines of the buffer, from the oldest line of the history, if the main
// screen, with the cursor left after the last cell of the last line. The
// modes that affect drawing must be those of a new screen.
func (w *state_writer) lines(main bool) {
	s := w.s
	// the lines are read with range_line(), of the buffer in use
	original := s.linebuf
	defer func() { s.linebuf = original }()
	if s.linebuf = s.alt_linebuf; main {
		s.linebuf = s.main_linebuf
	}
	first, count := 0, int(s.lines)
	row_cells := s.range_row_cells
	if main {
		hb := s.historybuf
		first = -int(hb.Count())
		count += int(hb.Count())
		row_cells = func(y int) ([]Cell, bool) {
			switch {
			case y < 0:
				return hb.row_cells(uint(-y - 1)), true
			case y < int(s.lines):
				return s.main_linebuf.Line(uint(y)).Cells, true
			}
			return nil, true
		}
	}
	var y int
	a := ANSIState{ExactCells: true, Hyperlinks: s.Hyperlinks, NeighbourRow: func(dy int) ([]Cell, bool) { return row_cells(first + y + dy) }}
	hb := s.historybuf
	ph := ""
	if main {
		ph = s.pager_history_text(true, true)
	}
	if ph != "" {
		// The lines of the pager history are written first, they scroll off
		// the full history into the pager history of the terminal, see
		// push_pager_history() for when the history is not full.
		w.sb.WriteString(pager_history_for_state(ph))
		w.sb.WriteString("\x1b[m\x1b]8;;\x1b\\")
		a.previous_line_continued = !strings.HasSuffix(ph, "\n")
	} else if main && hb.count == hb.ynum && s.range_line_is_continued(first) {
		// The oldest line continues a line that is gone. A line written before
		// it, that it continues, is dropped as it scrolls off the full history.
		w.sb.WriteString(strings.Repeat(" ", int(s.columns)))
		a.previous_line_continued = true
	}
	for y = 0; y < count; y++ {
		line := s.range_line(first + y)
		continued := line.Cells[len(line.Cells)-1].W1.Next_char_was_wrapped() != 0
		a.prev_style = CellStyle{}
		a.Output = a.Output[:0]
		a.placements = w.row_placements(w.grman(), first+y)
		a.bidi_row_start(line)
		a.WriteLine(line, 0, uint(len(line.Cells)), 0, true)
		a.bidi_row_end(continued && y+1 < count)
		// The controls of a paragraph that starts in the next line are written
		// before its text, which must be done with the cursor in that line
		bidi_starts_below := continued && y+1 < count && a.bidi_open == 0 && s.range_line(first+y+1).Attrs.Bidi_stamp() != 0
		if len(a.Output) > 0 {
			w.sb.WriteString("\x1b[m")
		}
		w.sb.WriteString(string(a.Output))
		if continued && y+1 < count {
			// The rows the wrapping char passed over that have nothing of
			// their own are not written, the cursor is moved back to the
			// others
			if n := w.blank_wrapped_cell(first+y, first+count, bidi_starts_below); n > 1 {
				j := 1
				for j < n && len(w.row_placements(w.grman(), first+y+j)) == 0 && !has_own_content(line, s.range_line(first+y+j), j) {
					j++
				}
				if j < n {
					w.csi("%dA", n-j)
				}
				y += j - 1
			}
		} else if y+1 < count {
			w.sb.WriteString("\r\n")
		}
	}
	if a.active_hyperlink_id != 0 {
		w.osc("8;;")
	}
	if a.bidi_open != 0 {
		a.Output = a.Output[:0]
		a.bidi_close()
		w.sb.WriteString(string(a.Output))
	}
	if ph != "" && hb.count < hb.ynum {
		w.push_pager_history(hb.ynum - hb.count)
	}
}

// The history is not full, as after the screen was made wider, which joins
// wrapped lines, so the lines of the pager history that were written before
// it are still in the history of the terminal. They are pushed into its pager
// history by filling the history with n more lines, by scrolling the screen up
// from its last row, the cursor being in it, then the n lines are taken back,
// with CSI + T, see docs/unscroll.rst, which puts the newest lines of the
// history back on the screen. The rows below them that are pushed off the
// screen are blank, those that scrolled the lines of the screen into the
// history.
func (w *state_writer) push_pager_history(n uint) {
	w.sb.WriteString("\r\x1b[m")
	w.sb.WriteString(strings.Repeat("\n", int(n)))
	w.csi("%d+T", n)
}

// The text of the pager history, with the \r at the end of every row, as
// written for a new screen, without the part of a row it starts with. The
// mark at the start of a row that continues the one above is moved to its
// end, as the cursor is on the row above until the text of the row is written.
func pager_history_for_state(ph string) string {
	if !strings.HasPrefix(ph, "\x1b[m") {
		// Only its last bytes are kept, so it starts in the middle of a row,
		// possibly of an escape code, which would be drawn as text. Every row
		// starts with SGR reset, see pager_history.push().
		_, ph, _ = strings.Cut(ph, "\r")
		ph = strings.TrimPrefix(ph, "\n")
	}
	var sb strings.Builder
	sb.Grow(len(ph) + strings.Count(ph, "\n"))
	for i, line := range strings.Split(ph, "\n") {
		if i > 0 {
			sb.WriteString("\r\n")
		}
		for j, row := range strings.Split(line, "\r") {
			if j > 0 {
				if rest, found := strings.CutPrefix(row, "\x1b[m"); found {
					for _, mark := range []string{"\x1b]133;A\x1b\\", "\x1b]133;A;k=s\x1b\\", "\x1b]133;C\x1b\\"} {
						if text, found := strings.CutPrefix(rest, mark); found {
							row = "\x1b[m" + text + mark
							break
						}
					}
				}
			}
			sb.WriteString(row)
		}
	}
	return sb.String()
}

// Whether the cell at x of the row n rows below line is part of a char of that
// line or of the rows above it
func continues_from(line, below Line, x, n int) bool {
	c := &below.Cells[x]
	return c.W2.Is_multicell() != 0 && int(c.W2.Y()) >= n && line.Cells[x].continues_multicell_char(c, c.W2.Y()-uint8(n))
}

// Whether the row n rows below line has anything other than that
func has_own_content(line, below Line, n int) bool {
	if below.Attrs.Prompt_kind() != 0 {
		return true
	}
	for x := range below.Cells {
		if !continues_from(line, below, x, n) && (!below.Cells[x].is_blank() || *below.Style(uint(x)) != (CellStyle{})) {
			return true
		}
	}
	return false
}

// A line that continues on the next one and ends with a blank cell is wrapped
// by the text of the next line, when its first char does not fit in the blank
// cells, otherwise by a wide char that does not fit in the last one, which is
// then erased from where it wrapped to. In the latter case, returns the number
// of rows the cursor moved down by, zero otherwise. y is the row of the line and
// end the one after the last row. With move_first the cursor is moved to the next
// line even when its first char would wrap the line.
func (w *state_writer) blank_wrapped_cell(y, end int, move_first bool) int {
	line, next := w.s.range_line(y), w.s.range_line(y+1)
	x := uint(len(line.Cells)) - 1
	c := &line.Cells[x]
	if !c.is_blank() {
		return 0
	}
	// whether the next line starts with cells that are drawn, rather than lower rows of a char of this line
	if first := &next.Cells[0]; first.W2.Is_multicell() != 0 && (first.W2.Y() == 0 || !line.Cells[0].continues_multicell_char(first, first.W2.Y()-1)) {
		blank := x
		for blank > 0 && line.Cells[blank-1].is_blank() {
			blank--
		}
		if _, width := multicell_char_columns(next.Cells, 0); width > x+1-blank && !move_first {
			w.csi("%dG", blank+1)
			return 0
		}
	}
	w.csi("%dG", x+1)
	w.cell_style(line, x)
	// The wide char goes to the first row with room for it, marking those
	// before it as wrapped
	n := 0
	for i := 1; n == 0 && y+i < end && w.s.range_line(y + i - 1).Cells[x].W1.Next_char_was_wrapped() != 0; i++ {
		below := w.s.range_line(y + i)
		for col := 0; col < int(x); col++ {
			if !continues_from(line, below, col, i) && !continues_from(line, below, col+1, i) {
				n = i
				break
			}
		}
	}
	text := w.s.text_of_cell(&next.Cells[0])
	if n == 0 || (next.Cells[0].W2.Is_multicell() != 0 && next.Cells[0].W2.Y() != 0 && !continues_from(line, next, 0, 1)) || (len(text) > 0 && 0x1f1e6 <= text[0] && text[0] <= 0x1f1ff) {
		w.sb.WriteString(" \x1b[m")
		return 0
	}
	w.sb.WriteString("\x1b[X\x1b[m\u4e16\x1b[2D\x1b[2X\r")
	return n
}

// The style of the cell, then its text
func (w *state_writer) cell_style(line Line, x uint) {
	if sgr := style_as_sgr(line.Style(x), &CellStyle{}); sgr != "" {
		w.csi("0;%sm", sgr)
	} else {
		w.csi("0m")
	}
}

func (w *state_writer) cell(line Line, x uint) {
	w.cell_style(line, x)
	w.hyperlink(line.Cells[x].W1.Hyperlink_id())
	w.sb.WriteString(string(w.s.text_of_cell(&line.Cells[x])))
}

func (w *state_writer) hyperlink(hid uint16) {
	if hid == 0 {
		w.osc("8;;")
		return
	}
	key := w.s.Hyperlinks.Get(hid, false)
	if id, url, found := strings.Cut(key, ":"); found {
		if id != "" {
			w.osc("8;id=%s;%s", id, url)
		} else {
			w.osc("8;;%s", url)
		}
	}
}

// Whether the cursor c, waiting to wrap, is put there by restoring the saved
// cursor, which is at the same place, rather than by drawing, which would
// forget that the line continues
func (s *Screen) restores_pending_wrap(c *Cursor) bool {
	sp, lb := &s.main_savepoint, s.main_linebuf
	if !s.IsMainLineBuf() {
		sp, lb = &s.alt_savepoint, s.alt_linebuf
	}
	return c.X >= s.columns && sp.valid && sp.cursor.X >= s.columns && sp.cursor.Y == c.Y && sp.DECOM == s.Modes.DECOM &&
		lb.Line(min(c.Y, s.lines-1)).Cells[s.columns-1].W1.Next_char_was_wrapped() != 0
}

// Move the cursor to c, with its style and shape. top is the top margin, when
// the cursor is positioned relative to it. A cursor after the last column,
// waiting to wrap, is put there by drawing the last cell again, which needs
// the modes that affect drawing to be those of a new screen. If that cell is
// blank a space is drawn, as erasing it would move the cursor. Drawing forgets
// that the line continues, so the saved cursor, which was written before the
// lines, is restored instead when possible.
func (w *state_writer) cursor(c *Cursor, lb *LineBuf, top uint) {
	if w.s.restores_pending_wrap(c) {
		w.sb.WriteString("\x1b8")
		// restoring also restored these modes, which are otherwise written
		// only when they are not those of a new screen
		w.private_mode(7, w.s.Modes.DECAWM)
		w.private_mode(5, w.s.Modes.DECSCNM)
	} else if c.X >= w.s.columns {
		y := min(c.Y, w.s.lines-1)
		line := lb.Line(y)
		x, _ := multicell_char_columns(line.Cells, w.s.columns-1)
		w.csi("%d;%dH", c.Y-top+1, x+1)
		if cell := &line.Cells[x]; !cell.HasText() && cell.W2.Is_multicell() == 0 {
			w.cell_style(line, x)
			w.sb.WriteByte(' ')
		} else if cell.W2.Is_multicell() != 0 {
			// Drawing the cells of a multicell char over themselves changes nothing
			w.cell_style(line, x)
			w.hyperlink(cell.W1.Hyperlink_id())
			a := ANSIState{NeighbourRow: func(dy int) ([]Cell, bool) {
				if row := int(y) + dy; 0 <= row && row < int(w.s.lines) {
					return lb.Line(uint(row)).Cells, true
				}
				return nil, true
			}}
			a.text_in_cell(line, x, false)
			a.close_multicell()
			w.sb.WriteString(string(a.Output))
		} else {
			w.cell(line, x)
		}
		w.osc("8;;")
	} else {
		w.csi("%d;%dH", c.Y-top+1, c.X+1)
	}
	w.cursor_style(c)
}

func (w *state_writer) cursor_style(c *Cursor) {
	if sgr := style_as_sgr(&c.Style, &CellStyle{}); sgr != "" {
		w.csi("0;%sm", sgr)
	} else {
		w.csi("0m")
	}
	// the hollow shape cannot be set by a program
	w.csi("%d q", []uint{0, 1, 5, 3, 1}[c.Shape])
	w.private_mode(12, !c.NonBlinking)
}

func (w *state_writer) charsets(cs *charset_state) {
	fmt.Fprintf(&w.sb, "\x1b(%c\x1b)%c", charset_designator(cs.zero), charset_designator(cs.one))
	if cs.current_num == 1 {
		w.sb.WriteByte(0x0e)
	} else {
		w.sb.WriteByte(0x0f)
	}
}

// The savepoint of a screen, before its lines are written, as the cursor is put
// after the last column by drawing in it, which would forget that a line continues.
// The cursor is left at the top of the screen, which stays blank.
func (w *state_writer) savepoint(sp *savepoint) {
	if !sp.valid {
		return
	}
	w.private_mode(6, sp.DECOM)
	w.private_mode(5, sp.DECSCNM)
	// DECOM homes the cursor, the margins are those of a new screen
	if sp.cursor.X >= w.s.columns {
		w.csi("%d;%dH ", sp.cursor.Y+1, w.s.columns)
	} else {
		w.csi("%d;%dH", sp.cursor.Y+1, sp.cursor.X+1)
	}
	w.cursor_style(&sp.cursor)
	w.private_mode(7, sp.DECAWM)
	w.charsets(&sp.charset)
	w.sb.WriteString("\x1b7")
	w.private_mode(6, false)
	w.private_mode(7, true)
	w.private_mode(5, false)
	w.charsets(&charset_state{})
	w.csi("0m")
	if sp.cursor.X >= w.s.columns {
		w.csi("%d;%dH\x1b[X", sp.cursor.Y+1, w.s.columns)
	}
	w.csi("H")
}

// The modes that are saved by XTSAVE, other than those that move the cursor
// or erase the screen, written when they differ from those of a new screen,
// or all of them if all.
func (w *state_writer) modes(m *ScreenModes, all bool) {
	for _, x := range []struct {
		mode    uint
		private bool
		on, def bool
	}{
		{4, false, m.IRM, false}, {20, false, m.LNM, false}, {8, false, m.BDSM, false},
		{1, true, m.DECCKM, false}, {5, true, m.DECSCNM, false}, {7, true, m.DECAWM, true}, {8, true, m.DECARM, true},
		{25, true, m.DECTCEM, true}, {1004, true, m.FOCUS_TRACKING, false}, {2004, true, m.BRACKETED_PASTE, false},
		{2031, true, m.COLOR_PREFERENCE_NOTIFICATION, false}, {2048, true, m.INBAND_RESIZE_NOTIFICATION, false},
		{2501, true, m.BIDI_AUTODETECT, false}, {5522, true, m.PASTE_EVENTS, false}, {5523, true, m.DETAILED_MOUSE_EVENTS, false},
		{19997, true, m.HANDLE_TERMIOS_SIGNALS, false}, {737769, true, m.IME_INPUT, true},
	} {
		if all || x.on != x.def {
			if x.private {
				w.private_mode(x.mode, x.on)
			} else {
				w.ansi_mode(x.mode, x.on)
			}
		}
	}
	tracking := map[MouseTrackingMode]uint{BUTTON_MODE: 1000, MOTION_MODE: 1002, ANY_MODE: 1003}
	if mode, ok := tracking[m.MouseTrackingMode]; ok {
		w.private_mode(mode, true)
	} else if all {
		w.private_mode(1000, false)
	}
	protocols := map[MouseTrackingProtocol]uint{UTF8_PROTOCOL: 1005, SGR_PROTOCOL: 1006, URXVT_PROTOCOL: 1015, SGR_PIXEL_PROTOCOL: 1016}
	if mode, ok := protocols[m.MouseTrackingProtocol]; ok {
		w.private_mode(mode, true)
	} else if all {
		w.private_mode(1006, false)
	}
}

func (w *state_writer) bidi_direction(rtl bool) {
	if rtl {
		w.csi("2 k")
	} else {
		w.csi("0 k")
	}
}

func (w *state_writer) pointer_shapes(ps *pointer_shape_stack) {
	for i, shape := range ps.shapes[:ps.count] {
		name := ""
		if shape > 0 {
			name = pointer_shape_css_names[shape-1]
		}
		if i == 0 {
			w.osc("22;=%s", name)
		} else if name != "" {
			// an empty name cannot be pushed
			w.osc("22;>%s", name)
		}
	}
}

func (w *state_writer) tabstops(stops []bool) {
	w.csi("3g")
	for x, on := range stops {
		if on {
			w.csi("1;%dH\x1bH", x+1)
		}
	}
}

// The stack of keyboard flags, the slots in use have 0x80 set, from the bottom
func (w *state_writer) key_flags(flags *[8]uint8) {
	for i, f := range flags {
		switch {
		case f&0x80 == 0:
			return
		case i == 0:
			w.csi("=%d;1u", f&0x7f)
		default:
			w.csi(">%du", f&0x7f)
		}
	}
}

// A graphics command without data
func (w *state_writer) graphics(keys string) { graphics(&w.sb, keys+w.fill_target) }

func graphics(sb *strings.Builder, keys string) { fmt.Fprintf(sb, "\x1b_G%s,q=2\x1b\\", keys) }

// A graphics command with the payload, in chunks
func graphics_in_chunks(sb *strings.Builder, keys string, payload []byte) {
	enc := base64.StdEncoding.EncodeToString(payload)
	for first := true; first || enc != ""; first = false {
		chunk := enc[:min(len(enc), 4096)]
		enc = enc[len(chunk):]
		more := 0
		if enc != "" {
			more = 1
		}
		switch {
		case first:
			fmt.Fprintf(sb, "\x1b_G%s,q=2,m=%d;%s\x1b\\", keys, more, chunk)
		case strings.HasPrefix(keys, "a=f,"):
			fmt.Fprintf(sb, "\x1b_G%s,q=2,m=%d;%s\x1b\\", frame_chunk_keys(keys), more, chunk)
		default:
			fmt.Fprintf(sb, "\x1b_Gm=%d;%s\x1b\\", more, chunk)
		}
	}
}

// The keys that every chunk of a frame must have, from those of the first one
func frame_chunk_keys(keys string) string {
	ans := "a=f"
	for key := range strings.SplitSeq(keys, ",") {
		if strings.HasPrefix(key, "b=") {
			ans += "," + key
		}
	}
	return ans
}

// The data of a frame of an image as it is sent: the pixels, or what they were
// received as, see cached_image_data. The data is not to be changed.
type frame_transmission struct {
	format   uint32
	encoding image_encoding
	data     []byte
	// The number of pixels in a row, needed to compress pixels
	width uint32
}

// The pixels of t, which must be raw, compressed if that makes them smaller
func (t frame_transmission) compressed() frame_transmission {
	if data, o, ok := pixelzstd.Compress(t.data, int(t.width), int(t.format/8), pixelzstd.Default); ok {
		t.data, t.encoding = data, image_zstd
		if o == pixelzstd.Planar {
			t.encoding = image_zstd_planar
		}
	}
	return t
}

// A graphics command with the data of the frame, keys must not have the f key
func (t frame_transmission) write(sb *strings.Builder, keys string) {
	keys = fmt.Sprintf("%s,f=%d", keys, t.format)
	// a terminal refuses compressed data that is much larger than the pixels, so it is only used when smaller
	if t.encoding == image_raw {
		t = t.compressed()
	}
	switch t.encoding {
	case image_zlib:
		keys += ",o=z"
	case image_zstd:
		keys += ",o=s"
	case image_zstd_planar:
		keys += ",o=p"
	}
	graphics_in_chunks(sb, keys, t.data)
}

// The data of the whole of the frame f of img, false if it could not be read
func (self *graphics_manager) whole_frame(img *graphics_image, f *graphics_frame) (ans frame_transmission, ok bool) {
	if f.base_frame_id == 0 && f.x == 0 && f.y == 0 && f.width == img.width && f.height == img.height {
		return self.frame_data(img, f)
	}
	data, format := self.frame_pixels(img, f)
	return frame_transmission{format: format, data: data, width: img.width}, data != nil
}

// The data of the frame f of img, which can be only a part of the image that is
// drawn over another frame or a background, false if there is none
func (self *graphics_manager) frame_data(img *graphics_image, f *graphics_frame) (ans frame_transmission, ok bool) {
	d, found := self.cache[image_and_frame{img.internal_id, f.id}]
	if !found {
		return ans, false
	}
	return frame_transmission{format: stored_format(img, f, d), encoding: d.encoding, data: d.data, width: f.width}, true
}

// The format of the data d of the frame f of img
func stored_format(img *graphics_image, f *graphics_frame, d cached_image_data) uint32 {
	switch {
	case d.encoding == image_png:
		return graphics_format_png
	case img.indexed_px_sz != 0:
		return uint32(img.indexed_px_sz) * 8
	case f.is_opaque:
		return graphics_format_rgb
	}
	return graphics_format_rgba
}

// Whether the image has no id or number, and placements that can show it. One
// with virtual placements is left out, as a=u would refuse to remove its id.
func is_placed_anonymous_image(img *graphics_image) bool {
	return img.client_id == 0 && img.client_number == 0 && img.root_frame_data_loaded &&
		!slices.ContainsFunc(img.refs, func(ref *image_ref) bool { return ref.is_virtual_ref }) &&
		slices.ContainsFunc(img.refs, func(ref *image_ref) bool { return ref.virtual_ref_id == 0 })
}

// An image without an id or number is recreated by the a=T command that places
// it, unless that cannot create all of it, as for one whose id was removed with
// a=u
func needs_temporary_id(img *graphics_image, parents map[uint64]bool) bool {
	if !is_placed_anonymous_image(img) {
		return false
	}
	placements := 0
	for _, ref := range img.refs {
		if ref.virtual_ref_id == 0 {
			placements++
		}
	}
	return placements > 1 || len(img.extra_frames) > 0 || img.root_frame.gap > 0 || img.animation_state != animation_stopped ||
		img.max_loops > 0 || parents[img.internal_id]
}

// Give the images that need them ids, from the largest one down, and their
// placements placement ids, so that relative placements can refer to them. They
// are removed with a=u by remove_temporary_ids().
func (w *state_writer) assign_temporary_ids(gm *graphics_manager) {
	id := uint32(math.MaxUint32)
	// the images that placements are relative to
	parents := map[uint64]bool{}
	for _, img := range gm.images {
		for _, ref := range img.refs {
			if ref.parent.img != 0 {
				parents[ref.parent.img] = true
			}
		}
	}
	for _, img := range gm.images {
		// a blank image can only be filled if it can be referred to
		if !needs_temporary_id(img, parents) && !(w.defers(gm, img) && is_placed_anonymous_image(img)) {
			continue
		}
		for gm.img_by_client_id(id) != nil {
			id--
		}
		if w.temporary_ids == nil {
			w.temporary_ids, w.temporary_placement_ids = map[*graphics_image]uint32{}, map[*image_ref]uint32{}
		}
		w.temporary_ids[img] = id
		id--
		for i, ref := range img.refs {
			w.temporary_placement_ids[ref] = uint32(i) + 1
		}
	}
}

// Those of the images that are yet to be filled are removed once they are, see fill()
func (w *state_writer) remove_temporary_ids(gm *graphics_manager) {
	for _, img := range gm.images {
		if id, found := w.temporary_ids[img]; found && !w.defers(gm, img) {
			w.graphics(fmt.Sprintf("a=u,i=%d", id))
		}
	}
}

// The id that the image is referred to with, zero if there is none
func (w *state_writer) image_id(img *graphics_image) uint32 {
	if img.client_id != 0 {
		return img.client_id
	}
	return w.temporary_ids[img]
}

func (w *state_writer) placement_id(ref *image_ref) uint32 {
	if ref.client_id != 0 {
		return ref.client_id
	}
	return w.temporary_placement_ids[ref]
}

// The keys of a transmission of the image, with its id, or its number, as
// both cannot be given. The id of an image with a number is the one the
// terminal gave it, see free_ids_below().
func image_keys(img *graphics_image, id uint32) string {
	k := fmt.Sprintf("s=%d,v=%d", img.width, img.height)
	if img.client_number != 0 {
		k += fmt.Sprintf(",I=%d", img.client_number)
	} else if id != 0 {
		k += fmt.Sprintf(",i=%d", id)
	}
	return k
}

// The ids that the images transmitted so far have, and those of the
// placeholder images that are transmitted to take ids, see free_ids_below()
type image_ids struct {
	used         map[uint32]bool
	placeholders []uint32
}

// An image transmitted with a number gets the smallest id that is free, see
// get_free_client_id(), so the free ids below its id are taken by placeholder
// images, which are deleted once all images are transmitted
func (w *state_writer) free_ids_below(ids *image_ids, id uint32) {
	if i := slices.Index(ids.placeholders, id); i > -1 {
		// taken for an image with a larger id, that was transmitted before
		w.graphics(fmt.Sprintf("a=d,d=I,i=%d", id))
		ids.placeholders = slices.Delete(ids.placeholders, i, i+1)
		delete(ids.used, id)
	}
	for x := uint32(1); x < id; x++ {
		if !ids.used[x] {
			fmt.Fprintf(&w.sb, "\x1b_Ga=t,f=24,s=1,v=1,i=%d,q=2;AAAA\x1b\\", x)
			ids.used[x] = true
			ids.placeholders = append(ids.placeholders, x)
		}
	}
}

// The a=f command that adds the frame at index i of the extra frames of img,
// as it is stored, so that only what differs from the frame it is drawn over is
// sent. A frame whose base does not precede it, which the commands cannot
// create, is sent whole, as are those not drawn over another frame, unless
// changes is not nil and sending only what changed is smaller.
func (w *state_writer) frame(gm *graphics_manager, img *graphics_image, i int, changes *frame_changes) {
	f := &img.extra_frames[i]
	base := uint32(0) // the number of the frame it is drawn over
	if f.base_frame_id != 0 {
		if img.root_frame.id == f.base_frame_id {
			base = 1
		} else if j := slices.IndexFunc(img.extra_frames[:i], func(x graphics_frame) bool { return x.id == f.base_frame_id }); j > -1 {
			base = uint32(j) + 2
		}
	}
	var t frame_transmission
	var ok bool
	keys := fmt.Sprintf("a=f,i=%d,z=%d", w.image_id(img), gap_key(f.gap)) + w.fill_target
	if f.base_frame_id != 0 && base == 0 {
		t, ok = gm.whole_frame(img, f)
		keys += fmt.Sprintf(",s=%d,v=%d,X=1", img.width, img.height)
	} else {
		t, ok = gm.frame_data(img, f)
		keys += fmt.Sprintf(",s=%d,v=%d", f.width, f.height)
		for _, k := range []struct {
			key   byte
			value uint32
		}{{'x', f.x}, {'y', f.y}, {'c', base}, {'Y', f.bgcolor}} {
			if k.value != 0 {
				keys += fmt.Sprintf(",%c=%d", k.key, k.value)
			}
		}
		if !f.alpha_blend {
			keys += ",X=1" // replace the pixels of the base rather than blend with them
		}
	}
	if ok && (base != 0 || changes == nil || !changes.write(w, gm, img, i, t)) {
		t.write(&w.sb, keys)
	}
}

// The pixels of the frames that the changes of later frames are relative to,
// those of the first frame and of the last one that was compared
type frame_changes struct {
	first, last coalesced_frame_data
	// The number of the last frame, zero if there is none
	last_number uint32
}

// Add the frame at index i of the extra frames of img, which is not drawn over
// another one, as the rectangle that differs from the first or the previous
// frame, false if that is not smaller than whole. As a change to a frame changes
// the frames drawn over it, it is then edited, without changing its pixels,
// which makes it independent again. a=c can do that too, but not for the screen
// that is not in use.
func (c *frame_changes) write(w *state_writer, gm *graphics_manager, img *graphics_image, i int, whole frame_transmission) bool {
	number := uint32(i) + 2
	cur := gm.get_coalesced_frame_data(img, &img.extra_frames[i])
	bpp := int(px_size(cur.is_opaque))
	width, height := int(img.width), int(img.height)
	size := width * height * bpp
	if len(cur.buf) < size {
		return false
	}
	if c.first.buf == nil {
		c.first = gm.get_coalesced_frame_data(img, &img.root_frame)
	}
	previous := c.first
	if number > 2 {
		if c.last_number != number-1 {
			c.last, c.last_number = gm.get_coalesced_frame_data(img, &img.extra_frames[i-1]), number-1
		}
		previous = c.last
	}
	var base uint32
	var x, y, rw, rh int
	// the previous frame is preferred when both are as good
	for _, b := range []struct {
		number uint32
		data   coalesced_frame_data
	}{{number - 1, previous}, {1, c.first}} {
		// a frame has the format of the one it is drawn over
		if b.data.is_opaque != cur.is_opaque || len(b.data.buf) < size {
			continue
		}
		bx, by, bw, bh := changed_rect(b.data.buf[:size], cur.buf[:size], width, height, bpp)
		if base == 0 || bw*bh < rw*rh {
			base, x, y, rw, rh = b.number, bx, by, bw, bh
		}
	}
	c.last, c.last_number = cur, number
	if base == 0 || rw*rh == width*height {
		return false
	}
	pixels := make([]byte, 0, rw*rh*bpp)
	for row := y; row < y+rh; row++ {
		start := (row*width + x) * bpp
		pixels = append(pixels, cur.buf[start:start+rw*bpp]...)
	}
	delta := frame_transmission{format: uint32(bpp) * 8, data: pixels, width: uint32(rw)}.compressed()
	if whole.encoding == image_raw {
		whole = whole.compressed()
	}
	// the edit that follows the delta takes less than 128 bytes
	if len(delta.data)+128 >= len(whole.data) {
		return false
	}
	id := w.image_id(img)
	delta.write(&w.sb, fmt.Sprintf("a=f,i=%d,z=%d,s=%d,v=%d,x=%d,y=%d,c=%d,X=1", id, gap_key(img.extra_frames[i].gap), rw, rh, x, y, base)+w.fill_target)
	// the first pixel, which the frame already has
	edit := frame_transmission{format: delta.format, data: cur.buf[:bpp], width: 1}
	edit.write(&w.sb, fmt.Sprintf("a=f,i=%d,r=%d,s=1,v=1,X=1", id, number)+w.fill_target)
	return true
}

// The smallest rectangle outside which the pixels of a and b are the same, one
// pixel if they are all the same, as a frame cannot be empty
func changed_rect(a, b []byte, width, height, bpp int) (x, y, w, h int) {
	stride := width * bpp
	same_row := func(row int) bool { return bytes.Equal(a[row*stride:(row+1)*stride], b[row*stride:(row+1)*stride]) }
	top, bottom := 0, height-1
	for top < height && same_row(top) {
		top++
	}
	if top == height {
		return 0, 0, 1, 1
	}
	for same_row(bottom) {
		bottom--
	}
	// the range of the bytes of a row that differ
	left, right := stride, 0
	for row := top; row <= bottom; row++ {
		ra, rb := a[row*stride:(row+1)*stride], b[row*stride:(row+1)*stride]
		if !bytes.Equal(ra[:left], rb[:left]) {
			i := 0
			for ra[i] == rb[i] {
				i++
			}
			left = i
		}
		if !bytes.Equal(ra[right:], rb[right:]) {
			i := stride
			for ra[i-1] == rb[i-1] {
				i--
			}
			right = i
		}
	}
	x = left / bpp
	return x, top, (right+bpp-1)/bpp - x, bottom - top + 1
}

// The images of the screen in use and their frames, and its placements that
// are not at a position on the screen. An image without an id or number, that
// is not given a temporary one, cannot be referred to, it is transmitted with
// its placement, see put().
func (w *state_writer) images(gm *graphics_manager) {
	w.assign_temporary_ids(gm)
	ids := image_ids{used: map[uint32]bool{}}
	for _, img := range gm.images {
		id := w.image_id(img)
		if !img.root_frame_data_loaded || (id == 0 && img.client_number == 0) {
			continue
		}
		defers := w.defers(gm, img)
		var root frame_transmission
		var ok bool
		if defers {
			root, ok = w.blank_frame(img), true
		} else {
			root, ok = gm.whole_frame(img, &img.root_frame)
		}
		if !ok {
			continue
		}
		if img.client_number != 0 {
			w.free_ids_below(&ids, id)
		} else if i := slices.Index(ids.placeholders, id); i > -1 {
			// the image replaces the placeholder that has its id
			ids.placeholders = slices.Delete(ids.placeholders, i, i+1)
		}
		ids.used[id] = true
		root.write(&w.sb, "a=t,"+image_keys(img, id))
		switch {
		case !defers:
			w.frames_and_animation(gm, img)
		case w.alt:
			w.alt_deferred = append(w.alt_deferred, img)
		default:
			w.main_deferred = append(w.main_deferred, img)
		}
		for _, ref := range img.refs {
			if ref.is_virtual_ref {
				w.graphics(fmt.Sprintf("a=p,i=%d,U=1,%s", id, w.ref_keys(img, ref)))
			}
		}
	}
	for _, id := range ids.placeholders {
		w.graphics(fmt.Sprintf("a=d,d=I,i=%d", id))
	}
}

// The frames of the image after the first one, and its animation
func (w *state_writer) frames_and_animation(gm *graphics_manager, img *graphics_image) {
	id := w.image_id(img)
	// Sending changes needs the frames to be decoded and compared, which is
	// worth it for a client that attaches, not for a daemon upgrade
	var changes *frame_changes
	if w.min_deferred_size >= 0 && img.indexed_px_sz == 0 {
		changes = &frame_changes{}
	}
	for i := range img.extra_frames {
		w.frame(gm, img, i, changes)
	}
	// the first frame has no gap unless it is set
	if img.root_frame.gap > 0 {
		w.graphics(fmt.Sprintf("a=a,i=%d,r=1,z=%d", id, gap_key(img.root_frame.gap)))
	}
	// an image with only one frame can be waiting for more
	if len(img.extra_frames) > 0 || img.animation_state != animation_stopped || img.max_loops > 0 {
		w.graphics(fmt.Sprintf("a=a,i=%d,c=%d,v=%d,s=%d", id, img.current_frame_index+1, img.max_loops+1, []int{1, 2, 3}[img.animation_state]))
	}
}

// Whether the image of the screen being written is transmitted blank and filled
// later
func (w *state_writer) defers(gm *graphics_manager, img *graphics_image) bool {
	// a=f does not support indexed colors
	if w.min_deferred_size < 0 || img.indexed_px_sz != 0 || !img.root_frame_data_loaded {
		return false
	}
	size := 0
	for i := -1; i < len(img.extra_frames); i++ {
		f := &img.root_frame
		if i >= 0 {
			f = &img.extra_frames[i]
		}
		size += len(gm.cache[image_and_frame{img.internal_id, f.id}].data)
	}
	return size >= w.min_deferred_size && gm.has_frame_data(img, &img.root_frame)
}

// A fully transparent, or black for an opaque image, first frame for the image,
// which compresses to almost nothing
func (w *state_writer) blank_frame(img *graphics_image) frame_transmission {
	channels := uint32(4)
	if img.root_frame.is_opaque {
		channels = 3
	}
	key := [3]uint32{img.width, img.height, channels}
	if ans, found := w.blank_frames[key]; found {
		return ans
	}
	pixels := make([]byte, int(img.width)*int(img.height)*int(channels))
	ans := frame_transmission{format: channels * 8, data: pixels, width: img.width}.compressed()
	// a copy, as the buffer of the compressor can be much larger than the data
	ans.data = bytes.Clone(ans.data)
	if w.blank_frames == nil {
		w.blank_frames = map[[3]uint32]frame_transmission{}
	}
	w.blank_frames[key] = ans
	return ans
}

// How soon a blank image is to be filled, smaller is sooner: those on the
// screen, then those in the history, newest first, then those without placements
func fill_priority(gm *graphics_manager, img *graphics_image) int64 {
	ans := int64(math.MaxInt64)
	for _, ref := range img.refs {
		if ref.is_virtual_ref {
			return 0 // the text that shows it can be anywhere
		}
		// relative placements are not shown where they were made
		if row, _, ok := gm.position_of_placement(ref); ok {
			ans = min(ans, max(0, 1-int64(row)-int64(ref.effective_num_rows)))
		}
	}
	return ans
}

// The data of the blank images, in the order they are to be filled. Extra frames
// can be drawn over the first one, so they come after it. target is the b key
// for the images of the screen not in use, otherwise empty.
func (w *state_writer) fill(gm *graphics_manager, images []*graphics_image, target string) {
	w.fill_target = target
	defer func() { w.fill_target = "" }()
	slices.SortStableFunc(images, func(a, b *graphics_image) int { return cmp.Compare(fill_priority(gm, a), fill_priority(gm, b)) })
	for _, img := range images {
		id := w.image_id(img)
		if root, ok := gm.whole_frame(img, &img.root_frame); ok {
			root.write(&w.sb, fmt.Sprintf("a=f,i=%d,r=1,X=1,s=%d,v=%d", id, img.width, img.height)+target)
		}
		w.frames_and_animation(gm, img)
		if _, found := w.temporary_ids[img]; found {
			w.graphics(fmt.Sprintf("a=u,i=%d", id))
		}
	}
}

// The z key that gives a frame the gap, zero means the default gap, so
// frames with no gap need a negative value
func gap_key(gap uint32) int32 {
	if gap == 0 {
		return -1
	}
	return int32(gap)
}

// The k key of a put command that creates a placement like ref
func (ref *image_ref) sampling_key() string {
	if ref.sampling_mode != uint8(sampling_linear) {
		return fmt.Sprintf(",k=%d", ref.sampling_mode)
	}
	return ""
}

func (w *state_writer) ref_keys(img *graphics_image, ref *image_ref) string {
	num_cols, num_rows := img.size_in_cells_to_place_at(ref, w.s.cell_pixel_size())
	k := fmt.Sprintf("x=%d,y=%d,w=%d,h=%d,X=%d,Y=%d,c=%d,r=%d,z=%d,C=1", int(ref.src_x), int(ref.src_y), int(ref.src_width), int(ref.src_height),
		ref.cell_x_offset, ref.cell_y_offset, num_cols, num_rows, ref.z_index) + ref.sampling_key()
	if pid := w.placement_id(ref); pid != 0 {
		k += fmt.Sprintf(",p=%d", pid)
	}
	return k
}

// The placements of the images that start in range line y, which are
// written with its text, see ANSIState.ExactCells
func (w *state_writer) row_placements(gm *graphics_manager, y int) (ans []pager_placement) {
	for _, img := range gm.images {
		for _, ref := range img.refs {
			if ref.is_virtual_ref || ref.virtual_ref_id != 0 || ref.parent.img != 0 || int(ref.start_row) != y ||
				ref.start_column >= int32(w.s.columns) { // entirely past the right edge, where an image cannot be placed
				continue
			}
			var sb strings.Builder
			w.put(&sb, gm, img, ref, "")
			ans = append(ans, pager_placement{column: uint32(ref.start_column), cmd: sb.String()})
		}
	}
	return
}

// A placement of the image at the cursor, with the keys in extra
func (w *state_writer) put(sb *strings.Builder, gm *graphics_manager, img *graphics_image, ref *image_ref, extra string) {
	id := w.image_id(img)
	if id == 0 && img.client_number == 0 {
		if t, ok := gm.whole_frame(img, &img.root_frame); ok {
			t.write(sb, "a=T,"+image_keys(img, 0)+","+w.ref_keys(img, ref)+extra)
		}
		return
	}
	graphics(sb, fmt.Sprintf("a=p,i=%d,%s%s", id, w.ref_keys(img, ref), extra))
}

// The placements that are relative to another placement, after the lines of
// the screen, see place(), each after the relative placements it is relative
// to, so that those of an image are in the same order, unless their parents
// are not. One whose parent image has no id cannot be referred to, so it is
// not placed.
func (w *state_writer) relative_placements(gm *graphics_manager) {
	type key struct{ img, ref uint64 }
	done := map[key]bool{}
	var place func(img *graphics_image, ref *image_ref)
	place = func(img *graphics_image, ref *image_ref) {
		k := key{img.internal_id, ref.internal_id}
		if done[k] {
			return
		}
		// a placement cannot be its own ancestor, see has_good_ancestry()
		done[k] = true
		parent := gm.img_by_internal_id(ref.parent.img)
		if parent == nil || w.image_id(parent) == 0 {
			return
		}
		parent_ref := parent.ref_by_internal_id(ref.parent.ref)
		if parent_ref == nil {
			return
		}
		if parent_ref.parent.img != 0 {
			place(parent, parent_ref)
		}
		// the cursor is where it was when the placement was made, which does not move it
		w.csi("%d;%dH", min(max(ref.start_row, 0), int32(w.s.lines)-1)+1, ref.start_column+1)
		extra := fmt.Sprintf(",P=%d,H=%d,V=%d", w.image_id(parent), ref.parent.offset.x, ref.parent.offset.y)
		if pid := w.placement_id(parent_ref); pid != 0 {
			extra += fmt.Sprintf(",Q=%d", pid)
		}
		w.put(&w.sb, gm, img, ref, extra)
	}
	for _, img := range gm.images {
		for _, ref := range img.refs {
			if !ref.is_virtual_ref && ref.virtual_ref_id == 0 && ref.parent.img != 0 {
				place(img, ref)
			}
		}
	}
}

// The state of the alternate screen, which is in use
func (w *state_writer) alt_screen() {
	s := w.s
	w.alt = true
	// the lines are written from the top, the cursor is where the main screen left it
	w.sb.WriteString("\x1b[H\x1b[m")
	w.savepoint(&s.alt_savepoint)
	w.images(s.alt_grman)
	w.lines(false)
	w.relative_placements(s.alt_grman)
	w.remove_temporary_ids(s.alt_grman)
	w.tabstops(s.alt_tabstops)
	w.key_flags(&s.alt_key_encoding_flags)
	w.pointer_shapes(&s.alt_pointer_shapes)
}

// Whether the alternate screen is as in a new screen, so that there is nothing to write for it when it is not in use
func (s *Screen) alt_screen_is_new() bool {
	n, err := NewScreen(s.columns, s.lines, 0)
	if err != nil {
		return false
	}
	for y := range s.lines {
		for _, c := range s.alt_linebuf.Line(y).Cells {
			if c != (Cell{}) {
				return false
			}
		}
		if s.alt_linebuf.attrs[y] != 0 {
			return false
		}
	}
	return len(s.alt_grman.images) == 0 && slices.Equal(s.alt_tabstops, n.alt_tabstops) && s.alt_key_encoding_flags == n.alt_key_encoding_flags &&
		s.alt_savepoint == n.alt_savepoint && s.alt_pointer_shapes.count == 0
}

// The glyphs registered with the glyph protocol, before the cells that use
// them are drawn. Cells that were drawn with a glyph that was replaced since
// get the new one.
func (w *state_writer) glyphs() {
	r := w.s.glyph_registry()
	for i, g := range r.glyphs {
		if g == nil {
			continue
		}
		p := &g.placement
		f := func(v float32) string { return strconv.FormatFloat(float64(v), 'g', -1, 32) }
		fmt.Fprintf(&w.sb, "\x1b_25a1;r;cp=%x;fmt=vg;reply=0;vb=%s,%s,%s,%s;fit=%s;align=%s,%s;%s\x1b\\",
			glyph_block_first+rune(i), f(p.ViewBox[0]), f(p.ViewBox[1]), f(p.ViewBox[2]), f(p.ViewBox[3]), p.Fit, p.AlignH, p.AlignV, g.payload())
	}
}

// Every prompt mark sets the prompt settings, so the newest one on the screen
// is marked again with them, if they are not those of a mark with none. If
// it is in the history there is no way to mark it again.
func (w *state_writer) prompt_settings() {
	if w.s.prompt_settings.redraws_prompts_at_all {
		return
	}
	lb := w.s.main_linebuf
	for y := int(w.s.lines) - 1; y >= 0; y-- {
		switch PromptKind(lb.attrs[y].Prompt_kind()) {
		case PROMPT_START:
			w.csi("%dH", y+1)
			w.osc("133;A;redraw=0")
			return
		case SECONDARY_PROMPT:
			w.csi("%dH", y+1)
			w.osc("133;A;k=s;redraw=0")
			return
		}
	}
}

// WriteState writes the escape codes that bring a terminal with a new screen
// of the same size into the state of this one.
func (self *Screen) WriteState() string {
	return self.write_state(-1, nil)
}

// WriteStateDeferringImages is like WriteState() except that large images are
// transmitted blank and filled at the end, so that everything else, including
// extra, which is written before the data of the images, arrives first. Images
// without an id have temporary ones until they are filled, so it is not to be
// used to restore a screen that output can be written to before all of it is
// parsed.
func (self *Screen) WriteStateDeferringImages(extra []byte) string {
	return self.write_state(min_deferred_image_size, extra)
}

func (self *Screen) write_state(min_deferred_size int, extra []byte) string {
	w := state_writer{s: self, min_deferred_size: min_deferred_size}
	w.color_profile()
	if self.saved_modes != default_screen_modes() || self.saved_bidi_rtl {
		// XTSAVE with no modes saves them all, then they are those of a new screen again
		w.modes(&self.saved_modes, true)
		w.bidi_direction(self.saved_bidi_rtl)
		w.csi("?s")
		dm := default_screen_modes()
		w.modes(&dm, true)
		w.bidi_direction(false)
		w.csi("H")
	}
	if len(self.last_reported_cwd) > 0 {
		w.osc("7;%s", self.last_reported_cwd)
	}
	alt := !self.IsMainLineBuf()
	// DECCOLM erases the screen
	if self.Modes.DECCOLM {
		w.private_mode(3, true)
	}
	w.glyphs()
	if self.prompt_settings.redraws_prompts_at_all {
		// A prompt mark was seen, the line it marked is deleted, the lines
		// that are marked are marked when they are written
		w.sb.WriteString("\x1b[H\x1b]133;A\x1b\\\x1b[M")
	}
	if !alt && !self.alt_screen_is_new() {
		// What the alternate screen has when it is not in use is shown again
		// by 47, which does not clear it, unlike 1049
		w.private_mode(47, true)
		w.alt_screen()
		w.alt = false
		w.private_mode(47, false)
		w.sb.WriteString("\x1b[H\x1b[m")
	}
	w.savepoint(&self.main_savepoint)
	w.images(self.main_grman)
	w.lines(true)
	w.relative_placements(self.main_grman)
	w.remove_temporary_ids(self.main_grman)
	w.prompt_settings()
	w.tabstops(self.main_tabstops)
	w.key_flags(&self.main_key_encoding_flags)
	w.pointer_shapes(&self.main_pointer_shapes)
	if alt {
		// the bidi modes of the main screen are kept while the alternate one is in use
		st := &self.main_bidi_stash
		m := default_screen_modes()
		m.BDSM, m.BIDI_AUTODETECT = st.bdsm, st.autodetect
		w.modes(&m, false)
		w.bidi_direction(st.rtl)
		w.private_mode(47, true)
		w.alt_screen()
	}
	w.last_graphic_char()
	if self.bidi_rtl {
		w.bidi_direction(true)
	}
	m := &self.Modes
	w.csi("%d;%dr", self.margin_top+1, self.margin_bottom+1)
	top := uint(0)
	if m.DECOM {
		w.private_mode(6, true)
		top = self.margin_top
	}
	w.cursor(&self.Cursor, self.linebuf, top)
	if self.active_hyperlink_id != 0 {
		w.hyperlink(self.active_hyperlink_id)
	}
	if m.DECSACE {
		w.csi("2*x")
	}
	w.modes(m, false)
	if m.VISIBILITY_REPORTS {
		w.private_mode(2033, true)
	}
	w.charsets(&self.charset)
	w.extra_cursors(&self.extra_cursors)
	w.sb.Write(extra)
	// the images of the screen in use first
	if alt {
		w.fill(self.alt_grman, w.alt_deferred, "")
		w.fill(self.main_grman, w.main_deferred, ",b=1")
	} else {
		w.fill(self.main_grman, w.main_deferred, "")
		w.fill(self.alt_grman, w.alt_deferred, ",b=2")
	}
	// last, as other graphics commands would end the transmission of the screen
	// in use, those of the other one are not affected by each other
	if alt {
		w.unfinished_transmission(self.main_grman, 1)
	} else {
		w.unfinished_transmission(self.alt_grman, 2)
	}
	w.unfinished_transmission(self.grman, 0)
	return w.sb.String()
}

// The cell to draw the char that REP repeats in, then erased with its style:
// blank cells for the width of the char, not the last cell, after which the
// cursor would wait to wrap and whose erasing would clear the mark that the
// line continues, and with nothing before them that the char could combine
// with. There is none when the cursor waits to wrap and is put there by
// drawing the last cell, see cursor(), whose char is then the one REP repeats.
func (s *Screen) cell_for_last_graphic_char() (x, y uint, ok bool) {
	width := last_graphic_char_width(s.last_graphic_char)
	if width < 1 || s.Cursor.X >= s.columns && !s.restores_pending_wrap(&s.Cursor) {
		return
	}
	is_blank := func(c *Cell) bool {
		return c.Ch == 0 && c.W2.Is_multicell() == 0 && c.W1.Hyperlink_id() == 0
	}
	for y = range s.lines {
		cells := s.linebuf.Line(y).Cells
		for x = 0; x+width < uint(len(cells)); x++ {
			if !is_blank(&cells[x]) || (width == 2 && (!is_blank(&cells[x+1]) || cells[x+1].W2.Style_idx() != cells[x].W2.Style_idx())) {
				continue
			}
			if x == 0 && !s.linebuf.IsContinued(y) || x > 0 && cells[x-1].Ch == 0 && cells[x-1].W2.Is_multicell() == 0 {
				return x, y, true
			}
		}
	}
	return 0, 0, false
}

// The char that REP repeats is the last one drawn, which is drawn in blank
// cells that are then erased with their style. A screen with no such cells
// keeps the char drawn last by the state.
func (w *state_writer) last_graphic_char() {
	s := w.s
	x, y, ok := s.cell_for_last_graphic_char()
	if !ok {
		return
	}
	w.csi("%d;%dH", y+1, x+1)
	w.cell_style(s.linebuf.Line(y), x)
	w.sb.WriteString("\x1b(B\x0f")
	w.sb.WriteRune(s.last_graphic_char)
	w.csi("%d;%dH", y+1, x+1)
	w.csi("%dX", last_graphic_char_width(s.last_graphic_char))
}

// The width of the char when it is drawn in a cell of its own, see draw_char(),
// zero for chars that combine with the previous one
func last_graphic_char_width(ch rune) uint {
	if ch == 0 {
		return 0
	}
	switch w := wcswidth.Runewidth(ch); {
	case w < 0:
		return 1
	default:
		return uint(w)
	}
}

// The keys of a graphics command, those that are not zero
func graphics_command_keys(g *GraphicsCommand) string {
	var sb strings.Builder
	add := func(k byte, v int64) {
		if v != 0 {
			if sb.Len() > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, "%c=%d", k, v)
		}
	}
	for _, kv := range []struct {
		k byte
		v byte
	}{{'a', g.Action}, {'d', g.Delete_action}, {'t', g.Transmission_type}, {'o', g.Compressed}, {'e', g.Report_supported}} {
		if kv.v != 0 {
			if sb.Len() > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, "%c=%c", kv.k, kv.v)
		}
	}
	for _, kv := range []struct {
		k byte
		v uint32
	}{
		{'f', g.Format}, {'m', g.More}, {'i', g.Id}, {'I', g.Image_number}, {'p', g.Placement_id}, {'q', g.Quiet},
		{'w', g.Width}, {'h', g.Height}, {'x', g.X_offset}, {'y', g.Y_offset}, {'v', g.Data_height}, {'s', g.Data_width},
		{'S', g.Data_sz}, {'O', g.Data_offset}, {'c', g.Num_cells}, {'r', g.Num_lines}, {'X', g.Cell_x_offset},
		{'Y', g.Cell_y_offset}, {'C', g.Cursor_movement}, {'U', g.Unicode_placement}, {'k', g.Sampling_mode}, {'P', g.Parent_id},
		{'Q', g.Parent_placement_id}, {'N', g.Usage_hints}, {'F', g.From_file}, {'b', g.Screen_buffer},
	} {
		add(kv.k, int64(kv.v))
	}
	add('z', int64(g.Z_index))
	add('H', int64(g.Offset_from_parent_x))
	add('V', int64(g.Offset_from_parent_y))
	return sb.String()
}

// The smallest id that no image transmitted by images() has, other than img
func first_free_id_after_images(gm *graphics_manager, img *graphics_image) uint32 {
	used := map[uint32]bool{}
	for _, x := range gm.images {
		if x != img && x.root_frame_data_loaded && x.client_id != 0 {
			if gm.has_frame_data(x, &x.root_frame) {
				used[x.client_id] = true
			}
		}
	}
	id := uint32(1)
	for used[id] {
		id++
	}
	return id
}

// A transmission of image data in chunks that has not finished, as the
// command that started it with the data received so far, so that the chunks
// that come next finish it. screen_buffer is the b key for the screen of gm
// when it is not in use, otherwise zero. Only frames can be transmitted to
// that screen.
func (w *state_writer) unfinished_transmission(gm *graphics_manager, screen_buffer uint32) {
	ld := &gm.currently_loading
	if ld.loading_for.image_id == 0 || ld.start_command.Transmission_type != 'd' && ld.start_command.Transmission_type != 0 {
		return
	}
	g := ld.start_command
	// Clearing images, as a reset does, does not end the transmission of a
	// frame of one of them, whose remaining chunks then fail
	if g.Action == 'f' && gm.img_by_internal_id(ld.loading_for.image_id) == nil {
		return
	}
	g.More = 1
	if screen_buffer != 0 {
		if g.Action != 'f' {
			return
		}
		g.Screen_buffer = screen_buffer
	}
	if g.Action == 'q' {
		g.Id = ld.query_id // the image of a query has no id
	}
	// a frame is added to an existing image, referred to as the command did
	if g.Image_number != 0 && g.Action != 'f' {
		// Both cannot be given. The terminal gives the image the smallest
		// id that is free, which is its id unless an image with a smaller
		// one was deleted since, then it loses its number, as placeholder
		// images that take the free ids could not be deleted after it.
		if img := gm.img_by_internal_id(ld.loading_for.image_id); img != nil && first_free_id_after_images(gm, img) == g.Id {
			g.Id = 0
		} else {
			g.Image_number = 0
		}
	}
	// in chunks, as an escape code can be at most max_escape_code_length
	enc := base64.StdEncoding.EncodeToString(ld.buf)
	for first := true; first || enc != ""; first = false {
		chunk := enc[:min(len(enc), 4096)]
		enc = enc[len(chunk):]
		if first {
			fmt.Fprintf(&w.sb, "\x1b_G%s;%s\x1b\\", graphics_command_keys(&g), chunk)
		} else {
			if screen_buffer != 0 {
				fmt.Fprintf(&w.sb, "\x1b_Ga=f,b=%d,m=1;%s\x1b\\", screen_buffer, chunk)
			} else {
				fmt.Fprintf(&w.sb, "\x1b_Gm=1;%s\x1b\\", chunk)
			}
		}
	}
}

// The cursors of the multiple cursors protocol, in their order, which the
// query of their positions reports, as one cell rectangles that are added in
// order, and their colors
func (w *state_writer) extra_cursors(ec *extra_cursors_state) {
	locs := ec.locations
	for len(locs) > 0 {
		n := 1
		for n < len(locs) && locs[n].shape == locs[0].shape {
			n++
		}
		var sb strings.Builder
		for _, c := range locs[:n] {
			y := c.cell / w.s.columns
			x := c.cell - y*w.s.columns
			fmt.Fprintf(&sb, ":%d:%d:%d:%d", y+1, x+1, y+1, x+1)
		}
		w.csi(">%d;4%s q", []int{0, 1, 2, 3, 29}[locs[0].shape], sb.String())
		locs = locs[n:]
	}
	if ec.color.text.Type != COLOR_NOT_SET {
		w.csi(">30;%s q", ec.color.text.as_multi_cursor_param())
	}
	if ec.color.cursor.Type != COLOR_NOT_SET {
		w.csi(">40;%s q", ec.color.cursor.as_multi_cursor_param())
	}
}
