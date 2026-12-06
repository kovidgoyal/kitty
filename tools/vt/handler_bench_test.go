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
	template  Cell
	hyperlink uint16
}

func new_bench_screen(xnum, ynum uint) *bench_screen {
	return &bench_screen{lb: NewLineBuf(xnum, ynum)}
}

func (self *bench_screen) Draw(text []rune) {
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
	t := &self.template
	if is_group {
		// a color, 38 or 48 and then 2 and r, g, b or 5 and the index
		var c CellColor
		switch {
		case len(params) == 5 && params[1] == 2:
			c.Set_red(uint8(params[2]))
			c.Set_green(uint8(params[3]))
			c.Set_blue(uint8(params[4]))
		case len(params) == 3 && params[1] == 5:
			c = index_color(uint8(params[2]))
		default:
			return
		}
		if params[0] == 38 {
			t.Fg = c
		} else if params[0] == 48 {
			t.Bg = c
		}
		return
	}
	for _, p := range params {
		switch {
		case p == 0:
			*t = Cell{}
			t.Attrs.Set_hyperlink_id(self.hyperlink)
		case p == 1:
			t.Attrs.Set_bold(1)
		case p == 3:
			t.Attrs.Set_italic(1)
		case 30 <= p && p <= 37:
			t.Fg = index_color(uint8(p - 30))
		case 40 <= p && p <= 47:
			t.Bg = index_color(uint8(p - 40))
		}
	}
}

func index_color(idx uint8) (c CellColor) {
	c.Set_blue(idx)
	c.Set_is_idx(1)
	return
}

func (self *bench_screen) SetActiveHyperlink(id, url []byte) {
	if len(url) == 0 {
		self.hyperlink = 0
	} else {
		self.hyperlink++
	}
	self.template.Attrs.Set_hyperlink_id(self.hyperlink)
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
	NewParser(s).Parse([]byte("a\x1b[1;31mb\x1b]8;;http://x\x1b\\c\x1b[0md\r\n\x1b[2;4He\x1b[2K"))
	cells := s.lb.Line(0).Cells
	check := func(x int, ch rune, bold uint8, fg CellColor, hyperlink uint16) {
		t.Helper()
		if c := cells[x]; rune(c.Ch.Ch_or_idx()) != ch || c.Attrs.Bold() != bold || c.Fg != fg || c.Attrs.Hyperlink_id() != hyperlink {
			t.Errorf("Cell %d is %+v, expected %q, bold: %d, fg: %v, hyperlink: %d", x, c, ch, bold, fg, hyperlink)
		}
	}
	check(0, 'a', 0, 0, 0)
	check(1, 'b', 1, index_color(1), 0)
	check(2, 'c', 1, index_color(1), 1)
	check(3, 'd', 0, 0, 1)
	// e was drawn at the cursor, which was moved to the second line, and then erased
	if s.y != 1 || s.x != 4 {
		t.Errorf("Cursor is at %d, %d", s.x, s.y)
	}
	if c := s.lb.Line(1).Cells[3]; c.Ch.Ch_or_idx() != 0 {
		t.Errorf("Line 2 was not erased: %+v", c)
	}
	NewParser(s).Parse([]byte("\x1b[1;1H\x1b[38;2;1;2;3;48;5;9mz"))
	var fg CellColor
	fg.Set_red(1)
	fg.Set_green(2)
	fg.Set_blue(3)
	if c := cells[0]; rune(c.Ch.Ch_or_idx()) != 'z' || c.Fg != fg || c.Bg != index_color(9) {
		t.Errorf("Cell 0 is %+v, expected z with fg %v and bg %v", c, fg, index_color(9))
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
			p := NewParser(new_bench_screen(80, 24))
			b.SetBytes(int64(len(bm.data)))
			for b.Loop() {
				parse_in_chunks(p, bm.data, 4096)
			}
		})
	}
}
