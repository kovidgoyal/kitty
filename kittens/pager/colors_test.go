// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/vt"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

func TestColorSchemeChange(t *testing.T) {
	a := selection_app(t, "alpha beta\n", 20, 2)
	// the light colors are a color of the palette
	a.conf.Select_bg = style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{IsIndex: true, Index: 4}}
	a.conf.Status_dim_bg = style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{IsIndex: true, Index: 7}}
	for _, e := range []*loop.MouseEvent{mouse(loop.MOUSE_PRESS, 0, 0), mouse(loop.MOUSE_RELEASE, 5, 0)} {
		if err := a.on_mouse_event(e); err != nil {
			t.Fatal(err)
		}
	}
	scheme := func(cp loop.ColorPreference) {
		t.Helper()
		if err := a.on_color_scheme_change(cp); err != nil {
			t.Fatal(err)
		}
	}
	check := func(light bool) {
		t.Helper()
		if s := a.status_line("1/1"); strings.Contains(s, "48;5;7m") != light {
			t.Fatalf("the status line %q is not in the light colors: %v", s, light)
		}
		if c := selected_cells(t, a); c[0] != "xxxxx" {
			t.Fatalf("the selected cells are %q", c)
		}
		var st vt.CellStyle
		a.colors.selection_style(&st)
		if b := shown_background(st); (b == cell_color(a.conf.Select_bg.ColorOrIndex)) != light {
			t.Fatalf("the color of the selection is not light: %v", light)
		}
	}
	// dark, until the terminal tells otherwise
	check(false)
	scheme(loop.LIGHT_COLOR_PREFERENCE)
	check(true)
	// the help has the same colors
	press(t, a, "f1")
	if a.help == nil || a.help.colors != a.colors {
		t.Fatal("the help does not have the colors of the pager")
	}
	scheme(loop.DARK_COLOR_PREFERENCE)
	press(t, a, "q")
	check(false)
}

func TestSourceRestyle(t *testing.T) {
	s := NewSource()
	s.Feed([]byte("a\nb\n"))
	g0, _, _ := s.State()
	s.Restyle([]byte("\x1b[1ma\x1b[m\nb\n"))
	g1, _, _ := s.State()
	if g1 == g0 || !s.SameLines(g0) || !s.SameLines(g1) || source_data(s) != "\x1b[1ma\x1b[m\nb\n" {
		t.Fatalf("restyled: %d %d %q", g0, g1, source_data(s))
	}
	s.Feed([]byte("c\n"))
	if !s.SameLines(g0) {
		t.Fatal("more lines are the lines continued")
	}
	s.Clear()
	if g2, _, _ := s.State(); s.SameLines(g0) || s.SameLines(g1) || !s.SameLines(g2) {
		t.Fatal("the lines are the same after the input started again")
	}
}

