// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// The URLs recognized are known-prefix://url-chars
type URLConfig struct {
	// The prefixes before the ://, lower case
	Prefixes []string
	// Chars that are never part of a URL
	ExcludedChars string
	// The expressions of the detect_url_regex option, for text that is not a URL, from CompileDetectURLRegex()
	Regexes []DetectURLRegex
}

// The default of the url_prefixes option, with no excluded chars
var DefaultURLConfig = &URLConfig{Prefixes: strings.Fields("file ftp ftps gemini git gopher http https irc ircs kitty mailto news sftp ssh")}

func (c *URLConfig) max_prefix_len() uint {
	ans := uint(0)
	for _, p := range c.Prefixes {
		ans = max(ans, uint(len([]rune(p))))
	}
	return ans
}

// See https://url.spec.whatwg.org/#url-code-points
func is_url_legal_char(ch rune) bool {
	if ch < 0xa0 {
		switch {
		case 'a' <= ch && ch <= 'z', 'A' <= ch && ch <= 'Z', '0' <= ch && ch <= '9':
			return true
		}
		return strings.ContainsRune("!$&'/:;@_~()*+,-.=?%#", ch)
	}
	if ch > 0x10fffd || (0xd800 <= ch && ch <= 0xdfff) { // outside valid unicode range or a surrogate
		return false
	}
	// non-characters
	return !((0xfdd0 <= ch && ch <= 0xfdef) || ch&0xfffe == 0xfffe)
}

func (c *URLConfig) is_url_char(ch rune) bool {
	return is_url_legal_char(ch) && !strings.ContainsRune(c.ExcludedChars, ch)
}

func (c *URLConfig) is_hostname_char(ch rune) bool {
	return ch == '[' || ch == ']' || c.is_url_char(ch)
}

// Whether the char can be removed from the end of a URL, to remove trailing punctuation
func can_strip_from_end_of_url(ch rune) bool {
	return wcswidth.CharPropsFor(ch).Is_punctuation() != 0 && !strings.ContainsRune("/&-)]}*", ch)
}

func (c *URLConfig) all_chars(chars []rune, is_ok func(rune) bool) bool {
	return !slices.ContainsFunc(chars, func(ch rune) bool { return !is_ok(ch) })
}

// The text of the cell
func (self Line) text_in_cell(x uint) []rune {
	c := &self.Cells[x]
	if c.Ch.Is_idx() != 0 {
		return self.text_cache.CharsAtIndex(c.Ch.Ch_or_idx())
	}
	return []rune{rune(c.Ch.Ch_or_idx())}
}

func (c *Cell) cell_scale() uint {
	if c.W2.Is_multicell() != 0 {
		return uint(c.W1.Scale())
	}
	return 1
}

// The extent of chars is found from the cells that actually continue them, as
// a multicell char can be split, so that the x of a cell does not give the
// position of the first cell of its char, and every step moves by at least one cell.

func (self Line) next_char_pos(x, num uint) uint {
	xnum := uint(len(self.Cells))
	for ; num > 0 && x < xnum; num-- {
		_, x = multicell_char_columns(self.Cells, x)
	}
	return x
}

// Returns the length of the line if there is no such char
func (self Line) prev_char_pos(x, num uint) uint {
	xnum := uint(len(self.Cells))
	if x >= xnum {
		return xnum
	}
	x, _ = multicell_char_columns(self.Cells, x)
	for ; num > 0; num-- {
		if x == 0 {
			return xnum
		}
		x, _ = multicell_char_columns(self.Cells, x-1)
	}
	return x
}

