// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/vt"
)

// The colors of cells, whose foreground and background are swapped if
// reverse is set, so that the foreground can be the background of the
// terminal, which has no color of its own in the escape codes
type cell_colors struct {
	fg, bg  vt.CellColor
	reverse bool
}

func (self cell_colors) apply(st *vt.CellStyle) {
	st.Fg, st.Bg = self.fg, self.bg
	st.Attrs.Set_reverse(utils.IfElse[uint8](self.reverse, 1, 0))
}

// The parameters of SGR for the color, after 3 for foregrounds or 4 for backgrounds
func cell_color_sgr(c vt.CellColor) string {
	switch c.Kind() {
	case vt.COLOR_INDEX:
		return fmt.Sprintf("8;5;%d", c.Value())
	case vt.COLOR_RGB:
		r, g, b := c.RGB()
		return fmt.Sprintf("8;2;%d;%d;%d", r, g, b)
	}
	return "9"
}

// The parameters of SGR for the colors, without the final m
func (self cell_colors) sgr() string {
	return "3" + cell_color_sgr(self.fg) + ";4" + cell_color_sgr(self.bg) + utils.IfElse(self.reverse, ";7", ";27")
}

// The colors of the pager, those of the options for the light or dark colors
// of the terminal, with those that are auto derived from the colors of the
// terminal, see resolve_colors(). The styles of the cells read them when the
// rows are drawn, so that they change when the colors of the terminal do.
type pager_colors struct {
	search, current_match, selection cell_colors
	// The colors of the labels of hyperlinks, see hints.go
	hint cell_colors
	// The colors of the marks of the matches on the scrollbar
	mark, current_mark style.ColorOrIndex
	// The colors that are those of kitty.conf when they are auto, which the
	// pager reads, of the underline of the hyperlink under the mouse, see
	// hover_style(), and of the scrollbar, see paint_scrollbar()
	link, scrollbar_handle, scrollbar_track style.AutoColorOrIndex
	// The colors of the segments of the status line, of the mode of cursor
	// mode, of the name of the text and of the position in it and the key of
	// the help, see status_line()
	status_mode, status_name, status_dim status_colors
	// The background of the terminal, which the segments fade into, with the
	// fade of status_style
	status_background style.RGBA
	// The colors of the bold and underlined text of man pages, the default
	// color if they are auto, see man_text_style()
	man_bold, man_underline vt.CellColor
}

// The colors of a segment of the status line, with the color its background
// is drawn in, which the fade of status_style is mixed from
type status_colors struct {
	fg, bg style.ColorOrIndex
	bg_rgb style.RGBA
}

// The options of the colors, for the light or dark colors of the terminal
type color_options struct {
	match                              style.AutoColorOrIndex
	search_fg, search_bg               style.AutoColorOrIndex
	current_match_fg, current_match_bg style.AutoColorOrIndex
	select_fg, select_bg               style.AutoColorOrIndex
	hint_fg, hint_bg                   style.AutoColorOrIndex
	link                               style.AutoColorOrIndex
	mark, current_mark                 style.AutoColorOrIndex
	scrollbar_handle, scrollbar_track  style.AutoColorOrIndex
	status_fg, status_bg               style.AutoColorOrIndex
	status_dim_fg, status_dim_bg       style.AutoColorOrIndex
	status_mode_fg, status_mode_bg     style.AutoColorOrIndex
	man_bold, man_underline            style.AutoColorOrIndex
}

func color_options_for(c *Config, light bool) color_options {
	if light {
		return color_options{
			c.Match_color, c.Search_fg, c.Search_bg, c.Current_match_fg, c.Current_match_bg, c.Select_fg, c.Select_bg,
			c.Hint_fg, c.Hint_bg, c.Link_color, c.Scrollbar_mark_color, c.Scrollbar_current_mark_color,
			c.Scrollbar_handle_color, c.Scrollbar_track_color,
			c.Status_fg, c.Status_bg, c.Status_dim_fg, c.Status_dim_bg, c.Status_mode_fg, c.Status_mode_bg,
			c.Man_bold_color, c.Man_underline_color,
		}
	}
	return color_options{
		c.Dark_match_color, c.Dark_search_fg, c.Dark_search_bg, c.Dark_current_match_fg, c.Dark_current_match_bg, c.Dark_select_fg, c.Dark_select_bg,
		c.Dark_hint_fg, c.Dark_hint_bg, c.Dark_link_color, c.Dark_scrollbar_mark_color, c.Dark_scrollbar_current_mark_color,
		c.Dark_scrollbar_handle_color, c.Dark_scrollbar_track_color,
		c.Dark_status_fg, c.Dark_status_bg, c.Dark_status_dim_fg, c.Dark_status_dim_bg, c.Dark_status_mode_fg, c.Dark_status_mode_bg,
		c.Dark_man_bold_color, c.Dark_man_underline_color,
	}
}

