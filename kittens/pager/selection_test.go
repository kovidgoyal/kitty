// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// An app showing the data, all of it read, in a window of the size
func selection_app(t *testing.T, data string, columns, height int) *app {
	t.Helper()
	s := NewSource()
	s.Feed([]byte(data))
	a := new_test_app(t, s, false)
	a.name = ""
	a.input_done.Store(true)
	a.columns, a.cell_width, a.cell_height = uint(columns), 10, 20
	a.term = new_sim_terminal(t, columns, height+1)
	a.painted = make([]string, height)
	if err := a.view.SetSize(uint(columns), uint(height)); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	return a
}

// A mouse event at the cell, at its left edge
func mouse(etype loop.MouseEventType, x, y int) *loop.MouseEvent {
	return &loop.MouseEvent{Event_type: etype, Buttons: loop.LEFT_MOUSE_BUTTON, Cell: struct{ X, Y int }{x, y}, Pixel: struct{ X, Y int }{x * 10, y*20 + 1}}
}

// The background a cell is shown with, its foreground if it is in reverse video
func shown_background(st vt.CellStyle) vt.CellColor {
	if st.Attrs.Reverse() != 0 {
		return st.Fg
	}
	return st.Bg
}

// The cells of the rows shown that are selected, as x, others as spaces
func selected_cells(t *testing.T, a *app) []string {
	t.Helper()
	frame, err := a.view.Render()
	if err != nil {
		t.Fatal(err)
	}
	s, err := vt.NewScreen(a.view.columns, uint(max(1, len(frame.Rows))), 0)
	if err != nil {
		t.Fatal(err)
	}
	p := vt.NewParser(s)
	for y, row := range frame.Rows {
		p.Parse(fmt.Appendf(nil, "\x1b[%dH%s", y+1, row))
	}
	var st vt.CellStyle
	a.colors.selection_style(&st)
	sel := shown_background(st)
	ans := make([]string, len(frame.Rows))
	for y := range ans {
		var b strings.Builder
		for x := range a.view.columns {
			if shown_background(*s.Line(uint(y)).Style(x)) == sel {
				b.WriteByte('x')
			} else {
				b.WriteByte(' ')
			}
		}
		ans[y] = strings.TrimRight(b.String(), " ")
	}
	return ans
}

func TestSelectionWithMouse(t *testing.T) {
	a := selection_app(t, "alpha beta gamma\nsecond\nthird line\n", 10, 4)
	ae := func(expected, actual any) {
		t.Helper()
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatal(diff)
		}
	}
	check := func(text string, cells ...string) {
		t.Helper()
		ae(text, a.selection_text())
		ae(cells, selected_cells(t, a))
	}
	ev := func(e *loop.MouseEvent) {
		t.Helper()
		if err := a.on_mouse_event(e); err != nil {
			t.Fatal(err)
		}
	}
	// drag from the b of beta to the a of gamma, in the second row of the line
	ev(mouse(loop.MOUSE_PRESS, 6, 0))
	ev(mouse(loop.MOUSE_MOVE, 3, 1))
	// the cell the mouse is in the first half of is not selected
	check("beta ga", "      xxxx", "xxx", "", "")
	m := mouse(loop.MOUSE_RELEASE, 3, 1)
	m.Pixel.X += 9
	ev(m)
	check("beta gam", "      xxxx", "xxxx", "", "")
	if a.selection.IsActive() {
		t.Fatal("the selection is active after the release")
	}
	// across lines
	ae(nil, a.mouse_selection("normal", a.in_line(mouse(loop.MOUSE_PRESS, 2, 2), RowInfo{})))
	a.selection.Update(mouse(loop.MOUSE_MOVE, 2, 3), sel_line{2, 0, 9})
	check("cond\nth", "", "", "  xxxx", "xx")
	// words and lines
	ae(nil, a.mouse_selection("word", mouse(loop.MOUSE_PRESS, 8, 0)))
	check("beta", "      xxxx", "", "", "")
	ae(nil, a.mouse_selection("line", mouse(loop.MOUSE_PRESS, 2, 1)))
	check("alpha beta gamma", "xxxxxxxxxx", "xxxxxx", "", "")
	// extending the selection
	ae(nil, a.mouse_selection("extend", mouse(loop.MOUSE_PRESS, 4, 2)))
	check("alpha beta gamma\nseco", "xxxxxxxxxx", "xxxxxx", "xxxx", "")
	// without wrapping, the columns are those of the line
	a.clear_selection()
	ae(nil, a.view.SetWrap(false))
	ae(nil, a.view.ScrollSideways(6))
	ae(nil, a.draw())
	ae(nil, a.mouse_selection("word", mouse(loop.MOUSE_PRESS, 0, 0)))
	check("beta", "xxxx", "", "")
	ev(mouse(loop.MOUSE_PRESS, 1, 0))
	ev(mouse(loop.MOUSE_MOVE, 3, 2))
	// the second line is left of the columns shown
	check("eta gamma\nsecond\nthird lin", " xxxxxxxxx", "", "xxx")
}