// Find :// at or before x, returns zero if not found
func (self Line) find_colon_slash(x, limit uint, cfg *URLConfig, scale uint) uint {
	xnum := uint(len(self.Cells))
	pos := min(x, xnum-1)
	const (
		ANY = iota
		FIRST_SLASH
		SECOND_SLASH
	)
	state := ANY
	limit = max(2, limit)
	if pos < limit {
		return 0
	}
	next_char_is := func(num uint, ch rune) bool {
		n := self.next_char_pos(pos, num)
		return n < xnum && self.Cells[n].IsChar(ch) && self.Cells[n].cell_scale() == scale
	}
	c := &self.Cells[pos]
	if c.IsChar(':') {
		if next_char_is(1, '/') && next_char_is(2, '/') {
			state = SECOND_SLASH
		}
	} else if c.IsChar('/') {
		if next_char_is(1, '/') {
			state = FIRST_SLASH
		}
	}
	for {
		if !cfg.all_chars(self.text_in_cell(pos), cfg.is_hostname_char) {
			return 0
		}
		switch state {
		case ANY:
			if c.IsChar('/') {
				state = FIRST_SLASH
			}
		case FIRST_SLASH:
			if c.IsChar('/') {
				state = SECOND_SLASH
			} else {
				state = ANY
			}
		case SECOND_SLASH:
			if c.IsChar(':') {
				return pos
			}
			if c.IsChar('/') {
				state = SECOND_SLASH
			} else {
				state = ANY
			}
		}
		pos = self.prev_char_pos(pos, 1)
		if pos >= xnum {
			break
		}
		c = &self.Cells[pos]
		if c.cell_scale() != scale || pos < limit {
			break
		}
	}
	return 0
}

func (self Line) prefix_matches(at uint, prefix []rune, scale uint) bool {
	if uint(len(prefix)) > at {
		return false
	}
	xnum := uint(len(self.Cells))
	for i := len(prefix) - 1; i >= 0; i-- {
		at = self.prev_char_pos(at, 1)
		if at >= xnum || self.Cells[at].cell_scale() != scale || !self.Cells[at].IsChar(prefix[i]) {
			return false
		}
	}
	return true
}

// The start of the URL prefix that ends just before at
func (self Line) has_url_prefix_at(at uint, cfg *URLConfig, scale uint) (uint, bool) {
	for _, p := range cfg.Prefixes {
		prefix := []rune(p)
		if uint(len(prefix)) > at {
			continue
		}
		if self.prefix_matches(at, prefix, scale) {
			if ans := self.prev_char_pos(at, uint(len(prefix))); ans < uint(len(self.Cells)) {
				return ans, true
			}
		}
	}
	return 0, false
}

// The position of the last char of the run of hostname chars from x that
// starts at or before limit, x if there is no such char after x
func (self Line) end_of_hostname_chars(x, limit uint, cfg *URLConfig, scale uint) uint {
	xnum := uint(len(self.Cells))
	pos := x
	for {
		n := self.next_char_pos(pos, 1)
		if n >= xnum || n > limit || self.Cells[n].cell_scale() != scale || !cfg.all_chars(self.text_in_cell(n), cfg.is_hostname_char) {
			break
		}
		pos = n
	}
	return pos
}

const MIN_URL_LEN = 5

func (self Line) has_url_beyond_colon_slash(x uint, cfg *URLConfig, scale uint) bool {
	xnum := uint(len(self.Cells))
	num_of_slashes, num_chars := 0, 0
	pos := x
	for {
		pos = self.next_char_pos(pos, 1)
		if pos >= xnum || num_chars >= MIN_URL_LEN+2 {
			break
		}
		num_chars++
		if self.Cells[pos].cell_scale() != scale {
			return false
		}
		text := self.text_in_cell(pos)
		if num_of_slashes < 3 {
			if !cfg.all_chars(text, cfg.is_hostname_char) {
				return false
			}
			if len(text) == 1 && text[0] == '/' {
				num_of_slashes++
			}
		} else if !cfg.all_chars(text, cfg.is_url_char) {
			return false
		}
	}
	return true
}

// Find the starting cell for a URL that contains the position x. A URL is
// defined as known-prefix://url-chars. If no URL is found the length of the
// line is returned.
func (self Line) URLStartAt(x uint, cfg *URLConfig) uint {
	xnum := uint(len(self.Cells))
	if x >= xnum || xnum <= MIN_URL_LEN+3 {
		return xnum
	}
	x, _ = multicell_char_columns(self.Cells, x)
	scale := self.Cells[x].cell_scale()
	// First look for :// ahead of x, in the hostname chars following x, so that
	// a char after the URL, such as a trailing space, does not prevent finding it
	ahead := self.end_of_hostname_chars(x, x+cfg.max_prefix_len()+3, cfg, scale)
	var limit uint
	if x >= 2 {
		limit = x - 2
	}
	if ds_pos := self.find_colon_slash(ahead, limit, cfg, scale); ds_pos != 0 && self.has_url_beyond_colon_slash(ds_pos, cfg, scale) {
		if t, found := self.has_url_prefix_at(ds_pos, cfg, scale); found && t <= x {
			return t
		}
	}
	ds_pos := self.find_colon_slash(x, 0, cfg, scale)
	if ds_pos == 0 || xnum < ds_pos+MIN_URL_LEN+3 || !self.has_url_beyond_colon_slash(ds_pos, cfg, scale) {
		return xnum
	}
	if t, found := self.has_url_prefix_at(ds_pos, cfg, scale); found {
		return t
	}
	return xnum
}

