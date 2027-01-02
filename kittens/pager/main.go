// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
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
	if _, err := parse_show_as(ans.Show_as); err != nil {
		return nil, err
	}
	if _, err := status_style_for(ans); err != nil {
		return nil, err
	}
	return ans, nil
}

// The entry point of the kitten
func main(_ *cli.Command, opts *Options, args []string) (rc int, err error) {
	args, start_commands := split_start_commands(args)
	disabled, bad_allowed := disabled_features(os.Getenv("LESSSECURE"), os.Getenv("PAGERSECURE"), os.Getenv("LESSSECURE_ALLOW"))
	if disabled&feature_lesskey != 0 {
		// the config files, pager.conf and kitty.conf, which is read in
		// several places, run no programs, see secure.go
		config.SetGenincludeAllowed(false)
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
			return 1, cli.UntrustedError{Err: err}
		}
		if tty.IsTerminal(input_file.Fd()) {
			return 1, cli.UntrustedError{Err: fmt.Errorf("%s is a terminal not paging it", args[0])}
		}
		name = args[0]
	}
	switch {
	case opts.Title != "":
		name = opts.Title
	case opts.Role == "scrollback" && len(args) == 0:
		name = "scrollback"
	case opts.Role == "man" && len(args) == 0 && os.Getenv("MAN_PN") != "":
		// the name of the page, such as ls(1), which man-db gives its pager
		name = os.Getenv("MAN_PN")
	}
	src := NewSource()
	// only kitty gives the pager images, see images.go
	src.SetTerminalImages(opts.Role == "scrollback")
	// the language of the input, empty to detect it, see highlight.go
	syntax, err := syntax_from_option(opts.Syntax)
	if err != nil {
		return 1, err
	}
	in_opts := input_options{follow: opts.Follow, wrap_markers: opts.WrapMarkers, live: opts.LiveInput, man_links: opts.Role == "man"}
	// it is checked when the config is loaded, see load_config()
	in_opts.handling, _ = parse_show_as(conf.Show_as)
	in_opts.handling.other_files = disabled&feature_examine == 0
	if syntax == "" && disabled&feature_lessopen == 0 {
		// SVG images are text when the language to highlight text in is given
		in_opts.handling.rsvg_convert = find_rsvg_convert()
	}
	if opts.Role != "pager" || opts.WrapMarkers || opts.LiveInput {
		// the text of a screen or a man page
		in_opts.kind = kind_text
	}
	// the colors change with those of the terminal, see colors.go
	lp, err := loop.New(loop.ColorSchemeChangeNotifications)
	if err != nil {
		return 1, err
	}
	app := new_app(lp, conf, src, name, opts.Follow)
	app.disabled = disabled
	in_opts.ctx, app.document.cancel = context.WithCancel(context.Background())
	if opts.Role == "man" {
		// the name of the page, to format it again when the window is resized, see man.go
		app.show_man_pages(utils.IfElse(len(args) == 0, os.Getenv("MAN_PN"), ""))
	}
	app.set_start(opts.Line, opts.CursorLine, opts.CursorColumn)
	app.live_input = opts.LiveInput
	// the other files are read without the locator of the rows of the start, see files.go
	app.file_opts.input = in_opts
	if opts.WrapMarkers {
		// the start is in the rows of the input, of which the first are read by fits_in_window()
		in_opts.rows = app.set_start_rows()
	}
	// only text that is read once is highlighted, and not the text of a
	// screen, which has wrap markers, nor STDIN, unless its language is given,
	// see highlight.go
	if opts.Syntax != "never" && !opts.Follow && opts.Role == "pager" && !opts.WrapMarkers {
		// also for the files opened later, such as those in an archive that is STDIN
		app.file_opts.highlight, app.file_opts.syntax = true, syntax
	}
	if app.file_opts.highlight && (len(args) > 0 || syntax != "") {
		// the path is used to detect the language, which is given for STDIN
		path := "STDIN"
		if len(args) > 0 {
			path = args[0]
		}
		in_opts.highlight = &highlight_spec{path: path, syntax: syntax}
	}
	// live input does not end, so whether it fits is not known
	quit_if_fits := opts.QuitIfOneScreen && !opts.Follow && !opts.LiveInput && len(args) < 2
	if quit_if_fits {
		// otherwise it is detected by start_reading()
		input_file = in_opts.unpack(input_file)
		if in_opts.listing != nil {
			src.SetPrivateLinks()
		}
		// shared by fits_in_window() and the reading of the rest of the input
		in_opts.decoders = new_input_decoders(in_opts)
	}
	if quit_if_fits && in_opts.kind != kind_picture {
		fits, err := fits_in_window(input_file, src, in_opts)
		if fits && err == nil && (in_opts.unpack_err != nil || in_opts.producer_error() != nil) {
			// it is shown with the error
			fits = false
		}
		if err != nil || fits {
			if err == nil {
				// the input as it is, as less does, so that the terminal wraps
				// its lines, and its tabs are kept
				_, err = src.WriteTo(os.Stdout)
			}
			if err != nil {
				return 1, cli.UntrustedError{Err: err}
			}
			return 0, nil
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
	// the options of kitty.conf for the scrollbar and hyperlinks, read
	// again when the window is focused, see kitty_conf.go
	app.read_kitty_options = func() kitty_options { return read_kitty_options(conf, read_kitty_config) }
	kitty_opts := app.read_kitty_options()
	app.use_kitty_options(kitty_opts)
	app.message = strings.Join(utils.Filter([]string{kitty_opts.message(), bad_allowed}, func(x string) bool { return x != "" }), "; ")
	mouse_tracking := kitty_opts.mouse_tracking()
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
		queries := strings.Builder{}
		if err := app.zstd.WriteQueries(&queries, graphics.GraphicsCommand{}, zstd_query_id); err != nil {
			return "", err
		}
		if err := write_graphics_query(&queries); err != nil {
			return "", err
		}
		if err := app.images.media.WriteQueries(&queries, media_query_id); err != nil {
			return "", err
		}
		lp.QueueWriteString(queries.String())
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
		app.on_graphics_known()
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
	lp.OnSIGTSTP = app.on_stop
	lp.OnWakeup = app.on_wakeup
	lp.OnKeyEvent = app.on_key_event
	lp.OnText = app.on_text
	lp.OnMouseEvent = app.on_mouse_event
	lp.OnEscapeCode = app.on_escape_code
	err = lp.Run()
	app.images.media.Cleanup()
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
		// it can have the names of files
		return 1, cli.UntrustedError{Err: *e}
	}
	if opts.DumpOnExit != "none" {
		if err = app.dump(opts.DumpOnExit == "full", os.Stdout); err != nil {
			return 1, err
		}
	}
	return
}

// Write the text of the document shown to w on quitting, as it is, so that
// the terminal wraps its lines, all of it if full is set, else from its start
// to the end of the last line shown, see --dump-on-exit
func (self *app) dump(full bool, w io.Writer) error {
	if p := self.src.Picture(); p != nil {
		return self.dump_picture(p, w)
	}
	var b bytes.Buffer
	if full {
		if _, err := self.src.WriteTo(&b); err != nil {
			return err
		}
	} else {
		lines, err := self.view.LinesToEndOfShown()
		if err != nil {
			return err
		}
		if _, err = self.src.WriteLinesTo(&b, lines); err != nil {
			return err
		}
	}
	if b.Len() > 0 && !bytes.HasSuffix(b.Bytes(), []byte{'\n'}) {
		b.WriteByte('\n')
	}
	if bytes.IndexByte(b.Bytes(), 0x1b) > -1 {
		// formatting or a hyperlink left on would apply to what comes after
		b.WriteString("\x1b[m\x1b]8;;\x1b\\")
	}
	_, err := w.Write(b.Bytes())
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