// The automatic colors, see the colors options in main.py
const (
	// The index of the color of the palette of matches, the yellow of themes
	found_index = 3
	// How different from the background, in OKLab, and how much of a color,
	// as chroma, the color of matches must be, or the fallback is used
	min_found_difference, min_found_chroma = 0.15, 0.05
	// How much of the color of matches is in the tint of the background of
	// the other matches, for dark and light colors of the terminal
	tint_dark, tint_light = 0.3, 0.45
	// How different from the colors of matches, in OKLab, the selection
	// background of the terminal must be, or the fallback is used
	min_selection_difference = 0.05
	// The contrast of text with its background, as in WCAG 2, an automatic
	// foreground has, if any of those it can be does
	min_text_contrast = 4.5
	// The index of the color of the palette of the name in the status line,
	// the blue of themes, which must stand out as much as the color of matches
	status_index = 4
	// How much of the foreground of the terminal is in the background of the
	// dim segments of the status line, for dark and light colors of the terminal
	status_dim_dark, status_dim_light = 0.3, 0.16
)

var (
	found_fallback_dark  = style.RGBA{Red: 0xf9, Green: 0xd7, Blue: 0x1c}
	found_fallback_light = style.RGBA{Red: 0xa8, Green: 0x74}
	selection_fallback   = style.RGBA{Red: 0x2c, Green: 0x59, Blue: 0x9c}
	status_fallback      = style.RGBA{Red: 0x3a, Green: 0x6a, Blue: 0xad}
	black, white         = style.RGBA{}, style.RGBA{Red: 0xff, Green: 0xff, Blue: 0xff}
)

// What an automatic foreground can be
type text_color_kind uint8

const (
	text_foreground text_color_kind = iota // the foreground of the terminal
	text_background                        // the background of the terminal, by reverse video
	text_rgb                               // the color
)

type text_color struct {
	kind  text_color_kind
	color style.RGBA
}

func cell_color(c style.ColorOrIndex) vt.CellColor {
	if c.IsIndex {
		return vt.IndexColor(c.Index)
	}
	return vt.RGBColor(c.Color.Red, c.Color.Green, c.Color.Blue)
}

// The colors of text of the option on the background, an automatic
// foreground being the first of the candidates that is readable on it, or
// the most readable, if none is, and the color of the foreground
func (self *terminal_colors) text_on(fg style.AutoColorOrIndex, bg style.ColorOrIndex, candidates []text_color) (cell_colors, style.ColorOrIndex) {
	bgc := cell_color(bg)
	if !fg.IsAuto {
		return cell_colors{fg: cell_color(fg.ColorOrIndex), bg: bgc}, fg.ColorOrIndex
	}
	bg_rgb := self.rgb(bg)
	best, best_contrast := candidates[0], 0.0
	for _, c := range candidates {
		if contrast := c.color.Contrast(bg_rgb); contrast >= min_text_contrast {
			best = c
			break
		} else if contrast > best_contrast {
			best, best_contrast = c, contrast
		}
	}
	text := style.ColorOrIndex{Color: best.color}
	switch best.kind {
	case text_foreground:
		return cell_colors{bg: bgc}, text
	case text_background:
		return cell_colors{fg: bgc, reverse: true}, text
	}
	return cell_colors{fg: cell_color(text), bg: bgc}, text
}

