// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"cmp"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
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
	// The images that are yet to be filled, of both screens
	deferred []*graphics_image
	// The handles of the images that private commands refer to
	handles map[*graphics_image]uint64
	// The handle of the image being filled, zero when not filling
	handle uint64
	// The private commands that fill that image, in groups that are each the
	// chunks of one transmission
	transfers [][]string
	// That of the private commands, see Parser.ImageCommandToken
	token string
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

// A graphics command without data, which while filling an image is a private
// command that runs it on the image
func (w *state_writer) graphics(keys string) {
	if w.handle != 0 {
		var sb strings.Builder
		w.private_command(&sb, 'r', w.handle, keys, "")
		w.transfers = append(w.transfers, []string{sb.String()})
		return
	}
	graphics(&w.sb, keys)
}

// A private command, see grman_handle_private_command()
func (w *state_writer) private_command(sb *strings.Builder, verb byte, handle uint64, keys, payload string) {
	fmt.Fprintf(sb, "\x1bP@kitty-image|%s|%c%016x|%s", w.token, verb, handle, keys)
	if payload != "" {
		sb.WriteByte(';')
		sb.WriteString(payload)
	}
	sb.WriteString("\x1b\\")
}

// A new handle, random so that programs cannot guess it
func NewImageHandle() uint64 {
	var b [8]byte
	for {
		_, _ = rand.Read(b[:]) // never fails
		if ans := binary.BigEndian.Uint64(b[:]); ans != 0 {
			return ans
		}
	}
}

func (w *state_writer) handle_for(img *graphics_image) uint64 {
	ans, found := w.handles[img]
	if !found {
		if w.handles == nil {
			w.handles = map[*graphics_image]uint64{}
		}
		ans = NewImageHandle()
		w.handles[img] = ans
	}
	return ans
}

// Once nothing more refers to images by their handles, they are forgotten, in
// the order they were made in
func (w *state_writer) forget_handles() {
	for _, gm := range []*graphics_manager{w.s.main_grman, w.s.alt_grman} {
		for _, img := range gm.images {
			// those of the images being filled are forgotten once they are
			if handle := w.handles[img]; handle != 0 && !slices.Contains(w.deferred, img) {
				w.private_command(&w.sb, 'd', handle, "", "")
			}
		}
	}
}

// The i key that refers to the image, empty while filling it, as the handle does
func (w *state_writer) image_key(img *graphics_image) string {
	if w.handle != 0 {
		return ""
	}
	return fmt.Sprintf(",i=%d", w.image_id(img))
}

// The data of a frame. While filling an image it is a private command with the
// verb, otherwise a graphics command
func (w *state_writer) frame_data_command(verb byte, t frame_transmission, keys string) {
	if w.handle == 0 {
		t.write(&w.sb, keys)
		return
	}
	keys, data := t.encoded(keys)
	enc := base64.StdEncoding.EncodeToString(data)
	var chunks []string
	for first := true; first || enc != ""; first = false {
		chunk := enc[:min(len(enc), 4096)]
		enc = enc[len(chunk):]
		more := 0
		if enc != "" {
			more = 1
		}
		if !first {
			keys = "a=f"
		}
		var sb strings.Builder
		w.private_command(&sb, verb, w.handle, fmt.Sprintf("%s,m=%d", keys, more), chunk)
		chunks = append(chunks, sb.String())
	}
	w.transfers = append(w.transfers, chunks)
}

// The usage hints of the command that transmits the frame, which has to be given
// to every command that creates a frame
func usage_hint_keys(f *graphics_frame) string {
	if f.transient {
		return fmt.Sprintf(",N=%d", graphics_usage_hint_transient)
	}
	return ""
}

// The keys of a command that adds the frame at index i of the extra frames of
// img, or while filling, replaces the placeholder that was added for it
func (w *state_writer) new_frame_keys(img *graphics_image, i int) string {
	if w.handle != 0 {
		return fmt.Sprintf("a=f,r=%d", i+2)
	}
	f := &img.extra_frames[i]
	return fmt.Sprintf("a=f,i=%d,z=%d", w.image_id(img), gap_key(f.gap)) + usage_hint_keys(f)
}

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
			// every chunk of a frame must have the action
			fmt.Fprintf(sb, "\x1b_Ga=f,q=2,m=%d;%s\x1b\\", more, chunk)
		default:
			fmt.Fprintf(sb, "\x1b_Gm=%d;%s\x1b\\", more, chunk)
		}
	}
}

// The data of a frame of an image as it is sent: the pixels, or what they were
// received as, see cached_image_data. The data is not to be changed.
type frame_transmission struct {
	format   uint32
	encoding image_encoding
	data     []byte
	// The number of pixels in a row, needed to compress pixels
	width uint32
	// Set when compression did not make the pixels smaller
	is_incompressible bool
}