func TestHyperlinkHintsMove(t *testing.T) {
	link := func(url, text string) string { return "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\" }
	a := selection_app(t, link("file:///a", "a")+"\n  "+link("file:///b", "b")+"\nxxxxxxxxx"+link("file:///c", "c")+"\nlast\n", 10, 3)
	a.open_link_with = "true"
	if err := a.dispatch_action("hyperlink_hints", ""); err != nil {
		t.Fatal(err)
	}
	// a label of two chars, as when there are many links, for the link in
	// the last column, is drawn in the window
	a.hints.hints[2].label = "dd"
	var labels []string
	a.term.(*sim_terminal).on_draw = func(x, y int, text string) {
		if strings.HasSuffix(text, "dd\x1b[m") {
			labels = append(labels, text)
		}
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	// in the colors of the hints
	if want := "\x1b[1;" + a.colors.hint.sgr() + "mdd\x1b[m"; !slices.Equal(labels, []string{want}) {
		t.Fatalf("the label drawn: %q not %q", labels, want)
	}
	a.term.(*sim_terminal).on_draw = nil
	rows := func() []string {
		ans := []string{}
		for _, r := range a.term.(*sim_terminal).rows[:3] {
			ans = append(ans, string(r))
		}
		return ans
	}
	if diff := cmp.Diff([]string{"a         ", "  s       ", "xxxxxxxxdd"}, rows()); diff != "" {
		t.Fatal(diff)
	}
	// the labels move with the links as the view scrolls, and the link that
	// is not shown any more is not labelled, nor can be chosen
	if err := a.view.ScrollBy(1); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"  s       ", "xxxxxxxxdd", "last      "}, rows()); diff != "" {
		t.Fatal(diff)
	}
	if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: "a"}); err != nil {
		t.Fatal(err)
	}
	if a.hints != nil || a.message != "No hyperlink has that label" {
		t.Fatalf("hints: %v message: %#v", a.hints, a.message)
	}
}

// Timers that are never fired, for the clicks of a MouseShortcutTracker
type idle_timers struct{ added int }

func (self *idle_timers) AddTimer(time.Duration, bool, loop.TimerCallback) (loop.IdType, error) {
	self.added++
	return loop.IdType(self.added), nil
}
func (self *idle_timers) RemoveTimer(loop.IdType) bool { return true }