// The colors of the pager for the options, those that are auto derived from
// the colors of the terminal, see the colors options in main.py. Those that
// are colors of the palette, or the foreground or background of the terminal,
// are drawn by the terminal in the colors it has, so they change with them.
func resolve_colors(o color_options, light bool, tc *terminal_colors) (ans pager_colors) {
	fg, bg := tc.default_colors(light)
	// the color of matches, the yellow of the palette, unless it does not stand out
	found := utils.IfElse(o.match.IsAuto, style.ColorOrIndex{IsIndex: true, Index: found_index}, o.match.ColorOrIndex)
	found_rgb := tc.rgb(found)
	if o.match.IsAuto && (found_rgb.DeltaE(bg) < min_found_difference || found_rgb.Chroma() < min_found_chroma) {
		found_rgb = utils.IfElse(light, found_fallback_light, found_fallback_dark)
		found = style.ColorOrIndex{Color: found_rgb}
	}
	tint := found_rgb.Mix(bg, utils.IfElse(light, tint_light, tint_dark))
	background := func(c style.AutoColorOrIndex, auto style.ColorOrIndex) style.ColorOrIndex {
		return utils.IfElse(c.IsAuto, auto, c.ColorOrIndex)
	}
	search_bg := background(o.search_bg, style.ColorOrIndex{Color: tint})
	current_bg := background(o.current_match_bg, found)
	text := []text_color{{text_foreground, fg}, {text_background, bg}, {text_rgb, black}, {text_rgb, white}}
	ans.search, _ = tc.text_on(o.search_fg, search_bg, text)
	var current_text style.ColorOrIndex
	ans.current_match, current_text = tc.text_on(o.current_match_fg, current_bg, text)
	ans.mark = background(o.mark, background(o.search_bg, found))
	ans.current_mark = background(o.current_mark, current_bg)
	ans.hint, _ = tc.text_on(o.hint_fg, background(o.hint_bg, found), text)
	ans.link, ans.scrollbar_handle, ans.scrollbar_track = o.link, o.scrollbar_handle, o.scrollbar_track

	// the selection colors of the terminal, unless they look like matches
	select_bg := style.ColorOrIndex{Color: selection_fallback}
	select_text := text
	if sb := tc.selection_background; tc.has_selection_background && sb.DeltaE(found_rgb) >= min_selection_difference && sb.DeltaE(tint) >= min_selection_difference {
		select_bg = style.ColorOrIndex{Color: sb}
		if tc.has_selection_foreground {
			select_text = append([]text_color{{text_rgb, tc.selection_foreground}}, text...)
		}
	}
	ans.selection, _ = tc.text_on(o.select_fg, background(o.select_bg, select_bg), select_text)

	// the status line, which is not drawn in reverse video, so an automatic
	// foreground that is the foreground or background of the terminal is
	// drawn as its color
	status_text := []text_color{{text_rgb, fg}, {text_rgb, bg}, {text_rgb, black}, {text_rgb, white}}
	status := func(fg, bg style.AutoColorOrIndex, auto_bg style.ColorOrIndex) status_colors {
		b := background(bg, auto_bg)
		_, f := tc.text_on(fg, b, status_text)
		return status_colors{fg: f, bg: b, bg_rgb: tc.rgb(b)}
	}
	// the colors of a tab of the tab bar of kitty, if it reported them, for
	// the colors that are both auto, so that they are those of the tab
	tab := func(fg, bg style.AutoColorOrIndex, which_fg, which_bg kitty_color) (status_colors, bool) {
		tfg, has_fg := tc.kitty_color(which_fg)
		tbg, has_bg := tc.kitty_color(which_bg)
		if !fg.IsAuto || !bg.IsAuto || !has_fg || !has_bg {
			return status_colors{}, false
		}
		return status_colors{fg: style.ColorOrIndex{Color: tfg}, bg: style.ColorOrIndex{Color: tbg}, bg_rgb: tbg}, true
	}
	mode_fg := o.status_mode_fg
	if mode_fg.IsAuto && o.status_mode_bg.IsAuto {
		// the colors of the current match, as they are
		mode_fg = style.AutoColorOrIndex{ColorOrIndex: current_text}
	}
	ans.status_mode = status(mode_fg, o.status_mode_bg, current_bg)
	// the colors of the active tab of kitty, or the blue of the palette,
	// unless it does not stand out
	var ok bool
	if ans.status_name, ok = tab(o.status_fg, o.status_bg, kitty_active_tab_foreground, kitty_active_tab_background); !ok {
		name_bg := style.ColorOrIndex{IsIndex: true, Index: status_index}
		if n := tc.rgb(name_bg); n.DeltaE(bg) < min_found_difference || n.Chroma() < min_found_chroma {
			name_bg = style.ColorOrIndex{Color: status_fallback}
		}
		ans.status_name = status(o.status_fg, o.status_bg, name_bg)
	}
	// the colors of the inactive tabs of kitty, or a shade of the background
	if ans.status_dim, ok = tab(o.status_dim_fg, o.status_dim_bg, kitty_inactive_tab_foreground, kitty_inactive_tab_background); !ok {
		ans.status_dim = status(o.status_dim_fg, o.status_dim_bg, style.ColorOrIndex{Color: fg.Mix(bg, utils.IfElse(light, status_dim_light, status_dim_dark))})
	}
	ans.status_background = bg
	if !o.man_bold.IsAuto {
		ans.man_bold = cell_color(o.man_bold.ColorOrIndex)
	}
	if !o.man_underline.IsAuto {
		ans.man_underline = cell_color(o.man_underline.ColorOrIndex)
	}
	return
}

