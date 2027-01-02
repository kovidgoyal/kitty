// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"slices"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// The default for View.max_lag
const default_max_lag = 64 * 1024

// The number of layouts whose checkpoints and rows of long lines are cached
const max_layout_caches = 4

// Long lines whose number of rows is cached have at least this many rows
const min_cached_line_rows = 64

// What of the input is shown in a window of the terminal, height rows starting
// at a row of a line. The rows are got from a window, see window, which is
// laid out again from a later checkpoint when the view moves down far enough,
// and from an earlier one when it moves up above the rows the window has, so
// only the part of the input around the view is laid out. The checkpoints
// are those of the source, at the start of lines, and the ones windows record
// in long lines, so that the rows of a long line can be laid out exactly
// without laying out all of the line before them. Lines are either wrapped at
// the width of the view, or not, in which case the view shows the columns of
// the lines starting at x. Not safe for concurrent use.
type View struct {
	src             *Source
	columns, height uint
	// Whether the view stays at the end of the input when it grows, if it is there
	follow bool
	// Whether lines are wrapped
	wrap bool
	// The first row shown is the row of line that has the cell col of the
	// line, as if all rows were as wide as the view. It does not change when
	// the width of the view does, so that the view keeps showing about the
	// same part of a long line, see skip().
	line, col int
	// The first column of the lines shown when they are not wrapped
	x          int
	win        *window
	generation uint64
	// The checkpoints and rows of long lines for the layouts the input was
	// laid out in, by the number of columns, 0 for lines that are not wrapped
	caches map[uint]*layout_cache
	// How far in the input the window can start before the checkpoint that
	// would be used for the first row shown, before it is laid out again,
	// which limits how much of the input is laid out
	max_lag int64
	// The search whose matches are highlighted, if any, and the match that
	// was gone to, if has_current, and where it was shown, see ShowMatch()
	search      *Search
	current     Match
	has_current bool
	current_at  match_position
	// The styles of the cells of matches and of the match that was gone to
	match_style, current_style func(*vt.CellStyle)
	// The columns of a row that are selected, see SetSelection()
	selection_bounds func(line, row, max_x int) (start, end int)
	selection_style  func(*vt.CellStyle)
	// The cell the mouse is over, in the columns and rows of RowInfo, the
	// cells of the hyperlink there, if any, having their style changed by
	// hover_style, if not nil, see SetHover()
	hover_x, hover_y int
	hover_style      func(*vt.CellStyle)
	// Changes the style of all the cells of the text, before those of the
	// selection, the matches and the hyperlink under the mouse, nil for none,
	// see SetTextStyle()
	text_style func(*vt.CellStyle)
	// The size of a cell in pixels, zero if not known, in which case no images are shown
	cell_width, cell_height int
	// How the picture of the source is shown, nil if it has none, see picture.go
	picture *picture_layout
	// Counts the rows of the input, see rows.go, and is called by the
	// goroutine counting them when it is done, nil for counting them
	// when they are needed instead, as in tests
	rows         *row_counter
	rows_counted func()
	// Whether the rows are not counted, for a view that is rendered once
	no_row_count bool
	// The row at which the line gone to by a jump is shown
	jump_target jump_target
}

// Set the size of a cell in pixels, for laying out images
func (self *View) SetCellSize(width, height int) { self.cell_width, self.cell_height = width, height }

// The images in the view, whose rows start at the row top of the window, see images.go
func (self *View) images_shown(w *window, top int) (ans []shown_image) {
	if self.cell_width <= 0 || self.cell_height <= 0 {
		return
	}
	if self.picture != nil {
		return self.picture_shown()
	}
	// placements are sorted by row, so only those starting in the rows an image can reach the view from are looked at
	ps := w.h.placements
	first, _ := slices.BinarySearchFunc(ps, top-w.h.max_image_rows, func(p placement, row int) int { return p.row - row })
	for i := first; i < len(ps) && ps[i].row < top+int(self.height); i++ {
		p := &ps[i]
		x := p.col
		if !self.wrap {
			x -= self.x
		}
		if s, ok := p.shown(x, p.row-top, int(self.columns), int(self.height), self.cell_width, self.cell_height); ok {
			ans = append(ans, s)
		}
	}
	return
}

// A view of the input, which stays at the end of it as it grows if follow is set and it is at the end
func NewView(src *Source, follow bool) *View {
	generation, _, _ := src.State()
	return &View{src: src, follow: follow, wrap: true, columns: 80, generation: generation, caches: map[uint]*layout_cache{}, max_lag: default_max_lag}
}