// The pixels of t, which must be raw, compressed if that makes them smaller
func (t frame_transmission) compressed() frame_transmission {
	if data, o, ok := pixelzstd.Compress(t.data, int(t.width), int(t.format/8), pixelzstd.Default); ok {
		t.data, t.encoding = data, image_zstd
		if o == pixelzstd.Planar {
			t.encoding = image_zstd_planar
		}
	} else {
		t.is_incompressible = true
	}
	return t
}

// A graphics command with the data of the frame, keys must not have the f key
func (t frame_transmission) write(sb *strings.Builder, keys string) {
	keys, data := t.encoded(keys)
	graphics_in_chunks(sb, keys, data)
}

// The keys and data of a command that transmits the frame
func (t frame_transmission) encoded(keys string) (string, []byte) {
	keys = fmt.Sprintf("%s,f=%d", keys, t.format)
	// a terminal refuses compressed data that is much larger than the pixels, so it is only used when smaller
	if t.encoding == image_raw && !t.is_incompressible {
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
	return keys, t.data
}

// The data of the whole of the frame f of img, false if it could not be read
func (self *graphics_manager) whole_frame(img *graphics_image, f *graphics_frame) (ans frame_transmission, ok bool) {
	if f.base_frame_id == 0 && f.covers(img) {
		return self.frame_data(img, f)
	}
	data, format := self.frame_pixels(img, f)
	return frame_transmission{format: format, data: data, width: img.width}, data != nil
}

// Whether the data of the frame is for all of the image, not only a part of it
func (f *graphics_frame) covers(img *graphics_image) bool {
	return f.x == 0 && f.y == 0 && f.width == img.width && f.height == img.height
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
// with virtual placements is left out, as its id cannot be removed.
func is_placed_anonymous_image(img *graphics_image) bool {
	return img.client_id == 0 && img.client_number == 0 && img.root_frame_data_loaded &&
		!slices.ContainsFunc(img.refs, func(ref *image_ref) bool { return ref.is_virtual_ref }) &&
		slices.ContainsFunc(img.refs, func(ref *image_ref) bool { return ref.virtual_ref_id == 0 })
}

// An image without an id or number is recreated by the a=T command that places
// it, unless that cannot create all of it, as for one that had an id which was
// removed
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
// are removed by release_temporary_ids().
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

// Once all the commands that refer to images by their ids are written, give the
// ones yet to be filled handles and remove the temporary ids, so that the
// output of programs cannot refer to them
func (w *state_writer) release_temporary_ids(gm *graphics_manager) {
	ld := &gm.currently_loading
	for _, img := range gm.images {
		// a frame being transmitted to the screen that is not in use is
		// continued by the handle of its image, see unfinished_transmission()
		if gm != w.s.grman && ld.start_command.Action == 'f' && ld.loading_for.image_id == img.internal_id {
			w.handle_for(img)
		}
		handle := w.handles[img]
		if id, found := w.temporary_ids[img]; found {
			w.private_command(&w.sb, 'u', handle, fmt.Sprintf("i=%d", id), "")
		} else if handle != 0 {
			w.private_command(&w.sb, 'n', handle, fmt.Sprintf("i=%d", img.client_id), "")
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
// create, is sent whole. For that one, and for those covering the image that are
// not drawn over another frame, what changed is sent instead, when it has been
// computed and is smaller, see graphics_changes.go.
func (w *state_writer) frame(gm *graphics_manager, img *graphics_image, i int) {
	f := &img.extra_frames[i]
	base := base_frame_number(img, i, f.base_frame_id) // the number of the frame it is drawn over
	var t frame_transmission
	var ok bool
	keys := w.new_frame_keys(img, i)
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
	// only for a client that attaches, a daemon upgrade sends nothing over a network
	if ok && base == 0 && w.min_deferred_size >= 0 && img.sent_whole(f) {
		if t.encoding == image_raw {
			t = t.compressed()
		}
		if w.frame_change(gm, img, i, len(t.data)) {
			return
		}
	}
	if ok {
		w.frame_data_command('s', t, keys)
	}
}

// Add the frame at index i of the extra frames of img as the rectangle that
// differs from an earlier one, false if that is not known or is not smaller
// than the whole frame, which takes whole_size bytes. As a change to a frame
// changes the frames drawn over it, it is then edited, without changing its
// pixels, which makes it independent again. a=c can do that too, but not for
// the screen that is not in use.
func (w *state_writer) frame_change(gm *graphics_manager, img *graphics_image, i int, whole_size int) bool {
	c := gm.frame_change_of(img, i)
	if c == nil || c.delta.data == nil || len(c.delta.data)+delta_overhead >= whole_size {
		return false
	}
	base := base_frame_number(img, i, c.base_id)
	// a frame that is drawn over a transient one becomes transient
	if base == 0 || (!img.extra_frames[i].transient && img.frame_chain_is_transient(img.frame_for_number(base))) {
		return false
	}
	w.frame_data_command('s', c.delta, fmt.Sprintf("%s,s=%d,v=%d,x=%d,y=%d,c=%d,X=1",
		w.new_frame_keys(img, i), c.width, c.height, c.x, c.y, base))
	// the first pixel, which the frame already has
	edit := frame_transmission{format: c.delta.format, data: c.first_pixel[:c.delta.format/8], width: 1}
	w.frame_data_command('r', edit, fmt.Sprintf("a=f%s,r=%d,s=1,v=1,X=1", w.image_key(img), i+2))
	return true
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
			ok = true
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
		if defers {
			w.blank_image(img, id)
			w.handle_for(img)
			w.deferred = append(w.deferred, img)
			w.placeholder_frames(gm, img)
		} else {
			root.write(&w.sb, "a=t,"+image_keys(img, id)+usage_hint_keys(&img.root_frame))
			w.frames_and_animation(gm, img)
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

// Frames for those of an image that is filled later, so that commands that come
// before that, such as those that add frames, find the same ones as here
func (w *state_writer) placeholder_frames(gm *graphics_manager, img *graphics_image) {
	for i := range img.extra_frames {
		if f := &img.extra_frames[i]; gm.has_frame_data(img, f) {
			fmt.Fprintf(&w.sb, "\x1b_Ga=f,i=%d,z=%d,f=32,s=1,v=1%s,q=2;AAAAAA==\x1b\\", w.image_id(img), gap_key(f.gap), usage_hint_keys(f))
		}
	}
	w.root_gap(img)
	// the animation is started once the frames are filled
	if len(img.extra_frames) > 0 || img.animation_state != animation_stopped || img.max_loops > 0 {
		w.graphics(fmt.Sprintf("a=a,i=%d,c=%d,v=%d", w.image_id(img), img.current_frame_index+1, img.max_loops+1))
	}
}

func (w *state_writer) root_gap(img *graphics_image) {
	// the first frame has no gap unless it is set
	if img.root_frame.gap > 0 {
		w.graphics(fmt.Sprintf("a=a,i=%d,r=1,z=%d", w.image_id(img), gap_key(img.root_frame.gap)))
	}
}

// The frames of the image after the first one, and its animation
func (w *state_writer) frames_and_animation(gm *graphics_manager, img *graphics_image) {
	id := w.image_id(img)
	for i := range img.extra_frames {
		w.frame(gm, img, i)
	}
	w.root_gap(img)
	// an image with only one frame can be waiting for more
	if len(img.extra_frames) > 0 || img.animation_state != animation_stopped || img.max_loops > 0 {
		w.graphics(fmt.Sprintf("a=a,i=%d,c=%d,v=%d,s=%d", id, img.current_frame_index+1, img.max_loops+1, []int{1, 2, 3}[img.animation_state]))
	}
}

// Whether the image of the screen being written is transmitted blank and filled
// later
func (w *state_writer) defers(gm *graphics_manager, img *graphics_image) bool {
	// a=f does not support indexed colors
	if img.indexed_px_sz != 0 || !img.root_frame_data_loaded {
		return false
	}
	// A frame that is added over a transient one becomes transient, so one that
	// is not, as the other was made transient later, can only be restored by
	// filling it
	if slices.ContainsFunc(img.extra_frames, func(f graphics_frame) bool {
		return !f.transient && f.base_frame_id != 0 && img.frame_chain_is_transient(img.frame_for_id(f.base_frame_id))
	}) {
		return gm.has_frame_data(img, &img.root_frame)
	}
	if w.min_deferred_size < 0 {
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

// The image with a first frame that is fully transparent, or black for an opaque
// image, which the terminal makes itself
func (w *state_writer) blank_image(img *graphics_image, id uint32) {
	format := graphics_format_rgba
	if img.root_frame.is_opaque {
		format = graphics_format_rgb
	}
	w.private_command(&w.sb, 'b', 0, fmt.Sprintf("%s,f=%d", image_keys(img, id), format)+usage_hint_keys(&img.root_frame), "")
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

// The data of the blank images, in the order they are to be filled, those of the
// screen in use, the images of which are in gm, first. Extra frames can be drawn
// over the first one, so they come after it.
func (w *state_writer) fill(gm, other *graphics_manager) *DeferredImageData {
	if len(w.deferred) == 0 {
		return nil
	}
	ans := &DeferredImageData{}
	screen_of := func(img *graphics_image) *graphics_manager {
		if slices.Contains(gm.images, img) {
			return gm
		}
		return other
	}
	priority := map[*graphics_image]int64{}
	for _, img := range w.deferred {
		priority[img] = fill_priority(screen_of(img), img)
	}
	slices.SortStableFunc(w.deferred, func(a, b *graphics_image) int {
		return cmp.Or(cmp.Compare(btoi(screen_of(a) != gm), btoi(screen_of(b) != gm)), cmp.Compare(priority[a], priority[b]))
	})
	for _, img := range w.deferred {
		g := screen_of(img)
		w.handle = w.handles[img]
		if root, ok := g.whole_frame(img, &img.root_frame); ok {
			w.frame_data_command('s', root, fmt.Sprintf("a=f,r=1,X=1,s=%d,v=%d", img.width, img.height))
		}
		for i := range img.extra_frames {
			w.frame(g, img, i)
		}
		if img.animation_state != animation_stopped {
			w.graphics(fmt.Sprintf("a=a,s=%d", []int{1, 2, 3}[img.animation_state]))
		}
		var sb strings.Builder
		w.private_command(&sb, 'd', w.handle, "", "")
		w.transfers = append(w.transfers, []string{sb.String()})
		ans.images = append(ans.images, &deferred_image{gm: g, internal_id: img.internal_id, root_frame_id: img.root_frame.id, transfers: w.transfers})
		w.handle, w.transfers = 0, nil
	}
	return ans
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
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
			t.write(sb, "a=T,"+image_keys(img, 0)+usage_hint_keys(&img.root_frame)+","+w.ref_keys(img, ref)+extra)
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
	w.release_temporary_ids(s.alt_grman)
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
// of the same size into the state of this one. Its parser must have token as
// its ImageCommandToken.
func (self *Screen) WriteState(token string) string {
	return self.write_state(token, -1, nil)
}

// WriteStateDeferringImages is like WriteState() except that large images are
// transmitted blank, with their data returned separately, so that everything
// else, including extra, arrives first. The data is to be parsed afterwards, see
// DeferredImageData.
func (self *Screen) WriteStateDeferringImages(token string, extra []byte) (string, *DeferredImageData) {
	return self.write_deferred_state(token, min_deferred_image_size, extra)
}

// The state with the data of the deferred images at its end
func (self *Screen) write_state(token string, min_deferred_size int, extra []byte) string {
	state, deferred := self.write_deferred_state(token, min_deferred_size, extra)
	return state + deferred.All()
}

func (self *Screen) write_deferred_state(token string, min_deferred_size int, extra []byte) (string, *DeferredImageData) {
	w := state_writer{s: self, min_deferred_size: min_deferred_size, token: token}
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
	w.release_temporary_ids(self.main_grman)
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
	// last, as other graphics commands would end the transmission. That of the
	// screen not in use is of a frame, and is continued by its handle.
	if alt {
		w.unfinished_transmission(self.main_grman, true)
		w.unfinished_transmission(self.alt_grman, false)
	} else {
		w.unfinished_transmission(self.alt_grman, true)
		w.unfinished_transmission(self.main_grman, false)
	}
	w.forget_handles()
	if self.UnverifiedImageMediaBlocked() {
		// After the transmissions above, which can be ones that programs made with these media. A private command, as
		// programs must not be able to tell.
		w.private_command(&w.sb, 'x', 0, "", "")
	}
	// the data of the images, which can be sent along with what comes next
	var deferred *DeferredImageData
	if alt {
		deferred = w.fill(self.alt_grman, self.main_grman)
	} else {
		deferred = w.fill(self.main_grman, self.alt_grman)
	}
	return w.sb.String(), deferred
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
		{'Q', g.Parent_placement_id}, {'N', g.Usage_hints},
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
// that come next finish it. Only the transmission of a frame is restored for the
// screen that is not in use.
func (w *state_writer) unfinished_transmission(gm *graphics_manager, is_other_screen bool) {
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
	var handle uint64
	if is_other_screen {
		img := gm.img_by_internal_id(ld.loading_for.image_id)
		if g.Action != 'f' || img == nil || w.handles[img] == 0 {
			return
		}
		handle = w.handles[img]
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
		switch {
		case first && is_other_screen:
			w.private_command(&w.sb, 'c', handle, graphics_command_keys(&g), chunk)
		case first && g.Handle_verb == 'f':
			g.Transmission_type = g.Original_medium
			w.private_command(&w.sb, 'f', g.Image_handle, graphics_command_keys(&g), chunk)
		case first:
			fmt.Fprintf(&w.sb, "\x1b_G%s;%s\x1b\\", graphics_command_keys(&g), chunk)
		case is_other_screen:
			w.private_command(&w.sb, 'c', handle, "a=f,m=1", chunk)
		default:
			fmt.Fprintf(&w.sb, "\x1b_Gm=1;%s\x1b\\", chunk)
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
