// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_app

import (
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/readline"
	"github.com/kovidgoyal/kitty/tools/vt/vttest"
)

func TestLongCommandIsNotCovered(t *testing.T) {
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{
		lp: lp, settings: &Settings{Config: NewConfig()}, input: &ChooserInput{}, db: &AppDatabase{},
		cmd_rl: readline.New(lp, readline.RlInit{Prompt: command_prompt, DontMarkPrompts: true}),
	}
	for height := 8; height < 22; height++ {
		h.screen_size = loop.ScreenSize{WidthCells: 40, HeightCells: uint(height)}
		term := vttest.New(t, lp, 40, uint(height))
		for _, num_args := range []int{1, 10, 20, 30} {
			command := "no-such-program " + strings.Repeat("arg ", num_args) + "END"
			h.cmd_rl.SetText(command)
			lp.QueueWriteString("\x1b[H\x1b[2J")
			h.draw_command_screen()
			screen := strings.Join(term.Lines(), "")
			// the screen scrolls when the command does not fit on it at all
			if !strings.Contains(strings.ReplaceAll(screen, " ", ""), "argEND") {
				t.Fatalf("The end of the command with %d arguments is not visible at height %d: %#v", num_args, height, term.Lines())
			}
		}
	}
}
