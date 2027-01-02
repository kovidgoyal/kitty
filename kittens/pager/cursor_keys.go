// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The keys of cursor mode, which are those of vim by default, are the
// shortcuts of the cursor mode of pager.conf. Others are those of the default
// mode, after which the cursor stays at the same cell of the window. The count
// typed before a key, see app.count, repeats motions, or is the line to go to.

// The shortcuts of the keyboard mode, empty for the default one
func shortcuts_of_mode(conf *Config, mode string) []*config.KeyAction {
	ans := make([]*config.KeyAction, 0, len(conf.KeyboardShortcuts))
	for _, ac := range conf.KeyboardShortcuts {
		if ac.Mode == mode {
			ans = append(ans, ac)
		}
	}
	return ans
}

// The shortcuts of cursor mode that can be used now, so that the keys of
// those that cannot do what they do in the default mode
func (self *app) cursor_shortcuts(selecting bool) []*config.KeyAction {
	ans := shortcuts_of_mode(self.conf, "cursor")
	usable := ans[:0]
	for _, ac := range ans {
		switch {
		case ac.Name == "cursor_select_word" && !selecting:
		case ac.Name == "cursor_section" && !self.man.enabled:
		default:
			usable = append(usable, ac)
		}
	}
	return usable
}

// A key in cursor mode, ev.Handled is left false for a key that is not one of
// cursor mode
func (self *app) on_visual_key_event(ev *loop.KeyEvent) error {
	vs := self.visual
	if ev.Type == loop.RELEASE {
		return nil
	}
	if vs.operator != nil {
		// the motion to copy the text of was not done, as for f followed
		// by a key that types no text
		self.cancel_operator()
	}
	yanking := vs.yanking
	ac := self.cursor_shortcut.Match(ev, self.cursor_shortcuts(yanking || vs.selecting != no_selection))
	switch {
	case ac == nil && self.cursor_shortcut.InSequence():
		return nil
	case ac == nil && !ev.Handled && !yanking:
		return nil
	}
	ev.Handled = true
	vs.yanking = false
	if ac == nil {
		// an unknown command, as vim does, the key is not used
		self.take_count()
		return self.draw()
	}
	action := strings.TrimSpace(ac.Name + " " + ac.Args)
	switch {
	case yanking && action == "cursor_yank":
		self.take_count()
		return self.copy_line()
	case yanking:
		return self.start_operator(action, ev)
	}
	return self.cursor_action(ac.Name, ac.Args, ev)
}

