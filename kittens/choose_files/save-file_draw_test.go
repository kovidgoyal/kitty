// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_files

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/readline"
	"github.com/kovidgoyal/kitty/tools/vt/vttest"
)

func TestSaveFileNameIsNotCoveredByFooter(t *testing.T) {
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{lp: lp, rl: readline.New(lp, readline.RlInit{Prompt: "> ", DontMarkPrompts: true})}
	h.state = State{current_dir: "/some/directory", screen: SAVE_FILE}
	for i := range 12 {
		h.state.selections = append(h.state.selections, fmt.Sprintf("/some/directory/selected-file-%d", i))
	}
	h.rl.SetText(strings.Repeat("x", 150) + "END")
	for height := 10; height < 20; height++ {
		h.screen_size = ScreenSize{width: 40, height: height}
		term := vttest.New(t, lp, 40, uint(height))
		lp.QueueWriteString("\x1b[H\x1b[2J")
		if err := h.draw_save_file_name_screen(); err != nil {
			t.Fatal(err)
		}
		if screen := strings.Join(term.Lines(), ""); !strings.Contains(screen, strings.Repeat("x", 150)+"END") {
			t.Fatalf("The file name is covered at height %d: %#v", height, term.Lines())
		}
	}
}