func TestClickedLink(t *testing.T) {
	link := func(url, text string) string { return "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\" }
	a := selection_app(t, link("file:///a", "a")+"\n"+link("file:///b", "b")+"\nc\n", 10, 2)
	timers := &idle_timers{}
	a.mouse.Timers = timers
	click := func(x, y int) *loop.MouseEvent {
		t.Helper()
		if err := a.on_mouse_event(mouse(loop.MOUSE_PRESS, x, y)); err != nil {
			t.Fatal(err)
		}
		release := mouse(loop.MOUSE_RELEASE, x, y)
		if err := a.on_mouse_event(release); err != nil {
			t.Fatal(err)
		}
		return release
	}
	// the click is dispatched after the release, when the view can have
	// scrolled, but the link that was clicked is the one under the release
	release := click(0, 0)
	if err := a.view.ScrollBy(1); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if u := a.link_at(0, 0).url; u != "file:///b" {
		t.Fatalf("not scrolled, the link at the top is %#v", u)
	}
	if u := a.clicked_link(release).url; u != "file:///a" {
		t.Fatalf("the link clicked is %#v", u)
	}
	// once dispatched, a click is forgotten, and a link is looked for under the mouse
	if u := a.clicked_link(release).url; u != "file:///b" {
		t.Fatalf("the link under the mouse is %#v", u)
	}
	if timers.added != 1 {
		t.Fatalf("%d clicks waiting to be dispatched", timers.added)
	}
	// clicks are dispatched in order, the clicks before the one dispatched are forgotten
	click(0, 0)
	if u := a.clicked_link(click(0, 1)).url; u != "" || len(a.released_links) != 0 {
		t.Fatalf("the link clicked is %#v, %d remembered", u, len(a.released_links))
	}
	// a release that ends selecting text does not click a link
	if err := a.on_mouse_event(mouse(loop.MOUSE_PRESS, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := a.on_mouse_event(mouse(loop.MOUSE_MOVE, 1, 1)); err != nil {
		t.Fatal(err)
	}
	release = mouse(loop.MOUSE_RELEASE, 1, 1)
	if err := a.on_mouse_event(release); err != nil {
		t.Fatal(err)
	}
	a.clear_selection()
	if u := a.clicked_link(release).url; u != "" {
		t.Fatalf("selecting text clicked %#v", u)
	}
}

func TestSelectionOfLongLines(t *testing.T) {
	long := strings.Repeat("ab", 30000)
	a := selection_app(t, "first\n"+long+"\nlast\n", 20, 5)
	// rows far below the rows a window keeps
	text := a.view.SelectedText(TextPos{1, 2000, 0}, TextPos{2, 0, 0}, func(line, row, max_x int) (int, int) {
		if line == 2 {
			return 0, 1
		}
		return 0, max_x
	})
	if expected := strings.Repeat("ab", 10*1000) + "\nla"; text != expected {
		t.Fatalf("%d chars selected, not %d", len(text), len(expected))
	}
	// without wrapping, the columns of rows are those of the line
	if err := a.view.SetWrap(false); err != nil {
		t.Fatal(err)
	}
	text = a.view.SelectedText(TextPos{1, 0, 0}, TextPos{1, 0, 0}, func(line, row, max_x int) (int, int) { return 50001, 50004 })
	if text != "baba" {
		t.Fatalf("%#v selected", text)
	}
}

func TestHyperlinkOfWideChars(t *testing.T) {
	// the text of a wide char is that of its first cell
	src := new_source(rand.New(rand.NewPCG(1, 2)), 4096, "a \x1b]8;;file:///y\x1b\\中文x\x1b]8;;\x1b\\\n")
	frame, err := new_test_view(t, src, false, 30, 3).Render()
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]row_link{{2, 6, "file:///y", "中文x", 1}}, frame.Info[0].links, cmp.AllowUnexported(row_link{})); diff != "" {
		t.Fatal(diff)
	}
}

func TestHyperlinks(t *testing.T) {
	a := selection_app(t, "see \x1b]8;;https://example.com\x1b\\the link\x1b]8;;\x1b\\ and \x1b]8;;file:///x\x1b\\x\x1b]8;;\x1b\\\n", 30, 3)
	if diff := cmp.Diff([]row_link{{4, 11, "https://example.com", "the link", 1}, {17, 17, "file:///x", "x", 2}}, a.frame.Info[0].links, cmp.AllowUnexported(row_link{})); diff != "" {
		t.Fatal(diff)
	}
	if u := a.link_at(5, 0).url; u != "https://example.com" {
		t.Fatalf("link at 5: %#v", u)
	}
	if u := a.link_at(12, 0).url; u != "" {
		t.Fatalf("link at 12: %#v", u)
	}
	a.open_link_with = "true"
	if err := a.dispatch_action("hyperlink_hints", ""); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"a", "s"}, []string{a.hints.hints[0].label, a.hints.hints[1].label}); diff != "" {
		t.Fatal(diff)
	}
	if got := string(a.term.(*sim_terminal).rows[0][4]); got != "a" {
		t.Fatalf("the label is not drawn: %#v", got)
	}
	if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: "s"}); err != nil {
		t.Fatal(err)
	}
	if a.hints != nil || a.message != "Opened file:///x" {
		t.Fatalf("hints: %v message: %#v", a.hints, a.message)
	}
	if got := string(a.term.(*sim_terminal).rows[0][4]); got != "t" {
		t.Fatalf("the label is not removed: %#v", got)
	}
	// the state of the lock keys does not stop labels being typed
	if err := a.dispatch_action("hyperlink_hints", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: "a", Mods: loop.CAPS_LOCK | loop.NUM_LOCK}); err != nil {
		t.Fatal(err)
	}
	if a.hints != nil || a.message != "Opened https://example.com" {
		t.Fatalf("with lock modifiers, hints: %v message: %#v", a.hints, a.message)
	}
	if diff := cmp.Diff([]string{"a", "s", "aa", "am", "mm"}, []string{hint_labels(2)[0], hint_labels(2)[1], hint_labels(27)[0], hint_labels(27)[25], hint_labels(26 * 26)[675]}); diff != "" {
		t.Fatal(diff)
	}
}

