// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package unicode_input

import (
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/vt/vttest"
)

func TestLongTextDoesNotScrollTheScreen(t *testing.T) {
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	h := &handler{lp: lp, mode: NAME}
	h.initialize()
	const width = 40
	for height := 5; height < 16; height++ {
		term := vttest.New(t, lp, width, uint(height))
		// from one line to all the lines below the two lines of the header
		for num_lines := 1; num_lines <= height-2; num_lines++ {
			h.rl.SetText(strings.Repeat("x", num_lines*width-10))
			lp.QueueWriteString("\x1b[H\x1b[2J")
			h.draw_screen()
			if lines := term.Lines(); !strings.HasPrefix(lines[0], "Search by:") {
				t.Fatalf("Screen of height %d scrolled by %d lines of text: %#v", height, num_lines, lines)
			}
		}
	}
}
