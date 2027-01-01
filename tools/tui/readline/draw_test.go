// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package readline

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/vt/vttest"
)

func TestDrawingWithCompletions(t *testing.T) {
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	rl := New(lp, RlInit{Prompt: "> ", DontMarkPrompts: true, Completer: func(before_cursor, after_cursor string) *cli.Completions {
		ans := cli.NewCompletions()
		mg := ans.AddMatchGroup("")
		mg.AddMatch("one")
		mg.AddMatch("two")
		ans.CurrentWordIdx = len(before_cursor)
		return ans
	}})
	term := vttest.New(t, lp, 10, 8)
	rl.SetText("abcdefghijkl ")
	if err := rl.PerformAction(ActionCompleteForward, 1); err != nil {
		t.Fatal(err)
	}
	cursor_line, num_lines := rl.DrawAtCursor()
	lines := term.Lines()
	if num_lines < 3 || lines[num_lines-1] == "" || lines[num_lines] != "" {
		t.Fatalf("Incorrect number of lines: %d for: %#v", num_lines, lines)
	}
	if cursor_line != 1 {
		t.Fatalf("Cursor on line %d: %#v", cursor_line, lines)
	}
	// redrawing must start at the same line, even with completions below the text
	rl.RedrawNonAtomic()
	if diff := cmp.Diff(lines, term.Lines()); diff != "" {
		t.Fatal(diff)
	}
}
