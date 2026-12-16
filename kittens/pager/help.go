// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"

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
	{"gg G", "Move to the first line, or the last, or the line of the count typed before"},
	{"H M L", "Move to the top, middle or bottom row of the window"},
	{"ctrl+e ctrl+y", "Scroll a line, keeping the cursor on its text"},
	{"ctrl+d ctrl+u ctrl+f ctrl+b", "Scroll half a page or a page, with the cursor"},
	{"v V", "Select chars or lines, from the cursor"},
	{"o", "Move the cursor to the other end of the selection"},
	{"y", "Copy the selection to the clipboard"},
	{"yy Y", "Copy the line of the cursor to the clipboard"},
	{"esc", "Stop selecting, or leave cursor mode"},
	{"q ctrl+c", "Leave cursor mode"},
}

// The text of the help: the keyboard shortcuts, with the titles of their
// actions, the keys of cursor mode, and the commands
func help_text(conf *Config) string {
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
		action := strings.TrimSpace(ac.Name + " " + ac.Args)
		title := KeyboardShortcutTitles[action]
		if title == "" {
			title = action
		}
		if _, seen := keys[title]; !seen {
			titles = append(titles, title)
		}
		keys[title] = append(keys[title], strings.Join(ac.Normalized_keys, ">"))
	}
	rows := make([][2]string, 0, len(titles))
	for _, title := range titles {
		rows = append(rows, [2]string{strings.Join(keys[title], " "), title})
	}
	table(&b, rows)
	b.WriteString("A number typed before a key that scrolls is the number of lines to\nscroll by, or, for g and G, the line to go to, as in less.\n\n")
	b.WriteString(heading("Cursor mode"))
	table(&b, cursor_mode_keys)
	b.WriteString(heading("Commands, typed after :"))
	rows = rows[:0]
	for _, c := range commands {
		name := c.name
		if c.min_len < len(name) {
			name = c.name[:c.min_len] + "[" + c.name[c.min_len:] + "]"
		}
		if c.arg != "" {
			name += " " + c.arg
		}
		rows = append(rows, [2]string{":" + name, c.help})
	}
	rows = append(rows, [2]string{":number", "Go to the line, counting from one, or to the percentage of the text, with %"})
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
	src.Feed([]byte(help_text(self.conf)))
	h := new_app(self.lp, self.conf, src, "Help", false)
	h.input_done.Store(true)
	h.hint = status_hint(self.conf, "quit", "close help")
	h.term, h.timers, h.open_link_with = self.term, self.timers, self.open_link_with
	h.smooth.supported, h.smooth.horizontal_supported = self.smooth.supported, self.smooth.horizontal_supported
	h.on_quit = func() error {
		self.help = nil
		h.clear_search()
		// the help replaced the smooth scroll region, as it has the same id
		self.smooth.defined = false
		self.redraw_all()
		// which also goes to a match the search found while the help was shown
		return self.on_wakeup()
	}
	// the images of the pager are not shown over the help
	self.images.update(nil, self.term, self.src)
	self.help = h
	return h.resize(loop.ScreenSize{
		WidthCells: self.columns, HeightCells: uint(len(self.painted) + status_rows),
		CellWidth: uint(self.cell_width), CellHeight: uint(self.cell_height)})
}
