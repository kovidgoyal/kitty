// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// The help is shown by another pager, in the same window, which gets the
// events of the terminal while it is shown, until it is quit

// The keys of cursor mode, which are not shortcuts, see on_visual_key_event()
var cursor_mode_keys = [][2]string{
	{"h j k l, arrows", "Move the cursor"},
	{"w b e, W B E", "Move to the next word, previous word, end of the word, or of WORDs, separated by blanks"},
	{"0 ^ $", "Move to the start of the line, its first char that is not blank, its end"},
	{"g_", "Move to the last char of the line that is not blank"},
	{"f F t T", "Move to the next char typed in the line, or the previous one, or next to it"},
	{"; ,", "Repeat the last of those moves, or in the other direction"},
	{"* #", "Search for the word of the cursor, forward or backward"},
	{"K ctrl+]", "Open the link at the cursor, or the man page of the word at the cursor"},
	{"{ }", "Move to the empty line before or after the paragraph"},
	{"[[ ]]", "Move to the heading of the section before or after, in man pages"},
	{"%", "Move to the bracket that matches the next one in the line, or to the percentage of the text typed before"},
	{"gg G", "Move to the first line, or the last, or the line of the count typed before"},
	{"H M L", "Move to the top, middle or bottom row of the window"},
	{"ctrl+e ctrl+y", "Scroll a line, keeping the cursor on its text"},
	{"ctrl+d ctrl+u ctrl+f ctrl+b", "Scroll half a page or a page, with the cursor"},
	{"v V", "Select chars or lines, from the cursor"},
	{"ctrl+v", "Select a block, of the columns from the cursor"},
	{"o", "Move the cursor to the other end of the selection"},
	{"iw aw iW aW", "Select the word of the cursor, or with the blanks next to it, or the WORD"},
	{"y", "Copy the selection to the clipboard"},
	{"yy Y", "Copy the line of the cursor to the clipboard"},
	{"y and a move", "Copy the text the move goes over, such as yw, y$ or yiw"},
	{"esc", "Stop selecting, or leave cursor mode"},
	{"q ctrl+c", "Leave cursor mode"},
}

// The names of keys, which are typed as chars, see typed_key()
var typed_key_names = map[string]string{
	"apostrophe": "'", "plus": "+", "minus": "-", "equal": "=", "comma": ",", "period": ".",
	"slash": "/", "backslash": "\\", "semicolon": ";", "grave": "`",
}

// A key of a shortcut, as typed, with shift and a letter as the uppercase
// letter, as in the docs of less, and F-keys in uppercase
func typed_key(key string) string {
	mods, name := "", key
	if i := strings.LastIndexByte(key[:len(key)-1], '+'); i > -1 {
		mods, name = key[:i+1], key[i+1:]
	}
	if n := typed_key_names[name]; n != "" {
		name = n
	}
	if len(name) == 1 && name[0] >= 'a' && name[0] <= 'z' && strings.Contains("+"+mods, "+shift+") {
		mods, name = strings.Replace("+"+mods, "+shift+", "+", 1)[1:], strings.ToUpper(name)
	}
	return mods + key_label(name)
}

// The keys of a shortcut, as typed, without spaces when each is a single
// char, as ZZ and -S
func typed_keys(keys []string) string {
	typed := make([]string, len(keys))
	sep := ""
	for i, k := range keys {
		typed[i] = typed_key(k)
		if wcswidth.Stringwidth(typed[i]) > 1 {
			sep = " "
		}
	}
	return strings.Join(typed, sep)
}

// A mouse shortcut, as in mouse_map, such as left doublepress
func mouse_label(ac *config.MouseAction) string {
	button := strings.ToLower(ac.Button.String())
	if ac.Mods != 0 {
		button = ac.Mods.String() + "+" + button
	}
	return button + " " + ac.Event.String()
}

