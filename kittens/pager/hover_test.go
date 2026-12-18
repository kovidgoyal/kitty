// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

func TestHoverOptions(t *testing.T) {
	read := func(lines ...string) func(func(key, val string) error) error {
		return func(handler func(key, val string) error) error {
			for _, l := range lines {
				k, v, _ := strings.Cut(l, " ")
				if err := handler(k, v); err != nil {
					return err
				}
			}
			return nil
		}
	}
	for _, c := range []struct {
		lines []string
		want  hover_options
		err   bool
	}{
		{nil, default_hover_options(), false},
		{[]string{"underline_hyperlinks always"}, hover_options{false, 3, vt.RGBColor(0, 0x87, 0xbd)}, false},
		{[]string{"underline_hyperlinks Never"}, hover_options{false, 3, vt.RGBColor(0, 0x87, 0xbd)}, false},
		{[]string{"underline_hyperlinks bad"}, default_hover_options(), true},
		{[]string{"url_style dotted", "url_color #ff0000"}, hover_options{true, 4, vt.RGBColor(0xff, 0, 0)}, false},
		{[]string{"url_style unknown"}, default_hover_options(), false},
		{[]string{"url_style none"}, hover_options{false, 0, vt.RGBColor(0, 0x87, 0xbd)}, false},
		{[]string{"url_color notacolor"}, default_hover_options(), true},
	} {
		got, err := hover_options_for(read(c.lines...))
		if (err != nil) != c.err {
			t.Fatalf("%v: unexpected error: %v", c.lines, err)
		}
		if got != c.want {
			t.Fatalf("%v: %+v != %+v", c.lines, got, c.want)
		}
	}
	if !links_clickable(NewConfig().MouseShortcuts) {
		t.Fatal("links are not clickable with the default mouse_map")
	}
	if links_clickable([]*config.MouseAction{{Button: loop.LEFT_MOUSE_BUTTON, Mods: loop.CTRL, Name: "mouse_handle_click", Args: "link"}}) {
		t.Fatal("links clicked with a modifier are clickable")
	}
}

// The cells of the rows shown that have the underline of the hyperlink the
// mouse is over, as u, others as spaces
func underlined_cells(t *testing.T, a *app) []string {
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
	// the style of underlined cells, none if hyperlinks are not underlined
	var want vt.CellStyle
	if style := a.hover_style(); style != nil {
		style(&want)
	} else {
		want.Decoration_fg = a.hover.opts.color
	}
	ans := make([]string, len(frame.Rows))
	for y := range ans {
		var b strings.Builder
		for x := range a.view.columns {
			st := s.Line(uint(y)).Style(x)
			if st.Attrs.Decoration() == a.hover.opts.decoration && st.Decoration_fg == want.Decoration_fg {
				b.WriteByte('u')
			} else {
				b.WriteByte(' ')
			}
		}
		ans[y] = strings.TrimRight(b.String(), " ")
	}
	return ans
}

