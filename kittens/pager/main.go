// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

// TODO:
// Scroll to line when starting
// Visual mode elect with copy/paste and copy-on-select
// Mouse based drag to select, drag scroll, double click to select
// Hyperlinks: Clicking should delegate to terminal and also allow user to specify action
// Keyboard hints mode for clicking hyperlinks
// Display images when used as scrollback pager
// syntax highlighting using chroma

import (
	"fmt"
	"os"

	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print
var debugprintln = tty.DebugPrintln
var _ = debugprintln

// Load pager.conf and the overrides of the command line
func load_config(opts *Options) (*Config, error) {
	ans := NewConfig()
	p := config.ConfigParser{LineHandler: ans.Parse}
	if err := p.LoadConfig("pager.conf", opts.Config, opts.Override); err != nil {
		return nil, err
	}
	ans.KeyboardShortcuts = config.ResolveShortcuts(ans.KeyboardShortcuts)
	return ans, nil
}

// The entry point of the kitten
func main(_ *cli.Command, opts *Options, args []string) (rc int, err error) {
	if len(args) > 1 {
		return 1, fmt.Errorf("Only a single file can be viewed at a time")
	}
	conf, err := load_config(opts)
	if err != nil {
		return 1, err
	}
	input_file, name := os.Stdin, "STDIN"
	if len(args) == 0 {
		if tty.IsTerminal(os.Stdin.Fd()) {
			return 1, fmt.Errorf("STDIN is a terminal and no filename specified. See --help")
		}
	} else {
		if input_file, err = os.Open(args[0]); err != nil {
			return 1, err
		}
		if tty.IsTerminal(input_file.Fd()) {
			return 1, fmt.Errorf("%s is a terminal not paging it", args[0])
		}
		name = args[0]
	}
	lp, err := loop.New()
	if err != nil {
		return 1, err
	}
	src := NewSource()
	app := new_app(lp, conf, src, name, opts.Follow)
	lp.MouseTrackingMode(loop.BUTTONS_AND_DRAG_MOUSE_TRACKING).DetailedMouseEvents()
	lp.OnInitialize = func() (string, error) {
		lp.SetCursorVisible(false)
		lp.AllowLineWrapping(false)
		lp.SetWindowTitle(name)
		lp.QuerySmoothScrolling()
		lp.QueryHorizontalSmoothScrolling()
		app.start_reading(input_file, opts.Follow)
		return "", app.on_resize(loop.ScreenSize{}, loop.ScreenSize{})
	}
	lp.OnFinalize = func() string {
		if app.smooth.defined {
			app.term.remove_region()
		}
		lp.SetCursorVisible(true)
		return ""
	}
	lp.OnResize = app.on_resize
	lp.OnWakeup = app.on_wakeup
	lp.OnKeyEvent = app.on_key_event
	lp.OnText = app.on_text
	lp.OnMouseEvent = app.on_mouse_event
	lp.OnEscapeCode = app.on_escape_code
	err = lp.Run()
	app.clear_search()
	if err != nil {
		return 1, err
	}
	if ds := lp.DeathSignalName(); ds != "" {
		fmt.Println("Killed by signal: ", ds)
		lp.KillIfSignalled()
		return 1, nil
	}
	if e := app.input_error.Load(); e != nil {
		return 1, *e
	}
	return
}

func EntryPoint(parent *cli.Command) {
	create_cmd(parent, main)
}