func TestVisualSelection(t *testing.T) {
	a := selection_app(t, "alpha beta gamma\nsecond\nthird line\n", 10, 2)
	key := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: name}); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(text string) {
		t.Helper()
		if got := a.selection_text(); got != text {
			t.Fatalf("%#v selected not %#v", got, text)
		}
	}
	key("v")
	check("a")
	key("w")
	check("alpha b")
	// words are moved to in the rows below, of the line and of the next
	// lines, scrolling to them, and back
	key("w")
	check("alpha beta g")
	key("w")
	check("alpha beta gamma\ns")
	if a.view.line != 0 || a.view.skip() != 1 {
		t.Fatalf("not scrolled to the word: line: %d skip: %d", a.view.line, a.view.skip())
	}
	key("b")
	check("alpha beta g")
	key("b", "b", "l", "l")
	check("alp")
	if a.view.line != 0 || a.view.skip() != 0 {
		t.Fatalf("not scrolled back to the word: line: %d skip: %d", a.view.line, a.view.skip())
	}
	key("j", "$")
	check("alpha beta gamma")
	// moving below the rows shown scrolls
	key("j", "0")
	check("alpha beta gamma\ns")
	if a.view.line != 0 || a.view.skip() != 1 {
		t.Fatalf("not scrolled: line: %d skip: %d", a.view.line, a.view.skip())
	}
	key("G", "$")
	check("alpha beta gamma\nsecond\nthird line")
	key("ESCAPE")
	check("")
	if a.visual != nil {
		t.Fatal("still selecting")
	}
	// esc clears the selection, before quitting
	key("v", "l", "y")
	check("se")
	key("ESCAPE")
	check("")
}

func TestVisualSelectionNoWrap(t *testing.T) {
	a := selection_app(t, "one two three four\nx\n", 10, 2)
	if err := a.dispatch_action("toggle_wrap", ""); err != nil {
		t.Fatal(err)
	}
	key := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: name}); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(text string, x int) {
		t.Helper()
		if got := a.selection_text(); got != text {
			t.Fatalf("%#v selected not %#v", got, text)
		}
		if a.view.x != x {
			t.Fatalf("scrolled sideways to %d not %d", a.view.x, x)
		}
	}
	// the cursor moving past the columns shown scrolls sideways
	key("v")
	check("o", 0)
	key("w", "w", "w")
	check("one two three f", 5)
	key("0")
	check("o", 0)
	key("$")
	check("one two three four", 8)
	key("b")
	check("one two three f", 8)
	key("h", "h", "h", "h", "h", "h")
	check("one two t", 8)
	key("h")
	check("one two ", 7)
}

func TestSelectionResize(t *testing.T) {
	for _, wrap := range []bool{true, false} {
		a := selection_app(t, "one two three four\nx\n", 10, 2)
		if !wrap {
			if err := a.dispatch_action("toggle_wrap", ""); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range []string{"v", "l"} {
			if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: name}); err != nil {
				t.Fatal(err)
			}
		}
		a.term = new_sim_terminal(t, 12, 4)
		if err := a.resize(loop.ScreenSize{WidthCells: 12, HeightCells: 4, CellWidth: 10, CellHeight: 20}); err != nil {
			t.Fatal(err)
		}
		// the selection stays only if the rows of lines are the same
		expected := "on"
		if wrap {
			expected = ""
		}
		if text := a.selection_text(); text != expected || (a.visual == nil) != wrap {
			t.Fatalf("wrap: %v, %#v selected after resizing, selecting with the keyboard: %v", wrap, text, a.visual != nil)
		}
	}
}

func TestCopyOnSelect(t *testing.T) {
	for val, expected := range map[string]bool{"clipboard": true, "Yes": true, " true ": true, "y": true, "no": false, "": false, "a1": false, "primary": false} {
		if got := is_copy_on_select_to_clipboard(val); got != expected {
			t.Fatalf("copy_on_select %#v copies to the clipboard: %v", val, got)
		}
	}
}

// Live input, of a window that keeps growing, is shown from the line as soon
// as the line is read, see --live-input
func TestStartLineOfLiveInput(t *testing.T) {
	a := selection_app(t, "line 1\nline 2\nline 3\n", 10, 5)
	a.input_done.Store(false)
	a.set_start(4, 0, 0)
	a.live_input = true
	draw := func() {
		t.Helper()
		a.input_changed.Store(true)
		if err := a.draw(); err != nil {
			t.Fatal(err)
		}
	}
	draw()
	if a.start_line != 3 || len(a.frame.Rows) != 0 {
		t.Fatalf("rows shown before the line: %#v", a.frame.Rows)
	}
	a.src.Feed([]byte("line 4\n"))
	draw()
	if a.start_line != -1 || len(a.frame.Rows) == 0 {
		t.Fatalf("not shown once the line is read: start: %d rows: %#v", a.start_line, a.frame.Rows)
	}
}

