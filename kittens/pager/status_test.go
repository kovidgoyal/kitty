// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/style"
)

func TestStatusStyleOptions(t *testing.T) {
	for val, expected := range map[string]string{
		`" ┇"`: " ┇", `'|'`: "|", `""`: "", `|`: "|", ``: " ┇", `"  "`: "\u00a0\u00a0", ` `: "\u00a0",
	} {
		if s := parse_status_separator(val); s != expected {
			t.Fatalf("the separator %q is %q, not %q", val, s, expected)
		}
	}
	conf := NewConfig()
	st, err := status_style_for(conf)
	if err != nil || len(st.fade) != 4 || st.fade[0] != 0.25 || st.fade[3] != 1 || st.separator != " ┇" || st.symbols != powerline_symbols[Status_powerline_style_angled] {
		t.Fatalf("the default style: %+v %v", st, err)
	}
	for _, bad := range []string{"0.5 x", "1.5", "-1"} {
		conf.Status_fade = bad
		if _, err := status_style_for(conf); err == nil {
			t.Fatalf("the fade %q is not an error", bad)
		}
	}
	conf.Status_fade = ""
	if st, err = status_style_for(conf); err != nil || len(st.fade) != 0 {
		t.Fatalf("no fade: %+v %v", st, err)
	}
}

func TestStatusStyles(t *testing.T) {
	a := selection_app(t, "x\n", 40, 2)
	a.name = "name"
	set := func(kind Status_style_Choice_Type, powerline Status_powerline_style_Choice_Type) {
		a.conf.Status_style, a.conf.Status_powerline_style = kind, powerline
		var err error
		if a.status_style, err = status_style_for(a.conf); err != nil {
			t.Fatal(err)
		}
	}
	check := func(expected string) {
		t.Helper()
		s := a.status_text("50%")
		if s != expected {
			t.Fatalf("the status line is %q, not %q", s, expected)
		}
		if w := len([]rune(s)); w != 40 {
			t.Fatalf("the status line %q is %d wide", s, w)
		}
	}
	fill := func(left, right string) string {
		return left + strings.Repeat(" ", 40-len([]rune(left))-len([]rune(right))) + right
	}
	set(Status_style_powerline, Status_powerline_style_round)
	check(fill(" name \ue0b4 50% \ue0b4", "\ue0b6 F1 help "))
	set(Status_style_powerline, Status_powerline_style_slanted)
	check(fill(" name \ue0bc 50% \ue0bc", "\ue0ba F1 help "))
	set(Status_style_slant, Status_powerline_style_angled)
	check(fill("\ue0be name \ue0bc\ue0be 50% \ue0bc", "\ue0be F1 help \ue0bc"))
	set(Status_style_separator, Status_powerline_style_angled)
	check(fill(" name  ┇ 50% ", " F1 help "))
	set(Status_style_fade, Status_powerline_style_angled)
	check(fill("    name        50%    ", "    F1 help    "))

	// the cells of the fade are the color of the segment mixed into the
	// background of the terminal
	c := a.colors
	c.status_name = status_colors{fg: style.ColorOrIndex{IsIndex: true, Index: 15}, bg: style.ColorOrIndex{IsIndex: true, Index: 4}, bg_rgb: style.RGBA{Blue: 200}}
	c.status_background = style.RGBA{Red: 100}
	line := a.status_line("")
	for _, expected := range []string{"48;2;75;0;50m ", "48;2;50;0;100m ", "48;2;25;0;150m ", "48;2;0;0;200m ", "38;5;15;48;5;4mname"} {
		if !strings.Contains(line, expected) {
			t.Fatalf("the status line %q does not have %q", line, expected)
		}
	}
	// the mode is a segment too
	a.visual = &visual_state{}
	set(Status_style_separator, Status_powerline_style_angled)
	if s := a.status_text(""); !strings.HasPrefix(s, " CURSOR  ┇ name ") {
		t.Fatalf("the status line %q", s)
	}
}

