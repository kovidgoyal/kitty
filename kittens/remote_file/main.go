// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package remote_file

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/kovidgoyal/kitty/kittens/choose_files"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/cli/markup"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/readline"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// reset_terminal performs a full terminal reset (RIS), exactly mirroring
// kittens/tui/operations.py:reset_terminal()'s escape sequence
// ('\033]\033\\\033c'). Python's remote_file calls this between UI phases
// (after the ask menu, around hostname-mismatch prompts, around the
// overwrite-prompt, and around the $EDITOR invocation) to clear whatever was
// drawn by the previous phase/loop before drawing the next; we mirror those
// call sites exactly so the two implementations look the same on screen.
// It is a no-op when stdout is not a terminal, for example when output is
// piped or captured by tests.
func reset_terminal() {
	if tty.IsTerminal(os.Stdout.Fd()) {
		fmt.Print("\x1b]\x1b\\\x1bc")
	}
}

// get_key_press shows `draw` and waits for one of the runes in allowed.
// Returns deflt on Esc/Ctrl+C. Mirrors kittens/tui/utils.py:get_key_press.
func get_key_press(draw func(lp *loop.Loop, ctx *markup.Context), allowed, deflt string) (ans string, err error) {
	lp, err := loop.NewForSimpleInteraction()
	if err != nil {
		return "", err
	}
	ctx := markup.New(true)
	ans = deflt
	lp.OnInitialize = func() (string, error) {
		lp.SetCursorVisible(false)
		draw(lp, ctx)
		return "", nil
	}
	lp.OnText = func(text string, from_key_event, in_bracketed_paste bool) error {
		text = strings.ToLower(text)
		if text != "" && strings.Contains(allowed, text) { // text is empty at the end of a paste
			ans = text
			lp.Quit(0)
		}
		return nil
	}
	lp.OnKeyEvent = func(e *loop.KeyEvent) error {
		if e.MatchesPressOrRepeat("esc") || e.MatchesPressOrRepeat("ctrl+c") {
			e.Handled = true
			lp.Quit(1)
		}
		return nil
	}
	err = lp.Run()
	lp.KillIfSignalled()
	return ans, err
}

// wait_for_any_key blocks until the user presses any single key. Unlike
// get_key_press it does not filter by an allowed set, matching Python's
// show_error which breaks on the first byte read regardless of its value.
func wait_for_any_key() error {
	lp, err := loop.NewForSimpleInteraction()
	if err != nil {
		return err
	}
	lp.OnInitialize = func() (string, error) {
		lp.SetCursorVisible(false)
		return "", nil
	}
	lp.OnText = func(text string, from_key_event, in_bracketed_paste bool) error {
		lp.Quit(0)
		return nil
	}
	lp.OnKeyEvent = func(e *loop.KeyEvent) error {
		e.Handled = true
		lp.Quit(0)
		return nil
	}
	err = lp.Run()
	lp.KillIfSignalled()
	return err
}

func show_error(msg string) {
	ctx := markup.New(true)
	fmt.Fprintln(os.Stderr, ctx.Err(utils.SanitizeText(msg)))
	fmt.Println()
	fmt.Println("Press any key to quit")
	_ = wait_for_any_key()
}

// screen_lines returns the number of lines of the screen used to show the text
func screen_lines(blocks [][]string, width int) (ans int) {
	for _, block := range blocks {
		for _, line := range block {
			ans += max(1, (wcswidth.Stringwidth(line)+width-1)/width)
		}
	}
	return
}

