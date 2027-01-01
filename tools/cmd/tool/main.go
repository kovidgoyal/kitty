// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package tool

import (
	"fmt"

	"github.com/kovidgoyal/kitty/kittens/ask"
	"github.com/kovidgoyal/kitty/kittens/broadcast"
	"github.com/kovidgoyal/kitty/kittens/choose_app"
	"github.com/kovidgoyal/kitty/kittens/choose_files"
	"github.com/kovidgoyal/kitty/kittens/choose_fonts"
	"github.com/kovidgoyal/kitty/kittens/choose_window"
	"github.com/kovidgoyal/kitty/kittens/clipboard"
	"github.com/kovidgoyal/kitty/kittens/command_palette"
	"github.com/kovidgoyal/kitty/kittens/desktop_ui"
	"github.com/kovidgoyal/kitty/kittens/diff"
	"github.com/kovidgoyal/kitty/kittens/dnd"
	"github.com/kovidgoyal/kitty/kittens/hints"
	"github.com/kovidgoyal/kitty/kittens/hyperlinked_grep"
	"github.com/kovidgoyal/kitty/kittens/icat"
	"github.com/kovidgoyal/kitty/kittens/notify"
	"github.com/kovidgoyal/kitty/kittens/pager"
	"github.com/kovidgoyal/kitty/kittens/panel"
	"github.com/kovidgoyal/kitty/kittens/query_terminal"
	"github.com/kovidgoyal/kitty/kittens/quick_access_terminal"
	"github.com/kovidgoyal/kitty/kittens/remote_file"
	"github.com/kovidgoyal/kitty/kittens/resize_window"
	"github.com/kovidgoyal/kitty/kittens/show_key"
	"github.com/kovidgoyal/kitty/kittens/ssh"
	"github.com/kovidgoyal/kitty/kittens/themes"
	"github.com/kovidgoyal/kitty/kittens/transfer"
	"github.com/kovidgoyal/kitty/kittens/unicode_input"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/cmd/at"
	"github.com/kovidgoyal/kitty/tools/cmd/atexit"
	"github.com/kovidgoyal/kitty/tools/cmd/benchmark"
	"github.com/kovidgoyal/kitty/tools/cmd/domain"
	"github.com/kovidgoyal/kitty/tools/cmd/edit_in_kitty"
	"github.com/kovidgoyal/kitty/tools/cmd/mouse_demo"
	"github.com/kovidgoyal/kitty/tools/cmd/pytest"
	"github.com/kovidgoyal/kitty/tools/cmd/run_shell"
	"github.com/kovidgoyal/kitty/tools/cmd/show_error"
	"github.com/kovidgoyal/kitty/tools/cmd/svg2vg"
	"github.com/kovidgoyal/kitty/tools/cmd/update_self"
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/utils/images"
	"github.com/kovidgoyal/kitty/tools/watch"
)

var _ = fmt.Print

type entry_point struct {
	name string
	add  func(root *cli.Command)
}

