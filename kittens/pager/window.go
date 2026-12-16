// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"slices"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// The number of lines of the screen the input is laid out on. The rows that
// scroll off its top are kept in its history, so the history and the screen
// together hold the last rows of the window, see window. It has to be taller
// than the tallest multiline char.
const screen_lines = 16

// The most input to parse at a time when laying out more of it, in bytes. A
// byte adds at most a row, and a multiline char, which takes more than seven
// bytes, at most seven, so parsing adds at most a few hundred more rows than
// are needed, which the history of a window must be able to keep, see
// View.history_rows(). Parsing stops at multiples of it in the input, so that
// all windows try to record checkpoints at the same places, see parse_more().
const parse_step = 512

// How far apart in the input the checkpoints in long lines that windows
// record are, see parse_more(). A multiple of parse_step.
const row_checkpoint_interval = 16 * 1024

// How far before a multiple of row_checkpoint_interval a checkpoint can be, as
// it has to be just before a printable ASCII char, see parse_to_safe_cut().
const max_checkpoint_shift = 64

// The number of lines after the first one of a window whose rows can be
// missing parts of scaled text drawn above the window. Scaled text takes up
// at most seven rows, so that it can reach at most the six rows below the one
// it is drawn in, and every line takes up a row.
const unsafe_lines = 7

// How the input is laid out, either wrapped at a number of columns or with
// lines that are not wrapped, of which only the columns of a band are laid
// out, see band.
type layout struct {
	wrap bool
	// The number of columns of the screen the input is laid out on, the
	// columns lines are wrapped at, or the width of the band
	columns uint
	// The column of the lines that is the first one of the band
	origin int
}

// The pager only needs the text, including scaled text, formatting and
// hyperlinks of its input, so all other escape codes are ignored. As the ones
// that move the cursor are ignored, the cursor is always at the end of the
// text. Records the row each line starts in.
type window_handler struct {
	vt.NoopHandler
	screen *vt.Screen
	parser *vt.Parser
	// Where the text is drawn when lines are not wrapped, nil if they are
	band *band
	// The row each line starts in, the first line is that of the start of
	// the window, after the first dropped ones, see window.forget_lines_before()
	line_starts []int
	// When lines are not wrapped, the number of columns each line that ended
	// takes up, after the first dropped ones
	line_widths []int
	// The number of lines whose starts and widths were dropped, see
	// window.forget_lines_before()
	dropped int
	// The row of the window that the first row of the screen is when no rows
	// have scrolled off it
	row_offset int
	// The active hyperlink, if url is not empty
	hyperlink_id, hyperlink_url string
	// Called when a line ends, when lines are not wrapped, with the number of
	// lines before it in the window and the number of columns it takes up
	on_line_end func(idx, width int)
	// The images placed in the window, at the cursor, see images.go, sorted
	// by row, and the most rows that one of them can take up, see max_image_rows()
	placements     []placement
	max_image_rows int
	// The row after the last one that the images placed can take up, see max_image_rows()
	images_end int
	// The number of graphics commands parsed, from the start of the input,
	// to look up the image a command placed, which the source knows, as it
	// depends on the commands before it, see scan_handler
	graphics   int
	src        *Source
	generation uint64
}

// Place the image the command placed, if any, at the cursor, which is at the end of the text
func (h *window_handler) HandleGraphicsCommand(cmd *vt.GraphicsCommand, payload []byte) {
	h.graphics++
	p, ok := h.src.PlacedImage(h.generation, h.graphics)
	if !ok {
		return
	}
	row, col := h.cursor_row(), int(h.screen.Cursor.X)
	switch {
	case h.band != nil:
		col = h.band.cursor_x()
	case col >= int(h.screen.Columns()):
		// the cursor waits to wrap, the image is placed where the text after it starts
		row, col = row+1, 0
	}
	h.add_placement(placement{n: h.graphics, row: row, col: col, image: p.Image, g: p.Cmd})
}

