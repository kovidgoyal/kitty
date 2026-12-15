// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"os"

	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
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
	ans.MouseShortcuts = config.ResolveMouseShortcuts(ans.MouseShortcuts)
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
	// only kitty gives the pager images, see images.go
	src.SetTerminalImages(opts.Role == "scrollback")
	app := new_app(lp, conf, src, name, opts.Follow)
	app.open_link_with = opts.OpenLinkWith
	app.set_start(opts.Line, opts.CursorLine, opts.CursorColumn)
	in_opts := input_options{follow: opts.Follow, wrap_markers: opts.WrapMarkers}
	// only regular files that are read once are highlighted, see read_input()
	highlight := opts.Syntax == "auto" && len(args) == 1 && !opts.Follow && opts.Role != "scrollback"
	// The serials of the events are needed to ask the terminal to open hyperlinks
	lp.MouseTrackingMode(loop.BUTTONS_AND_DRAG_MOUSE_TRACKING).DetailedMouseEvents().ReportKeySerials()
	lp.OnInitialize = func() (string, error) {
		lp.SetCursorVisible(false)
		lp.AllowLineWrapping(false)
		lp.SetWindowTitle(name)
		lp.QuerySmoothScrolling()
		lp.QueryHorizontalSmoothScrolling()
		if opts.Role == "scrollback" {
			// kitty then gives the pager the images of the scrollback, on the screen used, see images.go
			lp.SendOverlayReady()
		}
		// also queries the capabilities, the colors of the terminal, to
		// highlight with, so the input is read once they are known
		if err := app.query_open_url_support(); err != nil {
			return "", err
		}
		if !highlight {
			app.start_reading(input_file, in_opts)
		}
		return "", app.on_resize(loop.ScreenSize{}, loop.ScreenSize{})
	}
	lp.OnCapabilitiesReceived = func(tc loop.TerminalCapabilities) error {
		if err := app.on_capabilities(); err != nil {
			return err
		}
		if highlight {
			highlight = false
			light := tc.ColorPreference == loop.LIGHT_COLOR_PREFERENCE
			srd := style_resolver{style: utils.IfElse(light, conf.Pygments_style, conf.Dark_pygments_style), light: light}
			in_opts.highlight = func(f *os.File) (string, error) { return highlighted_text(f, args[0], srd) }
			app.start_reading(input_file, in_opts)
		}
		return nil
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