// Do the action of a shortcut of cursor mode, which can also be one of the
// default mode
func (self *app) cursor_action(name, args string, ev *loop.KeyEvent) (err error) {
	vs := self.visual
	words := strings.Fields(args)
	arg, big := "", false
	if len(words) > 0 {
		arg = words[0]
		big = len(words) > 1 && words[1] == "big"
	}
	unknown := func() error { return fmt.Errorf("Unknown argument for %s: %#v", name, args) }
	repeat := func(f func() error) error {
		n, _ := self.take_count()
		return self.do_visual(func() error {
			for range max(1, n) {
				if err := f(); err != nil {
					return err
				}
			}
			return nil
		})
	}
	vertical := func(f func() error) error {
		vs.motion = motion_vertical
		return repeat(f)
	}
	// a motion that does not use the count
	once := func(f func() error) error {
		self.take_count()
		return self.do_visual(f)
	}
	page, half := max(1, int(self.view.height)-1), max(1, int(self.view.height)/2)
	switch name {
	case "cursor_escape":
		if vs.selecting == no_selection {
			self.visual = nil
		} else {
			self.stop_selecting()
		}
		return self.draw()
	case "cursor_leave":
		self.visual = nil
		self.clear_selection()
		return self.draw()
	case "cursor_select":
		switch arg {
		case "chars":
			return self.toggle_selecting(select_chars)
		case "lines":
			return self.toggle_selecting(select_lines)
		case "block":
			return self.toggle_selecting(select_block)
		}
		return unknown()
	case "cursor_other_end":
		if vs.selecting == no_selection {
			return nil
		}
		cursor, ok := self.text_pos_at(vs.x, vs.y)
		if !ok {
			return nil
		}
		return self.do_visual(func() error {
			anchor := vs.anchor
			vs.anchor = cursor
			return self.move_cursor_to(anchor)
		})
	case "cursor_yank", "cursor_copy_or_down":
		if vs.selecting == no_selection {
			if name == "cursor_yank" {
				vs.yanking = true
				return nil
			}
			if self.listing_link_at_cursor() {
				self.take_count()
				return self.open_at_cursor(ev.Serial)
			}
			return vertical(func() error { vs.y++; return nil })
		}
		started := vs.started_selecting
		if err = self.copy_selection(); err != nil {
			return err
		}
		if started {
			// the selection stays shown, until esc
			self.visual = nil
			return self.draw()
		}
		vs.selecting = no_selection
		self.clear_selection()
		return self.draw()
	case "cursor_yank_line":
		self.take_count()
		return self.copy_line()
	case "cursor_move":
		switch arg {
		case "left":
			return repeat(func() error { return self.cursor_to_next_char(false) })
		case "right":
			return repeat(func() error { return self.cursor_to_next_char(true) })
		case "down":
			return vertical(func() error { vs.y++; return nil })
		case "up":
			return vertical(func() error { vs.y--; return nil })
		}
		return unknown()
	case "cursor_word":
		switch arg {
		case "next":
			return repeat(func() error { return self.word_motion(true, false, big) })
		case "previous":
			return repeat(func() error { return self.word_motion(false, false, big) })
		case "end":
			return repeat(func() error { return self.word_motion(true, true, big) })
		}
		return unknown()
	case "cursor_line":
		switch arg {
		case "start":
			return self.do_visual(func() error {
				if y := vs.y; y < len(self.frame.Info) {
					return self.move_cursor_to(TextPos{Line: self.frame.Info[y].Line})
				}
				return nil
			})
		case "first-char":
			return self.do_visual(func() error { return self.cursor_to_char(false, false) })
		case "last-char":
			// the last char that is not blank, of the line of the count
			n, _ := self.take_count()
			return self.do_visual(func() error {
				if n > 1 {
					vs.y += n - 1
					if err := self.update_visual(); err != nil {
						return err
					}
				}
				return self.cursor_to_char(true, false)
			})
		case "end":
			// the end of the line, of the count of lines, as in vim
			n, _ := self.take_count()
			vs.y += max(1, n) - 1
			if err := self.update_visual(); err != nil {
				return err
			}
			if ct, ok := self.cursor_text(); ok && len(ct.lt.chars) > 0 {
				if err := self.move_cursor_to(self.char_pos(&ct, len(ct.lt.chars)-1)); err != nil {
					return err
				}
			}
			vs.motion = motion_to_end
			return self.update_visual()
		}
		return unknown()
	case "cursor_goto":
		line, has := self.take_count()
		switch arg {
		case "first-line":
			line = max(1, line)
		case "last-line":
			if !has {
				line = self.view.NumLines()
			}
		default:
			return unknown()
		}
		return self.do_visual(func() error { return self.cursor_to_line(line - 1) })
	case "cursor_window":
		var y int
		switch arg {
		case "top":
		case "middle":
			y = (len(self.frame.Info) - 1) / 2
		case "bottom":
			y = len(self.frame.Info) - 1
		default:
			return unknown()
		}
		return once(func() error { vs.y = y; return self.cursor_to_char(false, true) })
	case "cursor_scroll":
		rows := 0
		switch arg {
		case "line-down":
			return vertical(func() error { return self.scroll_keeping_cursor(1) })
		case "line-up":
			return vertical(func() error { return self.scroll_keeping_cursor(-1) })
		case "half-page-down":
			rows = half
		case "half-page-up":
			rows = -half
		case "page-down":
			rows = page
		case "page-up":
			rows = -page
		default:
			return unknown()
		}
		return vertical(func() error { return self.scroll_with_cursor(rows) })
	case "cursor_paragraph":
		if arg != "next" && arg != "previous" {
			return unknown()
		}
		return repeat(func() error { return self.paragraph_motion(arg == "next") })
	case "cursor_section":
		if arg != "next" && arg != "previous" {
			return unknown()
		}
		n, _ := self.take_count()
		return self.do_visual(func() error { return self.section_motion(arg == "next", n) })
	case "cursor_percent":
		// a count is the percentage of the lines to go to, as in vim
		if n, has := self.take_count(); has {
			return self.do_visual(func() error { return self.cursor_to_line((n*self.view.NumLines()+99)/100 - 1) })
		}
		return self.do_visual(self.cursor_to_matching_bracket)
	case "cursor_find":
		var f line_find
		switch arg {
		case "forward":
			f = line_find{forward: true}
		case "backward":
		case "till-forward":
			f = line_find{forward: true, before: true}
		case "till-backward":
			f = line_find{before: true}
		default:
			return unknown()
		}
		n, _ := self.take_count()
		return self.read_key(utils.IfElse(ev.Text != "", ev.Text, ev.Key), func(text string) error {
			f.text = text
			vs.last_find = f
			before := [2]int{vs.x, vs.y}
			if err := self.do_visual(func() error { return self.find_in_line(f, max(1, n), false) }); err != nil || vs.operator == nil {
				return err
			}
			if before == [2]int{vs.x, vs.y} {
				// the char was not found, so nothing is copied, as in vim
				self.cancel_operator()
				return self.draw()
			}
			return self.finish_operator()
		})
	case "cursor_repeat_find":
		if arg != "same" && arg != "reverse" {
			return unknown()
		}
		n, _ := self.take_count()
		f := vs.last_find
		if f.text == "" {
			return nil
		}
		f.forward = f.forward == (arg == "same")
		return self.do_visual(func() error { return self.find_in_line(f, max(1, n), true) })
	case "cursor_search_word":
		if arg != "forward" && arg != "backward" {
			return unknown()
		}
		n, _ := self.take_count()
		word, line, offset, found := self.cursor_word()
		if !found {
			self.message = "No word under the cursor"
			return self.draw()
		}
		return self.search_word(word, line, offset, arg == "forward", n)
	case "cursor_open_link":
		self.take_count()
		return self.open_at_cursor(ev.Serial)
	case "cursor_select_word":
		if arg != "inner" && arg != "outer" {
			return unknown()
		}
		self.take_count()
		return self.do_visual(func() error { return self.select_word_object(arg == "outer", big) })
	}
	if err := self.dispatch_action(name, args); err != nil || self.visual == nil {
		return err
	}
	return self.update_visual()
}