// The row of the line that is the first one shown, see View.col
func (self *View) skip() int { return self.col / int(self.columns) }

func (self *View) set_skip(skip int) { self.col = skip * int(self.columns) }

// The number of rows of history the window keeps, enough for the rows shown
// and those parsed after them, see parse_step
func (self *View) history_rows() uint { return 2*self.height + 1024 }

// The layout cache for the layout of the view
func (self *View) cache() *layout_cache {
	key := uint(0)
	if self.wrap {
		key = self.columns
	}
	c := self.caches[key]
	if c == nil {
		if len(self.caches) >= max_layout_caches {
			clear(self.caches)
		}
		c = new_layout_cache()
		self.caches[key] = c
	}
	return c
}

// Whether the window has the layout of the view, for lines that are not
// wrapped, whether its band has the columns shown, with enough columns on
// either side that chars cut by its sides are not shown, see band.
func (self *View) has_layout(w *window) bool {
	l := w.layout
	if l.wrap != self.wrap {
		return false
	}
	if self.wrap {
		return l.columns == self.columns
	}
	return (l.origin == 0 || self.x >= l.origin+band_edge) && self.x+int(self.columns)+band_edge <= l.origin+int(l.columns)
}

// The layout for the view, with a band that has room for scrolling sideways
// on either side when lines are not wrapped
func (self *View) layout() layout {
	if self.wrap {
		return layout{wrap: true, columns: self.columns}
	}
	margin := band_edge + max(64, int(self.columns)/2)
	origin := max(0, self.x-margin) &^ 7
	return layout{columns: uint(self.x+int(self.columns)+margin-origin+7) &^ 7, origin: origin}
}

// The last checkpoint from which the row of the line is laid out exactly, see window.exact_for()
func (self *View) checkpoint_for(line, row int) checkpoint {
	_, cp, ok := self.src.CheckpointForLine(self.generation, line)
	// images placed in the lines above can reach the line
	first, images_above := line, ok && cp.image_lines > 0
	if images_above {
		first = cp.line - cp.image_lines
		_, cp, ok = self.src.CheckpointForLine(self.generation, first)
	}
	if ok && !cp.safe {
		_, cp, ok = self.src.CheckpointForLine(self.generation, first-unsafe_lines)
	}
	if !ok {
		// the input started again, the view is reset by SourceChanged(),
		// until then it shows an empty window
		cp = checkpoint{}
	}
	if self.wrap {
		// a checkpoint that no image placed before it reaches, in the line
		// or above, as a window laid out from it would not know of the image
		if c, ok := self.cache().before(line, row); ok && c.offset > cp.offset && c.clear_of_images {
			cp = c
		}
	}
	return cp
}

// The window to get the row of the line from, which lays it out exactly, see checkpoint_for()
func (self *View) window_for(line, row int) (*window, error) {
	return self.window_from(self.checkpoint_for(line, row), line, row)
}

// The window to get the row of the line from, the current one if it lays it
// out exactly and does not start too far before the checkpoint, or one laid
// out from the checkpoint
func (self *View) window_from(cp checkpoint, line, row int) (*window, error) {
	if w := self.win; w != nil && w.generation == self.generation && self.has_layout(w) && w.history >= self.history_rows() &&
		w.start.offset <= cp.offset && cp.offset-w.start.offset <= self.max_lag && w.exact_for(line, row) && w.retains(line, row) {
		return w, nil
	}
	w, err := new_window(self.src, self.generation, cp, self.layout(), self.history_rows(), self.cache())
	if err != nil {
		return nil, err
	}
	self.win = w
	return w, nil
}

// The window to get the rows from and the first row shown in it. If the line
// of the view is not in the input, which can only be the case for an empty
// window, see checkpoint_for(), it is moved to the last line.
func (self *View) locate() (*window, int, error) {
	w, err := self.window_for(self.line, self.skip())
	if err != nil {
		return nil, 0, err
	}
	if !w.parse_to_line(self.line) {
		self.line, self.col = w.last_line(), 0
	}
	return w, w.line_start(self.line) + self.skip(), nil
}