func (h *window_handler) add_placement(p placement) {
	h.placements = append(h.placements, p)
	h.max_image_rows = max(h.max_image_rows, max_image_rows(&p.g))
	h.images_end = max(h.images_end, p.row+max_image_rows(&p.g))
}

func (h *window_handler) draw(text []rune) {
	if len(text) == 0 {
		return
	}
	if h.band != nil {
		h.band.draw(text)
	} else {
		h.screen.Draw(text)
	}
}

// Draw the text on the screen, noting the rows the lines after its hard line breaks start in
func (h *window_handler) Draw(text []rune) {
	if !is_hard_line_break(h.parser) {
		h.draw(text)
		return
	}
	for len(text) > 0 {
		idx := slices.Index(text, '\n')
		if idx < 0 {
			h.draw(text)
			return
		}
		h.draw(text[:idx])
		h.end_line()
		text = text[idx+1:]
	}
}

// Start a new line, at a hard line break
func (h *window_handler) end_line() {
	if b := h.band; b != nil {
		h.line_widths = append(h.line_widths, b.width)
		if h.on_line_end != nil {
			h.on_line_end(h.dropped+len(h.line_starts)-1, b.width)
		}
		b.width = 0
		b.draw_control('\n')
		// a new line is not a move back in the line, see band.rewound
		b.rewound = false
	} else {
		h.screen.Draw([]rune{'\n'})
	}
	h.line_starts = append(h.line_starts, h.cursor_row())
}

// The row of the window the cursor is in
func (h *window_handler) cursor_row() int {
	return int(h.screen.HistoryBuf().NumPushed()) + int(h.screen.Cursor.Y) + h.row_offset
}

// Change the formatting of the text drawn after
func (h *window_handler) SelectGraphicRendition(params []int32, is_group bool) {
	h.screen.SelectGraphicRendition(params, is_group)
}

// Draw text in multiple cells, as text that is scaled, which takes up the rows below too
func (h *window_handler) HandleMultiCellCommand(cmd *vt.MultiCellCommand, payload []byte) {
	if h.band != nil {
		h.band.multicell(cmd, payload)
	} else {
		h.screen.HandleMultiCellCommand(cmd, payload)
	}
}

// Make the text drawn after a hyperlink
func (h *window_handler) SetActiveHyperlink(id []byte, url []byte) {
	h.screen.SetActiveHyperlink(id, url)
	h.hyperlink_id, h.hyperlink_url = string(id), string(url)
}

// The checkpoints windows record in long lines, see parse_more(), for the
// number of columns lines are wrapped at, and the number of rows of long
// lines, which also depends on it.
type layout_cache struct {
	// Sorted by offset
	checkpoints []checkpoint
	line_rows   map[int]int
	// When lines are not wrapped, what is known about long lines
	lines map[int]*line_info
}

func new_layout_cache() *layout_cache {
	return &layout_cache{line_rows: map[int]int{}, lines: map[int]*line_info{}}
}

// What is known about a long line when lines are not wrapped, once it was
// laid out from its start, so that the parts of it before and after the band
// of a window need not be laid out again, see window.skip_outside_band()
type line_info struct {
	// The checkpoints in the first row of the line, sorted by offset, see
	// window.try_column_checkpoint()
	checkpoints []checkpoint
	// The number of columns the line takes up
	width int
	// Whether multiline chars are drawn in the line
	multiline bool
	// The offset from which no control char in the line moves the cursor
	// back or to another row, and no multiline chars are drawn, -1 if none
	// does, see band.rewound
	rewound_by int64
	// The images placed in the line, with their rows counted from its
	// first row, which are placed when parts of it are skipped
	placements []placement
}

func (self *layout_cache) add(cp checkpoint) {
	idx, found := slices.BinarySearchFunc(self.checkpoints, cp.offset, func(c checkpoint, offset int64) int { return int(c.offset - offset) })
	if !found {
		self.checkpoints = slices.Insert(self.checkpoints, idx, cp)
	}
}

