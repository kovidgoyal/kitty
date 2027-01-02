// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

type charset_state struct {
	// The table in use, nil for ASCII, and the tables for G0 and G1
	current, zero, one *[256]rune
	current_num        uint8
}

type savepoint struct {
	cursor                 Cursor
	DECOM, DECAWM, DECSCNM bool
	charset                charset_state
	valid                  bool
}

// The state of a terminal: the cells of the screen and its scrollback, the
// cursor and the modes. This is a port of the parts of kitty/screen.c that
// do not concern rendering. A Screen is a Handler, the escape codes parsed by
// a Parser are applied to it.
type Screen struct {
	NoopHandler
	columns, lines uint
	text_cache     *TextCache
	main_linebuf   *LineBuf
	alt_linebuf    *LineBuf
	linebuf        *LineBuf
	historybuf     *HistoryBuf
	Cursor         Cursor
	Modes          ScreenModes
	saved_modes    ScreenModes
	extra_cursors  extra_cursors_state
	// The stacks of the flags of the kitty keyboard protocol of the main and alternate screens
	main_key_encoding_flags, alt_key_encoding_flags [8]uint8
	key_encoding_flags                              *[8]uint8
	// 0 is unknown, 1 visible, 2 not visible
	visibility_state  uint8
	margin_top        uint
	margin_bottom     uint
	tabstops          []bool
	main_tabstops     []bool
	alt_tabstops      []bool
	charset           charset_state
	main_savepoint    savepoint
	alt_savepoint     savepoint
	last_graphic_char rune
	// The number of lines the viewport is scrolled back into the history
	scrolled_by         uint
	active_hyperlink_id uint16
	Hyperlinks          *HyperlinkPool
	// Pull lines from the history into view when the screen is enlarged
	ScrollbackFillEnlargedWindow bool
	// Report the bidi modes as permanently reset, as the force_ltr option of kitty does
	ForceLTR bool
	// Whether a pending update is in progress, see pause_rendering(). The host
	// must end it when it times out.
	RenderingPaused bool
	bidi_rtl        bool
	// The SCP direction saved by the bare XTSAVE, terminal-global like saved_modes
	saved_bidi_rtl  bool
	main_bidi_stash bidi_stash
	// Whether a bidi record was written since the last hard reset, so that lines can have records, see screen_bidi.go
	bidi_records bool
	// The size of a cell in pixels, for reporting the size of the screen. If
	// zero the reports give a size of zero.
	CellWidth, CellHeight uint
	last_visited_prompt   last_visited_prompt_state
	// The images placed on the main and alternate screens, grman is the one of the screen in use
	main_grman, alt_grman, grman *graphics_manager
	// The cell images of the rows being rendered, see UpdateLineGraphics()
	cell_image_batch cell_image_batch
	// What the program may have the terminal read when it transmits images in files, by default everything
	ImageFilePolicy ImageFilePolicy
	// Whether any multiline chars (scale > 1) were drawn since the last reset
	multiline_chars_used bool
	smooth_scroll        smooth_scroll_state
	selections           selections_state
	// The ranges of the cells of the URL or hyperlink under the mouse
	url_ranges selections_state
	// The configured colors and the colors changed by the program, see ColorProfile
	ColorProfile ColorProfile
	// The kitty specific colors programs can query with OSC 21, by their keys,
	// set by the host. Those it does not set are reported as unknown fields.
	KittyColors map[string]KittyColor
	// The characters, other than letters and digits, that are part of words when selecting by word
	SelectByWordCharacters, SelectByWordCharactersForward string
	// The kitty options default_pointer_shape and pointer_shape_when_grabbed,
	// for the replies to pointer shape queries
	DefaultPointerShape, PointerShapeWhenGrabbed string
	// The pointer shapes set by programs with OSC 22, see screen_pointer.go
	main_pointer_shapes, alt_pointer_shapes pointer_shape_stack
	// The working directory the program last reported, see ProcessCwdNotification()
	last_reported_cwd []byte
	prompt_settings   prompt_settings
	// Replies to the child are written here. If nil they are discarded, errors
	// writing to it are ignored.
	Output io.Writer
	// Whether anything on screen changed since this was last cleared
	IsDirty bool
	// Text cache indices of tab cells by the number of cells they cover
	tab_cache [16]uint32
	// The text of a cell, to avoid allocating it when drawing combining chars
	text_scratch []rune
	// When the text cache was last collected to release glyphs when the glyph protocol limits were reached
	last_glyph_limit_gc_at time.Time
	// The char repeated by RepeatCharacter, so that it does not allocate
	repeat_buf *[64]rune
	// The chars draw_combining_char_run() collects, here so that it does not have to be zeroed for every call
	// a run of this many chars leaves no room in a cell for more, as it already has at least one
	combining_run [max_num_codepoints_per_cell - 1]rune
	// The last char that was not ASCII in the cell before drawn text and the segmentation state after it
	last_segmented_char struct {
		ch  rune
		seg wcswidth.GraphemeSegmentationResult
	}
}