func (self Line) is_pos_ok_for_url(x uint, in_hostname bool, last_hostname_char_pos uint, cfg *URLConfig) bool {
	if x >= uint(len(self.Cells)) {
		return false
	}
	text := self.text_in_cell(x)
	if in_hostname && x <= last_hostname_char_pos {
		return cfg.all_chars(text, cfg.is_hostname_char)
	}
	return cfg.all_chars(text, cfg.is_url_char)
}

func url_sentinel_opener(sentinel rune) rune {
	switch sentinel {
	case ')':
		return '('
	case ']':
		return '['
	case '}':
		return '{'
	case '>':
		return '<'
	}
	return 0
}

// Whether the cell at n ends a URL that is enclosed in brackets. A closing
// bracket ends it only when it balances the bracket before the URL, so that
// URLs that contain brackets themselves, such as
// (https://en.wikipedia.org/wiki/Foo_(bar)), are not cut short. bracket_depth
// counts the brackets opened inside the URL and is updated for the cell, so
// this must be called exactly once per cell, in order.
func (self Line) is_url_sentinel(n uint, sentinel rune, bracket_depth *uint) bool {
	if sentinel == 0 {
		return false
	}
	opener := url_sentinel_opener(sentinel)
	if opener != 0 && self.Cells[n].IsChar(opener) {
		*bracket_depth++
		return false
	}
	if !self.Cells[n].IsChar(sentinel) {
		return false
	}
	if opener != 0 && *bracket_depth > 0 {
		*bracket_depth--
		return false
	}
	return true
}

// The number of brackets opened and not yet closed in the cells [start, end)
// of a URL. ok is false if the URL ends before end, at a sentinel that is not
// part of it.
func (self Line) url_bracket_depth(start, end uint, sentinel rune) (depth uint, ok bool) {
	if sentinel == 0 {
		return 0, true
	}
	xnum := uint(len(self.Cells))
	for n := start; n < end && n < xnum; n = self.next_char_pos(n, 1) {
		if self.is_url_sentinel(n, sentinel, &depth) {
			return depth, false
		}
	}
	return depth, true
}

// The end cell of the URL that contains x, or zero if there is none. If
// sentinel is not zero the URL ends before a cell containing it, unless it
// closes a bracket opened inside the URL. bracket_depth, if not nil, is the
// number of such brackets open before x and is updated to the number open
// after the URL.
func (self Line) URLEndAt(x uint, check_short bool, sentinel rune, bracket_depth *uint, next_line_starts_with_url_chars, in_hostname bool, last_hostname_char_pos uint, cfg *URLConfig) uint {
	xnum := uint(len(self.Cells))
	var depth uint
	if bracket_depth != nil {
		depth = *bracket_depth
	}
	is_not_ok := func(n uint) bool {
		return self.is_url_sentinel(n, sentinel, &depth) || !self.is_pos_ok_for_url(n, in_hostname, last_hostname_char_pos, cfg)
	}
	if x >= xnum || (check_short && xnum <= MIN_URL_LEN+3) || is_not_ok(x) {
		return 0
	}
	ans := x
	for {
		n := self.next_char_pos(ans, 1)
		if n >= xnum || is_not_ok(n) {
			break
		}
		ans = n
	}
	if self.next_char_pos(ans, 1) < xnum || !next_line_starts_with_url_chars {
		for ans > x && self.Cells[ans].Ch.Is_idx() == 0 && can_strip_from_end_of_url(rune(self.Cells[ans].Ch.Ch_or_idx())) {
			n := self.prev_char_pos(ans, 1)
			if n >= xnum || n < x {
				break
			}
			ans = n
		}
	}
	if bracket_depth != nil {
		*bracket_depth = depth
	}
	return ans
}

