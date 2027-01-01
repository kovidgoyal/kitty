// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

// Package vttest shows the output of a loop on a screen, for tests of what is
// drawn.
package vttest

import (
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/vt"
)

type Terminal struct {
	t      testing.TB
	lp     *loop.Loop
	screen *vt.Screen
	parser *vt.Parser
}

// New returns a terminal of the specified size showing the output of lp, which
// must not be running.
func New(t testing.TB, lp *loop.Loop, columns, lines uint) *Terminal {
	t.Helper()
	screen, err := vt.NewScreen(columns, lines, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(screen.Close)
	lp.SetScreenSizeForTesting(columns, lines)
	return &Terminal{t: t, lp: lp, screen: screen, parser: vt.NewParser(screen)}
}

// Lines returns the text of the lines of the screen, after processing all
// pending output.
func (self *Terminal) Lines() []string {
	self.t.Helper()
	self.parser.Parse([]byte(self.lp.TakeOutputForTesting()))
	ans := make([]string, self.screen.Lines())
	for y := range ans {
		line := self.screen.Line(uint(y))
		text := strings.Builder{}
		for x := range self.screen.Columns() {
			cell := string(line.TextAt(x))
			if cell == "" || cell == "\x00" {
				cell = " "
			}
			text.WriteString(cell)
		}
		ans[y] = strings.TrimRight(text.String(), " ")
	}
	return ans
}