func (self *pager_colors) selection_style(st *vt.CellStyle)     { self.selection.apply(st) }
func (self *pager_colors) match_style(st *vt.CellStyle)         { self.search.apply(st) }
func (self *pager_colors) current_match_style(st *vt.CellStyle) { self.current_match.apply(st) }

// Whether man pages have colors, see man_text_style()
func (self *pager_colors) has_man_colors() bool {
	return self.man_bold.Kind() != vt.COLOR_DEFAULT || self.man_underline.Kind() != vt.COLOR_DEFAULT
}

// The style of the cells of man pages, the bold and underlined text that has
// no color of its own being in the colors of man_bold_color and
// man_underline_color, the latter for text that is both, as with the
// LESS_TERMCAP_md and LESS_TERMCAP_us of less
func (self *pager_colors) man_text_style(st *vt.CellStyle) {
	if st.Fg.Kind() != vt.COLOR_DEFAULT {
		return
	}
	switch {
	case st.Attrs.Decoration() != 0 && self.man_underline.Kind() != vt.COLOR_DEFAULT:
		st.Fg = self.man_underline
	case st.Attrs.Bold() != 0 && self.man_bold.Kind() != vt.COLOR_DEFAULT:
		st.Fg = self.man_bold
	}
}

// The colors of the pager for the colors of the terminal, light if light is set
func (self *app) colors_for(light bool) pager_colors {
	return resolve_colors(color_options_for(self.conf, light), light, self.scrollbar.colors)
}

// Use the colors for the colors of the terminal as they are now, drawing all
// of the screen again, and the help, if they changed, returning whether they did
func (self *app) update_colors() bool {
	c := self.colors_for(self.light.Load())
	if c == *self.colors {
		return false
	}
	*self.colors = c
	self.redraw_all()
	if self.help != nil {
		// which has the same colors
		self.help.redraw_all()
	}
	return true
}

// Use the colors for the colors of the terminal, which it tells of when it
// replies to the query of its capabilities, and when they change, see
// loop.ColorSchemeChangeNotifications
func (self *app) on_color_scheme_change(cp loop.ColorPreference) error {
	// the colors the pager derives from those of the terminal, which changed,
	// are updated when it replies, see on_escape_code()
	self.term.write(query_terminal_colors())
	light := cp == loop.LIGHT_COLOR_PREFERENCE
	if self.light.Swap(light) != light {
		// the text is shown in the colors it has until it is highlighted again
		self.rehighlight_all()
	}
	if !self.update_colors() {
		return nil
	}
	return self.draw()
}

// The colors of the terminal, and the options of kitty.conf, can have changed
// while the window was not focused, as by changing the theme, which, unlike
// switching between light and dark colors, the terminal does not tell of, so
// they are asked for, and read, again
func (self *app) on_focus_change(focused bool) error {
	if !focused {
		return nil
	}
	self.term.write(query_terminal_colors())
	return self.reload_kitty_options()
}
