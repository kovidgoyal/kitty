// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"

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
	if _, err := parse_jump_target(ans.Jump_target); err != nil {
		return nil, err
	}
	return ans, nil
}

// The entry point of the kitten
func main(_ *cli.Command, opts *Options, args []string) (rc int, err error) {
	args, start_commands := split_start_commands(args)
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
	switch {
	case opts.Title != "":
		name = opts.Title
	case opts.Role == "scrollback" && len(args) == 0:
		name = "scrollback"
	}
	src := NewSource()
	// only kitty gives the pager images, see images.go
	src.SetTerminalImages(opts.Role == "scrollback")
	// the language of the input, empty to detect it, see highlight.go
	syntax, err := syntax_from_option(opts.Syntax)
	if err != nil {
		return 1, err
	}
	in_opts := input_options{follow: opts.Follow, wrap_markers: opts.WrapMarkers}
	// the colors change with those of the terminal, see colors.go
	lp, err := loop.New(loop.ColorSchemeChangeNotifications)
	if err != nil {
		return 1, err
	}
	app := new_app(lp, conf, src, name, opts.Follow)
	app.set_start(opts.Line, opts.CursorLine, opts.CursorColumn)
	// the other files are read without the locator of the rows of the start, see files.go
	app.file_opts.input = in_opts
	if opts.WrapMarkers {
		// the start is in the rows of the input, of which the first are read by fits_in_window()
		in_opts.rows = app.set_start_rows()
	}
	// only text that is read once is highlighted, and not the text of a
	// screen, which has wrap markers, nor STDIN, unless its language is given,
	// see highlight.go
	if opts.Syntax != "never" && (len(args) > 0 || syntax != "") && !opts.Follow && opts.Role != "scrollback" && !opts.WrapMarkers {
		app.file_opts.highlight, app.file_opts.syntax = true, syntax
		// the path is used to detect the language, which is given for STDIN
		path := "STDIN"
		if len(args) > 0 {
			path = args[0]
		}
		in_opts.highlight = &highlight_spec{path: path, syntax: syntax}
	}
	if opts.QuitIfOneScreen && !opts.Follow && len(args) < 2 {
		if fits, err := fits_in_window(input_file, src, in_opts); err != nil || fits {
			if err == nil {
				// the input as it is, as less does, so that the terminal wraps
				// its lines, and its tabs are kept
				_, err = src.WriteTo(os.Stdout)
			}
			return utils.IfElse(err == nil, 0, 1), err
		}
	}
	if len(args) > 0 {
		app.input_path = args[0]
	}
	app.set_files(args)
	app.open_link_with = opts.OpenLinkWith
	if err = app.view.SetWrap(!opts.ChopLongLines); err != nil {
		return 1, err
	}
	app.regex = opts.Regex
	app.line_numbers = opts.LineNumbers
	app.start_commands = start_commands
	// kitty.conf is read once, if needed, for the options of the scrollbar
	// and of hyperlinks, and as kitty does, the options that are not valid
	// have the defaults
	var conf_errors []string
	read_kitty_conf := sync.OnceValue(func() (ans [][2]string) {
		if err := config.ReadKittyConfig(func(key, val string) error {
			ans = append(ans, [2]string{key, val})
			return nil
		}); err != nil && !errors.Is(err, fs.ErrNotExist) {
			conf_errors = append(conf_errors, "Failed to read kitty.conf: "+err.Error())
		}
		return
	})
	read_kitty_config := func(handler func(key, val string) error) error {
		for _, kv := range read_kitty_conf() {
			if err := handler(kv[0], kv[1]); err != nil {
				return err
			}
		}
		return nil
	}
	sb_opts, sb_err := scrollbar_options_for(conf.Scrollbar, read_kitty_config)
	app.scrollbar.opts = sb_opts
	if sb_err != nil {
		conf_errors = append(conf_errors, "The scrollbar options of kitty.conf: "+sb_err.Error())
	}
	if links_clickable(conf.MouseShortcuts) {
		hover_opts, hover_err := hover_options_for(read_kitty_config)
		app.hover.opts = &hover_opts
		if hover_err != nil {
			conf_errors = append(conf_errors, "The hyperlink options of kitty.conf: "+hover_err.Error())
		}
	}
	if len(conf_errors) > 0 {
		app.message = strings.ReplaceAll(strings.Join(conf_errors, "\n"), "\n", "; ")
	}
	mouse_tracking := loop.BUTTONS_AND_DRAG_MOUSE_TRACKING
	if (app.scrollbar.opts != nil && app.scrollbar.opts.hover_matters()) || app.hover.opts != nil {
		// the scrollbar or the hyperlinks change when the mouse is over them
		mouse_tracking = loop.FULL_MOUSE_TRACKING
	}
	// The serials of the events are needed to ask the terminal to open hyperlinks
	lp.MouseTrackingMode(mouse_tracking).DetailedMouseEvents().ReportKeySerials()
	lp.OnInitialize = func() (string, error) {
		// the scrollbar and the automatic colors are derived from them
		lp.QueueWriteString(query_terminal_colors())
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
		// highlight with, so the input is highlighted once they are known
		if err := app.query_open_url_support(); err != nil {
			return "", err
		}
		app.start_reading(input_file, in_opts)
		if err := app.on_resize(loop.ScreenSize{}, loop.ScreenSize{}); err != nil {
			return "", err
		}
		return "", app.start_in(opts.StartIn, opts.Pattern)
	}
	lp.OnCapabilitiesReceived = func(tc loop.TerminalCapabilities) error {
		app.terminal_replied = true
		if err := app.on_capabilities(); err != nil {
			return err
		}
		// in the colors of the terminal, which it told of before it
		// replied, see on_color_scheme_change(), as did the replies to
		// the query of its colors, which are used even if it did not
		// reply to all of them, see on_escape_code()
		app.update_colors()
		app.on_colors_known()
		// which waited for the reply, if the input was read before it
		return app.run_start_commands()
	}
	lp.OnFinalize = func() string {
		if app.smooth.defined {
			app.term.remove_region()
		}
		lp.SetCursorVisible(true)
		return ""
	}
	lp.OnColorSchemeChange = app.on_color_scheme_change
	lp.OnFocusChange = app.on_focus_change
	lp.OnResize = app.on_resize
	lp.OnResumeFromStop = app.on_resume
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
	if opts.DumpOnExit {
		rows, err := app.view.RenderText()
		if err == nil {
			err = write_rows(rows)
		}
		if err != nil {
			return 1, err
		}
	}
	return
}

