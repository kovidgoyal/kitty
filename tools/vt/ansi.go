// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"strconv"
	"strings"
)

var _ = fmt.Print

// Writing lines as text with ANSI escape codes. This is a port of
// line_as_ansi() in kitty/line.c. Multicell chars with an explicit size are not
// yet written with the escape code that sets their size, as the Screen cannot
// yet create them.

// The state of writing lines as ANSI, which is kept across lines so that
// formatting is only written when it changes
type ANSIState struct {
	Output []rune
	// If not nil, hyperlinks are written
	Hyperlinks          *HyperlinkPool
	active_hyperlink_id uint16
	prev_style          CellStyle
	// Whether the line before the one being written continues on it
	previous_line_continued bool
	wrote_text              bool
	// Whether anything other than text was written for the line
	escape_code_written bool
}

func (self *ANSIState) write(s string) {
	for _, ch := range s {
		self.Output = append(self.Output, ch)
	}
}

func (self *ANSIState) write_sgr(val string) {
	self.escape_code_written = true
	self.write("\x1b[" + val + "m")
}

func (self *ANSIState) write_hyperlink(hid uint16) {
	self.escape_code_written = true
	var key string
	if hid != 0 {
		key = self.Hyperlinks.Get(hid, false)
	}
	// keys are of the form id:url, are valid UTF-8 and id cannot contain a colon
	id, url, found := strings.Cut(key, ":")
	if !found {
		hid = 0
	}
	self.active_hyperlink_id = hid
	switch {
	case hid == 0:
		self.write("\x1b]8;;\x1b\\")
	case id != "":
		self.write("\x1b]8;id=" + id + ";" + url + "\x1b\\")
	default:
		self.write("\x1b]8;;" + url + "\x1b\\")
	}
}

func color_as_sgr(c CellColor, simple_code, aix_code, complex_code int) string {
	switch c.Kind() {
	case COLOR_INDEX:
		val := int(c.Value())
		if val < 16 && simple_code != 0 {
			if val < 8 {
				return strconv.Itoa(simple_code+val) + ";"
			}
			return strconv.Itoa(aix_code+val-8) + ";"
		}
		return fmt.Sprintf("%d:5:%d;", complex_code, val)
	case COLOR_RGB:
		r, g, b := c.RGB()
		return fmt.Sprintf("%d:2:%d:%d:%d;", complex_code, r, g, b)
	}
	return strconv.Itoa(complex_code+1) + ";" // reset
}

func decoration_as_sgr(decoration uint8) string {
	switch decoration {
	case 1:
		return "4;"
	case 2, 3, 4, 5:
		return fmt.Sprintf("4:%d;", decoration)
	}
	return "24;"
}

// The SGR parameters that change the style prev into the style cell
func style_as_sgr(cell, prev *CellStyle) string {
	var sb strings.Builder
	ca, pa := cell.Attrs, prev.Attrs
	if ca.Bold() != pa.Bold() || ca.Dim() != pa.Dim() {
		if ca.Bold() != 0 && ca.Dim() != 0 {
			if pa.Bold() == 0 {
				sb.WriteString("1;")
			}
			if pa.Dim() == 0 {
				sb.WriteString("2;")
			}
		} else {
			sb.WriteString("22;")
			if ca.Bold() != 0 {
				sb.WriteString("1;")
			}
			if ca.Dim() != 0 {
				sb.WriteString("2;")
			}
		}
	}
	flag := func(on, was uint8, set, unset string) {
		if on != was {
			if on != 0 {
				sb.WriteString(set)
			} else {
				sb.WriteString(unset)
			}
		}
	}
	flag(ca.Italic(), pa.Italic(), "3;", "23;")
	flag(ca.Reverse(), pa.Reverse(), "7;", "27;")
	flag(ca.Strike(), pa.Strike(), "9;", "29;")
	flag(ca.Blink(), pa.Blink(), "5;", "25;")
	if cell.Fg != prev.Fg {
		sb.WriteString(color_as_sgr(cell.Fg, 30, 90, 38))
	}
	if cell.Bg != prev.Bg {
		sb.WriteString(color_as_sgr(cell.Bg, 40, 100, 48))
	}
	if cell.Decoration_fg != prev.Decoration_fg {
		sb.WriteString(color_as_sgr(cell.Decoration_fg, 0, 0, decoration_fg_code))
	}
	if ca.Decoration() != pa.Decoration() {
		sb.WriteString(decoration_as_sgr(ca.Decoration()))
	}
	return strings.TrimSuffix(sb.String(), ";")
}

// The number of cells up to and including the last one with text
func xlimit_for_line(cells []Cell) uint {
	xlimit := uint(len(cells))
	for xlimit > 0 && cells[xlimit-1].Ch == 0 {
		xlimit--
	}
	return xlimit
}