func NewScreen(columns, lines, scrollback uint) (*Screen, error) {
	if columns == 0 || lines == 0 {
		return nil, errors.New("Cannot create a screen with no columns or no lines")
	}
	tc := NewTextCache()
	// As in C the history can hold at least as many lines as the screen
	hb, err := NewHistoryBuf(columns, max(scrollback, lines), tc)
	if err != nil {
		return nil, err
	}
	ans := &Screen{
		columns: columns, lines: lines, text_cache: tc, historybuf: hb, Hyperlinks: NewHyperlinkPool(), ColorProfile: NewColorProfile(),
		DefaultPointerShape: "beam", PointerShapeWhenGrabbed: "arrow",
	}
	ans.Hyperlinks.Collect = ans.garbage_collect_hyperlink_pool
	hb.Hyperlinks = ans.Hyperlinks
	ans.main_linebuf = NewLineBuf(columns, lines, tc)
	ans.alt_linebuf = NewLineBuf(columns, lines, tc)
	ans.linebuf = ans.main_linebuf
	ans.main_grman, ans.alt_grman = new_graphics_manager(&ans.ImageFilePolicy), new_graphics_manager(&ans.ImageFilePolicy)
	// so that switching screens gives programs nothing more
	ans.alt_grman.unverified_limit = ans.main_grman.unverified_limit
	ans.grman = ans.main_grman
	ans.main_tabstops, ans.alt_tabstops = make([]bool, columns), make([]bool, columns)
	ans.tabstops = ans.main_tabstops
	ans.key_encoding_flags = &ans.main_key_encoding_flags
	ans.reset_state(true)
	return ans, nil
}

// Release the glyphs registered with the glyph protocol and those bound to cells, which count towards the limits
// shared by all screens. The screen must not be used afterwards. Closing is optional, the glyphs of screens that are
// not closed are released some time after they are garbage collected, which can cause registrations on other screens
// to fail in the meantime. Calling it more than once is harmless.
func (self *Screen) Close() {
	self.text_cache.ReleaseGlyphs()
}

func (self *Screen) Columns() uint           { return self.columns }
func (self *Screen) Lines() uint             { return self.lines }
func (self *Screen) IsMainLineBuf() bool     { return self.linebuf == self.main_linebuf }
func (self *Screen) LineBuf() *LineBuf       { return self.linebuf }
func (self *Screen) HistoryBuf() *HistoryBuf { return self.historybuf }
func (self *Screen) TextCache() *TextCache   { return self.text_cache }

// The line y of the screen
func (self *Screen) Line(y uint) Line { return self.linebuf.Line(y) }

func init_tabstops(tabstops []bool) {
	clear(tabstops)
	// every 8 columns, starting at column 8
	for i := 8; i < len(tabstops); i += 8 {
		tabstops[i] = true
	}
}

func (self *Screen) reset_state(is_hard_reset bool) {
	self.pause_rendering(false)
	self.SmoothScrollRemoveAll()
	if is_hard_reset && !self.IsMainLineBuf() {
		self.toggle_screen_buffer(true, true)
	}
	self.main_key_encoding_flags, self.alt_key_encoding_flags = [8]uint8{}, [8]uint8{}
	self.extra_cursors = extra_cursors_state{}
	self.main_pointer_shapes, self.alt_pointer_shapes = pointer_shape_stack{}, pointer_shape_stack{}
	self.last_reported_cwd = nil
	self.ColorProfile.Reset()
	self.last_graphic_char = 0
	self.main_savepoint.valid, self.alt_savepoint.valid = false, false
	self.tab_cache = [16]uint32{}
	if is_hard_reset {
		self.main_linebuf.Clear()
		self.alt_linebuf.Clear()
		self.historybuf.Clear()
		// no line is left with a record
		self.bidi_records = false
		self.main_grman.clear(false) // dont delete images in scrollback
		self.alt_grman.clear(true)
		self.Hyperlinks.Clear()
		self.glyph_registry().clear_all()
	}
	self.Modes = default_screen_modes()
	self.saved_modes = self.Modes
	self.main_bidi_stash, self.bidi_rtl, self.saved_bidi_rtl = bidi_stash{}, false, false
	self.active_hyperlink_id = 0
	self.charset = charset_state{}
	self.prompt_settings = prompt_settings{}
	self.margin_top, self.margin_bottom = 0, self.lines-1
	init_tabstops(self.main_tabstops)
	init_tabstops(self.alt_tabstops)
	self.Cursor = Cursor{}
	self.IsDirty = true
	if is_hard_reset {
		self.clear_all_selections()
		self.multiline_chars_used = false
		self.scrolled_by = 0
		self.last_visited_prompt.is_set = false
	}
	self.CursorPosition(1, 1)
	if is_hard_reset {
		self.reset_style_table_if_unused()
		// Release glyphs registered with the glyph protocol that were bound to cells that no longer exist
		if vg_live_glyph_memory() > 0 {
			self.GarbageCollectTextCache()
		}
	}
}