// The last checkpoint before the row of the line, which a window can start at
// to lay out the row exactly, see window.exact_for()
func (self *layout_cache) before(line, row int) (checkpoint, bool) {
	is_before := func(c checkpoint) bool { return c.line < line || c.line == line && c.row < row }
	// the rows of checkpoints only go up as their offsets do, unless the
	// input moves the cursor back to the row above, which is rare enough not
	// to be worth searching for checkpoints better than the first one found
	idx, _ := slices.BinarySearchFunc(self.checkpoints, line, func(c checkpoint, line int) int {
		if is_before(c) {
			return -1
		}
		return 1
	})
	for idx--; idx >= 0; idx-- {
		if is_before(self.checkpoints[idx]) {
			return self.checkpoints[idx], true
		}
	}
	return checkpoint{}, false
}

// Where a part of the input is laid out in rows, from a checkpoint up to as
// far as it was needed. Rows are numbered from 0, the first row of the line of
// the checkpoint. Only the last rows are kept, see first_row(). Scaled text in
// the lines above the checkpoint, which can take up rows below it, is not
// drawn, so the rows near the checkpoint can be missing some of it, see
// exact_for().
type window struct {
	src        *Source
	generation uint64
	layout     layout
	// Where the window starts
	start checkpoint
	h     *window_handler
	// The offset of the input up to which it was parsed
	offset int64
	// The number of rows of history the screen keeps
	history uint
	// Where checkpoints in long lines are recorded, nil if they are not
	cache *layout_cache
	// The offset at which a checkpoint was last tried, see parse_more()
	tried_at int64
	// The number of bytes parsed
	parsed int64
	// When lines are not wrapped: the end of the data being parsed, whether
	// a part of the current line was skipped, see skip_outside_band(), the
	// offset by which the cursor last moved back in it, see line_info, and
	// the checkpoints in it, see try_column_checkpoint()
	data_end   int64
	skipped    bool
	rewound_by int64
	line_cps   []checkpoint
	// Whether the current line is long, see try_column_checkpoint()
	long_line bool
	// The index in the placements of the first one in the current line
	line_placements int
}

// Lay out the input from the checkpoint, keeping the last history rows that
// scroll off the top of the screen. Checkpoints in long lines are recorded in
// the cache, if any, which must be the one for the layout.
func new_window(src *Source, generation uint64, start checkpoint, l layout, history uint, cache *layout_cache) (*window, error) {
	l.columns = max(1, l.columns)
	s, err := vt.NewScreen(l.columns, screen_lines, history)
	if err != nil {
		return nil, err
	}
	// with the private flag false, LNM, so that a newline also returns to the
	// start of the line, as in the output of programs to a terminal
	s.SetMode(vt.LNM, false)
	s.Cursor.Style = start.style
	h := &window_handler{screen: s, line_starts: []int{0}, row_offset: start.row, graphics: start.graphics, src: src, generation: generation}
	if start.hyperlink_url != "" {
		h.SetActiveHyperlink([]byte(start.hyperlink_id), []byte(start.hyperlink_url))
	}
	if l.wrap {
		s.Cursor.X = start.x
	} else {
		// DECAWM is a private mode that is already shifted
		s.ResetMode(vt.DECAWM, false)
		if h.band, err = new_band(s, l.origin); err != nil {
			return nil, err
		}
	}
	if !start.clear_of_images {
		// images placed before the start, which the window does not know
		// of, can take up the rows after it, see try_checkpoint()
		h.images_end = h.cursor_row() + max_image_rows_reach
	}
	h.parser = vt.NewParser(h)
	ans := &window{src: src, generation: generation, layout: l, start: start, h: h, offset: start.offset, history: history, cache: cache, tried_at: -1, rewound_by: -1}
	if h.band != nil && cache != nil {
		h.on_line_end = ans.line_ended
	}
	return ans, nil
}

