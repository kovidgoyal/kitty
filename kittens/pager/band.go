// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"slices"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// The number of columns of the screen that measures where text is drawn when
// lines are not wrapped, see band. A multiple of 8.
const measure_columns = 1024

// The number of columns at the start of a band whose text is drawn a char at
// a time, so that the chars drawn in the band are where they are measured to
// be, see band.draw_run(). More than the widest char, which is seven times
// seven columns.
const band_edge = 64

// When lines are not wrapped, they are laid out as on a screen that is wide
// enough for all of them, but only the columns of a band are kept, on the
// screen of a window. Where text is drawn is measured on another screen,
// which is moved along the lines as text is drawn, so that its cursor is
// near the cells the text that is drawn next can combine with. All of the text
// is drawn on it, and the text drawn in the band is also drawn on the screen
// of the window, in the same place. The multiline chars that take up the rows
// of the cursor or below it are drawn on the measuring screen again when it
// moves, as text drawn in those rows moves past them.
type band struct {
	// The screen of the window, and the one that measures where text is drawn
	v, m *vt.Screen
	// The columns of the lines that are the first ones of the screens,
	// multiples of eight, so that their tab stops are those of the lines
	origin, m_origin int
	// The number of columns the line takes up so far
	width int
	// The multiline chars that can take up the row of the cursor or the rows below it
	multiline []multiline_char
	// Whether a control char moved the cursor back in the line or to another
	// row, or a multiline char was drawn, which a window notes, see line_info
	rewound bool
	// Whether a multiline char was drawn in the current line
	drew_multiline bool
}

// A multiline char drawn on the measuring screen, at the column of the line
// and the row, numbered as rows of the screen and its history are
type multiline_char struct {
	x, row, rows int
	cmd          vt.MultiCellCommand
	payload      []byte
}

func new_band(v *vt.Screen, origin int) (*band, error) {
	m, err := vt.NewScreen(measure_columns, screen_lines, 0)
	if err != nil {
		return nil, err
	}
	m.SetMode(vt.LNM, false)
	m.ResetMode(vt.DECAWM, false)
	return &band{v: v, m: m, origin: origin &^ 7}, nil
}

// The column of the line the cursor is in
func (self *band) cursor_x() int { return self.m_origin + int(self.m.Cursor.X) }

// Make room to draw on the measuring screen, by moving it to the right if its
// cursor is past half of it, keeping the cells just before the cursor
func (self *band) make_room() {
	m := self.m
	x := int(m.Cursor.X)
	if x < measure_columns/2 {
		return
	}
	shift := (x - band_edge) &^ 7
	y := m.Cursor.Y
	self.forget_lost_multiline_chars()
	// deleting chars removes the multiline chars they are part of
	for row := range m.Lines() {
		m.Cursor.Y, m.Cursor.X = row, 0
		m.DeleteCharacters(uint(shift))
	}
	m.Cursor.Y, m.Cursor.X = y, uint(x-shift)
	self.m_origin += shift
	self.redraw_multiline_chars()
}

// Move the cursor of the measuring screen to the column of the line, in the
// same row, starting it again to the left of the column if it is not on it
func (self *band) move_to(x int) {
	if x >= self.m_origin {
		self.m.Cursor.X = uint(x - self.m_origin)
		return
	}
	self.forget_lost_multiline_chars()
	self.m.EraseInDisplay(2, false)
	self.m_origin = max(0, x-band_edge) &^ 7
	self.m.Cursor.X = uint(x - self.m_origin)
	self.redraw_multiline_chars()
}

// The row of the measuring screen the cursor is in, numbered as for multiline_char
func (self *band) cursor_row() int {
	return int(self.m.HistoryBuf().NumPushed()) + int(self.m.Cursor.Y)
}

// Where the multiline char is on the measuring screen, if it is in its columns and rows
func (self *band) position_of(c *multiline_char) (x, y uint, ok bool) {
	top := int(self.m.HistoryBuf().NumPushed())
	cx := c.x - self.m_origin
	return uint(cx), uint(c.row - top), cx >= 0 && cx < measure_columns && c.row >= top
}

// Forget the multiline chars that no longer take up the row of the cursor or
// the rows below it, and the ones on the measuring screen that text was drawn
// over, which removes them, before the screen moves
func (self *band) forget_lost_multiline_chars() {
	cursor_row := self.cursor_row()
	self.multiline = slices.DeleteFunc(self.multiline, func(c multiline_char) bool {
		if c.row+c.rows <= cursor_row {
			return true
		}
		x, y, ok := self.position_of(&c)
		if !ok {
			return false
		}
		cell := &self.m.Line(y).Cells[x]
		return cell.W2.Is_multicell() == 0 || cell.W2.X() != 0 || cell.W2.Y() != 0
	})
}

// The number of rows from that of the cursor that multiline chars take up,
// 0 if there are none
func (self *band) multiline_rows() (ans int) {
	self.forget_lost_multiline_chars()
	cursor_row := self.cursor_row()
	for _, c := range self.multiline {
		ans = max(ans, c.row+c.rows-cursor_row)
	}
	return
}

