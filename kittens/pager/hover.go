// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// How hyperlinks are shown when the mouse is over them, as kitty does, by
// the underline_hyperlinks, url_style and url_color options of kitty.conf
type hover_options struct {
	// Whether the hyperlink the mouse is over is underlined by the pager.
	// kitty itself underlines the hyperlinks the pager writes when
	// underline_hyperlinks is always, as it does all hyperlinks.
	underline bool
	// The decoration of the underline, as for SGR 4, and its color
	decoration uint8
	color      vt.CellColor
}

// The decorations of url_style, as in kitty/options/utils.py
var url_styles = map[string]uint8{"none": 0, "single": 1, "straight": 1, "double": 2, "curly": 3, "dotted": 4, "dashed": 5}

func default_hover_options() hover_options {
	return hover_options{underline: true, decoration: url_styles["curly"], color: vt.RGBColor(0x00, 0x87, 0xbd)}
}

func (self *hover_options) parse(key, val string) error {
	val = strings.TrimSpace(val)
	switch key {
	case "underline_hyperlinks":
		switch strings.ToLower(val) {
		case "hover":
			self.underline = true
		case "always", "never":
			self.underline = false
		default:
			return fmt.Errorf("not a valid value for underline_hyperlinks: %#v", val)
		}
	case "url_style":
		// kitty uses curly for values it does not know, and is case sensitive
		d, ok := url_styles[val]
		if !ok {
			d = url_styles["curly"]
		}
		self.decoration = d
	case "url_color":
		c, err := style.ParseColor(val)
		if err != nil {
			return fmt.Errorf("not a valid value for url_color: %#v", val)
		}
		self.color = vt.RGBColor(c.Red, c.Green, c.Blue)
	}
	return nil
}

// The options of kitty.conf for showing the hyperlink the mouse is over, the
// options that are not valid have the defaults, as in kitty
func hover_options_for(read_kitty_config func(func(key, val string) error) error) (hover_options, error) {
	ans := default_hover_options()
	var errs []error
	if err := read_kitty_config(func(key, val string) error {
		if err := ans.parse(key, val); err != nil {
			errs = append(errs, err)
		}
		return nil
	}); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	if ans.decoration == 0 {
		ans.underline = false
	}
	return ans, errors.Join(errs...)
}

// Whether hyperlinks are opened by a click with no modifiers, as kitty shows
// the hyperlink the mouse is over only when a click there opens it
func links_clickable(actions []*config.MouseAction) bool {
	return slices.ContainsFunc(actions, func(ac *config.MouseAction) bool {
		return ac.Name == "mouse_handle_click" && ac.Mods == 0 && slices.Contains(strings.Fields(ac.Args), "link")
	})
}

// The hyperlink the mouse is over, see set_hover()
type hover_state struct {
	// Whether the hyperlinks the mouse is over are shown, by the pointer
	// shape, and how they are underlined, nil if they are not
	opts *hover_options
	// The cell the mouse is over, in the columns of the window of the
	// terminal, including those of the line numbers, -1 if it is not over the
	// rows of the view
	x, y int
}

// The pointer shapes the pager shows, of which the terminal is told of only
// the one with the highest priority, so that it pushes and pops only one
type pointer_state struct {
	// The shape over the scrollbar, if over_scrollbar is set, otherwise
	// that over a hyperlink, if over_link is set
	scrollbar                 loop.PointerShape
	over_scrollbar, over_link bool
	// The shape pushed, if any
	shown  loop.PointerShape
	pushed bool
}

// Tell the terminal of the pointer shape the pager wants, see pointer_state
func (self *app) update_pointer() {
	p := &self.pointer
	shape, set := p.scrollbar, true
	switch {
	case p.over_scrollbar:
	case p.over_link:
		shape = loop.POINTER_POINTER
	default:
		set = false
	}
	if p.pushed && (!set || p.shown != shape) {
		self.term.pop_pointer_shape()
		p.pushed = false
	}
	if set && !p.pushed {
		self.term.push_pointer_shape(shape)
		p.shown, p.pushed = shape, true
	}
}

// The style of the cells of the hyperlink the mouse is over, nil if they are
// not changed by the pager
// The color of the underline of hyperlinks, that of pager.conf, or that kitty
// reported, which can have changed since kitty.conf was read, or that of
// kitty.conf, looked up when the cells are drawn, so it is the current one
func (self *app) link_color(opts *hover_options) vt.CellColor {
	if c := self.colors.link; !c.IsAuto {
		return cell_color(c.ColorOrIndex)
	}
	if c, ok := self.scrollbar.colors.kitty_color(kitty_url_color); ok {
		return vt.RGBColor(c.Red, c.Green, c.Blue)
	}
	return opts.color
}

func (self *app) hover_style() func(*vt.CellStyle) {
	opts := self.hover.opts
	if opts == nil || !opts.underline {
		return nil
	}
	return func(st *vt.CellStyle) {
		st.Attrs.Set_decoration(opts.decoration)
		st.Decoration_fg = self.link_color(opts)
	}
}

// The cell the mouse is over, in the columns of the view, -1, -1 if it is
// not over the rows of the view, or is over the line numbers
func (self *app) hover_cell() (x, y int) {
	h := &self.hover
	if x = h.x - self.gutter; h.opts == nil || x < 0 || h.y < 0 {
		return -1, -1
	}
	return x, h.y
}

// Tell the view of the cell the mouse is over, before rendering it
func (self *app) sync_hover() {
	x, y := self.hover_cell()
	self.view.SetHover(x, y, self.hover_style())
}

// The id of the hyperlink the mouse is over in the frame, 0 if none
func (self *app) hovered_link(f *Frame) uint16 {
	x, y := self.hover_cell()
	if y < 0 || y >= len(f.Info) {
		return 0
	}
	for _, l := range f.Info[y].links {
		if int(l.first) <= x && x <= int(l.last) {
			return l.id
		}
	}
	return 0
}

// The rows of the frame that have the hyperlink with the id, underlined when
// the mouse is over it, none if it is not underlined by the pager
func (self *app) rows_with_link(f *Frame, id uint16) (ans []int) {
	if id == 0 || self.hover_style() == nil {
		return nil
	}
	for y, ri := range f.Info {
		if slices.ContainsFunc(ri.links, func(l row_link) bool { return l.id == id }) {
			ans = append(ans, y)
		}
	}
	return
}

// Set the cell the mouse is over, in the rows of the view and the columns of
// the window of the terminal, -1 if it is not over them, showing the hyperlink
// there, if any, drawing the rows again if it is another hyperlink
func (self *app) set_hover(x, y int) error {
	h := &self.hover
	if h.opts == nil {
		return nil
	}
	if x < 0 || y < 0 {
		x, y = -1, -1
	}
	if x == h.x && y == h.y {
		return nil
	}
	prev := self.hovered_link(&self.frame)
	h.x, h.y = x, y
	self.sync_hover()
	link := self.hovered_link(&self.frame)
	self.pointer.over_link = link != 0
	self.update_pointer()
	if link != prev && self.hover_style() != nil {
		return self.draw()
	}
	return nil
}

// Forget where the mouse is, as when it leaves the window, without drawing the
// rows again, which is done by the caller
func (self *app) forget_hover() {
	self.hover.x, self.hover.y = -1, -1
	self.sync_hover()
	self.pointer.over_link = false
	self.update_pointer()
}

// Called with each frame shown, as the hyperlink the mouse is over can be
// another one after the rows shown changed
func (self *app) frame_shown() {
	if self.hover.opts != nil {
		self.pointer.over_link = self.hovered_link(&self.frame) != 0
		self.update_pointer()
	}
}