// Whether the checkpoint is at the start of a line. The checkpoints in long
// lines are never at the start of the first row, see try_checkpoint().
func (cp checkpoint) is_line_start() bool { return cp.row == 0 && cp.x == 0 }

// Parse more of the input, returns false if there is no more of it. When it
// gets to a multiple of row_checkpoint_interval it tries to record a
// checkpoint there, see try_checkpoint().
func (self *window) parse_more() bool {
	b := self.h.band
	if b != nil && self.cache != nil {
		self.skip_outside_band()
	}
	end := (self.offset/parse_step + 1) * parse_step
	data := self.src.DataAt(self.generation, self.offset, int(end-self.offset))
	if len(data) == 0 {
		return false
	}
	self.data_end = self.offset + int64(len(data))
	try := self.cache != nil && end%row_checkpoint_interval == 0 && end != self.tried_at && self.data_end == end
	if try {
		self.tried_at = end
		n := self.parse_to_safe_cut(data)
		data, try = data[:n], n < len(data)
	} else {
		self.h.parser.Parse(data)
	}
	self.offset += int64(len(data))
	self.parsed += int64(len(data))
	if b != nil && b.rewound {
		self.rewound_by, b.rewound = self.offset, false
	}
	if try {
		if b == nil {
			self.try_checkpoint()
		} else {
			self.try_column_checkpoint()
		}
	}
	return true
}

// Record a checkpoint in a line, when lines are not wrapped, if the window
// laid out all of the line before it exactly, it is in the first row of the
// line, no text was drawn after it, and no multiline chars can take up the
// rows of the cursor or below it, so that the columns after it can be laid
// out from it, unless the cursor moves back after it, see skip_outside_band().
func (self *window) try_column_checkpoint() {
	b := self.h.band
	line := self.last_line()
	x := b.cursor_x()
	if self.skipped || !self.exact_for(line, 0) || line == self.start.line && !self.start.is_line_start() {
		return
	}
	// lines are long enough to be worth recording what is known about them
	// if they cross a multiple of row_checkpoint_interval
	self.long_line = true
	if self.h.cursor_row() != self.line_start(line) || x == 0 || x < b.width || b.multiline_rows() > 0 {
		return
	}
	self.line_cps = append(self.line_cps, checkpoint{offset: self.offset, line: line, x: uint(x), style: self.h.screen.Cursor.Style, graphics: self.h.graphics,
		hyperlink_id: self.h.hyperlink_id, hyperlink_url: self.h.hyperlink_url})
}

// Called when a line ends, when lines are not wrapped, records what is known
// about it, if it is a long line that the window laid out all of exactly
func (self *window) line_ended(idx, width int) {
	b := self.h.band
	if b.rewound {
		// the cursor moved back in the data being parsed
		self.rewound_by, b.rewound = self.data_end, false
	}
	if line := self.start.line + idx; self.long_line && !self.skipped && self.exact_for(line, 0) {
		placements := slices.Clone(self.h.placements[self.line_placements:])
		for i := range placements {
			placements[i].row -= self.line_start(line)
		}
		self.cache.lines[line] = &line_info{checkpoints: self.line_cps, width: width, rewound_by: self.rewound_by, multiline: b.drew_multiline,
			placements: placements}
	}
	self.line_placements = len(self.h.placements)
	b.drew_multiline = false
	self.line_cps, self.skipped, self.rewound_by, self.long_line = nil, false, -1, false
}