// Draw the multiline chars that take up the row of the cursor or the rows
// below it, and are in the columns of the measuring screen, on it again,
// after it moved
func (self *band) redraw_multiline_chars() {
	m := self.m
	x, y := m.Cursor.X, m.Cursor.Y
	for i := range self.multiline {
		c := &self.multiline[i]
		// the rows of a multiline char that can take up the row of the
		// cursor are always on the screen, as it is taller than them
		if cx, cy, ok := self.position_of(c); ok {
			m.Cursor.X, m.Cursor.Y = cx, cy
			cmd := c.cmd
			m.HandleMultiCellCommand(&cmd, c.payload)
		}
	}
	m.Cursor.X, m.Cursor.Y = x, y
}

// The column of the screen of the window that the column of the line is, if it is in the band
func (self *band) column_in_band(x int) (uint, bool) {
	x -= self.origin
	return uint(x), x >= 0 && x < int(self.v.Columns())
}

// Draw the text, which can have control chars
func (self *band) draw(text []rune) {
	for len(text) > 0 {
		i := 0
		for i < len(text) && text[i] >= ' ' {
			i++
		}
		if i > 0 {
			self.draw_run(text[:i])
		}
		if i < len(text) {
			self.draw_control(text[i])
			i++
		}
		text = text[i:]
	}
	self.width = max(self.width, self.cursor_x())
}

// Draw a control char, the ones that move the cursor move it in the line, as
// if the screen was as wide as it
func (self *band) draw_control(ch rune) {
	x := self.cursor_x()
	switch ch {
	case '\r':
		self.move_to(0)
		self.rewound = true
	case '\b':
		self.move_to(max(0, x-1))
		self.rewound = true
	case '\n', '\v', '\f':
		self.rewound = true
		// moves to the start of the next row, as LNM is set
		self.m.Linefeed()
		self.v.Linefeed()
		self.move_to(0)
	default:
		// tabs, and control chars that do not move the cursor, but can change the charset
		self.make_room()
		x = self.cursor_x()
		self.m.Draw([]rune{ch})
		if vx, ok := self.column_in_band(x); ok || ch != '\t' {
			self.v.Cursor.X = min(vx, self.v.Columns()-1)
			self.v.Draw([]rune{ch})
		}
		self.width = max(self.width, self.cursor_x())
	}
}

// Draw text with no control chars. The text is drawn in pieces that fit in
// the measuring screen, a char at a time near the start of the band, so that
// chars that combine with ones before the band do not move the cursor in the
// band differently than in the line.
func (self *band) draw_run(text []rune) {
	for len(text) > 0 {
		self.make_room()
		x := self.cursor_x()
		// chars take up at most two columns
		n := (measure_columns - 1 - int(self.m.Cursor.X)) / 2
		switch vx := x - self.origin; {
		case vx < 0:
			n = min(n, max(1, -vx/2))
		case vx < band_edge:
			n = 1
		}
		n = min(n, len(text))
		self.m.Draw(text[:n])
		if vx, ok := self.column_in_band(x); ok {
			self.v.Cursor.X = vx
			self.v.Draw(text[:n])
		}
		text = text[n:]
		self.width = max(self.width, self.cursor_x())
	}
}

// Start measuring again at the column of the line, with no text before it
func (self *band) restart_at(x int) {
	self.m.EraseInDisplay(2, false)
	self.multiline = self.multiline[:0]
	self.m_origin = max(0, x-band_edge) &^ 7
	self.m.Cursor.X = uint(x - self.m_origin)
}

// Draw a multicell char
func (self *band) multicell(cmd *vt.MultiCellCommand, payload []byte) {
	self.rewound = true
	self.make_room()
	x := self.cursor_x()
	saved := *cmd
	self.m.HandleMultiCellCommand(cmd, payload)
	if rows := min(7, max(1, int(saved.Scale))); rows > 1 {
		self.drew_multiline = true
		// the char is drawn just before the cursor, which can have moved
		// past the multiline chars in the way
		cells := self.m.Line(self.m.Cursor.Y).Cells
		start := int(self.m.Cursor.X) - 1
		for start > 0 && cells[start].W2.Is_multicell() != 0 && cells[start].W2.X() != 0 {
			start--
		}
		if start >= 0 && cells[start].W2.Is_multicell() != 0 && cells[start].W2.X() == 0 && cells[start].W2.Y() == 0 {
			self.multiline = append(self.multiline, multiline_char{x: self.m_origin + start, row: self.cursor_row(), rows: rows, cmd: saved, payload: slices.Clone(payload)})
		}
	}
	if vx, ok := self.column_in_band(x); ok {
		self.v.Cursor.X = vx
		self.v.HandleMultiCellCommand(cmd, payload)
	}
	self.width = max(self.width, self.cursor_x())
}