func (self *Screen) cursor_within_margins() bool {
	return self.margin_top <= self.Cursor.Y && self.Cursor.Y <= self.margin_bottom
}

func (self *Screen) ensure_bounds(force_use_margins, in_margins bool) {
	top, bottom := uint(0), self.lines-1
	if in_margins && (force_use_margins || self.Modes.DECOM) {
		top, bottom = self.margin_top, self.margin_bottom
	}
	self.Cursor.X = min(self.Cursor.X, self.columns-1)
	self.Cursor.Y = max(top, min(self.Cursor.Y, bottom))
}

func (self *Screen) cursor_move(count uint, forward, allow_move_to_previous_line bool) {
	if count == 0 {
		count = 1
	}
	in_margins := self.cursor_within_margins()
	if forward {
		self.Cursor.X += count
		self.ensure_bounds(false, in_margins)
		return
	}
	top := uint(0)
	if in_margins && self.Modes.DECOM {
		top = self.margin_top
	}
	for count > 0 {
		switch {
		case count <= self.Cursor.X:
			self.Cursor.X -= count
			count = 0
		case self.Cursor.X > 0:
			count -= self.Cursor.X
			self.Cursor.X = 0
		case self.Cursor.Y == top || !allow_move_to_previous_line:
			count = 0
		default:
			count--
			self.Cursor.Y--
			self.Cursor.X = self.columns - 1
		}
	}
}

// The cursor stops at the margin it moves towards, or at the edge of the
// screen if it is already beyond that margin
func (self *Screen) cursor_up(count uint, do_carriage_return bool, down bool) {
	y := self.Cursor.Y
	if count == 0 {
		count = 1
	}
	if down {
		bottom := self.lines - 1
		if y <= self.margin_bottom {
			bottom = self.margin_bottom
		}
		self.Cursor.Y = bottom
		if count < bottom-y {
			self.Cursor.Y = y + count
		}
	} else {
		top := uint(0)
		if y >= self.margin_top {
			top = self.margin_top
		}
		self.Cursor.Y = top
		if count < y-top {
			self.Cursor.Y = y - count
		}
	}
	if do_carriage_return {
		self.Cursor.X = 0
	}
	self.ensure_bounds(false, false)
}

// VPR, unlike CUD, is only limited by the bottom margin in origin mode
func (self *Screen) VerticalPositionRelative(count uint) {
	self.Cursor.Y += min(max(count, 1), self.lines)
	self.ensure_bounds(false, true)
}

func (self *Screen) Backspace()            { self.cursor_move(1, false, true) }
func (self *Screen) CursorBack(n uint)     { self.cursor_move(n, false, false) }
func (self *Screen) CursorForward(n uint)  { self.cursor_move(n, true, false) }
func (self *Screen) CursorUp(n uint)       { self.cursor_up(n, false, false) }
func (self *Screen) CursorDown(n uint)     { self.cursor_up(n, false, true) }
func (self *Screen) CursorPrevLine(n uint) { self.cursor_up(n, true, false) }
func (self *Screen) CursorNextLine(n uint) { self.cursor_up(n, true, true) }
func (self *Screen) CarriageReturn()       { self.Cursor.X = 0 }

func (self *Screen) CursorToColumn(column uint) {
	x := max(column, 1) - 1
	if x != self.Cursor.X {
		self.Cursor.X = x
		self.ensure_bounds(false, self.cursor_within_margins())
	}
}

func (self *Screen) CursorPosition(line, column uint) {
	in_margins := self.cursor_within_margins()
	line, column = max(line, 1)-1, max(column, 1)-1
	if self.Modes.DECOM {
		line += self.margin_top
		line = max(self.margin_top, min(line, self.margin_bottom))
	}
	self.Cursor.X, self.Cursor.Y = column, line
	self.ensure_bounds(false, in_margins)
}