// Skip the part of a long line before the band of the window, from a
// checkpoint in the line after which the cursor does not move back, or after
// the band, if the cursor does not move back after it, or all of it if it
// ends before the band, see line_info
func (self *window) skip_outside_band() {
	line := self.last_line()
	info := self.cache.lines[line]
	if info == nil {
		return
	}
	b := self.h.band
	x := b.cursor_x()
	if x >= b.origin+int(b.v.Columns()) && self.offset >= info.rewound_by || info.width <= b.origin && !info.multiline {
		if _, next, ok := self.src.CheckpointForLine(self.generation, line+1); ok && next.line == line+1 && next.offset > self.offset {
			self.skipped = true
			b.width = info.width
			self.place_skipped(info, line, next.graphics)
			self.h.end_line()
			self.restart_parser(next)
			return
		}
	}
	if x < b.origin && len(b.multiline) == 0 {
		for i := len(info.checkpoints) - 1; i >= 0; i-- {
			cp := info.checkpoints[i]
			if cp.offset <= self.offset || cp.offset < info.rewound_by {
				break
			}
			if int(cp.x) <= b.origin {
				b.restart_at(int(cp.x))
				self.place_skipped(info, line, cp.graphics)
				self.restart_parser(cp)
				self.skipped = true
				return
			}
		}
	}
}

// Place the images placed in the part of the line skipped, up to the
// graphics command that is the last one skipped, as they can reach the band
func (self *window) place_skipped(info *line_info, line, last int) {
	for _, p := range info.placements {
		if p.n > self.h.graphics && p.n <= last {
			p.row += self.line_start(line)
			self.h.add_placement(p)
		}
	}
}

// Parse the input from the checkpoint, in ground state
func (self *window) restart_parser(cp checkpoint) {
	self.h.screen.Cursor.Style = cp.style
	self.h.SetActiveHyperlink([]byte(cp.hyperlink_id), []byte(cp.hyperlink_url))
	self.h.parser = vt.NewParser(self.h)
	self.offset, self.h.graphics = cp.offset, cp.graphics
}

// Parse data up to where it can be cut, near its end, so that parsing can
// start again after the cut as if from the start of the line, from the
// formatting, hyperlink and position of the cursor, see try_checkpoint().
// That is where the parser is in ground state, just before a printable ASCII
// char after an ASCII byte, so that it does not combine with the char before.
// Returns the length parsed, all of data if there is no such place.
func (self *window) parse_to_safe_cut(data []byte) int {
	p := self.h.parser
	i := max(0, len(data)-max_checkpoint_shift)
	p.Parse(data[:i])
	for ; i < len(data); i++ {
		p.Parse(data[i : i+1])
		if i+1 < len(data) && data[i] < 0x80 && ' ' <= data[i+1] && data[i+1] < 0x7f && p.InGroundState() {
			return i + 1
		}
	}
	return len(data)
}

// Record a checkpoint at the offset parsed to, if the window lays out the row
// of the cursor exactly, and parsing again from there gives the same rows
// below it: when no multiline char takes up the rows of the cursor and below
// it, including the cells before the cursor, which text can be drawn in
// after a carriage return. Checkpoints are only needed in long lines, but are
// recorded in all lines, as they are only tried every row_checkpoint_interval.
func (self *window) try_checkpoint() {
	s := self.h.screen
	line := self.last_line()
	row := self.h.cursor_row() - self.line_start(line)
	if !self.exact_for(line, row) || (row == 0 && s.Cursor.X == 0) {
		return
	}
	for y := s.Cursor.Y; y < s.Lines(); y++ {
		if has_multiline_cells(s.Line(y).Cells) {
			return
		}
	}
	self.cache.add(checkpoint{offset: self.offset, line: line, row: row, x: s.Cursor.X, style: s.Cursor.Style, graphics: self.h.graphics,
		clear_of_images: self.h.images_end <= self.h.cursor_row(), hyperlink_id: self.h.hyperlink_id, hyperlink_url: self.h.hyperlink_url})
}

// Whether the rows of the line from the row on are laid out as they would be
// if the input was laid out from its start. The lines from a safe checkpoint
// at the start of a line on are, and those far enough below any other one,
// as scaled text above it cannot reach them. The rows below that of a
// checkpoint in a long line are, as no scaled text reaches below it, see
// try_checkpoint().
func (self *window) exact_for(line, row int) bool {
	if self.start.is_line_start() {
		return line >= self.start.line && (self.start.safe || self.start.line == 0 || line >= self.start.line+unsafe_lines)
	}
	return line > self.start.line || line == self.start.line && row > self.start.row
}