// The text of the help: the keyboard shortcuts, with the titles of their
// actions, the keys of cursor mode, and the commands, except those of the
// features that are disabled, see secure.go
func help_text(conf *Config, disabled secure_feature) string {
	sgr := func(text string, sgr string) string { return "\x1b[" + sgr + "m" + text + "\x1b[m" }
	heading := func(text string) string { return sgr(text, "1") + "\n\n" }
	table := func(b *strings.Builder, rows [][2]string) {
		width := 0
		for _, r := range rows {
			width = max(width, wcswidth.Stringwidth(r[0]))
		}
		for _, r := range rows {
			fmt.Fprintf(b, "  %s%s  %s\n", sgr(r[0], "32"), strings.Repeat(" ", width-wcswidth.Stringwidth(r[0])), r[1])
		}
		b.WriteString("\n")
	}
	var b strings.Builder
	b.WriteString(heading("Keyboard shortcuts"))
	// the keys of each title, in the order of the shortcuts, which is that
	// of the docs, see config.ResolveShortcuts(), actions without a title,
	// mapped in pager.conf, are their own title
	var titles []string
	keys := map[string][]string{}
	for _, ac := range conf.KeyboardShortcuts {
		if disabled&feature_of_action(ac.Name) != 0 {
			continue
		}
		action := strings.TrimSpace(ac.Name + " " + ac.Args)
		title := KeyboardShortcutTitles[action]
		if title == "" {
			title = action
		}
		if _, seen := keys[title]; !seen {
			titles = append(titles, title)
		}
		keys[title] = append(keys[title], typed_keys(ac.Normalized_keys))
	}
	rows := make([][2]string, 0, len(titles))
	for _, title := range titles {
		rows = append(rows, [2]string{strings.Join(keys[title], " "), title})
	}
	table(&b, rows)
	b.WriteString("A number typed before a key that scrolls is the number of lines to\nscroll by, or, for g and G, the line to go to, as in less.\nBefore n, N, / and ? it is the number of the match to go to.\n\n")
	if len(conf.MouseShortcuts) > 0 {
		b.WriteString(heading("Mouse"))
		rows = rows[:0]
		for _, ac := range conf.MouseShortcuts {
			action := strings.TrimSpace(ac.Name + " " + ac.Args)
			title := MouseShortcutTitles[action]
			if title == "" {
				title = action
			}
			rows = append(rows, [2]string{mouse_label(ac), title})
		}
		table(&b, rows)
	}
	b.WriteString(heading("Cursor mode"))
	table(&b, cursor_mode_keys)
	b.WriteString(heading("Commands, typed after :"))
	rows = rows[:0]
	for _, c := range commands {
		if disabled&command_features[c.name] != 0 {
			continue
		}
		name := c.name
		if c.min_len < len(name) {
			name = c.name[:c.min_len] + "[" + c.name[c.min_len:] + "]"
		}
		help := c.help
		if c.name == "wq" && disabled&feature_logfile != 0 {
			// it cannot save, see command_features
			help = "Quit"
		} else if c.arg != "" {
			name += " " + c.arg
		}
		rows = append(rows, [2]string{":" + name, help})
	}
	rows = append(rows, [2]string{":number", "Go to the line, counting from one, or to the percentage of the text, with %"})
	rows = append(rows, [2]string{":$", "Go to the last line"})
	table(&b, rows)
	return b.String()
}

// Show the help, in another pager, see help_text()
func (self *app) show_help() error {
	if self.on_quit != nil {
		// this is the pager showing the help, which the key closes
		return self.on_quit()
	}
	src := NewSource()
	src.Feed([]byte(help_text(self.conf, self.disabled)))
	h := new_app(self.lp, self.conf, src, "Help", false)
	h.input_done.Store(true)
	h.hint = status_hint(self.conf, "quit", "close help")
	h.colors = self.colors
	h.view.SetSelection(h.selection_bounds, h.colors.selection_style)
	h.term, h.timers, h.open_link_with, h.disabled = self.term, self.timers, self.open_link_with, self.disabled
	h.smooth.supported, h.smooth.horizontal_supported = self.smooth.supported, self.smooth.horizontal_supported
	h.scrollbar.opts, h.scrollbar.colors = self.scrollbar.opts, self.scrollbar.colors
	h.hover.opts, h.copy_on_select_to_clipboard = self.hover.opts, self.copy_on_select_to_clipboard
	// the images of the pager stay on the terminal, but not their placements
	h.scrollbar.in_use = func(ids ...uint32) bool { return self.src.ImageIdsUsed(ids...) }
	h.on_quit = func() error {
		self.help = nil
		// the scrollbar of the pager can have the same ids
		h.scrollbar.hide(h.term, true)
		h.scrollbar_pointer(0, false)
		h.forget_hover()
		h.clear_search()
		// the help replaced the smooth scroll region, as it has the same id
		self.smooth.defined = false
		self.redraw_all()
		// which also goes to a match the search found while the help was shown
		return self.on_wakeup()
	}
	// the images of the pager are not shown over the help
	self.images.update(nil, self.term, self.src)
	self.scrollbar.hide(self.term, true)
	self.scrollbar_pointer(0, false)
	self.scrollbar.hovering, self.scrollbar.dragging = false, false
	self.forget_hover()
	self.help = h
	return h.resize(loop.ScreenSize{
		WidthCells: self.columns, HeightCells: uint(len(self.painted) + status_rows),
		CellWidth: uint(self.cell_width), CellHeight: uint(self.cell_height)})
}
