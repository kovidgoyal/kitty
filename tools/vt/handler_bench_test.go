// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"testing"
)

var _ = fmt.Print

// Does the work a pager does for the escape codes it handles, drawing text with
// colors and attributes into a LineBuf, without being a Screen. It never
// scrolls, the cursor wraps around to the first line. This is for measuring the
// cost of calling a Handler that does real work, so that the benchmarks of the
// parser with the NoopHandler can be put in perspective.
type bench_screen struct {
	NoopHandler
	lb        *LineBuf
	x, y      uint
	styles    *CellStyleTable
	template  Cell
	style     CellStyle
	style_idx uint32
	// Whether style has changed since its index was put in template
	style_changed bool
	hyperlink     uint16
}

func new_bench_screen(xnum, ynum uint) *bench_screen {
	tc := NewTextCache()
	return &bench_screen{lb: NewLineBuf(xnum, ynum, tc), styles: tc.Styles}
}

func (self *bench_screen) Draw(text []rune) {
	if self.style_changed {
		self.template.W2.Set_style_idx(self.styles.InternCached(&self.style, &self.style_idx))
		self.style_changed = false
	}
	line := self.lb.Line(self.y).Cells
	for _, ch := range text {
		switch ch {
		case '\n':
			self.y = (self.y + 1) % self.lb.ynum
			line = self.lb.Line(self.y).Cells
			continue
		case '\r':
			self.x = 0
			continue
		}
		if ch < ' ' {
			continue
		}
		if self.x >= self.lb.xnum {
			self.x = 0
			self.y = (self.y + 1) % self.lb.ynum
			line = self.lb.Line(self.y).Cells
		}
		c := &line[self.x]
		*c = self.template
		c.Ch.Set_ch_or_idx(uint32(ch))
		self.x++
	}
}

func (self *bench_screen) SelectGraphicRendition(params []int32, is_group bool) {
	self.style_changed = true
	if is_group {
		// a color, 38 or 48 and then 2 and r, g, b or 5 and the index
		var c CellColor
		switch {
		case len(params) == 5 && params[1] == 2:
			c = RGBColor(uint8(params[2]), uint8(params[3]), uint8(params[4]))
		case len(params) == 3 && params[1] == 5:
			c = IndexColor(uint8(params[2]))
		default:
			return
		}
		if params[0] == 38 {
			self.style.Fg = c
		} else if params[0] == 48 {
			self.style.Bg = c
		}
		return
	}
	for _, p := range params {
		switch {
		case p == 0:
			self.style = CellStyle{}
		case p == 1:
			self.style.Attrs.Set_bold(1)
		case p == 3:
			self.style.Attrs.Set_italic(1)
		case 30 <= p && p <= 37:
			self.style.Fg = IndexColor(uint8(p - 30))
		case 40 <= p && p <= 47:
			self.style.Bg = IndexColor(uint8(p - 40))
		}
	}
}

func (self *bench_screen) SetActiveHyperlink(id, url []byte) {
	if len(url) == 0 {
		self.hyperlink = 0
	} else {
		self.hyperlink++
	}
	self.template.W1.Set_hyperlink_id(self.hyperlink)
}

func (self *bench_screen) CursorPosition(y, x uint) {
	self.y, self.x = min(max(y, 1)-1, self.lb.ynum-1), min(max(x, 1)-1, self.lb.xnum-1)
}

func (self *bench_screen) CursorUp(n uint)      { self.y -= min(n, self.y) }
func (self *bench_screen) CursorForward(n uint) { self.x = min(self.x+n, self.lb.xnum-1) }

func (self *bench_screen) EraseInLine(how uint, private bool) {
	line := self.lb.Line(self.y).Cells
	if how == 2 {
		clear(line)
	} else {
		clear(line[min(self.x, uint(len(line))):])
	}
}

func TestBenchScreen(t *testing.T) {
	s := new_bench_screen(10, 3)
	new_test_parser(s).Parse([]byte("a\x1b[1;31mb\x1b]8;;http://x\x1b\\c\x1b[0md\r\n\x1b[2;4He\x1b[2K"))
	cells := s.lb.Line(0).Cells
	check := func(x int, ch rune, bold uint8, fg CellColor, hyperlink uint16) {
		t.Helper()
		st := s.styles.Get(cells[x].W2.Style_idx())
		if c := cells[x]; rune(c.Ch.Ch_or_idx()) != ch || st.Attrs.Bold() != bold || st.Fg != fg || c.W1.Hyperlink_id() != hyperlink {
			t.Errorf("Cell %d is %+v, expected %q, bold: %d, fg: %v, hyperlink: %d", x, c, ch, bold, fg, hyperlink)
		}
	}
	check(0, 'a', 0, 0, 0)
	check(1, 'b', 1, IndexColor(1), 0)
	check(2, 'c', 1, IndexColor(1), 1)
	check(3, 'd', 0, 0, 1)
	// e was drawn at the cursor, which was moved to the second line, and then erased
	if s.y != 1 || s.x != 4 {
		t.Errorf("Cursor is at %d, %d", s.x, s.y)
	}
	if c := s.lb.Line(1).Cells[3]; c.Ch.Ch_or_idx() != 0 {
		t.Errorf("Line 2 was not erased: %+v", c)
	}
	new_test_parser(s).Parse([]byte("\x1b[1;1H\x1b[38;2;1;2;3;48;5;9mz"))
	fg := RGBColor(1, 2, 3)
	c := cells[0]
	if st := s.styles.Get(c.W2.Style_idx()); rune(c.Ch.Ch_or_idx()) != 'z' || st.Fg != fg || st.Bg != IndexColor(9) {
		t.Errorf("Cell 0 is %+v with style %+v, expected z with fg %v and bg %v", c, st, fg, IndexColor(9))
	}
}

// What the parser costs with a handler that does the work of the pager, see
// bench_screen. The MB/s are to be compared with those of BenchmarkParser.
func BenchmarkParserWithScreen(b *testing.B) {
	for _, bm := range parser_benchmarks() {
		switch bm.name {
		case "graphics", "multicell", "binary":
			// bench_screen does not handle these
			continue
		}
		b.Run(fmt.Sprintf("%s_chunk=4096", bm.name), func(b *testing.B) {
			p := new_test_parser(new_bench_screen(80, 24))
			b.SetBytes(int64(len(bm.data)))
			for b.Loop() {
				parse_in_chunks(p, bm.data, 4096)
			}
		})
	}
}