func (self *Screen) CursorToLine(line uint) { self.CursorPosition(line, self.Cursor.X+1) }

func (self *Screen) SetMargins(top, bottom uint) {
	top = max(top, 1)
	if bottom == 0 {
		bottom = self.lines
	}
	top, bottom = min(self.lines, top)-1, min(self.lines, bottom)-1
	if bottom > top {
		self.margin_top, self.margin_bottom = top, bottom
		self.CursorPosition(1, 1)
	}
}

// Turn the spaces in the count cells before the cursor into those of a tab, the
// first of them being the tab cell, covering tab - 1 cells, when tab is
// non-zero. See docs/misc-protocol.rst
func (self *Screen) MarkTabCells(count, tab uint) {
	end := min(self.Cursor.X, self.columns)
	count = min(count, end)
	if count == 0 {
		return
	}
	cells := self.linebuf.cells_for_line(self.Cursor.Y)
	for x := end - count; x < end; x++ {
		c := &cells[x]
		is_tab_cell := tab > 0 && x == end-count
		if c.W2.Is_multicell() != 0 || !c.IsChar(' ') {
			continue
		}
		c.W2.Set_natural_width(b2u8(!is_tab_cell))
		if is_tab_cell {
			c.Ch = Ch(0)
			c.Ch.Set_ch_or_idx(self.text_cache.GetOrInsertChars([]rune{'\t', rune(min(tab-1, math.MaxUint16))}))
			c.Ch.Set_is_idx(1)
		}
	}
	self.linebuf.MarkLineDirty(self.Cursor.Y)
	self.IsDirty = true
}

func (self *Screen) Tab() {
	found := uint(0)
	for i := self.Cursor.X + 1; i < self.columns; i++ {
		if self.tabstops[i] {
			found = i
			break
		}
	}
	if found == 0 {
		found = self.columns - 1
	}
	if found != self.Cursor.X {
		if self.Cursor.X < self.columns {
			self.fill_tab_cells(self.Cursor.X, found-self.Cursor.X)
		}
		self.Cursor.X = found
	}
}

// Fill the cells of a tab with spaces, if they are all empty, marking the first
// as a tab, see the use of '\t' in text cache entries in kitty/screen.c.
func (self *Screen) fill_tab_cells(x, diff uint) {
	cells := self.linebuf.cells_for_line_untracked(self.Cursor.Y)[x : x+diff]
	for i := range cells {
		if c := &cells[i]; c.HasText() && !c.IsChar(' ') {
			return
		}
	}
	self.linebuf.note_written(self.Cursor.Y, x+diff)
	for i := range cells {
		c := &cells[i]
		c.SetChar(' ')
		// the cells after the tab cell, see is_tab_filler()
		if c.W2.Is_multicell() == 0 {
			c.W2.Set_natural_width(b2u8(i > 0))
		}
	}
	var idx uint32
	if diff < uint(len(self.tab_cache)) && self.tab_cache[diff] != 0 {
		idx = self.tab_cache[diff] - 1
	} else {
		idx = self.text_cache.GetOrInsertChars([]rune{'\t', rune(diff - 1)})
		if diff < uint(len(self.tab_cache)) {
			self.tab_cache[diff] = idx + 1
		}
	}
	cells[0].Ch = Ch(0)
	cells[0].Ch.Set_ch_or_idx(idx)
	cells[0].Ch.Set_is_idx(1)
}

func (self *Screen) TabN(n uint) {
	if self.bidi_records {
		// The tab cells are written outside the draw loop, which checks the rows it writes. A tab does not take a
		// leading mark's direction.
		self.bidi_line_gets_text(self.Cursor.Y)
	}
	for range max(1, n) {
		x := self.Cursor.X
		self.Tab()
		if self.Cursor.X == x {
			break
		}
	}
}

func (self *Screen) BackTab(n uint) {
	if n == 0 {
		n = 1
	}
	for ; n > 0 && self.Cursor.X > 0; n-- {
		x := self.Cursor.X
		for x > 0 {
			x--
			if self.tabstops[x] {
				break
			}
		}
		self.Cursor.X = x
	}
}

func (self *Screen) SetTabStop() {
	if self.Cursor.X < self.columns {
		self.tabstops[self.Cursor.X] = true
	}
}

func (self *Screen) ClearTabStop(how uint) {
	switch how {
	case 0:
		if self.Cursor.X < self.columns {
			self.tabstops[self.Cursor.X] = false
		}
	case 3:
		clear(self.tabstops)
	}
}

func (self *Screen) ResetTabStops() { init_tabstops(self.tabstops) }