// Whether the line starts with chars that can be in a URL
func (self Line) StartsWithURLChars(in_hostname bool, cfg *URLConfig) bool {
	if in_hostname {
		return cfg.all_chars(self.text_in_cell(0), cfg.is_hostname_char)
	}
	return cfg.all_chars(self.text_in_cell(0), cfg.is_url_char)
}

// The first cell at or after start containing ch, or the length of the line if there is none
func (self Line) find_char(start uint, ch rune) uint {
	xnum := uint(len(self.Cells))
	for {
		if self.Cells[start].IsChar(ch) {
			return start
		}
		if start = self.next_char_pos(start, 1); start >= xnum {
			return xnum
		}
	}
}

// The char that ends the URL starting at url_start, based on the char before the URL, zero if none
func (self Line) URLSentinel(url_start uint) rune {
	var before rune
	if url_start > 0 && url_start < uint(len(self.Cells)) {
		if n := self.prev_char_pos(url_start, 1); n < uint(len(self.Cells)) {
			before = self.CharAt(n)
		}
	}
	switch before {
	case '"', '\'', '*':
		return before
	case '(':
		return ')'
	case '[':
		return ']'
	case '{':
		return '}'
	case '<':
		return '>'
	}
	return 0
}

// Detecting URLs in the screen

// The cells of the hyperlink or URL under the mouse, as a selection
func (self *Screen) add_url_range(start_x, start_y, end_x, end_y uint) {
	var r Selection
	r.start = SelectionBoundary{X: start_x, Y: start_y, In_left_half_of_cell: true}
	r.end = SelectionBoundary{X: end_x, Y: end_y}
	r.start_scrolled_by, r.end_scrolled_by = self.scrolled_by, self.scrolled_by
	self.url_ranges.items = append(self.url_ranges.items, r)
}

// Set the range of the URL, none is set if all the arguments are zero
func (self *Screen) mark_url(start_x, start_y, end_x, end_y uint) {
	self.url_ranges.clear()
	if start_x != 0 || start_y != 0 || end_x != 0 || end_y != 0 {
		self.add_url_range(start_x, start_y, end_x, end_y)
	}
}

// Add ranges for the cells in the line that have the hyperlink
func (self *Screen) mark_hyperlinks_in_line(line Line, id uint16, y uint) (found, found_nonzero_multiline bool) {
	var start uint
	in_range := false
	for x := range line.Cells {
		c := &line.Cells[x]
		has_hyperlink := c.W1.Hyperlink_id() == id
		if has_hyperlink && c.W2.Is_multicell() != 0 && c.W2.Y() > 0 {
			has_hyperlink = false
			found_nonzero_multiline = true
		}
		if in_range {
			if !has_hyperlink {
				self.add_url_range(start, y, uint(x)-1, y)
				in_range, start = false, 0
			}
		} else if has_hyperlink {
			start, in_range, found = uint(x), true, true
		}
	}
	if in_range {
		self.add_url_range(start, y, self.columns-1, y)
	}
	return
}

// Mark all the cells of the hyperlink at x, y, also across lines. Returns the id of the hyperlink, zero if there is none.
func (self *Screen) mark_hyperlink(x, y uint) uint16 {
	self.url_ranges.clear()
	if x >= self.columns || y >= self.lines {
		return 0
	}
	line := self.VisualLine(y)
	id := line.Cells[x].W1.Hyperlink_id()
	if id == 0 {
		return 0
	}
	ypos, last_marked_line := y, y
	for {
		found, found_nonzero_multiline := self.mark_hyperlinks_in_line(line, id, ypos)
		if found || found_nonzero_multiline {
			last_marked_line = ypos
		}
		if ypos == 0 {
			break
		}
		ypos--
		line = self.VisualLine(ypos)
		if last_marked_line-ypos >= 5 {
			break
		}
	}
	ypos, last_marked_line = y+1, y
	for ypos+1 < self.lines && ypos-last_marked_line < 5 {
		if found, _ := self.mark_hyperlinks_in_line(self.VisualLine(ypos), id, ypos); found {
			last_marked_line = ypos
		}
		ypos++
	}
	if len(self.url_ranges.items) > 1 {
		type sort_key struct{ x, y int }
		key := func(s *Selection) sort_key {
			d := s.iteration_data(self.columns, 0, 0)
			return sort_key{int(d.first.x), d.y}
		}
		slices.SortStableFunc(self.url_ranges.items, func(a, b Selection) int {
			ka, kb := key(&a), key(&b)
			if ka.y != kb.y {
				return ka.y - kb.y
			}
			return ka.x - kb.x
		})
	}
	return id
}