// The number of rows of the line, and whether it is the last line. Parses
// the input up to the start of the next line, the rows of the last line are
// those parsed so far.
func (self *View) rows_of_line(line int) (int, bool, error) {
	c := self.cache()
	if n, ok := c.line_rows[line]; ok {
		return n, false, nil
	}
	var err error
	w := self.win
	switch {
	case self.win_counts_rows_of(line):
		// the window has the line, the rows of which do not depend on its
		// band when lines are not wrapped
	default:
		// the rows of a long line are counted from a checkpoint in it, if
		// there is one, as the rows above it in the line are known, unless
		// images placed before it reach it, as the window can be shown
		if cp, ok := c.before(line+1, 0); ok && self.wrap && cp.line == line && cp.clear_of_images {
			w, err = self.window_from(cp, line, cp.row+1)
		} else {
			w, err = self.window_for(line, 0)
		}
	}
	if err != nil {
		return 0, false, err
	}
	if !w.parse_to_line(line + 1) {
		w.parse_to_end()
		return max(0, w.num_rows()-w.line_start(line)), true, nil
	}
	n := w.line_start(line+1) - w.line_start(line)
	if n >= min_cached_line_rows {
		c.line_rows[line] = n
	}
	return n, false, nil
}

// Whether the window has the line and can count its rows
func (self *View) win_counts_rows_of(line int) bool {
	w := self.win
	return w != nil && w.generation == self.generation && w.layout.wrap == self.wrap && (!self.wrap || w.layout.columns == self.columns) &&
		w.counts_rows_of(line) && line <= w.last_line()
}

// Whether the line is known to have more than n rows, as the window laid out
// the rows after them, which are complete, see window.parse_to_row(). Then the
// rows of the line need not be counted, which means laying out all of it, a
// long time for a long line, which is not cached if it is the last.
func (self *View) has_more_rows_than(line, n int) bool {
	if !self.win_counts_rows_of(line) {
		return false
	}
	w := self.win
	row := w.line_start(line) + n
	if line < w.last_line() {
		return row < w.line_start(line+1)
	}
	return row < w.h.cursor_row()-unsafe_lines
}

// Scroll down, without checking for the end of the input, returns the
// number of rows scrolled
func (self *View) scroll_down(rows int) (scrolled int, err error) {
	for rows > 0 {
		if _, _, err := self.locate(); err != nil {
			return scrolled, err
		}
		skip := self.skip()
		if self.has_more_rows_than(self.line, skip+rows) {
			self.set_skip(skip + rows)
			return scrolled + rows, nil
		}
		n, is_last, err := self.rows_of_line(self.line)
		if err != nil {
			return scrolled, err
		}
		if skip+rows < n || is_last {
			to := min(skip+rows, max(skip, n))
			self.set_skip(to)
			return scrolled + to - skip, nil
		}
		rows -= n - skip
		scrolled += n - skip
		self.line, self.col = self.line+1, 0
	}
	return scrolled, nil
}

// Scroll up, not past the start of the input, returns the number of rows scrolled
func (self *View) scroll_up(rows int) (scrolled int, err error) {
	for rows > 0 {
		skip := self.skip()
		if skip >= rows {
			self.set_skip(skip - rows)
			return scrolled + rows, nil
		}
		rows -= skip
		scrolled += skip
		if self.line == 0 {
			self.col = 0
			return scrolled, nil
		}
		self.line--
		n, _, err := self.rows_of_line(self.line)
		if err != nil {
			return scrolled, err
		}
		self.set_skip(n)
	}
	return scrolled, nil
}

// Parse the input as far as needed to show the rows of the view, returns the
// window and the first row shown in it
func (self *View) parse_shown() (*window, int, error) {
	w, top, err := self.locate()
	if err != nil {
		return nil, 0, err
	}
	w.parse_to_row(top + int(self.height))
	return w, top, nil
}

// Keep the view from being so far down that the last page is not full
func (self *View) clamp() error {
	_, err := self.clamped()
	return err
}

// As clamp(), returns the number of rows scrolled up
func (self *View) clamped() (int, error) {
	w, top, err := self.parse_shown()
	if err != nil {
		return 0, err
	}
	if missing := int(self.height) - (w.num_rows() - top); missing > 0 {
		return self.scroll_up(missing)
	}
	return 0, nil
}

// Whether the last row of the input is shown
func (self *View) at_end() (bool, error) {
	w, top, err := self.parse_shown()
	if err != nil {
		return false, err
	}
	return w.num_rows() <= top+int(self.height), nil
}