// Write the text of the cell at x, returns the number of cells after it that
// are covered by it, which is non zero for tabs
func (self *ANSIState) text_in_cell(line Line, x uint) (num_cells_to_skip_for_tab uint) {
	c := &line.Cells[x]
	if c.W2.Is_multicell() != 0 {
		// A multicell char is written at its first cell
		if start, _ := multicell_char_columns(line.Cells, x); x != start {
			return 0
		}
	}
	self.wrote_text = true
	pos := len(self.Output)
	self.Output = line.append_cell_text(self.Output, c)
	if len(self.Output) > pos {
		switch self.Output[pos] {
		case 0:
			self.Output[pos] = ' '
		case '\t':
			if n := len(self.Output) - pos; n > 1 {
				num_cells_to_skip_for_tab = uint(self.Output[pos+1])
				self.Output = self.Output[:pos+1]
			}
		}
	}
	return num_cells_to_skip_for_tab
}

// The blank cells at the end of a line that continues on the next line are
// written as well, so that a terminal writing the text wraps it at the same
// place, rather than continuing the next line after the last non-blank cell.
func continued_line_limit(line Line) uint {
	xlimit := xlimit_for_line(line.Cells)
	if xlimit == uint(len(line.Cells)) {
		return xlimit
	}
	// the next line is not known, so the blank cells are not written
	return xlimit
}

// Write the line to the output of s, from start_at to stop_before, preceded by
// prefix_char if non zero. Returns whether any escape codes were written.
func (self *ANSIState) WriteLine(line Line, start_at, stop_before uint, prefix_char rune) bool {
	cells := line.Cells
	xnum := uint(len(cells))
	continued := cells[xnum-1].W1.Next_char_was_wrapped() != 0
	limit := xlimit_for_line(cells)
	if continued {
		limit = continued_line_limit(line)
	}
	limit = min(stop_before, limit)
	continues_previous_line := self.previous_line_continued && start_at == 0
	self.previous_line_continued = false
	self.wrote_text = false
	self.escape_code_written = false
	if prefix_char != 0 {
		self.Output = append(self.Output, prefix_char)
	}
	if start_at == 0 {
		switch PromptKind(line.Attrs.Prompt_kind()) {
		case PROMPT_START:
			self.escape_code_written = true
			self.write("\x1b]133;A\x1b\\")
		case SECONDARY_PROMPT:
			self.escape_code_written = true
			self.write("\x1b]133;A;k=s\x1b\\")
		case OUTPUT_START:
			self.escape_code_written = true
			self.write("\x1b]133;C\x1b\\")
		}
	}
	finish := func() {
		if continues_previous_line && !self.wrote_text {
			// A terminal writing the text is at the end of the line above, which
			// continues on this line, until text is written for this line, so
			// that the line break after this line would be written in this line.
			// So write a space in its first blank cell.
			for _, c := range cells {
				if c.Ch == 0 && c.W2.Is_multicell() == 0 {
					self.Output = append(self.Output, ' ')
					break
				}
			}
		}
		self.previous_line_continued = continued && stop_before >= xnum
	}
	if limit <= start_at {
		if self.Hyperlinks != nil && self.active_hyperlink_id != 0 && start_at == 0 && cells[0].W1.Hyperlink_id() == 0 {
			self.write_hyperlink(0)
		}
		finish()
		return self.escape_code_written
	}
	prev_style_idx := ^uint32(0)
	for pos := start_at; pos < limit; pos++ {
		if self.Hyperlinks != nil {
			if hid := cells[pos].W1.Hyperlink_id(); hid != self.active_hyperlink_id {
				self.write_hyperlink(hid)
			}
		}
		if style_idx := cells[pos].W2.Style_idx(); style_idx != prev_style_idx {
			// consecutive cells usually have the same style
			prev_style_idx = style_idx
			if cs := line.text_cache.Styles.Get(style_idx); *cs != self.prev_style {
				if sgr := style_as_sgr(cs, &self.prev_style); sgr != "" {
					self.write_sgr(sgr)
				}
				self.prev_style = *cs
			}
		}
		for n := self.text_in_cell(line, pos); n > 0 && pos+1 < limit && cells[pos+1].IsChar(' '); n-- {
			pos++
		}
	}
	finish()
	if self.Hyperlinks != nil && self.active_hyperlink_id != 0 && limit < xnum && cells[limit].W1.Hyperlink_id() == 0 {
		self.write_hyperlink(0)
	}
	return self.escape_code_written
}

// The line with ANSI escape codes for its formatting, but not hyperlinks
func (self Line) AsANSI() string {
	var s ANSIState
	s.WriteLine(self, 0, uint(len(self.Cells)), 0)
	return string(s.Output)
}