func (self *Screen) savepoint() *savepoint {
	if self.IsMainLineBuf() {
		return &self.main_savepoint
	}
	return &self.alt_savepoint
}

func (self *Screen) SaveCursor() {
	*self.savepoint() = savepoint{cursor: self.Cursor, DECOM: self.Modes.DECOM, DECAWM: self.Modes.DECAWM, DECSCNM: self.Modes.DECSCNM, charset: self.charset, valid: true}
}

func (self *Screen) RestoreCursor() {
	sp := self.savepoint()
	if !sp.valid {
		self.CursorPosition(1, 1)
		self.Cursor.Style = CellStyle{}
		self.set_mode_from_const(DECOM, false)
		self.set_mode_from_const(DECSCNM, false)
		self.charset = charset_state{}
		return
	}
	self.set_mode_from_const(DECOM, sp.DECOM)
	self.set_mode_from_const(DECAWM, sp.DECAWM)
	self.set_mode_from_const(DECSCNM, sp.DECSCNM)
	self.Cursor = sp.cursor
	self.charset = sp.charset
	// A saved cursor one cell past the right margin is waiting to wrap.
	self.Cursor.X = min(self.Cursor.X, self.columns)
	self.Cursor.Y = min(self.Cursor.Y, self.lines-1)
}

func (self *Screen) clear_alt_screen() {
	self.alt_linebuf.Clear()
	self.alt_grman.clear(true)
}

func (self *Screen) toggle_screen_buffer(save_cursor, clear_alt_screen bool) {
	to_alt := self.IsMainLineBuf()
	// The regions are on the screen being switched away from
	self.SmoothScrollRemoveAll()
	self.active_hyperlink_id = 0
	if to_alt {
		if clear_alt_screen {
			self.clear_alt_screen()
		}
		if save_cursor {
			self.SaveCursor()
		}
		// the bidi modes are not used on the alternate screen
		self.main_bidi_stash = bidi_stash{self.Modes.BDSM, self.Modes.BIDI_AUTODETECT, self.bidi_rtl}
		self.Modes.BDSM, self.Modes.BIDI_AUTODETECT, self.bidi_rtl = false, false, false
		self.linebuf = self.alt_linebuf
		self.tabstops = self.alt_tabstops
		self.key_encoding_flags = &self.alt_key_encoding_flags
		self.grman = self.alt_grman
		self.CursorPosition(1, 1)
		self.Cursor = Cursor{}
	} else {
		self.Modes.BDSM, self.Modes.BIDI_AUTODETECT, self.bidi_rtl = self.main_bidi_stash.bdsm, self.main_bidi_stash.autodetect, self.main_bidi_stash.rtl
		self.linebuf = self.main_linebuf
		self.tabstops = self.main_tabstops
		self.key_encoding_flags = &self.main_key_encoding_flags
		if save_cursor {
			self.RestoreCursor()
		}
		self.grman = self.main_grman
	}
	self.HistoryScroll(SCROLL_FULL, false)
	self.IsDirty = true
	self.clear_all_selections()
	self.clear_extra_cursors()
}

func (self *Screen) Reset() { self.reset_state(true) }

// Reset everything except the content of the screen and the position of the cursor
func (self *Screen) SoftReset() {
	x, y := self.Cursor.X, self.Cursor.Y
	self.reset_state(false)
	// clamped like C does, which also ends a pending wrap
	self.Cursor.X, self.Cursor.Y = min(x, self.columns-1), min(y, self.lines-1)
}

func (self *Screen) DesignateCharset(which uint8, charset byte) {
	switch which {
	case 0:
		self.charset.zero = translation_table(charset)
		if self.charset.current_num == 0 {
			self.charset.current = self.charset.zero
		}
	case 1:
		self.charset.one = translation_table(charset)
		if self.charset.current_num == 1 {
			self.charset.current = self.charset.one
		}
	}
}

func (self *Screen) change_charset(which uint8) {
	switch which {
	case 0:
		self.charset.current_num, self.charset.current = 0, self.charset.zero
	case 1:
		self.charset.current_num, self.charset.current = 1, self.charset.one
	}
}

func (self *Screen) map_char(ch rune) rune {
	// BEL to SI are control chars in all charsets
	if self.charset.current != nil && uint32(ch) < 256 && (ch < 7 || ch > 0xf) {
		return self.charset.current[ch]
	}
	return ch
}

// The style of the cursor as an index into the style table of the screen
func (self *Screen) cursor_style_idx() uint32 {
	return self.Cursor.style_idx_in(self.text_cache.Styles)
}

// The bidi state of the main screen while the alternate screen is shown
type bidi_stash struct{ bdsm, autodetect, rtl bool }