func (self *Screen) hyperlink_id_for_range(sel *Selection) uint16 {
	idata := sel.iteration_data(self.columns, -int(self.historybuf.Count()), 0)
	for y := idata.y; y < idata.y_limit && y < int(self.lines); y++ {
		line := self.range_line(y)
		xr := idata.xrange_for(y, line)
		for x := xr.x; x < xr.x_limit; x++ {
			if id := line.Cells[x].W1.Hyperlink_id(); id != 0 {
				return id
			}
		}
	}
	return 0
}

// The URL of the hyperlink at x, y in the viewport, marking its cells as the current URL. Empty if there is no hyperlink.
func (self *Screen) HyperlinkAt(x, y uint) string {
	self.mark_hyperlink(x, y)
	if len(self.url_ranges.items) == 0 {
		return ""
	}
	if hid := self.hyperlink_id_for_range(&self.url_ranges.items[0]); hid != 0 {
		return self.Hyperlinks.Get(hid, true)
	}
	return ""
}

// The text of the cells of the current URL, if there is one
func (self *Screen) CurrentURLText() (string, bool) {
	var ans strings.Builder
	found := false
	for i := range self.url_ranges.items {
		if s := &self.url_ranges.items[i]; !s.is_empty() {
			found = true
			for _, x := range self.text_for_range(s, false, false) {
				ans.WriteString(x)
			}
		}
	}
	return ans.String(), found
}

// The position of the last char of the hostname in the URL starting at url_start, or the length of the line if there is none
func (self Line) last_hostname_char_pos(url_start uint) uint {
	xnum := uint(len(self.Cells))
	slash_count := 0
	for url_start < xnum {
		pos := self.find_char(url_start, '/')
		if pos >= xnum {
			return xnum
		}
		if slash_count++; slash_count > 2 {
			return self.prev_char_pos(pos, 1)
		}
		url_start = self.next_char_pos(pos, 1)
	}
	return xnum
}

// A URL that does not end on the line continues on the lines below it, if they start with URL chars
func (self *Screen) extend_url(cfg *URLConfig, line Line, x, y *uint, sentinel rune, bracket_depth *uint, newlines_allowed bool, last_hostname_char_pos, scale uint) {
	orig_y := *y
	depth_at_line_start := *bracket_depth
	for count := 0; count < 20; count++ {
		xnum := uint(len(line.Cells))
		in_hostname := last_hostname_char_pos >= xnum
		has_newline := line.Cells[xnum-1].W1.Next_char_was_wrapped() == 0
		if has_newline && !newlines_allowed {
			break
		}
		// a wide char that did not fit on the line leaves blank cells at its end
		num_blanks := uint(0)
		if limit := line.next_char_pos(*x, 1); limit < xnum {
			if num_blanks = xnum - limit; has_newline || xlimit_for_line(line.Cells) > limit {
				break
			}
		}
		next_line_starts_with_url_chars := false
		if *y+2*scale < self.lines {
			next := self.VisualLine(*y + 2*scale)
			next_line_starts_with_url_chars = next.StartsWithURLChars(in_hostname, cfg)
			has_newline = !self.visual_line_is_continued(*y + 2*scale)
			if next_line_starts_with_url_chars && has_newline && !newlines_allowed {
				next_line_starts_with_url_chars = false
			}
			if sentinel != 0 && *bracket_depth == 0 && next_line_starts_with_url_chars && next.Cells[0].IsChar(sentinel) {
				next_line_starts_with_url_chars = false
			}
		}
		if *y+scale >= self.lines {
			break
		}
		line = self.VisualLine(*y + scale)
		if num_blanks > 0 && blanks_are_text(num_blanks, line.Cells) {
			break
		}
		if in_hostname {
			last_hostname_char_pos = line.find_char(0, '/')
			if last_hostname_char_pos < xnum {
				if last_hostname_char_pos = line.prev_char_pos(last_hostname_char_pos, 1); last_hostname_char_pos >= xnum {
					in_hostname = false
				}
			}
		}
		depth_before := *bracket_depth
		new_x := line.URLEndAt(0, false, sentinel, bracket_depth, next_line_starts_with_url_chars, in_hostname, last_hostname_char_pos, cfg)
		if new_x == 0 && !line.StartsWithURLChars(in_hostname, cfg) {
			*bracket_depth = depth_before
			break
		}
		depth_at_line_start = depth_before
		*y += scale
		*x = new_x
	}
	if sentinel != 0 && depth_at_line_start == 0 && *x == 0 && *y > orig_y {
		line = self.VisualLine(*y)
		if line.Cells[0].IsChar(sentinel) {
			*y -= scale
			line = self.VisualLine(*y)
			start, _ := multicell_char_columns(line.Cells, uint(len(line.Cells))-1)
			*x = start
		}
	}
}