func TestHyperlinkHover(t *testing.T) {
	link := func(url, text string) string { return "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\" }
	data := "see " + link("https://a", "the link") + " and " + link("file:///x", "x") + "\n" + link("https://a", "again") + "\n" + strings.Repeat("z", 50) + "\n"
	for i := range 10 {
		data += fmt.Sprintf("line %d\n", i)
	}
	a := selection_app(t, data, 30, 3)
	opts := default_hover_options()
	a.hover.opts = &opts
	term := a.term.(*sim_terminal)
	send := func(ev *loop.MouseEvent) {
		t.Helper()
		if err := a.on_mouse_event(ev); err != nil {
			t.Fatal(err)
		}
	}
	move := func(x, y int) {
		t.Helper()
		ev := mouse(loop.MOUSE_MOVE, x, y)
		ev.Buttons = 0
		send(ev)
	}
	check := func(pointer bool, underlined ...string) {
		t.Helper()
		var want []loop.PointerShape
		if pointer {
			want = []loop.PointerShape{loop.POINTER_POINTER}
		}
		if !slices.Equal(term.pointers, want) {
			t.Fatalf("pointers: %v", term.pointers)
		}
		if diff := cmp.Diff(append(underlined, make([]string, 3-len(underlined))...), underlined_cells(t, a)); diff != "" {
			t.Fatal(diff)
		}
	}
	check(false)
	// all the cells of the hyperlink, in all rows, are underlined
	move(5, 0)
	check(true, "    uuuuuuuu", "uuuuu")
	move(17, 0)
	check(true, "                 u")
	move(16, 0)
	check(false)
	// the status line has no hyperlinks
	move(5, 3)
	check(false)
	move(3, 1)
	check(true, "    uuuuuuuu", "uuuuu")
	// in the color of kitty.conf, unless the pager has one
	var st vt.CellStyle
	if a.hover_style()(&st); st.Decoration_fg != opts.color {
		t.Fatalf("the color of the underline: %v", st.Decoration_fg)
	}
	// that kitty reported, which can be other than that of kitty.conf
	style_before_reply := a.hover_style()
	if err := a.on_escape_code(loop.OSC, []byte("21;url_color=rgb:00/ff/00")); err != nil {
		t.Fatal(err)
	}
	if style_before_reply(&st); st.Decoration_fg != vt.RGBColor(0, 0xff, 0) {
		t.Fatalf("the color of the underline kitty reported: %v", st.Decoration_fg)
	}
	a.colors.link = style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{IsIndex: true, Index: 1}}
	if a.hover_style()(&st); st.Decoration_fg != vt.IndexColor(1) {
		t.Fatalf("the color of the underline of the pager: %v", st.Decoration_fg)
	}
	a.colors.link.IsAuto = true
	a.scrollbar.colors.has_kitty_colors[kitty_url_color] = false
	// the colors of the selection do not hide the underline
	a.select_cells(TextPos{0, 0, 0}, TextPos{1, 0, 4})
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	check(true, "    uuuuuuuu", "uuuuu")
	if diff := cmp.Diff([]string{strings.Repeat("x", 18), "xxxxx", ""}, selected_cells(t, a)); diff != "" {
		t.Fatal(diff)
	}
	a.selection.Clear()
	a.block = nil
	// the hyperlink scrolled from under the mouse is no longer hovered
	if err := a.dispatch_action("scroll_by", "1"); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := a.dispatch_action("scroll_by", "-1"); err != nil {
		t.Fatal(err)
	}
	check(true, "    uuuuuuuu", "uuuuu")
	// leaving the window
	send(&loop.MouseEvent{Event_type: loop.MOUSE_LEAVE})
	check(false)
	// the columns shown, when lines are not wrapped and scrolled sideways
	if err := a.view.SetWrap(false); err != nil {
		t.Fatal(err)
	}
	if err := a.view.ScrollSideways(2); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	move(2, 0)
	check(true, "  uuuuuuuu", "uuu")
	// the line numbers are not hyperlinks
	a.line_numbers = true
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if a.gutter <= 2 {
		t.Fatalf("the gutter is %d columns", a.gutter)
	}
	// the mouse, which did not move, is now over the line numbers
	check(false)
	move(a.gutter-1, 1)
	check(false)
	move(a.gutter+1, 1)
	check(true, "  uuuuuuuu", "uuu")
	// the scrollbar has priority, with only one pointer shape pushed
	a.scrollbar_pointer(loop.DEFAULT_POINTER, true)
	if !cmp.Equal(term.pointers, []loop.PointerShape{loop.DEFAULT_POINTER}) {
		t.Fatalf("pointers: %v", term.pointers)
	}
	a.scrollbar_pointer(0, false)
	check(true, "  uuuuuuuu", "uuu")
	// when not underlined by the pager, the pointer still shows the hyperlink
	opts.underline = false
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestHyperlinkHoverSmoothScrolling(t *testing.T) {
	const columns, height = 20, 3
	s := NewSource()
	s.Feed([]byte("aaaa\x1b]8;;https://a\x1b\\link one\x1b]8;;\x1b\\" + strings.Repeat("b", 60) + "\n"))
	a := new_test_app(t, s, false)
	a.input_done.Store(true)
	opts := default_hover_options()
	a.hover.opts = &opts
	term := new_sim_terminal(t, columns, height)
	a.term = term
	a.smooth.supported, a.smooth.horizontal_supported = true, true
	a.set_size(loop.ScreenSize{WidthCells: columns, HeightCells: height + 1, CellWidth: 10, CellHeight: 20})
	if err := a.view.SetSize(columns, height); err != nil {
		t.Fatal(err)
	}
	if err := a.view.SetWrap(false); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	// whether the last time the first row was drawn whole it was underlined
	var underlined, drawn bool
	term.on_draw = func(x, y int, text string) {
		if x == 0 && y == 0 {
			drawn, underlined = true, strings.Contains(text, "4:3")
		}
	}
	send := func(ev *loop.MouseEvent) {
		t.Helper()
		if err := a.on_mouse_event(ev); err != nil {
			t.Fatal(err)
		}
	}
	check := func(x int, hovered bool, cells string) {
		t.Helper()
		if a.view.X() != x {
			t.Fatalf("scrolled to %d not %d", a.view.X(), x)
		}
		if len(term.pointers) > 0 != hovered {
			t.Fatalf("pointers: %v", term.pointers)
		}
		if !drawn || underlined != hovered {
			t.Fatalf("the row on the screen is drawn: %v underlined: %v", drawn, underlined)
		}
		if got := underlined_cells(t, a)[0]; got != cells {
			t.Fatalf("underlined: %#v", got)
		}
		drawn = false
	}
	// over plain text, which is not drawn again
	move := mouse(loop.MOUSE_MOVE, 2, 0)
	move.Buttons = 0
	send(move)
	drawn = true
	check(0, false, "")
	// the hyperlink scrolls under the mouse, and away from it
	wheel := func(dx int) {
		t.Helper()
		send(&loop.MouseEvent{Event_type: loop.MOUSE_WHEEL, Cell: move.Cell, Pixel: move.Pixel, Wheel: loop.WheelEvent{Unit: loop.WHEEL_UNIT_PIXELS, DX: dx}})
	}
	wheel(30)
	check(3, true, " uuuuuuuu")
	wheel(100)
	check(13, false, "")
}
