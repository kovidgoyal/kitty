package choose_files

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kovidgoyal/go-parallel"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

func FilePromptCompleter(getcwd func() string) func(string, string) *cli.Completions {
	if getcwd == nil {
		getcwd = func() string {
			ans, err := os.Getwd()
			if err != nil {
				ans = "."
			}
			return ans
		}
	}
	return func(before_cursor, after_cursor string) (ans *cli.Completions) {
		defer func() {
			if r := recover(); r != nil {
				err := parallel.Format_stacktrace_on_panic(r, 1)
				debugprintln(err)
			}
		}()
		ans = cli.NewCompletions()
		path := before_cursor
		prefix := ""
		if idx := strings.LastIndex(path, string(os.PathSeparator)); idx > -1 {
			// Keep the directory part as typed, cleaning it would turn ~/../ into ./
			prefix = path[:idx+1]
			path = utils.Expanduser(path)
		}
		dir := ""
		if path == "" {
			path = getcwd()
			dir = path
		} else {
			if !filepath.IsAbs(path) {
				path = filepath.Join(getcwd(), path)
			}
			dir = filepath.Dir(path)
			if strings.HasSuffix(before_cursor, string(os.PathSeparator)) {
				dir = path
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil
		}
		dirs := ans.AddMatchGroup("Directories")
		dirs.IsFiles = true
		dirs.NoTrailingSpace = true
		files := ans.AddMatchGroup("Files")
		files.IsFiles = true
		files.NoTrailingSpace = true
		leading, _ := filepath.Rel(dir, path)
		if leading == "." {
			leading = ""
		}
		for _, e := range entries {
			word := e.Name()
			if leading == "" || strings.HasPrefix(word, leading) {
				collection := utils.IfElse(is_directory(resolve_symlink_to_dir(filepath.Join(dir, e.Name()), e.Type())), dirs, files)
				if prefix != "" {
					word = prefix + word
				}
				collection.Matches = append(collection.Matches, &cli.Match{Word: word})
			}
		}
		return ans
	}
}

func (h *Handler) current_save_file_path() string {
	ans := h.rl.AllText()
	if ans != "" {
		ans = utils.Expanduser(ans)
		if !filepath.IsAbs(ans) {
			ans = filepath.Join(h.state.CurrentDir(), ans)
		}
	}
	return ans
}

func (h *Handler) save_file_name_handle_key(ev *loop.KeyEvent) (err error) {
	ac := h.shortcut_tracker.Match(ev, h.state.keyboard_shortcuts)
	if ac != nil {
		switch ac.Name {
		case "accept":
			if p := h.current_save_file_path(); p != "" {
				h.state.selections = append(h.state.selections, p)
				h.lp.Quit(0)
			} else {
				h.lp.Beep()
			}
			ev.Handled = true
			return nil
		case "select":
			if p := h.current_save_file_path(); p != "" {
				h.state.selections = append(h.state.selections, p)
			}
			ev.Handled = true
			h.rl.ResetText()
			return h.draw_screen()
		case "quit":
			h.state.screen = NORMAL
			ev.Handled = true
			return h.draw_screen()
		}
	}
	if err = h.rl.OnKeyEvent(ev); err == nil {
		err = h.draw_screen()
	}
	return
}

func (h *Handler) initialize_save_file_name(fname string) {
	h.state.screen = SAVE_FILE
	h.rl.ResetText()
	if len(h.state.selections) > 0 && fname == "" {
		if q, err := filepath.Abs(h.state.selections[0]); err == nil {
			if s, err := os.Stat(q); err == nil {
				if s.IsDir() == h.state.mode.OnlyDirs() {
					if fname, err = filepath.Rel(h.state.CurrentDir(), q); err != nil {
						fname = q
					}
				}
			}
		}
	}
	if sanitize_name(fname) != fname {
		// Do not pre-fill names containing control codes as the readline
		// would write them to the terminal unsanitized.
		fname = ""
	}
	h.rl.SetText(fname)
}

func (h *Handler) draw_save_file_name_screen() (err error) {
	h.lp.AllowLineWrapping(true)
	desc := utils.IfElse(h.state.mode == SELECT_SAVE_FILE, "file", "directory")
	used_lines := 0
	println := func(text string) {
		h.lp.Println(text)
		used_lines += wcswidth.NumberOfScreenLines(text, h.screen_size.width)
	}
	if h.state.DisplayTitle() {
		println(h.state.WindowTitle())
	}
	println(fmt.Sprintf("Enter the name of the %s below, relative to:", desc))
	println(h.lp.SprintStyled("fg=green", sanitize_name(h.state.CurrentDir())))
	if h.state.mode.AllowsMultipleSelection() {
		println("Use shift+enter (or whatever you mapped the select action to) to enter multiple filenames")
	}
	println("")
	_, num_lines := h.rl.DrawAtCursor()
	used_lines += num_lines
	h.lp.AllowLineWrapping(false)
	if len(h.state.selections) > 0 {
		h.lp.SaveCursorPosition()
		h.draw_footer(h.screen_size.height - used_lines)
		h.lp.RestoreCursorPosition()
	}
	return
}
