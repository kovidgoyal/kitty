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

func (c *URLConfig) is_hostname_char(ch rune) bool { return ch == '[' || ch == ']' || c.is_url_char(ch) }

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

// The end cell of the URL that contains x, or zero if there is none. If
// sentinel is not zero the URL ends before a cell containing it.
func (self Line) URLEndAt(x uint, check_short bool, sentinel rune, next_line_starts_with_url_chars, in_hostname bool, last_hostname_char_pos uint, cfg *URLConfig) uint {
	xnum := uint(len(self.Cells))
	is_not_ok := func(n uint) bool {
		return (sentinel != 0 && self.Cells[n].IsChar(sentinel)) || !self.is_pos_ok_for_url(n, in_hostname, last_hostname_char_pos, cfg)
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
