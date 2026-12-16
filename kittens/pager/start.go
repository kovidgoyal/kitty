// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// The commands of the arguments that start with +, as for less, such as +G
// to start at the end, or +/text to start at the first match of a search,
// are the keys pressed once all of the input was read.

// The arguments that are not commands, and the commands, without their +
func split_start_commands(args []string) (rest, commands []string) {
	for _, a := range args {
		if cmd, found := strings.CutPrefix(a, "+"); found && cmd != "" {
			commands = append(commands, cmd)
		} else {
			rest = append(rest, a)
		}
	}
	return
}

// The key event of pressing the key that types the char
func key_event_for(ch rune) *loop.KeyEvent {
	ev := &loop.KeyEvent{Type: loop.PRESS, Key: string(ch), Text: string(ch)}
	if lower := unicode.ToLower(ch); lower != ch {
		ev.Key, ev.ShiftedKey, ev.Mods = string(lower), string(ch), loop.SHIFT
	}
	return ev
}

// Press the keys of the commands, once all of the input was read, a command
// that types in the status line, such as a search, ends with Enter
func (self *app) run_start_commands() error {
	// they can run programs, see app.terminal_replied
	if len(self.start_commands) == 0 || !self.input_done.Load() || self.start_line > -1 || !self.terminal_replied {
		return nil
	}
	commands := self.start_commands
	self.start_commands = nil
	for _, cmd := range commands {
		if strings.Trim(cmd, "0123456789") == "" {
			// a line to go to, as less does for +INPUT_LINE_NUMBER
			cmd += "g"
		}
		for _, ch := range cmd {
			if self.prompt != nil {
				self.prompt.text = append(self.prompt.text, ch)
				continue
			}
			if err := self.on_key_event(key_event_for(ch)); err != nil {
				return err
			}
		}
		if self.prompt != nil {
			if err := self.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: "ENTER"}); err != nil {
				return err
			}
		}
	}
	return nil
}