// Write the rows to STDOUT, one below the other
func write_rows(rows []string) error {
	var b strings.Builder
	for _, row := range rows {
		b.WriteString(row)
		b.WriteString("\n")
	}
	_, err := os.Stdout.WriteString(b.String())
	return err
}

// Read the input until it ends or has more lines than fit in the window of
// the terminal, returning whether all of it fits, see --quit-if-one-screen
// and fits_in_size()
func fits_in_window(f *os.File, src *Source, opts input_options) (fits bool, err error) {
	term, err := tty.OpenControllingTerm()
	if err != nil {
		// no terminal to show the text in, which the pager then fails to use
		return false, nil
	}
	sz, err := term.GetSize()
	if cerr := term.Close(); err == nil {
		err = cerr
	}
	if err != nil || sz.Row <= status_rows {
		return false, nil
	}
	height := uint(sz.Row) - status_rows
	ended, err := read_start(f, src, opts, int(height))
	if err != nil || !ended {
		return false, err
	}
	return fits_in_size(src, uint(sz.Col), height)
}

// Whether all of the input fits in a window of the size, with its lines
// wrapped, as the terminal wraps them when the input is written to it
func fits_in_size(src *Source, columns, height uint) (bool, error) {
	v := NewView(src, false)
	// only whether it is at the end is needed
	v.no_row_count = true
	if err := v.SetSize(columns, height); err != nil {
		return false, err
	}
	frame, err := v.Render()
	return err == nil && frame.AtEnd, err
}

func EntryPoint(parent *cli.Command) {
	create_cmd(parent, main)
}