func TestRehighlight(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString("package main\n\n")
	for i := range 20 {
		fmt.Fprintf(&b, "func f%d() int { return %d }\n", i, i)
	}
	text := b.String()
	write := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	p0, p1 := write("a.go"), write("b.go")
	a := selection_app(t, text, 40, 5)
	a.input_path, a.name = p0, p0
	a.set_files([]string{p0, p1})
	a.file_opts.highlight = true
	a.colors_known.Store(true)
	command := func(text string) {
		t.Helper()
		press(t, a, ":")
		if err := a.on_text(text, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
		wait_until(t, a, "the file is read", func() bool { return a.input_done.Load() && a.jump == nil })
	}
	typed := func(key, text string) {
		t.Helper()
		press(t, a, key)
		if err := a.on_text(text, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
	}
	// highlighted in the dark colors, until the terminal tells otherwise
	command("e")
	// it is shown as it is, until it is highlighted
	wait_until(t, a, "the file is highlighted", func() bool {
		h := a.highlighted.Load()
		return h != nil && h.styled
	})
	dark := source_data(a.src)
	if dark == text || wcswidth.StripEscapeCodes(dark) != text {
		t.Fatalf("the file is not highlighted: %q", dark)
	}
	// the other file is highlighted again too, though it is not shown
	command("n")
	other := a.files.files[1].doc
	wait_until(t, a, "the other file is highlighted", func() bool {
		h := other.highlighted.Load()
		return h != nil && h.styled
	})
	command("N")
	// where the view is, a mark, the match of a search and the selection
	press(t, a, "j", "j", "j", "m", "a", "j")
	typed("/", "f5")
	wait_until(t, a, "the search is done", func() bool { return a.view.has_current })
	for _, e := range []*loop.MouseEvent{mouse(loop.MOUSE_PRESS, 0, 1), mouse(loop.MOUSE_RELEASE, 4, 1)} {
		if err := a.on_mouse_event(e); err != nil {
			t.Fatal(err)
		}
	}
	top, match, selected := top_line(a), a.view.current, a.selection_text()
	if selected == "" {
		t.Fatal("nothing is selected")
	}
	restyled := func(d *document, from string) {
		t.Helper()
		wait_until(t, a, "the text is highlighted again", func() bool {
			data := source_data(d.src)
			return data != from && wcswidth.StripEscapeCodes(data) == wcswidth.StripEscapeCodes(from)
		})
	}
	if err := a.on_color_scheme_change(loop.LIGHT_COLOR_PREFERENCE); err != nil {
		t.Fatal(err)
	}
	restyled(a.document, dark)
	restyled(other, dark)
	if top_line(a) != top || a.view.current != match || !a.view.has_current || a.selection_text() != selected || len(a.marks) != 1 {
		t.Fatalf("the view is at %d, the match is %v, the selection %q, the marks %v", top_line(a), a.view.current, a.selection_text(), a.marks)
	}
	// the filtered text is filtered again, keeping its lines
	typed("&", "return 1")
	wait_until(t, a, "the text is filtered", func() bool { return a.filter != nil && a.input_done.Load() })
	filtered, lines := source_data(a.src), a.filter.lines
	if len(lines) != 11 {
		t.Fatalf("the lines filtered are %v", lines)
	}
	// before it is highlighted again, which a goroutine does at once
	base := source_data(a.filter.base.src)
	if err := a.on_color_scheme_change(loop.DARK_COLOR_PREFERENCE); err != nil {
		t.Fatal(err)
	}
	restyled(a.filter.base, base)
	restyled(a.document, filtered)
	if a.filter == nil || a.filter.lines == nil || len(a.filter.lines) != 11 || a.message != "" {
		t.Fatalf("the filter is %v, the message %q", a.filter, a.message)
	}
}

func TestResolveColors(t *testing.T) {
	rgb := func(s string) style.RGBA {
		t.Helper()
		c, err := style.ParseColor(s)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	theme := func(fg, bg, yellow string) *terminal_colors {
		tc := &terminal_colors{foreground: rgb(fg), background: rgb(bg), has_foreground: true, has_background: true}
		tc.palette[found_index], tc.has_palette[found_index] = rgb(yellow), true
		return tc
	}
	auto := style.AutoColorOrIndex{IsAuto: true}
	all_auto := color_options{
		match: auto, search_fg: auto, search_bg: auto, current_match_fg: auto, current_match_bg: auto, select_fg: auto, select_bg: auto,
		hint_fg: auto, hint_bg: auto, link: auto, mark: auto, current_mark: auto, scrollbar_handle: auto, scrollbar_track: auto,
		status_fg: auto, status_bg: auto, status_dim_fg: auto, status_dim_bg: auto, status_mode_fg: auto, status_mode_bg: auto,
	}
	yellow := style.ColorOrIndex{IsIndex: true, Index: found_index}

	// a dark theme: the current match is in its yellow, with its background
	// as the text, by reverse video, the other matches in a tint, with its foreground
	tc := theme("#dddddd", "#000000", "#cdcd00")
	c := resolve_colors(all_auto, false, tc)
	if c.current_match != (cell_colors{fg: cell_color(yellow), reverse: true}) || c.status_mode.bg != yellow || c.status_mode.fg.Color != rgb("#000000") {
		t.Fatalf("the current match in a dark theme: %+v", c)
	}
	if tint := rgb("#cdcd00").Mix(rgb("#000000"), tint_dark); c.search != (cell_colors{bg: vt.RGBColor(tint.Red, tint.Green, tint.Blue)}) {
		t.Fatalf("the matches in a dark theme: %+v", c.search)
	}
	if c.mark != yellow || c.current_mark != yellow {
		t.Fatalf("the marks in a dark theme: %+v %+v", c.mark, c.current_mark)
	}
	if c.hint != c.current_match || c.hint.sgr() != "38;5;3;49;7" {
		t.Fatalf("the hints in a dark theme: %+v %q", c.hint, c.hint.sgr())
	}
	// without the selection colors of the terminal, the fallback
	if c.selection.bg != vt.RGBColor(selection_fallback.Red, selection_fallback.Green, selection_fallback.Blue) || c.selection.reverse {
		t.Fatalf("the selection without the colors of the terminal: %+v", c.selection)
	}
	// with them, unless the background looks like matches
	tc.selection_background, tc.has_selection_background = rgb("#44475a"), true
	tc.selection_foreground, tc.has_selection_foreground = rgb("#f8f8f2"), true
	if c = resolve_colors(all_auto, false, tc); c.selection != (cell_colors{fg: vt.RGBColor(0xf8, 0xf8, 0xf2), bg: vt.RGBColor(0x44, 0x47, 0x5a)}) {
		t.Fatalf("the selection colors of the terminal: %+v", c.selection)
	}
	tc.selection_background = rgb("#cfcf05")
	if c = resolve_colors(all_auto, false, tc); c.selection.bg != vt.RGBColor(selection_fallback.Red, selection_fallback.Green, selection_fallback.Blue) {
		t.Fatalf("the selection like the current match: %+v", c.selection)
	}

	// a light theme, whose yellow needs black text
	c = resolve_colors(all_auto, true, theme("#657b83", "#fdf6e3", "#b58900"))
	if c.current_match != (cell_colors{fg: vt.RGBColor(0, 0, 0), bg: cell_color(yellow)}) {
		t.Fatalf("the current match in a light theme: %+v", c.current_match)
	}

	// a grayscale theme, or one whose yellow is its background, has the fallback
	for _, tc := range []*terminal_colors{theme("#b9b9b9", "#101010", "#a0a0a0"), theme("#b9b9b9", "#202000", "#202000")} {
		c = resolve_colors(all_auto, false, tc)
		f := style.ColorOrIndex{Color: found_fallback_dark}
		if c.mark != f || c.current_mark != f || c.current_match.fg != cell_color(f) {
			t.Fatalf("the fallback for matches: %+v", c)
		}
	}

	// colors that are set are used as they are, for the marks too
	o := all_auto
	red, blue := style.ColorOrIndex{Color: rgb("red")}, style.ColorOrIndex{IsIndex: true, Index: 4}
	o.search_bg, o.current_match_fg = style.AutoColorOrIndex{ColorOrIndex: red}, style.AutoColorOrIndex{ColorOrIndex: blue}
	c = resolve_colors(o, false, theme("#dddddd", "#000000", "#cdcd00"))
	shown := func(cc cell_colors) vt.CellColor {
		var st vt.CellStyle
		cc.apply(&st)
		return shown_background(st)
	}
	if shown(c.search) != cell_color(red) || c.mark != red || c.current_match != (cell_colors{fg: cell_color(blue), bg: cell_color(yellow)}) || c.status_mode.fg != blue {
		t.Fatalf("colors that are set: %+v", c)
	}
	// the color of matches that is set, which the other colors of matches
	// follow, as it is, even if it does not stand out, unless they are set
	o = all_auto
	o.match = style.AutoColorOrIndex{ColorOrIndex: blue}
	c = resolve_colors(o, false, theme("#dddddd", "#000000", "#cdcd00"))
	if c.mark != blue || c.current_mark != blue || shown(c.current_match) != cell_color(blue) || shown(c.hint) != cell_color(blue) {
		t.Fatalf("the color of matches that is set: %+v", c)
	}
	o.match = style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{Color: rgb("#808080")}}
	if c = resolve_colors(o, false, theme("#dddddd", "#000000", "#cdcd00")); c.mark.Color != rgb("#808080") {
		t.Fatalf("the gray color of matches that is set: %+v", c.mark)
	}
	o = all_auto
	o.mark, o.current_mark = style.AutoColorOrIndex{ColorOrIndex: red}, style.AutoColorOrIndex{ColorOrIndex: blue}
	o.hint_fg, o.hint_bg = style.AutoColorOrIndex{ColorOrIndex: red}, style.AutoColorOrIndex{ColorOrIndex: blue}
	o.link = style.AutoColorOrIndex{ColorOrIndex: blue}
	c = resolve_colors(o, false, theme("#dddddd", "#000000", "#cdcd00"))
	if c.mark != red || c.current_mark != blue || shown(c.current_match) != cell_color(yellow) || c.link != o.link {
		t.Fatalf("the marks that are set: %+v", c)
	}
	if s := c.hint.sgr(); s != "38;2;255;0;0;48;5;4;27" {
		t.Fatalf("the hints that are set: %q", s)
	}
}

func TestColorsFollowTheTerminal(t *testing.T) {
	a := selection_app(t, "alpha beta\n", 20, 2)
	term := a.term.(*sim_terminal)
	reply := func(payload string) {
		t.Helper()
		if err := a.on_escape_code(loop.OSC, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	before := *a.colors
	// the colors change once all of the replies are in
	reply("4;3;rgb:00/00/ff")
	if *a.colors != before {
		t.Fatal("the colors changed before the last reply")
	}
	reply("4;255;rgb:ee/ee/ee")
	// a blue that the foreground of the terminal is readable on
	if blue := (style.ColorOrIndex{IsIndex: true, Index: found_index}); a.colors.mark != blue || a.colors.current_match != (cell_colors{bg: cell_color(blue)}) || *a.colors == before {
		t.Fatalf("the colors after the replies: %+v", a.colors)
	}
	// they are asked for again when the window is focused
	n := term.color_queries
	if err := a.on_focus_change(false); err != nil || term.color_queries != n {
		t.Fatal("the colors asked for when the window lost focus", err)
	}
	if err := a.on_focus_change(true); err != nil || term.color_queries == n {
		t.Fatal("the colors not asked for when the window is focused", err)
	}
}