// Keep the first row shown in its line, after the layout changed
func (self *View) relayout() error {
	n, _, err := self.rows_of_line(self.line)
	if err != nil {
		return err
	}
	if self.skip() >= n {
		self.set_skip(max(0, n-1))
	}
	return nil
}

// Change the layout with change(), keeping the first row shown, or the last
// one if the view is at the end and follows the input
func (self *View) change_layout(change func()) error {
	stay_at_end := false
	if self.follow && self.height > 0 {
		var err error
		if stay_at_end, err = self.at_end(); err != nil {
			return err
		}
	}
	change()
	if err := self.relayout(); err != nil {
		return err
	}
	if stay_at_end {
		return self.ScrollToEnd()
	}
	return self.clamp()
}

// Change the size of the window of the terminal
func (self *View) SetSize(columns, height uint) error {
	return self.change_layout(func() { self.columns, self.height = max(1, columns), height })
}

// Whether lines are wrapped
func (self *View) Wrap() bool { return self.wrap }

// Wrap lines, or not, keeping the line shown first. When lines are wrapped,
// the first row shown is the one with the first column shown when they were
// not.
func (self *View) SetWrap(wrap bool) error {
	if wrap == self.wrap {
		return nil
	}
	return self.change_layout(func() {
		self.wrap = wrap
		if wrap {
			self.col = self.x
		} else {
			self.col = 0
		}
	})
}

// Scroll down by rows, up if negative, not past the start or past the last full page
func (self *View) ScrollBy(rows int) error {
	_, err := self.ScrollRows(rows)
	return err
}

// As ScrollBy(), returns the number of rows scrolled, negative if up
func (self *View) ScrollRows(rows int) (scrolled int, err error) {
	if rows > 0 {
		scrolled, err = self.scroll_down(rows)
	} else {
		scrolled, err = self.scroll_up(-rows)
		scrolled = -scrolled
	}
	if err != nil {
		return scrolled, err
	}
	up, err := self.clamped()
	return scrolled - up, err
}

// Scroll by a number of pages, positive is down, a page overlaps the previous one by a row
func (self *View) ScrollPages(pages int) error {
	return self.ScrollBy(pages * max(1, int(self.height)-1))
}

// Scroll by a number of half pages, positive is down
func (self *View) ScrollHalfPages(halves int) error {
	return self.ScrollBy(halves * max(1, int(self.height)/2))
}

// Show the start of the input
func (self *View) ScrollToStart() error {
	self.line, self.col = 0, 0
	return self.clamp()
}

// Show the end of the input
func (self *View) ScrollToEnd() error {
	_, _, num_lines := self.src.State()
	w, err := self.window_for(max(0, num_lines-1), math.MaxInt/2)
	if err != nil {
		return err
	}
	w.parse_to_end()
	line, skip := w.line_of_row(w.num_rows())
	self.line = line
	self.set_skip(skip)
	return self.clamp()
}

// The number of columns the longest line shown takes up, when lines are not wrapped
func (self *View) longest_line_shown() (int, error) {
	if self.wrap {
		return 0, nil
	}
	if self.picture != nil {
		return self.picture.cols, nil
	}
	w, top, err := self.parse_shown()
	if err != nil {
		return 0, err
	}
	first, _ := w.line_of_row(top)
	last, _ := w.line_of_row(top + max(1, int(self.height)) - 1)
	ans := 0
	for line := first; line <= last; line++ {
		ans = max(ans, w.line_width(line))
	}
	return ans, nil
}

// The first column shown when lines are not wrapped
func (self *View) X() int { return self.x }

// Scroll sideways by columns, to the right if positive, when lines are not
// wrapped, not further right than needed to show the end of the longest line
// shown
func (self *View) ScrollSideways(columns int) error {
	_, err := self.ScrollColumns(columns)
	return err
}

// As ScrollSideways(), returns the number of columns scrolled, negative if left
func (self *View) ScrollColumns(columns int) (int, error) {
	if self.wrap || columns == 0 {
		return 0, nil
	}
	before := self.x
	if columns < 0 {
		self.x = max(0, self.x+columns)
		return self.x - before, nil
	}
	longest, err := self.longest_line_shown()
	if err != nil {
		return 0, err
	}
	self.x = max(self.x, min(self.x+columns, longest-int(self.columns)))
	return self.x - before, nil
}

// Show the end of the longest line shown at the right edge, when lines are not wrapped
func (self *View) ScrollToLineEnd() error {
	if self.wrap {
		return nil
	}
	longest, err := self.longest_line_shown()
	if err == nil {
		self.x = max(0, longest-int(self.columns))
	}
	return err
}