var entry_points = []entry_point{
	{"update-self", func(root *cli.Command) { update_self.EntryPoint(root) }},
	{"edit-in-kitty", func(root *cli.Command) { edit_in_kitty.EntryPoint(root) }},
	{"clipboard", clipboard.EntryPoint},
	{"dnd", dnd.EntryPoint},
	{"icat", icat.EntryPoint},
	{"ssh", ssh.EntryPoint},
	{"transfer", transfer.EntryPoint},
	{"panel", panel.EntryPoint},
	{"quick-access-terminal", quick_access_terminal.EntryPoint},
	{"resize-window", resize_window.EntryPoint},
	{"broadcast", broadcast.EntryPoint},
	{"remote-file", remote_file.EntryPoint},
	{"unicode-input", unicode_input.EntryPoint},
	{"pager", pager.EntryPoint},
	{"show-key", show_key.EntryPoint},
	{"desktop-ui", desktop_ui.EntryPoint},
	{"mouse-demo", func(root *cli.Command) {
		root.AddSubCommand(&cli.Command{
			Name: "mouse-demo", ShortDescription: "Demo the mouse handling kitty implements for terminal programs", OnlyArgsAllowed: true,
			Run: func(cmd *cli.Command, args []string) (rc int, err error) { return mouse_demo.Run(args) },
		})
	}},
	{"hyperlinked-grep", hyperlinked_grep.EntryPoint},
	{"ask", ask.EntryPoint},
	{"hints", hints.EntryPoint},
	{"diff", diff.EntryPoint},
	{"notify", notify.EntryPoint},
	{"themes", themes.EntryPoint},
	{"run-shell", func(root *cli.Command) { run_shell.EntryPoint(root) }},
	{"domain", domain.EntryPoint},
	{"choose-fonts", choose_fonts.EntryPoint},
	{"choose-files", choose_files.EntryPoint},
	{"choose-app", choose_app.EntryPoint},
	{"choose-window", choose_window.EntryPoint},
	{"command-palette", command_palette.EntryPoint},
	{"query-terminal", query_terminal.EntryPoint},
	{"__benchmark__", benchmark.EntryPoint},
}

// If args start with the name of a command only it is added, along with some that are cheap to create, as creating
// all of them is slow compared to running most of them.
func KittyToolEntryPoints(root *cli.Command, args ...string) {
	root.Add(cli.OptionSpec{
		Name: "--version", Type: "bool-set", Help: "The current kitten version."})
	tui.PrepareRootCmd(root)
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	if name == "@" {
		at.EntryPoint(root, args[1:]...)
		return
	}
	for _, e := range entry_points {
		if e.name == name {
			e.add(root)
			return
		}
	}
	// themes
	themes.ParseEntryPoint(root)
	// show_error
	show_error.EntryPoint(root)
	// __pytest__
	pytest.EntryPoint(root)
	// __hold_till_enter__
	root.AddSubCommand(&cli.Command{
		Name:            "__hold_till_enter__",
		Hidden:          true,
		OnlyArgsAllowed: true,
		Run: func(cmd *cli.Command, args []string) (rc int, err error) {
			return tui.ExecAndHoldTillEnter(args)
		},
	})
	// __shebang__
	root.AddSubCommand(&cli.Command{
		Name:            "__shebang__",
		Hidden:          true,
		OnlyArgsAllowed: true,
		Run: func(cmd *cli.Command, args []string) (rc int, err error) {
			return run_shebang(args)
		},
	})
	// __confirm_and_run_exe__
	root.AddSubCommand(&cli.Command{
		Name:            "__confirm_and_run_exe__",
		Hidden:          true,
		OnlyArgsAllowed: true,
		Run: func(cmd *cli.Command, args []string) (rc int, err error) {
			return confirm_and_run_exe(args)
		},
	})
	// __watch_conf__
	watch.EntryPoint(root)
	// __convert_image__
	images.ConvertEntryPoint(root)
	// __atexit__
	atexit.EntryPoint(root)
	// __svg2vg__
	svg2vg.EntryPoint(root)
	// __width_test__
	cli.WcswidthKittenEntryPoint(root)
	if root.FindSubCommand(name) != nil {
		return
	}
	// __generate_man_pages__
	root.AddSubCommand(&cli.Command{
		Name:            "__generate_man_pages__",
		Hidden:          true,
		OnlyArgsAllowed: true,
		Run: func(cmd *cli.Command, args []string) (rc int, err error) {
			q := root
			if len(args) > 0 {
				for _, scname := range args {
					sc := q.FindSubCommand(scname)
					if sc == nil {
						return 1, fmt.Errorf("No sub command named: %s found", scname)
					}
					if err = sc.GenerateManPages(1, true); err != nil {
						return 1, err
					}
				}
			} else {
				if err = q.GenerateManPages(1, false); err != nil {
					rc = 1
				}
			}
			return
		},
	})
	// @
	at.EntryPoint(root)
	for _, e := range entry_points {
		e.add(root)
	}
}