// Whether the window has the number of rows of the line, once it is parsed
// up to the start of the next line
func (self *window) counts_rows_of(line int) bool {
	return self.exact_for(line, 0) || line == self.start.line && !self.start.is_line_start()
}

// Whether the window has the row of the line, or can parse the input up to it
func (self *window) retains(line, row int) bool {
	switch {
	case line < self.start.line:
		return false
	case line > self.last_line():
		return true
	}
	return self.line_start(line)+row >= self.first_row()
}

// Parse the input until the line starts or the input ends. Returns false if the line did not start.
func (self *window) parse_to_line(line int) bool {
	for line-self.start.line-self.h.dropped >= len(self.h.line_starts) {
		if !self.parse_more() {
			return false
		}
	}
	return true
}

// Parse the input until the row and the one after it are complete, or the
// input ends. A row is complete once the cursor is far enough below it that
// drawing text cannot change it, which it can do by drawing over a part of a
// multiline char that is in the row.
func (self *window) parse_to_row(row int) {
	for self.h.cursor_row() <= row+unsafe_lines && self.parse_more() {
	}
}

// Parse all of the input
func (self *window) parse_to_end() {
	for self.parse_more() {
	}
}

// The number of the last line that started, which can have no rows yet
func (self *window) last_line() int {
	return self.start.line + self.h.dropped + len(self.h.line_starts) - 1
}

// The first row the window has, the rows above it scrolled off the history,
// or are not laid out, being above the start of the window
func (self *window) first_row() int {
	hb := self.h.screen.HistoryBuf()
	ans := int(hb.NumPushed()) - int(hb.Count()) + self.h.row_offset
	if !self.start.is_line_start() {
		// the row of the checkpoint is missing the text before it
		ans = max(ans, self.start.row+1)
	}
	return ans
}

// The number of rows parsed so far
func (self *window) num_rows() int {
	s := self.h.screen
	// the row the cursor is on has text if the cursor is not at its start, or
	// it was moved back to its start, by a carriage return, for example
	y := s.Cursor.Y
	if s.Cursor.X > 0 || has_text(s.Line(y).Cells) {
		y++
	}
	// multiline chars take up the rows below the row they are drawn on, which the cursor stays on
	for ; y < s.Lines(); y++ {
		if !has_multicell_cells(s.Line(y).Cells) {
			break
		}
	}
	ans := int(s.HistoryBuf().NumPushed()) + int(y) + self.h.row_offset
	if self.h.band != nil {
		// including the ones outside of the band
		ans = max(ans, self.h.cursor_row()+self.h.band.multiline_rows())
	}
	return ans
}

// Whether any of the cells have text
func has_text(cells []vt.Cell) bool {
	for i := range cells {
		if cells[i].HasText() || cells[i].W2.Is_multicell() != 0 {
			return true
		}
	}
	return false
}

// Whether any of the cells are part of a multicell char that takes up more
// than one row, unlike wide chars, which can be multicell chars too
func has_multiline_cells(cells []vt.Cell) bool {
	for i := range cells {
		if cells[i].W2.Is_multicell() != 0 && cells[i].W1.Scale() > 1 {
			return true
		}
	}
	return false
}

// Whether any of the cells are part of a multicell char
func has_multicell_cells(cells []vt.Cell) bool {
	for i := range cells {
		if cells[i].W2.Is_multicell() != 0 {
			return true
		}
	}
	return false
}

// The row the line starts in, which must have started, and not be one of the
// lines forgotten by forget_lines_before()
func (self *window) line_start(line int) int {
	return self.h.line_starts[line-self.start.line-self.h.dropped]
}

// The least number of lines forget_lines_before() forgets at once, as the
// ones that are kept are moved
const forget_batch = 4096