// Show the start of the lines
func (self *View) ScrollToLineStart() error {
	self.x = 0
	return nil
}

// Called when the input has grown or started again, scrolls to the end if the
// view was there and follows, or to the start if the input started again,
// with other lines, rather than restyled, see Source.Restyle()
func (self *View) SourceChanged(was_at_end bool) error {
	if generation, _, _ := self.src.State(); generation != self.generation {
		// the position is kept in the lines that are the same, or that
		// continue them after the tail of live input was replaced
		_, unchanged := self.src.Unchanged(self.generation)
		same_lines := unchanged || self.src.SameLines(self.generation)
		self.generation, self.win = generation, nil
		clear(self.caches)
		if !same_lines {
			self.line, self.col, self.x = 0, 0, 0
		}
	}
	if self.follow && was_at_end {
		return self.ScrollToEnd()
	}
	return self.clamp()
}

// What to show of the input in the window of the terminal
type Frame struct {
	// The rows, each is text with the escape codes for its formatting and
	// hyperlinks. Fewer rows than the height at the end of the input.
	Rows []string
	// A description of where the view is in the input, for the status line
	Status string
	// Whether the last row of the input is shown
	AtEnd bool
	// The number of lines of the input
	NumLines int
	// The first row shown, counting from the first row of the input, and the
	// number of rows of the input, if they are counted, see rows.go
	FirstRow, NumRows int
	RowsCounted       bool
	// What is in the rows, one for each row that has text
	Info []RowInfo
	// The images shown, see images.go
	Images []shown_image
}

// The columns from up to but not including limit of the rows shown, counted
// from the first column shown, as for Frame.Rows, for drawing the columns
// that are scrolled into view sideways
func (self *View) RenderColumns(from, limit uint) ([]string, error) {
	w, top, err := self.parse_shown()
	if err != nil {
		return nil, err
	}
	x := uint(self.x - w.layout.origin)
	bottom := top + int(self.height)
	return self.styled_rows(w, top, bottom, self.row_info(w, top, bottom), x+min(from, self.columns), x+min(limit, self.columns)), nil
}

// The number of lines up to the end of the last line shown, the lines of
// the input from the start that are written to the terminal on quitting
// with --dump-on-exit=to-current
func (self *View) LinesToEndOfShown() (int, error) {
	w, top, err := self.parse_shown()
	if err != nil {
		return 0, err
	}
	bottom := min(top+int(self.height), w.num_rows())
	if bottom <= top {
		return 0, nil
	}
	line, _ := w.line_of_row(bottom - 1)
	return line + 1, nil
}

// What to show of the input
func (self *View) Render() (ans Frame, err error) {
	w, top, err := self.parse_shown()
	if err != nil {
		return ans, err
	}
	bottom := top + int(self.height)
	ans.Info = self.row_info(w, top, bottom)
	if self.wrap {
		ans.Rows = self.styled_rows(w, top, bottom, ans.Info, 0, w.layout.columns)
	} else {
		x := uint(self.x - w.layout.origin)
		ans.Rows = self.styled_rows(w, top, bottom, ans.Info, x, x+self.columns)
	}
	ans.AtEnd = w.num_rows() <= bottom
	ans.Images = self.images_shown(w, top)
	_, size, num_lines := self.src.State()
	ans.NumLines = num_lines
	if ans.FirstRow, ans.NumRows, ans.RowsCounted, err = self.row_position(w, len(ans.Rows)); err != nil {
		return ans, err
	}
	switch {
	case size == 0:
		ans.Status = "(empty)"
	case ans.AtEnd:
		ans.Status = "(END)"
	case ans.RowsCounted:
		// the percentage of the rows down to the last one shown
		ans.Status = fmt.Sprintf("%d%%", 100*(ans.FirstRow+max(1, len(ans.Rows)))/max(1, ans.NumRows))
	default:
		last, _ := w.line_of_row(max(top, bottom-1))
		ans.Status = fmt.Sprintf("%d%%", 100*(last+1)/max(1, num_lines, last+1))
	}
	if p := self.src.Picture(); p != nil {
		if int(self.height) < num_lines {
			ans.Status = p.String() + " " + ans.Status
		} else {
			// all of it is shown
			ans.Status = p.String()
		}
	}
	return ans, nil
}