func ask_action(opts *Options) (string, error) {
	allowed := "ceos"
	conn, err := parse_conn_data(opts.SshConnectionData)
	can_run := err == nil && conn.can_run_on_remote()
	if can_run {
		allowed += "r"
	}
	draw := func(lp *loop.Loop, ctx *markup.Context) {
		hostname := utils.SanitizeName(opts.Hostname)
		if hostname == "" {
			hostname = "unknown"
		}
		choice := func(title, description string) []string {
			return []string{title, lp.SprintStyled("dim", description)}
		}
		blocks := [][]string{
			{"What would you like to do with the remote file on " + ctx.Magenta(hostname) + ":", ctx.Yellow(utils.SanitizeName(opts.Path))},
			choice(ctx.Green("E")+"dit the file", "The file will be downloaded and opened in an editor. Any changes you save will be automatically sent back to the remote machine"),
			choice(ctx.Green("O")+"pen the file", "The file will be downloaded and opened by the default open program"),
			choice(ctx.Green("S")+"ave the file", "The file will be downloaded to a destination you select"),
		}
		if can_run {
			blocks = append(blocks, choice(ctx.Green("R")+"un on the remote machine", "The file will be opened in an editor there, without downloading it"))
		}
		blocks = append(blocks, []string{ctx.Green("C") + "ancel"})
		// In small windows the name of the file must not be scrolled off the screen
		sz, err := lp.ScreenSize()
		add_separators := err != nil || sz.WidthCells == 0 || screen_lines(blocks, int(sz.WidthCells))+len(blocks)-1 < int(sz.HeightCells)
		for i, block := range blocks {
			if i > 0 && add_separators {
				lp.Println()
			}
			for _, line := range block {
				lp.Println(line)
			}
		}
	}
	response, err := get_key_press(draw, allowed, "c")
	if err != nil {
		return "cancel", err
	}
	return map[string]string{"e": "edit", "o": "open", "s": "save", "r": "run"}[response], nil
}

// check_hostname_matches prompts the user when the remote hostname does not
// match the hyperlink hostname; mirrors main.py ControlMaster.check_hostname_matches.
func check_hostname_matches(master *ControlMaster, cli_hostname string) (bool, error) {
	if !master.conn.uses_control_master() {
		return true, nil
	}
	return confirm_hostname(master, cli_hostname)
}

// confirm_hostname is like check_hostname_matches but also checks shared
// connections, as with nested SSH sessions these too can be to another machine
func confirm_hostname(master *ControlMaster, cli_hostname string) (bool, error) {
	q := master.remote_hostname()
	// The hostname of the hyperlink is not known when it has none, for
	// example, when kitty knows it is from another machine from its machine id
	if q == "" || cli_hostname == "" || hostname_matches(cli_hostname, q) {
		return true, nil
	}
	reset_terminal()
	draw := func(lp *loop.Loop, ctx *markup.Context) {
		lp.Println("The remote hostname " + ctx.Green(utils.SanitizeName(q)) + " does not match the")
		lp.Println("hostname in the hyperlink " + ctx.Err(utils.SanitizeName(cli_hostname)))
		lp.Println("This indicates that kitty has not connected to the correct remote machine.")
		lp.Println("This can happen, for example, when using nested SSH sessions.")
		lp.Printf("The hostname kitty used to connect was: %s", ctx.Yellow(utils.SanitizeName(master.conn.Hostname)))
		if master.conn.Port > 0 {
			lp.Printf(" with port: %d", master.conn.Port)
		}
		lp.Println()
		lp.Println()
		lp.Println("Do you want to continue anyway?")
		lp.Println(ctx.Green("Y") + "es\t" + ctx.Err("N") + "o")
	}
	response, err := get_key_press(draw, "yn", "n")
	reset_terminal()
	return response == "y", err
}

