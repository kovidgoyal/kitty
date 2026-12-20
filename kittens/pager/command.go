// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils"
	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// A command typed after :, as in vim. Like vim, a command can be shortened
// to any prefix of its name that is at least min_len long.
type command struct {
	name    string
	min_len int
	// The argument, if the command takes one, for the help
	arg string
	// What the command does, for the help
	help string
	run  func(self *app, arg string) error
}

// The features the commands use, which secure mode can disable, see secure.go
var command_features = map[string]secure_feature{
	"write": feature_logfile, "save": feature_logfile, "edit": feature_examine,
	"suspend": feature_stop, "stop": feature_stop,
}

// The commands, set by init(), as some of them show the help, which lists them
var commands []command

func init() {
	commands = []command{
		{"help", 1, "", "Show the keyboard shortcuts and commands", func(self *app, _ string) error { return self.show_help() }},
		{"quit", 1, "", "Quit", func(self *app, _ string) error { return self.quit() }},
		{"write", 1, "path", "Save the text read to the file, which must not exist, see the s key", func(self *app, arg string) error {
			return self.save_command(arg)
		}},
		{"save", 2, "path", "The same as write", func(self *app, arg string) error { return self.save_command(arg) }},
		{"wq", 2, "[path]", "Save to the file, if a path is given, then quit, as the text cannot be changed", func(self *app, arg string) error {
			if arg == "" {
				return self.quit()
			}
			return self.save_then(arg, true)
		}},
		{"xit", 1, "", "Quit, as the text cannot be changed, so there is nothing to save", func(self *app, _ string) error { return self.quit() }},
		{"page", 1, "number", "Go to the page, counting from one, as the pages of the f key", func(self *app, arg string) error {
			n, err := strconv.Atoi(arg)
			if err != nil || n < 1 {
				self.message = "Not a page number: " + arg
				return nil
			}
			self.remember_position()
			if err = self.view.ScrollToStart(); err != nil {
				return err
			}
			return self.view.ScrollPages(n - 1)
		}},
		{"suspend", 3, "", "Suspend the pager, as ctrl+z does, fg in the shell resumes it", func(self *app, _ string) error { return self.suspend() }},
		{"stop", 2, "", "The same as suspend", func(self *app, _ string) error { return self.suspend() }},
		{"set", 2, "[no]wrap|[no]number", "Wrap lines or cut them at the edge of the window, show the numbers of lines or not, with ! after the name of the option to switch it", func(self *app, arg string) error {
			name, on, toggle := parse_set_arg(arg)
			switch name {
			case "wrap":
				v := self.view
				wrap := utils.IfElse(toggle, !v.Wrap(), on)
				if wrap != v.Wrap() {
					self.rows_changed_selection()
				}
				return v.SetWrap(wrap)
			case "number", "nu":
				return self.set_line_numbers(utils.IfElse(toggle, !self.line_numbers, on))
			}
			self.message = "Unknown option: " + arg
			return nil
		}},
		{"next", 1, "", "Show the next file", func(self *app, _ string) error { return self.next_file(1) }},
		{"Next", 1, "", "Show the previous file", func(self *app, _ string) error { return self.next_file(-1) }},
		{"previous", 4, "", "The same as Next", func(self *app, _ string) error { return self.next_file(-1) }},
		{"first", 3, "", "Show the first file", func(self *app, _ string) error { return self.show_file(0) }},
		{"last", 2, "", "Show the last file", func(self *app, _ string) error { return self.show_file(len(self.files.paths) - 1) }},
		{"edit", 1, "path", "Show the file, after the file shown, or read the file shown again, without a path", func(self *app, arg string) error {
			return self.edit_file(arg)
		}},
		{"args", 2, "", "List the files, with the one shown in brackets", func(self *app, _ string) error {
			self.message = self.files_text()
			if self.message == "" {
				self.message = self.name
			}
			return nil
		}},
		{"nohlsearch", 3, "", "Stop highlighting the matches of the search, until n or N", func(self *app, _ string) error {
			self.view.SetSearch(nil, nil, nil)
			return nil
		}},
	}
}

// The name of the option of :set, whether it is to be on, and whether it is
// to be switched, as for vim: name, noname, name!, invname
func parse_set_arg(arg string) (name string, on, toggle bool) {
	switch {
	case strings.HasSuffix(arg, "!"):
		return strings.TrimSuffix(arg, "!"), false, true
	case strings.HasPrefix(arg, "inv"):
		return arg[3:], false, true
	case strings.HasPrefix(arg, "no"):
		return arg[2:], false, false
	}
	return arg, true, false
}

// The command that the name typed is, if any
func find_command(name string) *command {
	for i, c := range commands {
		if len(name) >= c.min_len && strings.HasPrefix(c.name, name) {
			return &commands[i]
		}
	}
	return nil
}

// Do the command typed after :, which can also be a line number, or a
// percentage of the input, to go to, as in vim. ! after the name, as in :q!,
// is ignored, as no command of the pager has a forced form.
func (self *app) run_command(text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if text[0] >= '0' && text[0] <= '9' {
		return self.goto_position(text)
	}
	if text == "$" {
		// the last line, as in vim
		self.remember_position()
		return self.view.ScrollToLine(self.view.NumLines() - 1)
	}
	name, arg, _ := strings.Cut(text, " ")
	name = strings.TrimSuffix(name, "!")
	c := find_command(name)
	if c == nil {
		self.message = "Not a command: " + name
		return nil
	}
	if self.is_disabled(command_features[c.name]) {
		return nil
	}
	return c.run(self, strings.TrimSpace(arg))
}

// Complete the name of the command typed, as far as the commands it can be
// agree, for the tab key
func complete_command(text string) string {
	if strings.ContainsRune(text, ' ') {
		return text
	}
	var common string
	found := false
	for _, c := range commands {
		if !strings.HasPrefix(c.name, text) {
			continue
		}
		if !found {
			common, found = c.name, true
			continue
		}
		n := 0
		for n < len(common) && n < len(c.name) && common[n] == c.name[n] {
			n++
		}
		common = common[:n]
	}
	if !found {
		return text
	}
	return common
}

// Save to the file of the command, see save()
func (self *app) save_command(path string) error {
	if path == "" {
		self.message = "No file to save to"
		return nil
	}
	return self.save(path)
}

// Suspend the pager, as ctrl+z does, see the SIGTSTP handler of the loop,
// which redraws it when it resumes
func (self *app) suspend() error {
	if self.is_disabled(feature_stop) {
		return nil
	}
	return unix.Kill(os.Getpid(), unix.SIGTSTP)
}

// Called on ctrl+z or SIGTSTP, returns whether the loop is not to suspend the
// pager, as secure mode disables suspending it to the shell, see secure.go
func (self *app) on_stop() (bool, error) {
	shown := utils.IfElse(self.help != nil, self.help, self)
	if !shown.is_disabled(feature_stop) {
		return false, nil
	}
	return true, shown.draw()
}
