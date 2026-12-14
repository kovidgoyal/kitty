// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"regexp"
	"unicode/utf8"
)

var _ = fmt.Print

// Detecting URLs with the regular expressions of the detect_url_regex option, a
// port of detect_url_with_regex() in kitty/screen.c

// The most soft wrapped lines above and below the line of the mouse that are matched
const detect_url_regex_max_wrapped_lines = 3

// Compiles the expressions of the detect_url_regex option as POSIX extended
// regular expressions, with leftmost longest matching, as regcomp() with
// REG_EXTENDED does. The expressions that are invalid are left out, with their
// errors returned.
func CompileDetectURLRegex(patterns ...string) (ans []*regexp.Regexp, errs []error) {
	for _, p := range patterns {
		if re, err := regexp.CompilePOSIX(p); err == nil {
			ans = append(ans, re)
		} else {
			errs = append(errs, fmt.Errorf("Ignoring invalid detect_url_regex: %s with error: %w", p, err))
		}
	}
	return
}

type regex_cell_pos struct{ x, y uint }

// Appends the text of the row as UTF-8, with the cell of each byte, ignoring the
// trailing empty cells, which are either unused space at the end of the line or
// space left over when a wide char is wrapped onto the next line
func append_regex_row(text []byte, positions []regex_cell_pos, line Line, y uint) ([]byte, []regex_cell_pos) {
	add := func(b []byte, x uint) {
		text = append(text, b...)
		for range b {
			positions = append(positions, regex_cell_pos{x, y})
		}
	}
	limit := uint(len(line.Cells))
	for limit > 0 && line.Cells[limit-1].Ch.Ch_or_idx() == 0 && line.Cells[limit-1].Ch.Is_idx() == 0 {
		limit--
	}
	var buf [utf8.UTFMax]byte
	for x := uint(0); x < limit; x++ {
		c := &line.Cells[x]
		if c.W2.Is_multicell() != 0 && (c.W2.X() != 0 || c.W2.Y() != 0) {
			continue
		}
		chars := line.text_in_cell(x)
		switch {
		case len(chars) == 0 || chars[0] == 0:
			add([]byte{' '}, x)
		case chars[0] == '\t':
			add([]byte{'\t'}, x)
			var skip uint
			if len(chars) > 1 {
				skip = uint(chars[1])
			}
			for ; skip > 0 && x+1 < limit && line.Cells[x+1].Ch.Is_idx() == 0 && line.Cells[x+1].Ch.Ch_or_idx() == ' '; skip-- {
				x++
			}
		default:
			for _, ch := range chars {
				if ch != 0 {
					add(buf[:utf8.EncodeRune(buf[:], ch)], x)
				}
			}
		}
	}
	return text, positions
}

// Marks the first match of the expressions, in order, that covers the cell at x, y
// of the soft wrapped line containing y, looking only a limited number of rows above
// and below y
func (self *Screen) detect_url_with_regex(regexes []*regexp.Regexp, x, y uint) bool {
	top, bottom := y, y
	for top > 0 && y-top < detect_url_regex_max_wrapped_lines && self.visual_line_is_continued(top) {
		top--
	}
	for bottom+1 < self.lines && bottom-y < detect_url_regex_max_wrapped_lines && self.visual_line_is_continued(bottom+1) {
		bottom++
	}
	var text []byte
	var positions []regex_cell_pos
	for r := top; r <= bottom; r++ {
		text, positions = append_regex_row(text, positions, self.VisualLine(r), r)
	}
	mouse_start, mouse_end := len(text), 0
	for i, p := range positions {
		if p.x == x && p.y == y {
			mouse_start = min(mouse_start, i)
			mouse_end = i + 1
		}
	}
	if mouse_start >= mouse_end {
		return false
	}
	for _, re := range regexes {
		// The matches after the first do not match at the start of the text, as with
		// REG_NOTBOL in C, and an empty match moves on by a char
		for _, m := range re.FindAllIndex(text, -1) {
			start, end := m[0], m[1]
			if start >= mouse_end {
				break
			}
			if end > mouse_start && end > start {
				s, e := positions[start], positions[end-1]
				// end at the last cell of the char, that is present in the line
				_, limit := multicell_char_columns(self.VisualLine(e.y).Cells, e.x)
				self.url_ranges.clear()
				self.add_url_range(s.x, s.y, limit-1, e.y)
				return true
			}
		}
	}
	return false
}