// Forget where the lines before line start, so that the memory of a window
// that reads its lines in order, as a search does, does not grow with the
// number of lines. The rows of these lines cannot be looked up after, so
// windows that show rows must not use it.
func (self *window) forget_lines_before(line int) {
	h := self.h
	n := min(line-self.start.line-h.dropped, len(h.line_starts)-1)
	if n < forget_batch || n < len(h.line_starts)/2 {
		return
	}
	h.line_starts = h.line_starts[:copy(h.line_starts, h.line_starts[n:])]
	if len(h.line_widths) > 0 {
		h.line_widths = h.line_widths[:copy(h.line_widths, h.line_widths[min(n, len(h.line_widths)):])]
	}
	h.dropped += n
}

// The number of columns the line takes up when lines are not wrapped, as far
// as it was parsed. The line must have started.
func (self *window) line_width(line int) int {
	if i := line - self.start.line - self.h.dropped; i < len(self.h.line_widths) {
		return self.h.line_widths[i]
	}
	return self.h.band.width
}

// The line the row is in, and the number of rows of the line above it. Rows
// past the start of the last line are in it. The row must not be in a line
// forgotten by forget_lines_before().
func (self *window) line_of_row(row int) (line, skip int) {
	if self.h.dropped > 0 && row < self.h.line_starts[0] {
		panic(fmt.Sprintf("row %d is in a line that the window forgot", row))
	}
	idx, found := slices.BinarySearch(self.h.line_starts, row)
	if !found {
		idx--
	}
	idx = max(0, idx)
	return self.start.line + self.h.dropped + idx, row - self.h.line_starts[idx]
}

// The rows first up to but not including limit, as text with the escape codes
// for their formatting and hyperlinks, ready to be written to a terminal at the
// start of a row, over what is there, see vt.Screen.RowCellsAsANSI(). Fewer
// rows are returned if they were not parsed, the rows the window does not
// have are blank.
func (self *window) rows(first, limit int) []string {
	return self.rect(first, limit, 0, self.layout.columns)
}

// The columns x_start up to but not including x_limit of the rows, as for
// rows(). Each row is written on its own, so that the multiline chars in it
// are written as the parts of them in it, and the rows can be written in any
// order, or only some of them.
func (self *window) rect(first, limit int, x_start, x_limit uint) []string {
	return self.rect_restyled(first, limit, x_start, x_limit, nil)
}

// As rect(), with the style of the cells changed by restyle, if not nil,
// which is called with the row of the window and the column of each cell
func (self *window) rect_restyled(first, limit int, x_start, x_limit uint, restyle func(row int, x uint, style *vt.CellStyle)) []string {
	first, limit = max(0, first), min(limit, self.num_rows())
	if first >= limit {
		return nil
	}
	// the rows of the screen are numbered from its first row, not counting
	// the rows pushed into its scrollback
	offset := int(self.h.screen.HistoryBuf().NumPushed()) + self.h.row_offset
	// rows the window does not have, or, when lines are not wrapped, rows
	// that multiline chars outside of the band take up, below the screen,
	// are blank, as the screen has no such rows
	var rs func(y int, x uint, style *vt.CellStyle)
	if restyle != nil {
		rs = func(y int, x uint, style *vt.CellStyle) { restyle(y+offset, x, style) }
	}
	return self.h.screen.PaddedRowsAsANSIRestyled(first-offset, limit-offset, x_start, x_limit, rs)
}

// The columns of the rows, as for rect(), without the blank cells after the
// text of each row, for writing them one below the other, see
// vt.Screen.RectAsANSI()
func (self *window) text_rect(first, limit int, x_start, x_limit uint) []string {
	first, limit = max(0, first), min(limit, self.num_rows())
	if first >= limit {
		return nil
	}
	offset := int(self.h.screen.HistoryBuf().NumPushed()) + self.h.row_offset
	return self.h.screen.RectAsANSI(first-offset, limit-offset, x_start, x_limit)
}