// Detect a hyperlink or URL at x, y in the viewport. Returns the id of the hyperlink if there is one, -1 if there is a
// URL, otherwise zero. If mark is true the cells of the URL or hyperlink are marked as the current URL.
func (self *Screen) DetectURL(cfg *URLConfig, x, y uint, mark bool) int {
	if y >= self.lines || x >= self.columns {
		return 0
	}
	line := self.VisualLine(y)
	if c := &line.Cells[x]; c.W2.Is_multicell() != 0 && c.W1.Scale() > 1 && c.W2.Y() != 0 {
		// Move to the top row of the char
		ref := *c
		ry := ref.W2.Y()
		for ; ry != 0 && y != 0; ry, y = ry-1, y-1 {
			if !self.VisualLine(y - 1).Cells[x].continues_multicell_char(&ref, ry-1) {
				break
			}
		}
		if ry != 0 {
			return 0
		}
		line = self.VisualLine(y)
	}
	x, _ = multicell_char_columns(line.Cells, x)
	if hid := line.Cells[x].W1.Hyperlink_id(); hid != 0 {
		if mark {
			self.mark_hyperlink(x, y)
		} else {
			self.mark_url(0, 0, 0, 0)
		}
		return int(hid)
	}
	xnum := uint(len(line.Cells))
	var sentinel rune
	var bracket_depth uint
	newlines_allowed := !strings.ContainsRune(cfg.ExcludedChars, '\n')
	last_hostname_char_pos := self.columns
	var url_end uint
	url_start := line.URLStartAt(x, cfg)
	scale := uint(1)
	if url_start < xnum {
		scale = line.Cells[url_start].cell_scale()
		next_line_starts_with_url_chars := false
		if y+scale < self.lines {
			next := self.VisualLine(y + scale)
			next_line_starts_with_url_chars = next.StartsWithURLChars(last_hostname_char_pos >= xnum, cfg)
			if next_line_starts_with_url_chars && !newlines_allowed && !self.visual_line_is_continued(y+scale) {
				next_line_starts_with_url_chars = false
			}
		}
		sentinel = line.URLSentinel(url_start)
		last_hostname_char_pos = line.last_hostname_char_pos(url_start)
		// The mouse is after the end of the URL if a sentinel that is not part of it is before x
		var ok bool
		if bracket_depth, ok = line.url_bracket_depth(url_start, x, sentinel); ok {
			url_end = line.URLEndAt(x, true, sentinel, &bracket_depth, next_line_starts_with_url_chars, x <= last_hostname_char_pos, last_hostname_char_pos, cfg)
		}
	}
	has_url := url_end > url_start
	if has_url {
		y_extended := y
		self.extend_url(cfg, line, &url_end, &y_extended, sentinel, &bracket_depth, newlines_allowed, last_hostname_char_pos, scale)
		self.mark_url(url_start, y, url_end, y_extended)
	} else if len(cfg.Regexes) > 0 && self.detect_url_with_regex(cfg.Regexes, x, y) {
		has_url = true
	}
	if !has_url || !mark {
		self.mark_url(0, 0, 0, 0)
	}
	if has_url {
		return -1
	}
	return 0
}
