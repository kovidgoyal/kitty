// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/style"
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