// get_save_path reads a single line of input for the destination path,
// with filename tab-completion, mirroring kittens/tui/path_completer.py's
// PathCompleter/get_path. aborted is true on Ctrl+C/EOF, matching Python's
// catch of KeyboardInterrupt/EOFError in save_as.
func get_save_path(prompt string) (result string, aborted bool, err error) {
	lp, err := loop.New(loop.NoAlternateScreen, loop.NoRestoreColors)
	if err != nil {
		return "", false, err
	}
	rl := readline.New(lp, readline.RlInit{Prompt: prompt, Completer: choose_files.FilePromptCompleter(nil)})
	lp.OnInitialize = func() (string, error) { rl.Start(); return "", nil }
	lp.OnFinalize = func() string { rl.End(); return "" }
	lp.OnResumeFromStop = func() error { rl.Start(); return nil }
	lp.OnResize = rl.OnResize
	lp.OnKeyEvent = func(event *loop.KeyEvent) error {
		if event.MatchesPressOrRepeat("ctrl+c") {
			aborted = true
			lp.Quit(0)
			return nil
		}
		kerr := rl.OnKeyEvent(event)
		if kerr != nil {
			if kerr == io.EOF {
				aborted = true
				lp.Quit(0)
				return nil
			}
			if kerr == readline.ErrAcceptInput {
				result = rl.AllText()
				lp.Quit(0)
				return nil
			}
			return kerr
		}
		if event.Handled {
			rl.Redraw()
		}
		return nil
	}
	lp.OnText = func(text string, from_key_event, in_bracketed_paste bool) error {
		terr := rl.OnText(text, from_key_event, in_bracketed_paste)
		if terr == nil && !in_bracketed_paste {
			rl.Redraw()
		}
		return terr
	}
	err = lp.Run()
	rl.Shutdown()
	if err != nil {
		return "", false, err
	}
	if ds := lp.DeathSignalName(); ds != "" {
		return "", false, fmt.Errorf("killed by signal: %s", ds)
	}
	return result, aborted, nil
}

func master_show_error(m *ControlMaster, msg string) {
	if m.LastErrorLog != "" {
		fmt.Fprintln(os.Stderr, utils.SanitizeText(m.LastErrorLog))
		m.LastErrorLog = ""
	}
	show_error(msg)
}

