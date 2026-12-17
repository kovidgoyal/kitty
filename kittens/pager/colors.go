// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/vt"
)

// The colors of the pager, those of the options for the light or dark colors
// of the terminal. The styles of the cells read them when the rows are drawn,
// so that they change when the colors of the terminal do.
type pager_colors struct {
	search_fg, search_bg               style.ColorOrIndex
	current_match_fg, current_match_bg style.ColorOrIndex
	select_fg, select_bg               style.ColorOrIndex
	status_fg, status_bg               style.ColorOrIndex
	status_dim_fg, status_dim_bg       style.ColorOrIndex
}

func colors_for(c *Config, light bool) pager_colors {
	if light {
		return pager_colors{
			c.Search_fg, c.Search_bg, c.Current_match_fg, c.Current_match_bg, c.Select_fg, c.Select_bg,
			c.Status_fg, c.Status_bg, c.Status_dim_fg, c.Status_dim_bg,
		}
	}
	return pager_colors{
		c.Dark_search_fg, c.Dark_search_bg, c.Dark_current_match_fg, c.Dark_current_match_bg, c.Dark_select_fg, c.Dark_select_bg,
		c.Dark_status_fg, c.Dark_status_bg, c.Dark_status_dim_fg, c.Dark_status_dim_bg,
	}
}

func cell_color(c style.ColorOrIndex) vt.CellColor {
	if c.IsIndex {
		return vt.IndexColor(c.Index)
	}
	return vt.RGBColor(c.Color.Red, c.Color.Green, c.Color.Blue)
}

func (self *pager_colors) selection_style(st *vt.CellStyle) {
	st.Fg, st.Bg = cell_color(self.select_fg), cell_color(self.select_bg)
}

func (self *pager_colors) match_style(st *vt.CellStyle) {
	st.Fg, st.Bg = cell_color(self.search_fg), cell_color(self.search_bg)
}

func (self *pager_colors) current_match_style(st *vt.CellStyle) {
	st.Fg, st.Bg = cell_color(self.current_match_fg), cell_color(self.current_match_bg)
}

// Use the colors for the colors of the terminal, which it tells of when it
// replies to the query of its capabilities, and when they change, see
// loop.ColorSchemeChangeNotifications
func (self *app) on_color_scheme_change(cp loop.ColorPreference) error {
	if self.scrollbar.opts != nil {
		// the colors of the scrollbar can be those of the terminal, which changed
		self.term.write(query_terminal_colors())
	}
	light := cp == loop.LIGHT_COLOR_PREFERENCE
	if self.light.Swap(light) != light {
		// the text is shown in the colors it has until it is highlighted again
		self.rehighlight_all()
	}
	c := colors_for(self.conf, light)
	if c == *self.colors {
		return nil
	}
	*self.colors = c
	self.redraw_all()
	if self.help != nil {
		// which has the same colors
		self.help.redraw_all()
	}
	return self.draw()
}
