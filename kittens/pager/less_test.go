// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Press the keys, each as a terminal reports it with the kitty keyboard
// protocol: such as a, shift+g, ctrl+d, esc or '
func press(t *testing.T, a *app, keys ...string) {
	t.Helper()
	for _, spec := range keys {
		ev := &loop.KeyEvent{Type: loop.PRESS}
		parts := strings.Split(spec, "+")
		ev.Key = parts[len(parts)-1]
		for _, m := range parts[:len(parts)-1] {
			switch m {
			case "shift":
				ev.Mods |= loop.SHIFT
			case "ctrl":
				ev.Mods |= loop.CTRL
			case "alt":
				ev.Mods |= loop.ALT
			}
		}
		// a terminal reports an upper case letter as the letter with shift
		if r := []rune(ev.Key); len(r) == 1 && unicode.IsUpper(r[0]) {
			ev.Key, ev.Mods = string(unicode.ToLower(r[0])), ev.Mods|loop.SHIFT
		}
		switch ev.Key {
		case "esc":
			ev.Key = "ESCAPE"
		case "enter", "tab", "up", "down", "left", "right", "backspace", "f1":
			ev.Key = strings.ToUpper(ev.Key)
		}
		if len([]rune(ev.Key)) == 1 && ev.Mods&^loop.SHIFT == 0 {
			ev.Text = ev.Key
			if ev.Mods == loop.SHIFT {
				ev.ShiftedKey = strings.ToUpper(ev.Key)
				ev.Text = ev.ShiftedKey
			}
		}
		if err := a.on_key_event(ev); err != nil {
			t.Fatal(err)
		}
		if !ev.Handled && ev.Text != "" {
			if err := a.on_text(ev.Text, true, false); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// An app showing lines numbered from 0, all of them read, in a window of the size
func numbered_app(t *testing.T, num_lines, columns, height int) *app {
	t.Helper()
	var b strings.Builder
	for i := range num_lines {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return selection_app(t, b.String(), columns, height)
}

// The first line shown, counting from zero
func top_line(a *app) int { return a.frame.Info[0].Line }

func TestCursorModeMappings(t *testing.T) {
	a := selection_app(t, "one two three\nfour five\nsix\n", 20, 4)
	for _, line := range []string{
		"--mode=cursor z cursor_word next",
		"--mode cursor g>e cursor_goto last-line",
		// unmapped, so that it does what it does in the default mode
		"--mode=cursor j no_op",
		// an action of the default mode
		"--mode=cursor x show_position",
		// a mapping of the default mode, which does not change cursor mode
		"w quit",
	} {
		if err := a.conf.Parse("map", line); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.conf.Parse("map", "--mode=nope z quit"); err == nil {
		t.Fatal("an unknown mode was accepted")
	}
	a.conf.KeyboardShortcuts = config.ResolveShortcuts(a.conf.KeyboardShortcuts)
	cursor := func(line, x int, keys ...string) {
		t.Helper()
		press(t, a, keys...)
		p, ok := a.text_pos_at(a.visual.x, a.visual.y)
		if !ok || p.Line != line || p.X != x {
			t.Fatalf("%v: the cursor is at %v not %d,%d", keys, p, line, x)
		}
	}
	cursor(0, 0, "c")
	cursor(0, 4, "z")
	cursor(0, 8, "w")
	cursor(2, 0, "g", "e")
	cursor(0, 0, "g", "g")
	// a count is kept for a sequence of keys
	cursor(1, 0, "2", "g", "g")
	// the remapped key is a motion after y
	press(t, a, "y", "z")
	if a.message != "Copied 5 characters" {
		t.Fatalf("the message is %q", a.message)
	}
	press(t, a, "x")
	if a.message == "" || a.visual == nil {
		t.Fatal("the action of the default mode was not done")
	}
	// j scrolls, as in the default mode, and there is nothing to scroll
	cursor(1, 0, "j")
	help := help_text(a.conf, 0)
	for _, expected := range []string{"w z", "gg", "ge"} {
		if !strings.Contains(help, expected) {
			t.Fatalf("%q is not in the help:\n%s", expected, help)
		}
	}
}

func TestCounts(t *testing.T) {
	a := numbered_app(t, 100, 20, 10)
	check := func(line int, keys ...string) {
		t.Helper()
		press(t, a, keys...)
		if top_line(a) != line {
			t.Fatalf("%v: the first line shown is %d not %d", keys, top_line(a), line)
		}
		if a.count != 0 {
			t.Fatalf("%v: the count %d was not used", keys, a.count)
		}
	}
	check(5, "5", "j")
	check(2, "3", "k")
	check(41, "4", "2", "g")
	check(0, "g")
	check(90, "shift+g")
	check(9, "1", "0", "shift+g")
	check(50, "5", "0", "p")
	check(0, "p")
	// a count of lines for the keys that scroll by pages
	check(4, "4", "f")
	check(13, "f")
	check(11, "2", "u")
	// the count is shown and esc cancels it, rather than quitting
	press(t, a, "7")
	if s := a.status_text(""); !strings.Contains(s, " 7") {
		t.Fatalf("the count is not shown: %q", s)
	}
	check(11, "esc")
	check(12, "j")
	// a key that is not a command drops it
	check(13, "3", "x", "j")
}

func TestRepeatCounts(t *testing.T) {
	// matches on the lines 5, 25, ... 185
	var b strings.Builder
	for i := range 200 {
		b.WriteString(utils.IfElse(i%20 == 5, "needle\n", "hay\n"))
	}
	for _, incremental := range []bool{true, false} {
		a := selection_app(t, b.String(), 20, 10)
		a.conf.Incremental_search = incremental
		check := func(line int, message string, keys ...string) {
			t.Helper()
			press(t, a, keys...)
			wait_until(t, a, "the match is found", func() bool { return a.jump == nil })
			if top_line(a) != line || a.message != message {
				t.Fatalf("incremental: %v %v: line %d %q is shown, not %d %q", incremental, keys, top_line(a), a.message, line, message)
			}
		}
		check(45, "", "3", "/", "n", "e", "e", "d", "l", "e", "enter")
		check(105, "", "3", "n")
		check(65, "", "2", "shift+n")
		// the last search again
		check(105, "", "2", "/", "enter")
		check(5, "wrapped to the top", "5", "n")
		check(165, "wrapped to the bottom", "2", "shift+n")
		// a count of many times around the 10 matches
		check(5, "wrapped to the top", "1", "0", "0", "0", "0", "0", "0", "2", "n")
	}

	// going back several man pages, at most to the first one
	a := numbered_app(t, 10, 20, 10)
	first, second := a.new_document(NewSource(), "first"), a.new_document(NewSource(), "second")
	a.man.back = []*document{first, second}
	press(t, a, "5", "ctrl+t")
	if a.document != first || len(a.man.back) != 0 {
		t.Fatalf("%q is shown, with %d pages to go back to", a.name, len(a.man.back))
	}
}

func TestSidewaysKeys(t *testing.T) {
	a := selection_app(t, strings.Repeat("0123456789", 10)+"\nshort\n", 20, 4)
	check := func(x int, keys ...string) {
		t.Helper()
		press(t, a, keys...)
		if a.view.X() != x {
			t.Fatalf("%v: the first column shown is %d not %d", keys, a.view.X(), x)
		}
	}
	// wrapped lines are not scrolled sideways
	check(0, "l")
	press(t, a, "-", "shift+s")
	check(10, "l")
	check(20, "l")
	check(10, "h")
	// a count is the number of columns
	check(13, "3", "l")
	check(9, "4", "h")
	check(0, "h")
	// which multiplies the columns of a mapping that has a number of them
	a.count = 3
	if err := a.dispatch_action("scroll_sideways", "4"); err != nil || a.view.X() != 12 {
		t.Fatalf("the first column shown is %d: %v", a.view.X(), err)
	}
}

func TestCommands(t *testing.T) {
	a := numbered_app(t, 100, 20, 10)
	command := func(text string) {
		t.Helper()
		press(t, a, ":")
		if a.prompt == nil || a.prompt.kind != ':' {
			t.Fatal("no command prompt")
		}
		if err := a.on_text(text, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
	}
	check := func(line int, message string) {
		t.Helper()
		if top_line(a) != line {
			t.Fatalf("the first line shown is %d not %d", top_line(a), line)
		}
		if a.message != message {
			t.Fatalf("the message is %q not %q", a.message, message)
		}
	}
	command("42")
	check(41, "")
	command("50%")
	check(50, "")
	// pages are those of f, which overlap by a row
	command("page 3")
	check(18, "")
	command("pa x")
	check(18, "Not a page number: x")
	command("bogus")
	check(18, "Not a command: bogus")
	// commands are shortened as in vim
	command("se nowrap")
	if a.view.Wrap() {
		t.Fatal(":set nowrap did not stop wrapping")
	}
	command("set wrap!")
	if !a.view.Wrap() {
		t.Fatal(":set wrap! did not toggle wrapping")
	}
	command("s nowrap")
	check(18, "Not a command: s")
	// the history of commands, with up and down
	press(t, a, ":", "up")
	if got := string(a.prompt.text); got != "s nowrap" {
		t.Fatalf("up shows %q", got)
	}
	press(t, a, "up", "up")
	if got := string(a.prompt.text); got != "se nowrap" {
		t.Fatalf("up shows %q", got)
	}
	press(t, a, "down", "down", "down")
	if got := string(a.prompt.text); got != "" {
		t.Fatalf("down past the history shows %q, not what was typed", got)
	}
	// completion of the names of commands
	if err := a.on_text("su", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "tab")
	if got := string(a.prompt.text); got != "suspend" {
		t.Fatalf("tab completed to %q", got)
	}
	a.prompt.text = []rune("s")
	press(t, a, "tab")
	if got := string(a.prompt.text); got != "s" {
		t.Fatalf("tab completed an ambiguous name to %q", got)
	}
	press(t, a, "esc")
	quit := false
	a.on_quit = func() error { quit = true; return nil }
	command("q!")
	if !quit {
		t.Fatal(":q! did not quit")
	}
	// the last line
	command("$")
	check(90, "")
	// the text cannot be changed, so :x and :wq quit, after :wq saves to
	// the file, if given one
	for _, cmd := range []string{"x", "wq"} {
		quit = false
		command(cmd)
		if !quit {
			t.Fatalf(":%s did not quit", cmd)
		}
	}
	quit = false
	path := filepath.Join(t.TempDir(), "saved")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	command("wq " + path)
	if quit || !strings.HasPrefix(a.message, "Not saved, the file exists") {
		t.Fatalf(":wq quit, without saving: %q", a.message)
	}
	path += "2"
	command("wq " + path)
	if data, err := os.ReadFile(path); !quit || err != nil || !strings.HasPrefix(string(data), "line 0\n") {
		t.Fatalf(":wq did not save, then quit: %v", err)
	}
	for name, cmd := range map[string]string{"write": "w", "save": "sa", "help": "h", "nohlsearch": "noh", "suspend": "sus", "stop": "st", "wq": "wq", "xit": "x"} {
		if c := find_command(cmd); c == nil || c.name != name {
			t.Fatalf("%s is not %s", cmd, name)
		}
	}
}

func TestMarks(t *testing.T) {
	a := numbered_app(t, 100, 20, 10)
	check := func(line int, keys ...string) {
		t.Helper()
		press(t, a, keys...)
		if top_line(a) != line {
			t.Fatalf("%v: the first line shown is %d not %d", keys, top_line(a), line)
		}
	}
	check(20, "2", "0", "j", "m")
	if a.key_reader == nil || !strings.Contains(a.status_text(""), "mark: ") {
		t.Fatal("not waiting for the letter of the mark")
	}
	check(20, "a")
	check(20, "4", "0", "j", "'", "a")
	// '' goes back to before the jump, and again
	check(60, "'", "'")
	check(20, "'", "'")
	check(0, "'", "^")
	check(90, "'", "$")
	check(90, "'", "b")
	if a.message != "Mark not set: b" {
		t.Fatalf("the message is %q", a.message)
	}
	// keys that type no text cancel it
	check(0, "m", "esc", "'", "'")
	// marks are letters, as in less
	check(0, "m", "1")
	if a.message != "Marks are letters, not: 1" || len(a.marks) != 1 {
		t.Fatalf("the message is %q, the marks: %v", a.message, a.marks)
	}
	check(0, "'", "1")
	if a.message != "Marks are letters, not: 1" {
		t.Fatalf("the message is %q", a.message)
	}
	// the jumps of searches and commands are remembered
	press(t, a, ":")
	if err := a.on_text("5", false, false); err != nil {
		t.Fatal(err)
	}
	check(4, "enter")
	check(0, "'", "'")
}

func TestHelp(t *testing.T) {
	a := numbered_app(t, 100, 40, 10)
	// the key of the help is shown at the right of the status line
	if s := a.status_text(""); !strings.HasSuffix(s, " F1 help ") {
		t.Fatalf("the key of the help is not shown: %q", s)
	}
	press(t, a, "5", "j", "f1")
	if a.help == nil {
		t.Fatal("no help")
	}
	h := a.help
	if s := h.status_text(""); !strings.HasPrefix(s, " Help ") || !strings.HasSuffix(s, " q close help ") {
		t.Fatalf("the status of the help is %q", s)
	}
	text := strings.Join(h.frame.Rows, "\n")
	if !strings.Contains(text, "Keyboard shortcuts") {
		t.Fatalf("the help is not shown: %q", text)
	}
	// the keys move in the help
	press(t, a, "j")
	if top_line(h) != 1 || h.help != nil || a.help != h {
		t.Fatalf("keys were not those of the help: %d", top_line(h))
	}
	// searching in the help
	press(t, a, "/")
	if err := a.on_text("Cursor mode", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	for h.jump != nil {
		if err := a.on_wakeup(); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(h.frame.Rows[0], "Cursor mode") {
		t.Fatalf("the search in the help did not go to the match: %q", h.frame.Rows[0])
	}
	press(t, a, "esc", "q")
	if a.help != nil {
		t.Fatal("q did not close the help")
	}
	// F1 closes it too
	press(t, a, "f1", "f1")
	if a.help != nil {
		t.Fatal("F1 did not close the help")
	}
	if top_line(a) != 5 || !strings.Contains(a.frame.Rows[0], "line 5") {
		t.Fatalf("the pager was not shown again: %d", top_line(a))
	}
	// the help has the titles of the shortcuts of the docs, and the commands
	ht := help_text(a.conf, 0)
	for _, x := range []string{"Scroll to a percentage of the text", "Go to a mark", ":q[uit]", ":w[rite] path", "Cursor mode"} {
		if !strings.Contains(ht, x) {
			t.Fatalf("the help does not have %q", x)
		}
	}
}

func TestHelpOrder(t *testing.T) {
	conf, err := load_config(&Options{Config: []string{"NONE"}, Override: []string{"map x quit", "map ctrl+x scroll_by 3"}})
	if err != nil {
		t.Fatal(err)
	}
	// the keyboard shortcuts, before the keys of cursor mode
	ht, _, _ := strings.Cut(help_text(conf, 0), "Cursor mode")
	// the order of the docs, with all the keys of a title in one row
	last := -1
	for _, title := range []string{"Quit", "Scroll down", "Scroll up", "Scroll to top", "Scroll to bottom", "Search forward"} {
		idx := strings.Index(ht, " "+title+"\n")
		if idx < last {
			t.Fatalf("%q is not after the titles before it in the docs:\n%s", title, ht)
		}
		last = idx
		if strings.Count(ht, " "+title+"\n") != 1 {
			t.Fatalf("%q is not in one row:\n%s", title, ht)
		}
	}
	// the keys as typed, as in the docs of less
	for _, keys := range []string{"q esc ctrl+c Q ZZ x\x1b[m", " G ", "32m'\x1b", "32m-S\x1b", "32malt+N\x1b", "32mF1\x1b"} {
		if !strings.Contains(ht, keys) {
			t.Fatalf("the keys %q are not shown:\n%s", keys, ht)
		}
	}
	// the mouse shortcuts, with their titles
	full := help_text(conf, 0)
	if !strings.Contains(full, "left doublepress\x1b[m") || !strings.Contains(full, "Select a word") {
		t.Fatalf("the mouse shortcuts are not shown:\n%s", full)
	}
	// an action without a title is its own title, after the others
	if idx := strings.Index(ht, "scroll_by 3\n"); idx < last {
		t.Fatalf("an action without a title is not shown after the others:\n%s", ht)
	}
}

//kitty:race
func TestQuitIfOneScreen(t *testing.T) {
	check := func(data string, columns, height uint, expected bool) {
		t.Helper()
		s := NewSource()
		s.Feed([]byte(data))
		fits, err := fits_in_size(s, columns, height)
		if err != nil {
			t.Fatal(err)
		}
		if fits != expected {
			t.Fatalf("%q fits: %v", data, fits)
		}
		// the input is written as it is
		var b strings.Builder
		if _, err = s.WriteTo(&b); err != nil {
			t.Fatal(err)
		}
		if b.String() != data {
			t.Fatalf("%q written as %q", data, b.String())
		}
	}
	check("one\ntwo\n", 10, 2, true)
	check("one\ntwo\nthree\n", 10, 2, false)
	// the lines are wrapped by the terminal
	check("one two three\n", 8, 1, false)
	check("one two\tthree\n", 16, 1, true)
	check("\x1b[31mred\x1b[m\n", 10, 2, true)
	check("", 10, 2, true)

	// the input is read until it has more lines than fit
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// w is passed, not captured, as the variable is reused for the next pipe,
	// while this goroutine may still be writing
	go func(w *os.File) {
		for i := range 100 {
			if _, err := fmt.Fprintf(w, "%d\n", i); err != nil {
				return
			}
		}
	}(w)
	s := NewSource()
	ended, err := read_start(r, s, input_options{}, 10)
	if err != nil || ended {
		t.Fatalf("ended: %v err: %v", ended, err)
	}
	if _, _, n := s.State(); n <= 10 {
		t.Fatalf("only %d lines read", n)
	}
	w.Close()
	r.Close()
	r, w, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		fmt.Fprint(w, "a\rb\r\n")
		w.Close()
	}()
	s = NewSource()
	ended, err = read_start(r, s, input_options{wrap_markers: true}, 10)
	r.Close()
	if err != nil || !ended {
		t.Fatalf("ended: %v err: %v", ended, err)
	}
	// without the \r of the markers
	var b strings.Builder
	if _, err = s.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	if b.String() != "ab\n" {
		t.Fatalf("written as %q", b.String())
	}
}

func TestDumpOnExit(t *testing.T) {
	dump := func(a *app, full bool) string {
		t.Helper()
		var b strings.Builder
		if err := a.dump(full, &b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	lines := func(from, limit int) string {
		var b strings.Builder
		for i := from; i < limit; i++ {
			fmt.Fprintf(&b, "line %d\n", i)
		}
		return b.String()
	}
	a := numbered_app(t, 100, 20, 3)
	press(t, a, "5", "j", "/")
	if err := a.on_text("line 6", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	for a.jump != nil {
		if err := a.on_wakeup(); err != nil {
			t.Fatal(err)
		}
	}
	// the lines from the start to the last one shown, without the highlights of the search
	if diff := cmp.Diff(lines(0, 9), dump(a, false)); diff != "" {
		t.Fatal(diff)
	}
	if diff := cmp.Diff(lines(0, 100), dump(a, true)); diff != "" {
		t.Fatal(diff)
	}
	// the whole of a wrapped line only partly shown, a newline added at the
	// end, and the formatting turned off after it
	a = selection_app(t, "a\n\x1b[31m"+strings.Repeat("x", 50)+"\nb\nc", 10, 3)
	if diff := cmp.Diff("a\n\x1b[31m"+strings.Repeat("x", 50)+"\n\x1b[m\x1b]8;;\x1b\\", dump(a, false)); diff != "" {
		t.Fatal(diff)
	}
	a = selection_app(t, "a\nb", 10, 3)
	if diff := cmp.Diff("a\nb\n", dump(a, false)); diff != "" {
		t.Fatal(diff)
	}
	if diff := cmp.Diff("", dump(selection_app(t, "", 10, 3), false)); diff != "" {
		t.Fatal(diff)
	}
}

func TestWriteLinesTo(t *testing.T) {
	// a newline in an escape code does not end a line, and checkpoints are
	// close together, so that lines are found both at and after them
	data := "one\n\x1b]2;a\nb\x1b\\two\nthree\n" + strings.Repeat("abc\n", 20) + "end"
	s := &Source{checkpoint_interval: 8, checkpoint_lines: 2, terminal_images: true}
	s.reset()
	for i := 0; i < len(data); i += 5 {
		s.Feed([]byte(data[i:min(i+5, len(data))]))
	}
	starts := []int{0, 4}
	for i := 4; i < len(data); i++ {
		if data[i] == '\n' && !strings.HasPrefix(data[i+1:], "b\x1b") {
			starts = append(starts, i+1)
		}
	}
	for line := range len(starts) + 2 {
		var b strings.Builder
		if _, err := s.WriteLinesTo(&b, line); err != nil {
			t.Fatal(err)
		}
		expected := data
		if line < len(starts) {
			expected = data[:starts[line]]
		}
		if b.String() != expected {
			t.Fatalf("line %d: %q != %q", line, b.String(), expected)
		}
	}
}

func TestCursorColumn(t *testing.T) {
	a := selection_app(t, "long line here\nab\n\nanother long\nx y  \n", 20, 5)
	term := a.term.(*sim_terminal)
	cursor := func(x, y int) {
		t.Helper()
		if term.cursor == nil || *term.cursor != [2]int{x, y} {
			t.Fatalf("the cursor is at %v not %v", term.cursor, [2]int{x, y})
		}
	}
	// after $ the cursor goes to the end of the lines it moves to
	press(t, a, "c", "$")
	cursor(13, 0)
	press(t, a, "j")
	cursor(1, 1)
	press(t, a, "j")
	cursor(0, 2)
	press(t, a, "j")
	cursor(11, 3)
	// the cursor stays on the text of short lines, and goes back to its
	// column in longer ones, as in vim
	press(t, a, "g", "g", "w")
	cursor(5, 0)
	press(t, a, "j")
	cursor(1, 1)
	// l stops at the end of the line, and h at its start
	press(t, a, "l")
	cursor(1, 1)
	press(t, a, "h", "h", "h")
	cursor(0, 1)
	press(t, a, "k")
	cursor(0, 0)
	press(t, a, "w", "2", "j")
	cursor(0, 2)
	press(t, a, "j")
	cursor(5, 3)
	// g_ is the last char that is not blank, $ the last char
	press(t, a, "j", "g", "_")
	cursor(2, 4)
	press(t, a, "0", "$")
	if x := term.cursor[0]; x < 2 {
		t.Fatalf("$ moved to %d", x)
	}
	press(t, a, "4", "k", "2", "$")
	cursor(1, 1)
}

func TestFindInLine(t *testing.T) {
	a := selection_app(t, "a,b,c,d x\nnext\n", 20, 3)
	term := a.term.(*sim_terminal)
	cursor := func(x int) {
		t.Helper()
		if term.cursor == nil || *term.cursor != [2]int{x, 0} {
			t.Fatalf("the cursor is at %v not %v", term.cursor, [2]int{x, 0})
		}
	}
	press(t, a, "c", "f", ",")
	cursor(1)
	press(t, a, ";")
	cursor(3)
	// a count that is more than the chars found does not move
	press(t, a, "2", ";")
	cursor(3)
	press(t, a, ",")
	cursor(1)
	// t and T move to the char before, and ; does not stay next to it
	press(t, a, "t", ",")
	cursor(2)
	press(t, a, ";")
	cursor(4)
	press(t, a, "shift+t", ",")
	cursor(4)
	press(t, a, ",")
	cursor(4)
	press(t, a, "shift+f", "a")
	cursor(0)
	press(t, a, "2", "f", ",")
	cursor(3)
	// chars not in the line do not move, and the next line is not searched
	press(t, a, "f", "n")
	cursor(3)
	press(t, a, "v", "f", "x")
	cursor(8)
	if s := a.selection_text(); s != ",c,d x" {
		t.Fatalf("selected %q", s)
	}
}

func TestCursorMatchBracket(t *testing.T) {
	a := selection_app(t, "f(a[1], {\n  b\n}) end\nlast\n", 20, 4)
	term := a.term.(*sim_terminal)
	cursor := func(x, y int) {
		t.Helper()
		if term.cursor == nil || *term.cursor != [2]int{x, y} {
			t.Fatalf("the cursor is at %v not %v", term.cursor, [2]int{x, y})
		}
	}
	// the first bracket from the cursor, and its match in another line
	press(t, a, "c", "%")
	cursor(1, 2)
	press(t, a, "%")
	cursor(1, 0)
	press(t, a, "l", "l", "%")
	cursor(5, 0)
	press(t, a, "%")
	cursor(3, 0)
	press(t, a, "f", ",", "%")
	cursor(0, 2)
	// no bracket after the cursor
	press(t, a, "$", "%")
	cursor(5, 2)
	// a count is the percentage of the lines
	press(t, a, "1", "%")
	cursor(0, 0)
}

func TestParagraphMotions(t *testing.T) {
	a := selection_app(t, "a\nb\n\n\nc\nd\n\ne end", 10, 10)
	term := a.term.(*sim_terminal)
	cursor := func(x, y int) {
		t.Helper()
		if term.cursor == nil || *term.cursor != [2]int{x, y} {
			t.Fatalf("the cursor is at %v not %v", term.cursor, [2]int{x, y})
		}
	}
	press(t, a, "c", "}")
	cursor(0, 2)
	// the empty lines between paragraphs are skipped
	press(t, a, "}")
	cursor(0, 6)
	// the end of the last line, when there is no empty line after it
	press(t, a, "}")
	cursor(4, 7)
	press(t, a, "{")
	cursor(0, 6)
	press(t, a, "2", "{")
	cursor(0, 0)
	press(t, a, "v", "}")
	if s := a.selection_text(); s != "a\nb\n" {
		t.Fatalf("selected %q", s)
	}
}

func TestSearchWord(t *testing.T) {
	a := selection_app(t, "foo food\n  foo, x.y\nbar foo\nx.y ==\n==\n", 20, 5)
	term := a.term.(*sim_terminal)
	cursor := func(x, y int) {
		t.Helper()
		wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
		if term.cursor == nil || *term.cursor != [2]int{x, y} {
			t.Fatalf("the cursor is at %v not %v", term.cursor, [2]int{x, y})
		}
	}
	// the whole word, not food
	press(t, a, "c", "*")
	cursor(2, 1)
	if q := a.search.Load().Query; q != `\bfoo\b` {
		t.Fatalf("the query is %q", q)
	}
	press(t, a, "*")
	cursor(4, 2)
	press(t, a, "n")
	cursor(0, 0)
	press(t, a, "#")
	cursor(4, 2)
	// the next word in the line, from blanks
	press(t, a, "k", "0", "*")
	cursor(4, 2)
	// words of letters after the cursor, before words of other chars
	press(t, a, "g", "g", "j", "f", ",", "*")
	cursor(0, 3)
	press(t, a, "f", "=", "*")
	cursor(0, 4)
}

func TestWordObjects(t *testing.T) {
	a := selection_app(t, "one two  three,x\nnext\n", 30, 3)
	selects := func(x int, keys, expected string) {
		t.Helper()
		press(t, a, "0")
		for range x {
			press(t, a, "l")
		}
		press(t, a, "v")
		press(t, a, strings.Split(keys, "")...)
		if s := a.selection_text(); s != expected {
			t.Fatalf("%s at %d selected %q not %q", keys, x, s, expected)
		}
		press(t, a, "esc")
	}
	press(t, a, "c")
	selects(5, "iw", "two")
	// the blanks after the word
	selects(5, "aw", "two  ")
	// or before it, when there are none after it
	selects(10, "aw", "  three")
	selects(10, "iW", "three,x")
	selects(10, "aW", "  three,x")
	// the blanks, and the word after them
	selects(7, "iw", "  ")
	selects(7, "aw", "  three")
	if a.visual == nil || a.visual.selecting != no_selection {
		t.Fatal("esc did not stop selecting")
	}
}

func TestCopyMotions(t *testing.T) {
	a := selection_app(t, "one two three\nfour five\nsix\n", 20, 4)
	term := a.term.(*sim_terminal)
	copies := func(keys string, copied, x, y int) {
		t.Helper()
		press(t, a, strings.Split(keys, " ")...)
		expected := utils.IfElse(copied > 0, fmt.Sprintf("Copied %d characters", copied), "")
		if a.message != expected {
			t.Fatalf("%s: the message is %q not %q", keys, a.message, expected)
		}
		if term.cursor == nil || *term.cursor != [2]int{x, y} {
			t.Fatalf("%s: the cursor is at %v not %v", keys, term.cursor, [2]int{x, y})
		}
		if a.visual == nil || a.visual.selecting != no_selection || a.selection_text() != "" {
			t.Fatalf("%s: still selecting", keys)
		}
	}
	press(t, a, "c")
	// the cursor stays at the start of what is copied
	copies("y w", 4, 0, 0)
	copies("w y e", 3, 4, 0)
	copies("y b", 4, 0, 0)
	copies("w y $", 9, 4, 0)
	copies("y 0", 4, 0, 0)
	copies("w y i w", 3, 4, 0)
	copies("y a w", 4, 4, 0)
	copies("y f e", 8, 4, 0)
	copies("y t e", 7, 4, 0)
	copies("y F n", 3, 1, 0)
	// a char that is not found, keys that are not motions
	copies("w y f z", 0, 4, 0)
	copies("y g x", 0, 4, 0)
	copies("y esc", 0, 4, 0)
	// lines
	copies("y j", 23, 4, 0)
	copies("j y k", 23, 4, 0)
	copies("j y g g", 23, 0, 0)
	// the newline at the end of the line is not copied, as in vim
	copies("w w y w", 5, 8, 0)
	// counts, before y or the motion
	copies("0 2 y w", 8, 0, 0)
	copies("y 2 w", 8, 0, 0)
	copies("y g _", 13, 0, 0)
}

func TestBlockSelection(t *testing.T) {
	a := selection_app(t, "abcdef\nxy\nABCDEFG\n", 30, 4)
	check := func(expected string) {
		t.Helper()
		if s := a.selection_text(); s != expected {
			t.Fatalf("%q selected not %q", s, expected)
		}
	}
	press(t, a, "c", "l", "ctrl+v", "j", "j", "l", "l")
	check("bcd\ny\nBCD")
	if s := a.status_text(""); !strings.Contains(s, " VISUAL BLOCK ") {
		t.Fatalf("the mode is not shown: %q", s)
	}
	if diff := cmp.Diff([]string{" xxx", " x", " xxx"}, selected_cells(t, a)[:3]); diff != "" {
		t.Fatal(diff)
	}
	// the other corner, and chars, then a block again
	press(t, a, "o")
	check("bcd\ny\nBCD")
	press(t, a, "v")
	check("bcdef\nxy\nABCD")
	press(t, a, "ctrl+v", "y")
	if a.message != "Copied 9 characters" || a.selection_text() != "" || a.block != nil {
		t.Fatalf("y: %q %q", a.message, a.selection_text())
	}
}

func TestCursorMode(t *testing.T) {
	a := selection_app(t, "  alpha beta,gamma one\nsecond\n\n  third line\nfour\nfive\nsix\n", 12, 4)
	term := a.term.(*sim_terminal)
	cursor := func(x, y int, selected string) {
		t.Helper()
		if a.visual == nil {
			t.Fatal("not in cursor mode")
		}
		if term.cursor == nil || *term.cursor != [2]int{x, y} {
			t.Fatalf("the cursor is at %v not %v", term.cursor, [2]int{x, y})
		}
		if got := a.selection_text(); got != selected {
			t.Fatalf("%#v selected not %#v", got, selected)
		}
	}
	press(t, a, "c")
	cursor(0, 0, "")
	a.columns = 40
	if s := a.status_text(""); !strings.Contains(s, " CURSOR ") {
		t.Fatalf("the mode is not shown: %q", s)
	}
	a.columns = 12
	// words, ends of words and WORDs, across the rows of a line, which
	// are "  alpha beta" and ",gamma one"
	press(t, a, "w")
	cursor(2, 0, "")
	press(t, a, "e")
	cursor(6, 0, "")
	press(t, a, "w")
	cursor(8, 0, "")
	press(t, a, "w")
	cursor(0, 1, "")
	press(t, a, "w")
	cursor(1, 1, "")
	press(t, a, "shift+b")
	cursor(8, 0, "")
	press(t, a, "shift+e")
	cursor(5, 1, "")
	press(t, a, "shift+w")
	cursor(7, 1, "")
	press(t, a, "2", "b")
	cursor(0, 1, "")
	press(t, a, "^")
	cursor(2, 0, "")
	press(t, a, "$")
	cursor(9, 1, "")
	press(t, a, "0")
	cursor(0, 0, "")
	// selecting chars and lines, and the other end
	press(t, a, "v", "e")
	cursor(6, 0, "  alpha")
	press(t, a, "o")
	cursor(0, 0, "  alpha")
	press(t, a, "shift+v")
	cursor(0, 0, "  alpha beta,gamma one")
	press(t, a, "j", "j")
	cursor(0, 2, "  alpha beta,gamma one\nsecond")
	// v again stops selecting, leaving the cursor
	press(t, a, "v", "v")
	cursor(0, 2, "")
	// counts move by lines, and are lines to go to
	press(t, a, "2", "j")
	cursor(0, 3, "")
	if a.frame.Info[3].Line != 3 {
		t.Fatalf("the cursor is on line %d", a.frame.Info[3].Line)
	}
	press(t, a, "6", "g", "g")
	cursor(0, 3, "")
	if l := a.frame.Info[3].Line; l != 5 {
		t.Fatalf("6gg went to line %d", l)
	}
	press(t, a, "g", "g")
	cursor(2, 0, "")
	press(t, a, "shift+g")
	cursor(0, 3, "")
	press(t, a, "shift+h")
	cursor(2, 0, "")
	press(t, a, "shift+l")
	cursor(0, 3, "")
	// the cursor stays on its text as the view scrolls a row
	press(t, a, "ctrl+y")
	cursor(0, 3, "")
	press(t, a, "k", "ctrl+y")
	cursor(0, 3, "")
	// copying the line
	press(t, a, "y", "y")
	if a.message != "Copied 4 characters" || a.selection_text() != "" {
		t.Fatalf("yy: %q %q", a.message, a.selection_text())
	}
	press(t, a, "shift+y")
	if a.message != "Copied 4 characters" {
		t.Fatalf("Y: %q", a.message)
	}
	// y copies the selection and stops selecting
	press(t, a, "v", "l", "y")
	cursor(1, 3, "")
	if a.message != "Copied 2 characters" {
		t.Fatalf("y: %q", a.message)
	}
	// esc stops selecting, then leaves cursor mode
	press(t, a, "v", "l", "esc")
	cursor(2, 3, "")
	press(t, a, "esc")
	if a.visual != nil || term.cursor != nil {
		t.Fatal("esc did not leave cursor mode")
	}
	// search moves the cursor to the match
	press(t, a, "c", "/")
	if err := a.on_text("four", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	for a.jump != nil {
		if err := a.on_wakeup(); err != nil {
			t.Fatal(err)
		}
	}
	if p, _ := a.text_pos_at(a.visual.x, a.visual.y); p.Line != 4 || p.X != 0 {
		t.Fatalf("the cursor is at %+v, not the match", p)
	}
	press(t, a, "q")
	if a.visual != nil {
		t.Fatal("q did not leave cursor mode")
	}
}

func TestStartIn(t *testing.T) {
	a := selection_app(t, "one\ntwo\nthree two\nfour\nfive\n", 12, 2)
	if err := a.start_in("cursor", "thre"); err != nil {
		t.Fatal(err)
	}
	for a.jump != nil {
		if err := a.on_wakeup(); err != nil {
			t.Fatal(err)
		}
	}
	if a.visual == nil {
		t.Fatal("not in cursor mode")
	}
	if p, _ := a.text_pos_at(a.visual.x, a.visual.y); p.Line != 2 || p.X != 0 {
		t.Fatalf("the cursor is at %+v, not the match", p)
	}
	a = selection_app(t, "one\n", 12, 2)
	if err := a.start_in("search", ""); err != nil {
		t.Fatal(err)
	}
	if a.prompt == nil || a.prompt.kind != '/' {
		t.Fatal("not typing a search")
	}
}

// Wait until the condition is true, drawing as on_wakeup() does, without
// its timers, which need the loop
func wait_until(t *testing.T, a *app, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	// the condition must be true both before and after the changes are
	// applied and drawn: it can be true before they are, when the input is
	// read at once, and become true after they are, but before the check,
	// such as input_done, set by the goroutine reading the input after the
	// changes were applied and drawn, but before the condition is checked
	for {
		ready := cond()
		if err := a.apply_input_changes(); err != nil {
			t.Fatal(err)
		}
		if err := a.do_jump(); err != nil {
			t.Fatal(err)
		}
		if err := a.draw(); err != nil {
			t.Fatal(err)
		}
		now_ready := cond()
		if ready && now_ready {
			return
		}
		if time.Now().After(deadline) {
			_, size, lines := a.src.State()
			t.Fatalf("timed out waiting for: %s\nsize: %d lines: %d info: %+v follow: %v at_end: %v done: %v following: %v reading: %v search: %q offset: %d",
				what, size, lines, a.frame.Info, a.view.follow, a.was_at_end, a.input_done.Load(), a.following, a.follow_reading.Load(), a.search_status(), a.input_offset.Load())
		}
		if !now_ready {
			// when it became true, it is checked again at once
			time.Sleep(time.Millisecond)
		}
	}
}

//kitty:race
func TestFollowKey(t *testing.T) {
	defer func(before time.Duration) { poll_interval = before }(poll_interval)
	poll_interval = time.Millisecond
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("a\nb\nc\nd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := selection_app(t, "", 20, 2)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	a.input_path = path
	a.input_done.Store(false)
	a.start_reading(f, input_options{})
	wait_until(t, a, "the file is read", func() bool { return a.input_done.Load() && a.input_offset.Load() == 8 })
	press(t, a, "g", "/")
	if err := a.on_text("e", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	wait_until(t, a, "the search is done", func() bool { return a.search.Load().is_done() && a.jump == nil })
	press(t, a, "shift+f")
	if !a.following || a.input_done.Load() || top_line(a) != 2 {
		t.Fatalf("not following: %v %v %d", a.following, a.input_done.Load(), top_line(a))
	}
	a.columns = 80
	if s := a.status_text(""); !strings.Contains(s, "Waiting for data") {
		t.Fatalf("the status line is: %q", s)
	}
	a.columns = 20
	w, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err = w.WriteString("e\nf\n"); err != nil {
		t.Fatal(err)
	}
	// the end is shown as the file grows, with the matches of the search in what is new
	wait_until(t, a, "the end is shown", func() bool {
		return len(a.frame.Info) > 0 && top_line(a) == 4
	})
	wait_until(t, a, "the new match is found", func() bool { return strings.Contains(a.search_status(), "1+ matches") })
	// ctrl+c stops following, but does not quit
	quit := false
	a.on_quit = func() error { quit = true; return nil }
	press(t, a, "ctrl+c")
	if a.following || quit || a.view.follow {
		t.Fatalf("ctrl+c did not only stop following: %v %v", a.following, quit)
	}
	// the file is read until its end, from where F reads it again
	wait_until(t, a, "reading stops", func() bool { return a.input_done.Load() && a.input_offset.Load() == 12 })
	if e := a.input_error.Load(); e != nil {
		t.Fatalf("reading stopped with: %v", *e)
	}
	if _, err = w.WriteString("g\n"); err != nil {
		t.Fatal(err)
	}
	press(t, a, "shift+f")
	wait_until(t, a, "the end is shown again", func() bool { return len(a.frame.Info) > 0 && top_line(a) == 5 })
	press(t, a, "k")
	wait_until(t, a, "reading stops again", func() bool { return a.input_done.Load() })
	if diff := cmp.Diff("a\nb\nc\nd\ne\nf\ng\n", source_data(a.src)); diff != "" {
		t.Fatal(diff)
	}
}

func TestRepeatSearch(t *testing.T) {
	a := numbered_app(t, 100, 20, 5)
	search := func(kind, text string) {
		t.Helper()
		press(t, a, kind)
		if err := a.on_text(text, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
		wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
	}
	search("/", "")
	if a.message != "No previous search" {
		t.Fatalf("the message is %q", a.message)
	}
	search("/", "line 3")
	if top_line(a) != 3 {
		t.Fatalf("the first line shown is %d", top_line(a))
	}
	// an empty search repeats the last one, in its direction
	search("/", "")
	if top_line(a) != 30 {
		t.Fatalf("the first line shown is %d", top_line(a))
	}
	search("?", "")
	if top_line(a) != 3 || a.search_forward {
		t.Fatalf("the first line shown is %d", top_line(a))
	}
	// also once the search was stopped, from the history
	press(t, a, "esc")
	if a.search.Load() != nil {
		t.Fatal("esc did not stop the search")
	}
	// a new search, from the top of the rows shown, which has a match
	search("/", "")
	if a.search.Load() == nil || top_line(a) != 3 {
		t.Fatalf("the first line shown is %d", top_line(a))
	}
}

func TestToggleSearchHighlight(t *testing.T) {
	a := numbered_app(t, 10, 20, 5)
	press(t, a, "/")
	if err := a.on_text("line", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
	s := a.search.Load()
	press(t, a, "alt+u")
	if a.view.search != nil || a.search.Load() != s {
		t.Fatal("alt+u did not stop highlighting, keeping the search")
	}
	press(t, a, "alt+u")
	if a.view.search != s {
		t.Fatal("alt+u did not highlight the matches again")
	}
}

func TestLineNumbers(t *testing.T) {
	a := selection_app(t, "zero\none two three four\ntwo\n", 20, 4)
	term := a.term.(*sim_terminal)
	press(t, a, "-", "shift+n")
	// the rows of a wrapped line after its first have no number
	expected := []string{"      1 zero        ", "      2 one two thre", "        e four      ", "      3 two         "}
	if diff := cmp.Diff(expected, a.frame.Rows); diff != "" {
		t.Fatal(diff)
	}
	if a.view.columns != 12 {
		t.Fatalf("the view has %d columns", a.view.columns)
	}
	// the cursor and the mouse are in the columns after the numbers
	press(t, a, "c", "j", "l")
	if term.cursor == nil || *term.cursor != [2]int{9, 1} {
		t.Fatalf("the cursor is at %v", term.cursor)
	}
	press(t, a, "q")
	a.mouse.Timers = &idle_timers{}
	if err := a.on_mouse_event(mouse(loop.MOUSE_PRESS, 3, 0)); err != nil {
		t.Fatal(err)
	}
	if err := a.on_mouse_event(mouse(loop.MOUSE_MOVE, 10, 0)); err != nil {
		t.Fatal(err)
	}
	if got := a.selection_text(); got != "ze" {
		t.Fatalf("the mouse selected %q", got)
	}
	if err := a.on_mouse_event(mouse(loop.MOUSE_RELEASE, 10, 0)); err != nil {
		t.Fatal(err)
	}
	// when lines are not wrapped, each row has the number of its line
	press(t, a, "-", "shift+s")
	expected = []string{"      1 zero        ", "      2 one two thre", "      3 two         "}
	if diff := cmp.Diff(expected, a.frame.Rows); diff != "" {
		t.Fatal(diff)
	}
	press(t, a, ":")
	if err := a.on_text("set nonu", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	if a.line_numbers || a.gutter != 0 || a.view.columns != 20 || strings.TrimSpace(a.frame.Rows[0]) != "zero" {
		t.Fatalf("the numbers are still shown: %#v", a.frame.Rows)
	}
	press(t, a, ":")
	if err := a.on_text("set number!", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	if !a.line_numbers {
		t.Fatal(":set number! did not show the numbers")
	}
	// more lines than less has room for
	if w := line_number_width(123456789); w != 9 {
		t.Fatalf("the width is %d", w)
	}
}

func TestFilter(t *testing.T) {
	long := strings.Repeat("x", 300) + " two"
	a := selection_app(t, "one\n\x1b[31mtwo\x1b[m red\nthree\n"+long+"\nfour two\nfive\n", 40, 3)
	filter := func(pattern string) {
		t.Helper()
		press(t, a, "&")
		if err := a.on_text(pattern, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
		wait_until(t, a, "the filter is done", func() bool { return a.input_done.Load() })
	}
	filter("two")
	if a.filter == nil || source_data(a.src) != "\x1b[31mtwo\x1b[39m red\n"+long+"\nfour two\n" {
		t.Fatalf("the filtered text is %q", source_data(a.src))
	}
	a.columns = 80
	if s := a.status_text(""); !strings.Contains(s, "&two") {
		t.Fatalf("the filter is not shown: %q", s)
	}
	a.columns = 40
	// There is no file to reload for filtered STDIN.
	press(t, a, ":", "e", "enter")
	if a.message != "No file to read again" || a.filter == nil {
		t.Fatalf(":edit on filtered STDIN: %q, filter: %v", a.message, a.filter != nil)
	}
	// the numbers of the lines are those of the text filtered
	press(t, a, "-", "shift+n")
	if !strings.HasPrefix(a.frame.Rows[0], "      2 ") {
		t.Fatalf("the number of the line is not that of the text: %q", a.frame.Rows[0])
	}
	press(t, a, "-", "shift+n")
	// searching in the filtered text
	press(t, a, "/")
	if err := a.on_text("four", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
	if !strings.Contains(a.frame.Rows[len(a.frame.Rows)-1], "four") {
		t.Fatalf("the match is not shown: %q", a.frame.Rows)
	}
	press(t, a, "esc")
	// ! shows the lines that do not match, replacing the filter
	filter("!two")
	if source_data(a.src) != "one\nthree\nfive\n" {
		t.Fatalf("the filtered text is %q", source_data(a.src))
	}
	// one, two red, three, five
	filter("e")
	press(t, a, "j")
	// no text shows all the lines, from the line shown first
	filter("")
	if a.filter != nil || a.filtering.Load() != nil || top_line(a) != 1 {
		t.Fatalf("not all the lines are shown, from line %d", top_line(a))
	}
	press(t, a, "&")
	if err := a.on_text("!", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	if a.filter != nil || a.message != "No pattern to filter with" {
		t.Fatalf("the message is %q", a.message)
	}
}

func TestStartCommands(t *testing.T) {
	if rest, cmds := split_start_commands([]string{"+G", "f", "+", "+/x y"}); !cmp.Equal(rest, []string{"f", "+"}) || !cmp.Equal(cmds, []string{"G", "/x y"}) {
		t.Fatalf("%#v %#v", rest, cmds)
	}
	check := func(line int, cmds ...string) *app {
		t.Helper()
		a := numbered_app(t, 100, 20, 5)
		a.start_commands = cmds
		if err := a.draw(); err != nil {
			t.Fatal(err)
		}
		wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
		if a.start_commands != nil || top_line(a) != line {
			t.Fatalf("%v: the first line shown is %d", cmds, top_line(a))
		}
		return a
	}
	// the commands, which can run programs, wait for the terminal to reply
	a := numbered_app(t, 100, 20, 5)
	a.terminal_replied, a.start_commands = false, []string{"G"}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if a.start_commands == nil || top_line(a) != 0 {
		t.Fatal("the commands did not wait for the terminal to reply")
	}
	a.terminal_replied = true
	if err := a.run_start_commands(); err != nil || a.start_commands != nil || top_line(a) != 95 {
		t.Fatalf("the commands were not run once the terminal replied: %v %d", err, top_line(a))
	}
	check(95, "G")
	check(41, "42")
	check(9, "10g")
	check(50, "50%")
	a = check(77, "/line 77")
	if a.prompt != nil || a.search.Load() == nil {
		t.Fatal("the search was not run")
	}
	// commands are run once all of the input was read
	a = numbered_app(t, 100, 20, 5)
	a.input_done.Store(false)
	a.start_commands = []string{"G"}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if a.start_commands == nil || top_line(a) != 0 {
		t.Fatal("the commands were run before the input was read")
	}
}

func TestSearchModifiers(t *testing.T) {
	a := numbered_app(t, 30, 20, 5)
	search := func(kind, text string, keys ...string) {
		t.Helper()
		press(t, a, kind)
		press(t, a, keys...)
		if err := a.on_text(text, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
		wait_until(t, a, "the search is done", func() bool { return a.jump == nil && a.search.Load().is_done() })
	}
	if q, m := parse_search_modifiers("!@*x"); q != "x" || m != (search_modifiers{true, true, true}) {
		t.Fatalf("%q %v", q, m)
	}
	// ! finds the lines that do not match
	search("/", "!line")
	if s := a.search_status(); s != "[!line: no matches]" {
		t.Fatalf("the status is %q", s)
	}
	search("/", "!1")
	// lines 0, 2 to 9, 20 and 22 to 29 do not have a 1
	if top_line(a) != 0 || !strings.Contains(a.search_status(), "line 1 of 18") {
		t.Fatalf("the first line shown is %d, the status: %q", top_line(a), a.search_status())
	}
	press(t, a, "n")
	if top_line(a) != 2 {
		t.Fatalf("n went to line %d", top_line(a))
	}
	// @ searches from the start, rather than the rows shown
	press(t, a, "2", "0", "g")
	search("/", "@line 2")
	if top_line(a) != 2 {
		t.Fatalf("the first line shown is %d", top_line(a))
	}
	search("?", "@line 2")
	if top_line(a) != 25 {
		t.Fatalf("searching backward from the end went to line %d", top_line(a))
	}
	// ctrl+k highlights the matches without going to one
	press(t, a, "g")
	search("/", "line 9", "ctrl+k")
	if top_line(a) != 0 || a.view.search == nil || a.search.Load().Query != "line 9" {
		t.Fatalf("the first line shown is %d", top_line(a))
	}
	press(t, a, "/", "ctrl+k")
	if !strings.HasPrefix(a.prompt_text(), "[keep] /") {
		t.Fatalf("the prompt is %q", a.prompt_text())
	}
	press(t, a, "esc")
}

func TestSearchBlankLines(t *testing.T) {
	var b strings.Builder
	for i := range 60 {
		if i%20 == 19 {
			b.WriteString("\n")
		} else {
			fmt.Fprintf(&b, "line %d\n", i)
		}
	}
	plain := b.String()
	for _, text := range []string{plain, strings.ReplaceAll(plain, "line", "\x1b[31mline\x1b[m")} {
		for _, wrap := range []bool{true, false} {
			for _, query := range []string{"^$", "!line"} {
				a := selection_app(t, text, 20, 5)
				if err := a.view.SetWrap(wrap); err != nil {
					t.Fatal(err)
				}
				a.regex = true
				check := func(line int, status string) {
					t.Helper()
					wait_until(t, a, "the search is done", func() bool { return a.jump == nil && a.search.Load().is_done() })
					if a.view.Position().line != line || !strings.Contains(a.search_status(), status) {
						t.Fatalf("%q in %q, wrap: %v: at line %d not %d, the status: %q", query, text[:12], wrap, a.view.Position().line, line, a.search_status())
					}
				}
				press(t, a, "/")
				if err := a.on_text(query, false, false); err != nil {
					t.Fatal(err)
				}
				press(t, a, "enter")
				check(19, " 1 of 3")
				press(t, a, "n")
				check(39, " 2 of 3")
				press(t, a, "N")
				check(19, " 1 of 3")
			}
		}
	}
}

func TestEmptyMatches(t *testing.T) {
	for query, expected := range map[string]bool{
		"^$": true, `^\s*$`: true, ".*": true, "a|^$": true,
		"^": false, "$": false, "x*": false, "a?": false, "foo|": false,
	} {
		re, err := compile_query(query, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if actual := len(find_in_line(re, 0, nil, nil, -1)) == 1; actual != expected {
			t.Errorf("%q finds blank lines: %v", query, actual)
		}
	}
}

func TestEditInHomeDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "notes")
	if err := os.WriteFile(path, []byte("from home\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := selection_app(t, "zero\n", 40, 2)
	press(t, a, ":")
	if err := a.on_text("e ~/notes", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	wait_until(t, a, "the file is read", func() bool { return a.input_done.Load() })
	if a.name != path || source_data(a.src) != "from home\n" {
		t.Fatalf("%q %q is shown, with the message %q", a.name, source_data(a.src), a.message)
	}
}

func TestFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	a0 := "zero\none\ntwo\nthree\n"
	p0, p1, p2, p3 := write("a", a0), write("b", "bee\nmatch\n"), write("c", "sea\nmatch\n"), write("d", "dee\n")
	a := selection_app(t, a0, 40, 2)
	a.input_path, a.name = p0, p0
	a.set_files([]string{p0, p1, p2})
	command := func(text string) {
		t.Helper()
		press(t, a, ":")
		if err := a.on_text(text, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
		wait_until(t, a, "the file is read", func() bool { return a.input_done.Load() && a.jump == nil })
	}
	check := func(path, data string, line int) {
		t.Helper()
		if a.name != path || source_data(a.src) != data || top_line(a) != line {
			t.Fatalf("%q %q %d is shown", a.name, source_data(a.src), top_line(a))
		}
	}
	press(t, a, "j", "j")
	command("n")
	check(p1, "bee\nmatch\n", 0)
	if s := a.file_status(); s != "(file 2 of 3)" {
		t.Fatalf("the status is %q", s)
	}
	// :edit reads the file again even when only matching lines are shown.
	press(t, a, "&", "b", "enter")
	wait_until(t, a, "the filter is done", func() bool { return a.input_done.Load() })
	check(p1, "bee\n", 0)
	write("b", "new\nmatch\n")
	command("e")
	check(p1, "new\nmatch\n", 0)
	// where a file was shown is kept
	command("N")
	check(p0, a0, 2)
	command("la")
	check(p2, "sea\nmatch\n", 0)
	command("n")
	if a.message != "No next file" {
		t.Fatalf("the message is %q", a.message)
	}
	command("fir")
	check(p0, a0, 2)
	// a file is added after the one shown
	command("e " + p3)
	check(p3, "dee\n", 0)
	command("args")
	if a.message != strings.Join([]string{p0, "[" + p3 + "]", p1, p2}, " ") {
		t.Fatalf("the message is %q", a.message)
	}
	command("e " + filepath.Join(dir, "missing"))
	if !strings.Contains(a.message, "no such file") || a.name != p3 || len(a.files.files) != 4 {
		t.Fatalf("the message is %q, the files: %q", a.message, a.files_text())
	}
	// A failed :edit keeps the current document so it can be read again.
	if err := os.Remove(p3); err != nil {
		t.Fatal(err)
	}
	command("e")
	if !strings.Contains(a.message, "no such file") || a.files.files[a.files.current].doc != a.document {
		t.Fatalf("failed to keep the current document after :edit: %q", a.message)
	}
	check(p3, "dee\n", 0)
	if err := os.WriteFile(p3, []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command("e")
	check(p3, "changed\n", 0)
	// the search goes on to the next files with alt+n, or with *
	command("fir")
	press(t, a, "/")
	if err := a.on_text("match", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
	if a.name != p0 || a.message != "Pattern not found: match" {
		t.Fatalf("%q %q", a.name, a.message)
	}
	press(t, a, "alt+n")
	wait_until(t, a, "the match is found", func() bool { return a.jump == nil && a.input_done.Load() })
	if a.name != p1 || !strings.Contains(a.frame.Rows[1], "match") {
		t.Fatalf("%q %q", a.name, a.frame.Rows)
	}
	press(t, a, "alt+n")
	wait_until(t, a, "the match is found", func() bool { return a.jump == nil && a.input_done.Load() })
	if a.name != p2 {
		t.Fatalf("%q is shown", a.name)
	}
	press(t, a, "alt+n")
	wait_until(t, a, "the search is done", func() bool { return a.jump == nil })
	if a.name != p2 || a.message != "Pattern not found: match" {
		t.Fatalf("%q %q", a.name, a.message)
	}
	// a count goes on across the files
	command("fir")
	press(t, a, "2", "alt+n")
	wait_until(t, a, "the match is found", func() bool { return a.jump == nil && a.input_done.Load() })
	if a.name != p2 {
		t.Fatalf("%q is shown", a.name)
	}
	command("fir")
	press(t, a, "/")
	if err := a.on_text("*match", false, false); err != nil {
		t.Fatal(err)
	}
	press(t, a, "enter")
	wait_until(t, a, "the match is found", func() bool { return a.jump == nil && a.input_done.Load() })
	if a.name != p1 {
		t.Fatalf("%q is shown", a.name)
	}
	press(t, a, "n")
	wait_until(t, a, "the match is found", func() bool { return a.jump == nil && a.input_done.Load() })
	if a.name != p2 {
		t.Fatalf("%q is shown", a.name)
	}
	press(t, a, "shift+n")
	wait_until(t, a, "the match is found", func() bool { return a.jump == nil && a.input_done.Load() })
	if a.name != p1 {
		t.Fatalf("%q is shown", a.name)
	}
}

func TestFileTitles(t *testing.T) {
	dir := t.TempDir()
	p0, p1 := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, p := range []string{p0, p1} {
		if err := os.WriteFile(p, []byte(p+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// the first file is named by --title
	a := selection_app(t, p0+"\n", 40, 2)
	a.input_path, a.name = p0, "a title"
	a.set_files([]string{p0, p1})
	term := a.term.(*sim_terminal)
	command := func(text, name string) {
		t.Helper()
		press(t, a, ":")
		if err := a.on_text(text, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
		wait_until(t, a, "the file is read", func() bool { return a.input_done.Load() })
		if a.name != name || term.title != name || !strings.HasPrefix(a.status_text(""), " "+status_name(name, 40)+" ") {
			t.Fatalf("the name is %q, the title %q, the status line %q, not %q", a.name, term.title, a.status_text(""), name)
		}
	}
	command("n", p1)
	command("N", "a title")
	// the file read again keeps its name
	command("e", "a title")
	command("n", p1)
	command("e", p1)
}

func TestStatusName(t *testing.T) {
	for _, tc := range []struct {
		name    string
		columns int
		want    string
	}{
		{"short", 20, "short"},
		{"0123456789", 20, "0123456789"},
		{"0123456789a", 20, "012345678…"},
		{"日本語の題名", 8, "日…"},
		{"abc", 0, "a…"},
	} {
		if got := status_name(tc.name, tc.columns); got != tc.want {
			t.Fatalf("status_name(%q, %d) = %q, not %q", tc.name, tc.columns, got, tc.want)
		}
	}
	// the position stays visible with a long name
	a := selection_app(t, "x\n", 20, 2)
	a.name = strings.Repeat("long title ", 10)
	if s := a.status_text("1/1"); !strings.Contains(s, " 1/1 ") {
		t.Fatalf("the status line %q does not show the position", s)
	}
}

// A terminal for the commands that are run, which presses Enter, forever,
// as what the commands do not read of it is read by the pager, and has what
// they wrote
type command_terminal struct{ strings.Builder }

func (self *command_terminal) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = '\n'
	}
	return len(p), nil
}

func (self *command_terminal) Close() error { return nil }

func TestShellCommands(t *testing.T) {
	a := numbered_app(t, 50, 20, 5)
	a.input_path = "some file"
	term := &command_terminal{}
	a.run_suspended = func(run func() error) error { return run() }
	a.terminal_for_commands = func() (io.ReadWriteCloser, error) {
		term.Reset()
		return term, nil
	}
	run := func(keys []string, command string) {
		t.Helper()
		press(t, a, keys...)
		if err := a.on_text(command, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
	}
	t.Setenv("SHELL", "/bin/sh")
	// no program is run until the terminal replied, as it could read the
	// token to read the data of images with
	a.terminal_replied = false
	run([]string{"!"}, "echo hello")
	if term.String() != "" || !strings.HasPrefix(a.message, "Waiting for the terminal") {
		t.Fatalf("a program was run before the terminal replied: %q %q", term.String(), a.message)
	}
	a.terminal_replied = true
	if got := a.expand_command("echo % 100%%"); got != "echo 'some file' 100%" {
		t.Fatalf("expanded to %q", got)
	}
	run([]string{"!"}, "echo hello")
	if !strings.HasPrefix(term.String(), "hello\n") || !strings.Contains(term.String(), "Press Enter") {
		t.Fatalf("the output is %q", term.String())
	}
	// the rows shown, from a mark to them, or from the start
	press(t, a, "1", "0", "j")
	run([]string{"|", "."}, "cat")
	if !strings.HasPrefix(term.String(), "line 10\nline 11\nline 12\nline 13\nline 14\n\r\n") {
		t.Fatalf("the output is %q", term.String())
	}
	press(t, a, "m", "a", "2", "0", "j")
	run([]string{"|", "a"}, "wc -l")
	if got := strings.TrimSpace(strings.Split(term.String(), "\n")[0]); got != "25" {
		t.Fatalf("%q lines were piped", got)
	}
	run([]string{"|", "^"}, "head -n 1")
	if !strings.HasPrefix(term.String(), "line 0\n") {
		t.Fatalf("the output is %q", term.String())
	}
	if a.prompt != nil || a.message != "" {
		t.Fatalf("the message is %q", a.message)
	}
}

func TestMatchBrackets(t *testing.T) {
	var b strings.Builder
	b.WriteString("a { b { c\n")
	for i := range 600 {
		fmt.Fprintf(&b, "%d (x)\n", i)
	}
	b.WriteString("} } [y]\nend\n")
	a := selection_app(t, b.String(), 20, 4)
	check := func(top int, keys ...string) {
		t.Helper()
		press(t, a, keys...)
		if top_line(a) != top {
			t.Fatalf("%v: the first line shown is %d, message: %q", keys, top_line(a), a.message)
		}
	}
	// the first { matches the second }, shown in the bottom line, read in batches
	check(598, "{")
	if l := a.frame.Info[len(a.frame.Info)-1].Line; l != 601 {
		t.Fatalf("the bottom line is %d", l)
	}
	// the bracket of the bottom line goes back to the one that matches
	check(0, "}")
	check(598, "2", "{")
	check(0, "2", "}")
	// a bracket of another kind
	check(0, "(")
	if a.message != "No matching bracket" {
		t.Fatalf("the message is %q", a.message)
	}
	check(2, "5", "j", "(")
	// the bracket in the top line matches in it, which is shown at the bottom
	if l := a.frame.Info[len(a.frame.Info)-1].Line; l != 5 {
		t.Fatalf("the bottom line is %d", l)
	}
}

func TestToggleCase(t *testing.T) {
	a := selection_app(t, "Line one\nline two\n", 40, 2)
	search := func(text string) string {
		t.Helper()
		press(t, a, "/")
		if err := a.on_text(text, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
		wait_until(t, a, "the search is done", func() bool { return a.jump == nil && a.search.Load().is_done() })
		return a.search_status()
	}
	if s := search("line"); s != "[line: match 1 of 2]" {
		t.Fatalf("the status is %q", s)
	}
	press(t, a, "-", "i")
	if a.message != "Searches are case sensitive" {
		t.Fatalf("the message is %q", a.message)
	}
	if s := search("line"); s != "[line: match 1 of 1]" {
		t.Fatalf("the status is %q", s)
	}
	press(t, a, "-", "i")
	if s := search("line"); s != "[line: match 1 of 2]" {
		t.Fatalf("the status is %q", s)
	}
}

func TestStatusLineLayout(t *testing.T) {
	a := selection_app(t, "x\n", 40, 2)
	a.name = "name"
	sym := powerline_symbols[Status_powerline_style_angled]
	// the name, the position, and the hint at the right, filling the width
	if s := a.status_text("50%"); s != " name "+sym.right+" 50% "+sym.right+strings.Repeat(" ", 17)+sym.left+" F1 help " {
		t.Fatalf("the status line is %q", s)
	}
	// the mode is before the name
	a.visual = &visual_state{selecting: select_block}
	if s := a.status_text(""); !strings.HasPrefix(s, " VISUAL BLOCK "+sym.right+" name "+sym.right+" ") {
		t.Fatalf("the status line is %q", s)
	}
	a.visual = nil
	// the hint is left out when there is no room for it, and the line is
	// always as wide as the window
	for columns := range 30 {
		a.columns = uint(columns)
		s := a.status_text("100%")
		if w := len([]rune(s)); w != columns {
			t.Fatalf("the status line %q is %d wide, not %d", s, w, columns)
		}
		if strings.Contains(s, "help") != (columns >= 25) {
			t.Fatalf("the status line %q at %d columns", s, columns)
		}
	}
}