func TestStatusColors(t *testing.T) {
	auto := style.AutoColorOrIndex{IsAuto: true}
	o := color_options{
		match: auto, search_fg: auto, search_bg: auto, current_match_fg: auto, current_match_bg: auto, select_fg: auto, select_bg: auto,
		hint_fg: auto, hint_bg: auto, link: auto, mark: auto, current_mark: auto, scrollbar_handle: auto, scrollbar_track: auto,
		status_fg: auto, status_bg: auto, status_dim_fg: auto, status_dim_bg: auto, status_mode_fg: auto, status_mode_bg: auto,
	}
	theme := func(fg, bg, blue style.RGBA) *terminal_colors {
		tc := &terminal_colors{foreground: fg, background: bg, has_foreground: true, has_background: true}
		tc.palette[status_index], tc.has_palette[status_index] = blue, true
		return tc
	}
	light_fg, light_bg := style.RGBA{Red: 0x38, Green: 0x3a, Blue: 0x42}, style.RGBA{Red: 0xfa, Green: 0xfa, Blue: 0xfa}
	dark_fg, dark_bg := style.RGBA{Red: 0xdd, Green: 0xdd, Blue: 0xdd}, style.RGBA{Red: 0x1e, Green: 0x1e, Blue: 0x2e}
	blue_index := style.ColorOrIndex{IsIndex: true, Index: status_index}

	// the blue of the palette, with readable text, the dim segments a shade
	// of the background, following light and dark themes
	for _, light := range []bool{true, false} {
		fg, bg := utils.IfElse(light, light_fg, dark_fg), utils.IfElse(light, light_bg, dark_bg)
		blue := utils.IfElse(light, style.RGBA{Red: 0x40, Green: 0x78, Blue: 0xf2}, style.RGBA{Red: 0x89, Green: 0xb4, Blue: 0xfa})
		c := resolve_colors(o, light, theme(fg, bg, blue))
		if c.status_name.bg != blue_index || c.status_name.bg_rgb != blue || c.status_background != bg {
			t.Fatalf("the name in a theme that is light: %v: %+v", light, c.status_name)
		}
		if c.status_name.fg.Color.Contrast(blue) < 3 {
			t.Fatalf("the name is not readable in a theme that is light: %v: %+v", light, c.status_name)
		}
		dim := fg.Mix(bg, utils.IfElse(light, status_dim_light, status_dim_dark))
		if c.status_dim.bg.Color != dim || c.status_dim.fg.Color != fg {
			t.Fatalf("the dim segments in a theme that is light: %v: %+v", light, c.status_dim)
		}
		// the mode, in the colors of the current match
		if c.status_mode.bg != (style.ColorOrIndex{IsIndex: true, Index: found_index}) {
			t.Fatalf("the mode: %+v", c.status_mode)
		}
	}
	// a grayscale theme has the fallback
	if c := resolve_colors(o, false, theme(dark_fg, dark_bg, style.RGBA{Red: 0x80, Green: 0x80, Blue: 0x80})); c.status_name.bg.Color != status_fallback {
		t.Fatalf("the name in a grayscale theme: %+v", c.status_name)
	}
	// colors that are set are used as they are, a foreground that is auto
	// being readable on a background that is set
	red := style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{Color: style.RGBA{Red: 0xff}}}
	yellow := style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{Color: style.RGBA{Red: 0xff, Green: 0xff}}}
	set := o
	set.status_fg, set.status_dim_bg, set.status_mode_bg = red, yellow, yellow
	c := resolve_colors(set, false, theme(dark_fg, dark_bg, style.RGBA{Blue: 0xff}))
	if c.status_name.fg != red.ColorOrIndex || c.status_name.bg != blue_index || c.status_dim.bg != yellow.ColorOrIndex || c.status_dim.fg.Color != dark_bg {
		t.Fatalf("the colors that are set: %+v %+v", c.status_name, c.status_dim)
	}
	if c.status_mode.bg != yellow.ColorOrIndex || c.status_mode.fg.Color != dark_bg {
		t.Fatalf("the mode with a background that is set: %+v", c.status_mode)
	}

	// the colors of the tabs of kitty, when it reports them, for colors that
	// are both auto, the others as before
	tc := theme(dark_fg, dark_bg, style.RGBA{Blue: 0xff})
	tab_colors := map[kitty_color]style.RGBA{
		kitty_active_tab_foreground: {Red: 1}, kitty_active_tab_background: {Red: 2},
		kitty_inactive_tab_foreground: {Red: 3}, kitty_inactive_tab_background: {Red: 4},
	}
	for k, v := range tab_colors {
		tc.kitty_colors[k], tc.has_kitty_colors[k] = v, true
	}
	tab := func(fg, bg kitty_color) status_colors {
		return status_colors{fg: style.ColorOrIndex{Color: tab_colors[fg]}, bg: style.ColorOrIndex{Color: tab_colors[bg]}, bg_rgb: tab_colors[bg]}
	}
	c = resolve_colors(o, false, tc)
	if c.status_name != tab(kitty_active_tab_foreground, kitty_active_tab_background) || c.status_dim != tab(kitty_inactive_tab_foreground, kitty_inactive_tab_background) {
		t.Fatalf("the colors of the tabs: %+v %+v", c.status_name, c.status_dim)
	}
	if c = resolve_colors(set, false, tc); c.status_name.fg != red.ColorOrIndex || c.status_name.bg != blue_index || c.status_dim.bg != yellow.ColorOrIndex {
		t.Fatalf("the colors that are set, with the colors of the tabs: %+v %+v", c.status_name, c.status_dim)
	}
	// kitty reports a color as empty if it does not have it
	tc.has_kitty_colors[kitty_active_tab_background] = false
	if c = resolve_colors(o, false, tc); c.status_name.bg != blue_index {
		t.Fatalf("the name without the background of the active tab: %+v", c.status_name)
	}
}

// The names of files, and errors with them, are not trusted
func TestStatusLineIsSanitized(t *testing.T) {
	const evil = "a\x1b]2;x\x07\x1b[2Jb\nc\u009b31m"
	a := selection_app(t, "x\n", 200, 5)
	a.name, a.message = evil, evil
	got := a.status_line("")
	if strings.Contains(got, "\x1b]") || strings.Contains(got, "\x1b[2J") || strings.ContainsAny(got, "\x07\n\u009b") || strings.Count(got, "a␛]2;x␇␛[2Jb␤c�31m") != 2 {
		t.Fatalf("the status line is: %q", got)
	}
}