func TestStartLine(t *testing.T) {
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, "line %d\n", i+1)
	}
	data := b.String()
	a := selection_app(t, data[:strings.Index(data, "line 52\n")], 10, 3)
	a.input_done.Store(false)
	a.set_start(50, 2, 6)
	draw := func() {
		t.Helper()
		a.input_changed.Store(true)
		if err := a.draw(); err != nil {
			t.Fatal(err)
		}
	}
	// the input does not have the lines to fill the window from the line
	draw()
	if len(a.frame.Rows) != 0 || a.start_line != 49 {
		t.Fatalf("rows shown before the line: %#v", a.frame.Rows)
	}
	// the status line is shown, with how far the input got
	if st := a.frame.Status; st != "going to line 50, 51 lines read" {
		t.Fatalf("the status while waiting for the line is: %#v", st)
	}
	a.src.Feed([]byte(data[len(a.src.DataAt(a.view.generation, 0, 1<<20)):]))
	draw()
	if a.start_line != -1 || a.frame.Info[0].Line != 49 {
		t.Fatalf("not at the line: %#v", a.frame.Info)
	}
	// more input does not move the view
	a.src.Feed([]byte("more\n"))
	draw()
	if a.frame.Info[0].Line != 49 {
		t.Fatalf("moved by more input: %#v", a.frame.Info[0])
	}
	// selecting with the keyboard starts at the cursor
	if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: "v"}); err != nil {
		t.Fatal(err)
	}
	if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: "l"}); err != nil {
		t.Fatal(err)
	}
	if text := a.selection_text(); text != "51" {
		t.Fatalf("%#v selected", text)
	}
}

func TestOpenURLViaTerminal(t *testing.T) {
	link := func(url, text string) string { return "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\" }
	a := selection_app(t, link("https://a.example/", "a")+" "+link("file:///b", "b")+"\n", 10, 3)
	osc := func(payload string) {
		t.Helper()
		if err := a.on_escape_code(loop.OSC, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	choose := func(label string, serial uint32) {
		t.Helper()
		a.message = ""
		if err := a.dispatch_action("hyperlink_hints", ""); err != nil {
			t.Fatal(err)
		}
		if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: label, Serial: serial}); err != nil {
			t.Fatal(err)
		}
		if a.hints != nil {
			t.Fatalf("hints not closed after choosing %#v", label)
		}
	}
	check := func(message string, pending ...string) {
		t.Helper()
		if a.message != message {
			t.Fatalf("message: %#v != %#v", a.message, message)
		}
		actual := slices.Sorted(maps.Values(a.pending_urls))
		if diff := cmp.Diff(pending, actual, cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("pending:\n%s", diff)
		}
	}
	// the terminal is asked once support is known
	if err := a.query_open_url_support(); err != nil {
		t.Fatal(err)
	}
	osc("5525;i=other-query:p=?;k=m,s,t")
	if a.open_url_support != open_url_support_unknown {
		t.Fatal("support detected from the reply to another query")
	}
	osc("5525;i=pager-query:p=?;k=m,s,t")
	if a.open_url_support != open_url_supported {
		t.Fatal("support not detected")
	}
	if err := a.on_capabilities(); err != nil || a.open_url_support != open_url_supported {
		t.Fatalf("support changed by the capabilities: %v", err)
	}
	choose("a", 7)
	check("", "https://a.example/")
	osc("5525;i=pager-1;ok")
	check("")
	// replies to unknown requests are ignored
	osc("5525;i=pager-1:e=ENOINPUT")
	check("")
	choose("s", 9)
	check("", "file:///b")
	osc("5525;i=pager-2:e=ENOTFOCUSED")
	check("Not opening the link as the window is not focused")
	// without the serial of the key press, the terminal cannot be asked
	choose("a", 0)
	check("The terminal did not identify the click or key press, which it needs to open links")
	// terminals that do not reply to the query do not support it
	a.open_url_support = open_url_support_unknown
	choose("a", 11)
	check("", "https://a.example/")
	if err := a.on_capabilities(); err != nil {
		t.Fatal(err)
	}
	check(open_url_unsupported_message)
	choose("a", 12)
	check(open_url_unsupported_message)
	// only links with known schemes are opened
	a.open_url_support = open_url_supported
	a.message = ""
	if err := a.request_open_url("ssh://host", "host", 13); err == nil || len(a.pending_urls) != 0 {
		t.Fatalf("a link with an unknown scheme was opened: %v", err)
	}
}