// save_as mirrors main.py:save_as. hostname is the CLI --hostname value used
// by check_hostname_matches.
func save_as(conn *SSHConnectionData, remote_path, hostname string) error {
	ddir := utils.CacheDir()
	if err := os.MkdirAll(ddir, 0o755); err != nil {
		return err
	}
	last_used_store := filepath.Join(ddir, "remote-file-last-used.txt")
	last_used_path := os.TempDir()
	if b, err := os.ReadFile(last_used_store); err == nil {
		last_used_path = string(b)
	}
	last_used_file := filepath.Join(last_used_path, filepath.Base(remote_path))
	ctx := markup.New(true)
	fmt.Println("Where do you want to save the file? Leaving it blank will save it as:", ctx.Yellow(utils.SanitizeName(last_used_file)))
	cwd, _ := os.Getwd()
	fmt.Println("Relative paths will be resolved from:", ctx.Bold(cwd))
	fmt.Println()

	dest, aborted, err := get_save_path("> ")
	if err != nil {
		return err
	}
	if aborted {
		return nil
	}
	if dest != "" {
		dest = utils.Expanduser(os.ExpandEnv(dest))
		if st, err := os.Stat(dest); err == nil && st.IsDir() {
			dest = filepath.Join(dest, filepath.Base(remote_path))
		}
		if abs, err := filepath.Abs(dest); err == nil {
			_ = os.WriteFile(last_used_store, []byte(filepath.Dir(abs)), 0o644)
			dest = abs
		}
	} else {
		dest = last_used_file
	}
	if _, err := os.Stat(dest); err == nil {
		reset_terminal()
		draw := func(lp *loop.Loop, mctx *markup.Context) {
			lp.Println("The file " + mctx.Yellow(utils.SanitizeName(dest)) + " already exists. What would you like to do?")
			lp.Println(mctx.Green("O") + "verwrite  " + mctx.Green("A") + "bort  Auto " + mctx.Green("R") + "ename " + mctx.Green("N") + "ew name")
		}
		response, err := get_key_press(draw, "anor", "a")
		if err != nil {
			return err
		}
		switch response {
		case "a":
			return nil
		case "n":
			reset_terminal()
			return save_as(conn, remote_path, hostname)
		case "r":
			dest = auto_rename_dest(dest, func(p string) bool { _, err := os.Stat(p); return err == nil })
		}
	}
	if d := filepath.Dir(dest); d != "" {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	master := new_control_master(conn, remote_path, dest)
	if err := master.Start(); err != nil {
		return err
	}
	defer master.Close()
	ok, err := check_hostname_matches(master, hostname)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if err := master.Download(); err != nil {
		master_show_error(master, "Failed to copy file from remote machine")
	}
	return nil
}

// The prefix of the temporary directory used for the "open" action, which
// handle_result in main.py relies on.
const open_tdir_prefix = "kitty-remote-file-open-"

// open_file downloads remote_path into a new temporary directory and returns
// the local path for kitty to open, or "" on failure. On success, kitty
// deletes the directory when it exits, as the file must outlive this kitten
// for the program opening it.
func open_file(conn *SSHConnectionData, remote_path, hostname string) (result string, err error) {
	tdir, err := os.MkdirTemp("", open_tdir_prefix)
	if err != nil {
		return "", err
	}
	defer func() {
		if result == "" {
			if rerr := os.RemoveAll(tdir); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}()
	dest := filepath.Join(tdir, filepath.Base(remote_path))
	master := new_control_master(conn, remote_path, dest)
	if err = master.Start(); err != nil {
		return "", err
	}
	defer master.Close()
	ok, err := check_hostname_matches(master, hostname)
	if err != nil || !ok {
		return "", err
	}
	if err = master.Download(); err != nil {
		master_show_error(master, "Failed to copy file from remote machine")
		return "", nil
	}
	return dest, nil
}

// handle_action returns the path to open locally (for the "open" action) or "".
func handle_action(action string, opts *Options) (result string, err error) {
	conn, err := parse_conn_data(opts.SshConnectionData)
	if err != nil {
		return "", err
	}
	remote_path := opts.Path
	switch action {
	case "open":
		fmt.Println("Opening", utils.SanitizeName(opts.Path), "from", utils.SanitizeName(opts.Hostname))
		return open_file(conn, remote_path, opts.Hostname)
	case "edit":
		fmt.Println("Editing", utils.SanitizeName(opts.Path), "from", utils.SanitizeName(opts.Hostname))
		master := new_control_master(conn, remote_path, "")
		if err := master.Start(); err != nil {
			return "", err
		}
		defer master.Close()
		ok, err := check_hostname_matches(master, opts.Hostname)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", nil
		}
		if err := master.Download(); err != nil {
			master_show_error(master, "Failed to download "+remote_path)
			return "", nil
		}
		if err := edit_and_upload(master, get_editor()); err != nil {
			master_show_error(master, err.Error())
		}
	case "save":
		fmt.Println("Saving", utils.SanitizeName(opts.Path), "from", utils.SanitizeName(opts.Hostname))
		if err := save_as(conn, remote_path, opts.Hostname); err != nil {
			return "", err
		}
	case "run":
		return "", run_on_remote(conn, remote_path, opts.Hostname, opts.Kitten)
	}
	return "", nil
}

func main(cmd *cli.Command, opts *Options, args []string) (rc int, err error) {
	action := opts.Mode
	if action == "ask" {
		action, err = ask_action(opts)
		reset_terminal()
		if err != nil {
			return 1, err
		}
	}
	if action == "" || action == "cancel" {
		return 0, nil
	}
	result, err := handle_action(action, opts)
	if err != nil {
		reset_terminal()
		show_error(err.Error())
		return 1, nil
	}
	if result != "" {
		serialized, err := tui.KittenOutputSerializer()(result)
		if err != nil {
			return 1, err
		}
		os.Stdout.WriteString(serialized)
	}
	return 0, nil
}

func EntryPoint(parent *cli.Command) {
	create_cmd(parent, main)
}
