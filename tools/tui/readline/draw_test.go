// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package readline

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/vt/vttest"
)

func TestDrawAtBottom(t *testing.T) {
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	rl := New(lp, RlInit{Prompt: "> ", DontMarkPrompts: true})
	term := vttest.New(t, lp, 10, 4)
	check := func(expected_shrunk bool, expected ...string) {
		t.Helper()
		lp.QueueWriteString("\x1b[H\x1b[2J")
		if shrunk := rl.DrawAtBottom(); shrunk != expected_shrunk {
			t.Fatalf("shrunk: %v", shrunk)
		}
		if diff := cmp.Diff(expected, term.Lines()); diff != "" {
			t.Fatal(diff)
		}
	}
	rl.SetText("abcdefghijkl")
	check(false, "", "", "> abcdefgh", "ijkl")
	// the position does not depend on where the cursor is in the text
	rl.input_state.cursor.X = 0
	check(false, "", "", "> abcdefgh", "ijkl")
	// widening the screen
	term = vttest.New(t, lp, 20, 4)
	check(true, "", "", "", "> abcdefghijkl")
	term = vttest.New(t, lp, 8, 4)
	check(false, "", "", "> abcdef", "ghijkl")
	rl.SetText(strings.Repeat("x", 2))
	check(true, "", "", "", "> xx")
}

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
