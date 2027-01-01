// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_window

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

func load_config() (*Config, error) {
	ans := NewConfig()
	p := config.ConfigParser{LineHandler: ans.Parse}
	if err := p.LoadConfig("choose-window.conf", nil, nil); err != nil {
		return nil, err
	}
	ans.KeyboardShortcuts = config.ResolveShortcuts(ans.KeyboardShortcuts)
	return ans, nil
}

func main(_ *cli.Command, _ *Options, _ []string) (rc int, err error) {
	if tty.IsTerminal(os.Stdin.Fd()) {
		return 1, fmt.Errorf("This kitten must only be run via the select_tab and select_window actions mapped to shortcuts in kitty.conf")
	}
	output := tui.KittenOutputSerializer()
	var input InputData
	if err = json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		return 1, fmt.Errorf("failed to parse the data from kitty on STDIN with error: %w", err)
	}
	conf, err := load_config()
	if err != nil {
		return 1, err
	}
	lp, err := loop.New()
	if err != nil {
		return 1, err
	}
	lp.MouseTrackingMode(loop.FULL_MOUSE_TRACKING)
	h := new_handler(lp, conf, &input)
	lp.OnInitialize = h.OnInitialize
	lp.OnResize = h.OnResize
	lp.OnKeyEvent = h.OnKeyEvent
	lp.OnText = h.OnText
	lp.OnMouseEvent = h.OnMouseEvent
	if err = lp.Run(); err != nil {
		return 1, err
	}
	if ds := lp.DeathSignalName(); ds != "" {
		fmt.Println("Killed by signal:", ds)
		lp.KillIfSignalled()
		return 1, nil
	}
	if h.result != nil {
		s, err := output(h.result)
		if err != nil {
			return 1, err
		}
		fmt.Println(s)
	}
	return lp.ExitCode(), nil
}

func EntryPoint(parent *cli.Command) {
	create_cmd(parent, main)
}
