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
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

func TestColorSchemeChange(t *testing.T) {
	a := selection_app(t, "alpha beta\n", 20, 2)
	// the light colors are a color of the palette
	a.conf.Select_bg = style.ColorOrIndex{IsIndex: true, Index: 4}
	a.conf.Status_dim_bg = style.ColorOrIndex{IsIndex: true, Index: 7}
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
		if b := cell_color(a.colors.select_bg); (b == cell_color(a.conf.Select_bg)) != light {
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
	other := a.files.docs[1]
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
