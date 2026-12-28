// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"strconv"
	"strings"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/style"
	"github.com/kovidgoyal/kitty/tools/vt"
)

// The scrollbar, which looks and behaves like the scrollbar of kitty windows,
// see draw_scrollbar() in kitty/shaders.c and handle_scrollbar_mouse() in
// kitty/mouse.c, with the options of kitty.conf. It is drawn with the
// graphics protocol over the right edge of the rows, as images of the exact
// size in pixels: the handle, and the track in three parts, its top and bottom
// and its middle, which is placed once in each row between them. The images
// are placed relative to an image of a transparent pixel in the status line,
// which is outside the smooth scroll region, so that they do not move with
// the region, as the images placed relative to another move with the region
// of the image at the root of their chain of parents, see
// docs/smooth-scrolling-protocol.rst. The position of the handle is that of
// the percentage shown in the status line, see View.Render(), by rows, once
// they are counted, see rows.go, and by lines until then.

// When the scrollbar is shown, as the scrollbar option of kitty.conf
type scrollbar_visibility int

const (
	scrollbar_scrolled scrollbar_visibility = iota
	scrollbar_always
	scrollbar_never
	scrollbar_hovered
	scrollbar_scrolled_and_hovered
	scrollbar_scrolled_or_hovered
)

var scrollbar_visibilities = map[string]scrollbar_visibility{
	"scrolled": scrollbar_scrolled, "always": scrollbar_always, "never": scrollbar_never, "hovered": scrollbar_hovered,
	"scrolled-and-hovered": scrollbar_scrolled_and_hovered, "scrolled-or-hovered": scrollbar_scrolled_or_hovered,
}

// A color of the scrollbar, as the scrollbar_*_color options of kitty.conf
type scrollbar_color struct {
	kind scrollbar_color_kind
	// for scrollbar_color_rgb
	rgb style.RGBA
}

type scrollbar_color_kind int

const (
	scrollbar_color_foreground scrollbar_color_kind = iota
	scrollbar_color_selection_background
	scrollbar_color_rgb
)

// The options of the scrollbar, those of kitty.conf, with the sizes in
// units of cells, as in kitty.conf
type scrollbar_options struct {
	visibility                                                           scrollbar_visibility
	interactive, jump_on_click                                           bool
	width, hover_width, radius, gap, min_handle_height                   float64
	hitbox_expansion, handle_opacity, track_opacity, track_hover_opacity float64
	handle_color, track_color                                            scrollbar_color
}

// The defaults of kitty.conf
func default_scrollbar_options() scrollbar_options {
	return scrollbar_options{
		visibility: scrollbar_scrolled, interactive: true, jump_on_click: true,
		width: 0.5, hover_width: 1, radius: 0.3, gap: 0.1, min_handle_height: 1,
		hitbox_expansion: 0.25, handle_opacity: 0.5, track_opacity: 0, track_hover_opacity: 0.1,
	}
}

// The value of a positive_float option of kitty.conf
func positive_float(val string) (float64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("not a finite number: %#v", val)
	}
	return max(0, f), nil
}

func parse_scrollbar_color(val string) (scrollbar_color, error) {
	switch v := strings.ToLower(strings.TrimSpace(val)); v {
	case "foreground":
		return scrollbar_color{kind: scrollbar_color_foreground}, nil
	case "selection_background":
		return scrollbar_color{kind: scrollbar_color_selection_background}, nil
	default:
		c, err := style.ParseColor(v)
		if err != nil {
			return scrollbar_color{}, err
		}
		return scrollbar_color{kind: scrollbar_color_rgb, rgb: c}, nil
	}
}

// Set the option of kitty.conf, if it is one of the scrollbar, returns an
// error for values that are not valid, which leave the option as it was
func (self *scrollbar_options) parse(key, val string) (err error) {
	set_float := func(dest *float64) {
		var f float64
		if f, err = positive_float(val); err == nil {
			*dest = f
		}
	}
	set_color := func(dest *scrollbar_color) {
		var c scrollbar_color
		if c, err = parse_scrollbar_color(val); err == nil {
			*dest = c
		}
	}
	switch key {
	case "scrollbar":
		v, ok := scrollbar_visibilities[strings.ToLower(strings.TrimSpace(val))]
		if !ok {
			return fmt.Errorf("not a valid value for scrollbar: %#v", val)
		}
		self.visibility = v
	case "scrollbar_interactive":
		self.interactive = config.StringToBool(val)
	case "scrollbar_jump_on_click":
		self.jump_on_click = config.StringToBool(val)
	case "scrollbar_width":
		set_float(&self.width)
	case "scrollbar_hover_width":
		set_float(&self.hover_width)
	case "scrollbar_radius":
		set_float(&self.radius)
	case "scrollbar_gap":
		set_float(&self.gap)
	case "scrollbar_min_handle_height":
		set_float(&self.min_handle_height)
	case "scrollbar_hitbox_expansion":
		set_float(&self.hitbox_expansion)
	case "scrollbar_handle_opacity":
		set_float(&self.handle_opacity)
	case "scrollbar_track_opacity":
		set_float(&self.track_opacity)
	case "scrollbar_track_hover_opacity":
		set_float(&self.track_hover_opacity)
	case "scrollbar_handle_color":
		set_color(&self.handle_color)
	case "scrollbar_track_color":
		set_color(&self.track_color)
	}
	if err != nil {
		return fmt.Errorf("not a valid value for %s: %#v: %w", key, val, err)
	}
	return nil
}

// The options of the scrollbar for the scrollbar option of pager.conf, with
// the function kitty.conf is read with, nil if the scrollbar is not shown.
// Options that are not valid, or a kitty.conf that cannot be read, have the
// defaults, as in kitty, and are returned as the error, a kitty.conf that
// does not exist is not one.
func scrollbar_options_for(setting Scrollbar_Choice_Type, read_kitty_config func(func(key, val string) error) error) (*scrollbar_options, error) {
	if setting == Scrollbar_no {
		return nil, nil
	}
	ans := default_scrollbar_options()
	var errs []error
	if err := read_kitty_config(func(key, val string) error {
		if err := ans.parse(key, val); err != nil {
			errs = append(errs, err)
		}
		return nil
	}); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	if setting == Scrollbar_yes {
		ans.visibility = scrollbar_always
	}
	if ans.visibility == scrollbar_never {
		return nil, errors.Join(errs...)
	}
	return &ans, errors.Join(errs...)
}

// Whether the scrollbar is shown, for a view that can be scrolled
func (self *scrollbar_options) shown(scrolled, hovering bool) bool {
	switch self.visibility {
	case scrollbar_always:
		return true
	case scrollbar_scrolled:
		return scrolled
	case scrollbar_hovered:
		return hovering
	case scrollbar_scrolled_and_hovered:
		return scrolled && hovering
	case scrollbar_scrolled_or_hovered:
		return scrolled || hovering
	}
	return false
}

// Whether hovering over the scrollbar changes it, so that the terminal is
// to report the movement of the mouse without a button held down
func (self *scrollbar_options) hover_matters() bool {
	if !self.interactive {
		return false
	}
	switch self.visibility {
	case scrollbar_hovered, scrollbar_scrolled_and_hovered, scrollbar_scrolled_or_hovered:
		return true
	}
	return self.hover_width != self.width || self.track_hover_opacity != self.track_opacity
}

// Where the view is in the input, for the scrollbar, as for the percentage of
// the status line, by rows, if they are counted, or lines
type scroll_position struct {
	// The position of the handle, 0 at the start of the input and 1 at its end
	fraction float64
	// The part of the input that is shown
	visible float64
	// The number of rows (lines) of the input, the first one shown and the
	// number of those shown
	total, first, shown int
	rows, at_end        bool
}

// Where the frame is in the input, false if all of the input is shown, when
// the view cannot be scrolled. The bottom of a handle of the height of the
// rows (lines) shown is at the percentage of the status line, of the rows
// (lines) down to the last one shown, see View.Render().
func frame_position(f *Frame) (ans scroll_position, ok bool) {
	if len(f.Info) == 0 {
		return ans, false
	}
	if f.RowsCounted {
		ans.rows, ans.first, ans.shown, ans.total = true, f.FirstRow, len(f.Rows), max(1, f.NumRows, f.FirstRow+len(f.Rows))
	} else {
		first, last := f.Info[0].Line, f.Info[len(f.Info)-1].Line
		ans.first, ans.shown, ans.total = first, last+1-first, max(1, f.NumLines, last+1)
	}
	if ans.first == 0 && f.Info[0].Row == 0 && f.AtEnd {
		return ans, false
	}
	ans.visible = float64(ans.shown) / float64(ans.total)
	ans.at_end = f.AtEnd
	switch hidden := ans.total - ans.shown; {
	case f.AtEnd:
		ans.fraction = 1
	case hidden > 0:
		ans.fraction = min(1, float64(ans.first)/float64(hidden))
	}
	return ans, true
}

// The rectangles of the scrollbar, in pixels, relative to the top left
// corner of the window
type scrollbar_geometry struct {
	left, width                  int
	track_top, track_height      int
	handle_top, handle_height    int
	radius, hitbox, window_width int
	track_opacity                float64
}

// The rectangles of the scrollbar, as in draw_scrollbar() in kitty/shaders.c,
// for a window of the cells and rows above the status line, false if there is
// no room for it
func (self *scrollbar_options) geometry(pos scroll_position, hovering bool, columns, rows, cw, ch int) (g scrollbar_geometry, ok bool) {
	g.window_width = columns * cw
	width := self.width
	g.track_opacity = self.track_opacity
	if hovering {
		width, g.track_opacity = self.hover_width, self.track_hover_opacity
	}
	g.width = min(int(width*float64(cw)), g.window_width)
	gap := int(self.gap * float64(cw))
	g.left = max(0, g.window_width-g.width-gap)
	g.track_top = gap
	g.track_height = rows*ch - 2*gap
	if g.width <= 0 || g.track_height <= 0 {
		return g, false
	}
	// as in kitty, the least height is a part of the window, of the track
	least := self.min_handle_height * float64(ch) / float64(rows*ch)
	g.handle_height = min(g.track_height, max(1, int(max(least, pos.visible)*float64(g.track_height))))
	g.handle_top = g.track_top + int(math.Round(pos.fraction*float64(g.track_height-g.handle_height)))
	g.radius = int(self.radius * float64(cw))
	g.hitbox = int(self.hitbox_expansion * float64(cw))
	return g, true
}

// What is at a pixel of the window
type scrollbar_hit int

const (
	scrollbar_hit_none scrollbar_hit = iota
	scrollbar_hit_track
	scrollbar_hit_handle
)

// What of the scrollbar is at the pixel, as in get_scrollbar_hit_type() in
// kitty/mouse.c, with the hitbox expansion around the handle
func (self *scrollbar_geometry) hit(x, y int) scrollbar_hit {
	gap := self.track_top
	if x < self.left-self.hitbox || x > self.window_width+gap || y < 0 || y >= self.track_height+2*gap {
		return scrollbar_hit_none
	}
	if y >= self.handle_top-self.hitbox && y <= self.handle_top+self.handle_height+self.hitbox {
		return scrollbar_hit_handle
	}
	return scrollbar_hit_track
}

// The images of the scrollbar, by their index in scrollbar_state.ids
const (
	sb_anchor = iota
	sb_track_top
	sb_track_middle
	sb_track_bottom
	sb_handle
	sb_match
	sb_current_match
	sb_num_images
)

// The ids of the images of the scrollbar are the largest ones up to this that
// the images of the input do not have, see scrollbar_state.ensure_ids(). The
// pager gives the terminal the images of the input with the ids they have,
// which are usually small, or count down from the largest id, for images
// without one, see vt.Images, or follow the ids of the images of kitty, for
// the scrollback.
const scrollbar_max_id = math.MaxInt32

// The z-index of the track of the scrollbar, above the text and the images of
// the input, the handle, the marks of the search and the mark of the current
// match are above it, in that order, so that the marks are not hidden by the
// handle, as the mark of the match that was gone to would be, it being in view
const scrollbar_z_index = math.MaxInt32 - 3

// An image of the scrollbar, a rectangle, with rounded corners of the radius,
// filled with the color at the opacity, which is transmitted when it changes.
// If indexed is set, the color is the color of the palette of the terminal
// with the index instead, which the terminal draws the image in, see
// indexed_color_data in docs/graphics-protocol.rst, so that it is the color
// of the palette the terminal has, and changes with it.
type scrollbar_image struct {
	width, height, radius int
	color                 style.RGBA
	opacity               float64
	indexed               bool
	index                 uint8
}

// The format of the pixels of the image
func (self scrollbar_image) format() graphics.GRT_f {
	if self.indexed {
		return graphics.GRT_format_indexed_alpha
	}
	return graphics.GRT_format_rgba
}

// The pixels of the image, RGBA, the color with the opacity and the
// coverage of the rounded rectangle as alpha, anti-aliased, or the index of
// the color and the alpha, if indexed
func (self scrollbar_image) pixels() []byte {
	bpp := utils.IfElse(self.indexed, 2, 4)
	ans := make([]byte, bpp*self.width*self.height)
	r := min(float64(self.radius), float64(self.width)/2, float64(self.height)/2)
	w, h := float64(self.width), float64(self.height)
	opacity := min(1, max(0, self.opacity))
	i := 0
	for y := range self.height {
		for x := range self.width {
			coverage := 1.0
			if r > 0 {
				// the signed distance of the center of the pixel to the rounded rectangle
				px, py := float64(x)+0.5, float64(y)+0.5
				dx := max(r-px, px-(w-r), 0)
				dy := max(r-py, py-(h-r), 0)
				coverage = min(1, max(0, r-math.Hypot(dx, dy)+0.5))
			}
			alpha := uint8(math.Round(255 * opacity * coverage))
			if self.indexed {
				ans[i], ans[i+1] = self.index, alpha
			} else {
				ans[i], ans[i+1], ans[i+2], ans[i+3] = self.color.Red, self.color.Green, self.color.Blue, alpha
			}
			i += bpp
		}
	}
	return ans
}

// The colors of the terminal, which it tells of in reply to queries, see
// query_terminal_colors(), that the colors of the scrollbar and the automatic
// colors of the pager, see resolve_colors(), are derived from. Shared with
// the pager showing the help.
type terminal_colors struct {
	foreground, background                             style.RGBA
	has_foreground, has_background                     bool
	selection_foreground, selection_background         style.RGBA
	has_selection_foreground, has_selection_background bool
	// The colors of the palette that were queried, see queried_palette
	palette     [256]style.RGBA
	has_palette [256]bool
	// The kitty specific colors of OSC 21, see docs/color-stack.rst, which
	// are those kitty draws, also when they were changed since kitty.conf
	// was read, and are used instead of those of kitty.conf when kitty
	// reports them, see kitty_color()
	kitty_colors     [num_kitty_colors]style.RGBA
	has_kitty_colors [num_kitty_colors]bool
}

// The kitty specific colors of OSC 21 that are queried, see vt.KittyColorKeys
type kitty_color = vt.KittyColorKey

const (
	kitty_url_color               = vt.KittyColorUrlColor
	kitty_scrollbar_handle_color  = vt.KittyColorScrollbarHandleColor
	kitty_scrollbar_track_color   = vt.KittyColorScrollbarTrackColor
	kitty_active_tab_foreground   = vt.KittyColorActiveTabForeground
	kitty_active_tab_background   = vt.KittyColorActiveTabBackground
	kitty_inactive_tab_foreground = vt.KittyColorInactiveTabForeground
	kitty_inactive_tab_background = vt.KittyColorInactiveTabBackground
	num_kitty_colors              = vt.NumKittyColorKeys
)

var kitty_color_keys = vt.KittyColorKeys

// The kitty specific color, as kitty reported it, if it did
func (self *terminal_colors) kitty_color(which kitty_color) (style.RGBA, bool) {
	return self.kitty_colors[which], self.has_kitty_colors[which]
}

// The first index of the palette that is a special color in indexed images,
// see indexed_color_data in docs/graphics-protocol.rst
const first_special_index = 248

// The indices of the palette that are queried: the 16 colors of themes, the
// automatic colors are derived from, and the special colors of indexed
// images, see search_mark_image(). The last is replied to last, which ends
// the replies to a query, see terminal_colors.on_reply().
var queried_palette = func() (ans []int) {
	for i := range 256 {
		if i < 16 || i >= first_special_index {
			ans = append(ans, i)
		}
	}
	return
}()

// The color of the palette of the terminal with the index, that of the
// standard palette if it was not queried or the terminal did not reply
func (self *terminal_colors) palette_color(index uint8) style.RGBA {
	if self.has_palette[index] {
		return self.palette[index]
	}
	v := style.FixedColorTable[index]
	return style.RGBA{Red: uint8(v >> 16), Green: uint8(v >> 8), Blue: uint8(v)}
}

// The color, or that of the palette of the terminal with its index
func (self *terminal_colors) rgb(c style.ColorOrIndex) style.RGBA {
	if c.IsIndex {
		return self.palette_color(c.Index)
	}
	return c.Color
}

// The foreground and background of the terminal, those usual for terminals
// whose colors are light if light is set, until it replies
func (self *terminal_colors) default_colors(light bool) (fg, bg style.RGBA) {
	fg, bg = utils.IfElse(light, style.RGBA{}, style.RGBA{Red: 0xdd, Green: 0xdd, Blue: 0xdd}), utils.IfElse(light, style.RGBA{Red: 0xff, Green: 0xff, Blue: 0xff}, style.RGBA{})
	if self.has_foreground {
		fg = self.foreground
	}
	if self.has_background {
		bg = self.background
	}
	return
}

// The color, for a terminal whose colors are light if light is set
func (self *terminal_colors) resolve(c scrollbar_color, light bool) style.RGBA {
	switch c.kind {
	case scrollbar_color_rgb:
		return c.rgb
	case scrollbar_color_selection_background:
		if self.has_selection_background {
			return self.selection_background
		}
	}
	fg, _ := self.default_colors(light)
	return fg
}

// The OSC numbers of the colors of the terminal that are queried
const (
	osc_palette              = 4
	osc_color_control        = 21
	osc_foreground           = 10
	osc_background           = 11
	osc_selection_background = 17
	osc_selection_foreground = 19
)

// The escape codes that query the colors of the terminal, those of its
// palette last, see queried_palette
func query_terminal_colors() string {
	var b strings.Builder
	for _, code := range []int{osc_foreground, osc_background, osc_selection_background, osc_selection_foreground} {
		fmt.Fprintf(&b, "\x1b]%d;?\x1b\\", code)
	}
	fmt.Fprintf(&b, "\x1b]%d", osc_color_control)
	for _, key := range kitty_color_keys {
		fmt.Fprintf(&b, ";%s=?", key)
	}
	b.WriteString("\x1b\\")
	fmt.Fprintf(&b, "\x1b]%d", osc_palette)
	for _, i := range queried_palette {
		fmt.Fprintf(&b, ";%d;?", i)
	}
	b.WriteString("\x1b\\")
	return b.String()
}

// Set the color of the palette of a reply to an OSC 4 query, of the payload
// after the code, returning whether it is a reply for a color, and whether it
// is the last of the replies to a query
func (self *terminal_colors) on_palette_reply(payload string) (handled, last bool) {
	idx, val, found := strings.Cut(payload, ";")
	if !found {
		return false, false
	}
	n, err := strconv.Atoi(idx)
	if err != nil || n < 0 || n > 255 {
		return false, false
	}
	c, err := style.ParseColor(val)
	// a color the terminal does not have, that of the standard palette is used
	self.palette[n], self.has_palette[n] = c, err == nil
	return true, n == queried_palette[len(queried_palette)-1]
}

// Set the kitty specific colors of a reply to an OSC 21 query, of the payload
// after the code. A color that is empty, as it is not defined, or that the
// terminal does not know, is not used.
func (self *terminal_colors) on_color_control_reply(payload string) {
	for field := range strings.SplitSeq(payload, ";") {
		key, val, _ := strings.Cut(field, "=")
		for i, k := range kitty_color_keys {
			if k == key {
				c, err := style.ParseColor(val)
				self.kitty_colors[i], self.has_kitty_colors[i] = c, err == nil && val != ""
			}
		}
	}
}

// Set the color of a reply to query_terminal_colors(), returning whether the
// payload of the OSC is one, and whether it is the last of the replies to the
// query, after which the colors derived from them are updated
func (self *terminal_colors) on_reply(payload []byte) (handled, last bool) {
	code, val, found := strings.Cut(string(payload), ";")
	if !found {
		return false, false
	}
	switch code {
	case strconv.Itoa(osc_palette):
		return self.on_palette_reply(val)
	case strconv.Itoa(osc_color_control):
		self.on_color_control_reply(val)
		return true, false
	}
	n, err := strconv.Atoi(code)
	if err != nil {
		return false, false
	}
	var color *style.RGBA
	var has *bool
	switch n {
	case osc_foreground:
		color, has = &self.foreground, &self.has_foreground
	case osc_background:
		color, has = &self.background, &self.has_background
	case osc_selection_background:
		color, has = &self.selection_background, &self.has_selection_background
	case osc_selection_foreground:
		color, has = &self.selection_foreground, &self.has_selection_foreground
	default:
		return false, false
	}
	c, err := style.ParseColor(val)
	// a color the terminal does not have, the default is used
	*color, *has = c, err == nil
	return true, false
}

// A placement of an image of the scrollbar relative to the anchor in the
// status line, at the pixel of the window
type scrollbar_placement struct {
	id, placement uint32
	x, y          int
}

// The scrollbar of a pager
type scrollbar_state struct {
	// Whether the terminal supports zstd compression of image data
	use_zstd bool
	// The options, nil if the scrollbar is not shown
	opts *scrollbar_options
	// The colors of the terminal, shared with the pager showing the help
	colors *terminal_colors
	// Whether the mouse is over the scrollbar, and whether its handle is
	// dragged, from where, the pixel of the window and the position of the
	// handle when the drag started
	hovering, dragging bool
	drag_start_y       int
	drag_start         float64
	// The ids of the images, zero until they are chosen, and whether any of
	// some ids are those of images of the input, see ensure_ids()
	ids    [sb_num_images]uint32
	in_use func(ids ...uint32) bool
	// The images on the terminal, by id, the cell of the anchor, if placed,
	// and the placements, with the commands that placed them
	images map[uint32]scrollbar_image
	anchor *[2]int
	placed map[[2]uint32]string
	// The marks of the matches of the search, and what they were computed
	// for, see app.scrollbar_search_marks()
	marks     search_marks
	marks_key search_marks_key
}

// The images transmitted to the terminal are gone, as after the pager was suspended
func (self *scrollbar_state) reset() {
	self.images, self.placed, self.anchor = nil, nil, nil
}

// Choose the ids of the images, if they are not chosen, or the input has
// images with any of them, which replace those of the scrollbar, whose other
// images are then deleted, as they are drawn again with other ids
func (self *scrollbar_state) ensure_ids(term terminal) {
	used := func(id uint32) bool { return self.in_use != nil && self.in_use(id) }
	if self.ids[0] != 0 {
		if self.in_use == nil || !self.in_use(self.ids[:]...) {
			return
		}
		var b strings.Builder
		for _, id := range self.ids {
			if !used(id) {
				fmt.Fprintf(&b, "\x1b_Ga=d,d=I,q=2,i=%d\x1b\\", id)
			}
		}
		term.write(b.String())
		self.reset()
	}
	id := uint32(scrollbar_max_id)
	for i := range self.ids {
		for ; used(id); id-- {
		}
		self.ids[i], id = id, id-1
	}
}

// Where the images are on the terminal is not known, after the screen was
// cleared or resized, so they are all placed again
func (self *scrollbar_state) forget_positions() {
	self.placed, self.anchor = nil, nil
}

// Delete the placements of the images of the scrollbar from the terminal,
// which keeps the images, to show them again, unless free is set, as the
// pager showing the help draws its scrollbar with the same ids
func (self *scrollbar_state) hide(term terminal, free bool) {
	if self.images == nil && self.anchor == nil && self.placed == nil {
		return
	}
	var b strings.Builder
	// the anchor last, so that the images placed relative to it are not
	// deleted with it, which would delete their images too
	for i := len(self.ids) - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "\x1b_Ga=d,d=%s,q=2,i=%d\x1b\\", utils.IfElse(free, "I", "i"), self.ids[i])
	}
	term.write(b.String())
	if free {
		self.reset()
	} else {
		self.forget_positions()
	}
}

// Transmit the image with the id if the terminal does not have it, which
// deletes its placements
func (self *scrollbar_state) transmit(term terminal, id uint32, im scrollbar_image) {
	if old, ok := self.images[id]; ok && old == im {
		return
	}
	gc := graphics.GraphicsCommand{UseZstd: self.use_zstd}
	gc.SetAction(graphics.GRT_action_transmit).SetQuiet(graphics.GRT_quiet_silent).SetImageId(id).SetFormat(
		im.format()).SetDataWidth(uint64(im.width)).SetDataHeight(uint64(im.height))
	term.write(gc.AsAPC(im.pixels()))
	if self.images == nil {
		self.images = map[uint32]scrollbar_image{}
	}
	self.images[id] = im
	if id == self.ids[sb_anchor] {
		// which deletes the placements relative to it
		self.anchor, self.placed = nil, nil
		return
	}
	for k := range self.placed {
		if k[0] == id {
			delete(self.placed, k)
		}
	}
}

// Draw the scrollbar of the geometry, in a window of the columns and rows,
// above the status line, the anchor of the images is placed in
func (self *scrollbar_state) draw(term terminal, g scrollbar_geometry, columns, rows, cw, ch int, handle_color, track_color style.RGBA, marks search_marks, mark_color, current_mark_color style.ColorOrIndex) {
	self.ensure_ids(term)
	ids := &self.ids
	// the anchor, an image of a transparent pixel, in the last cell of the status line
	anchor := [2]int{columns - 1, rows}
	self.transmit(term, ids[sb_anchor], scrollbar_image{width: 1, height: 1})
	if self.anchor == nil || *self.anchor != anchor {
		term.draw(anchor[0], anchor[1], fmt.Sprintf("\x1b_Ga=p,q=2,C=1,i=%d,p=1,z=%d\x1b\\", ids[sb_anchor], -1))
		self.anchor = &anchor
		// the placements relative to it are kept, and are where they were relative to it
	}
	var wanted []scrollbar_placement
	place := func(id uint32, im scrollbar_image, placements ...scrollbar_placement) {
		self.transmit(term, id, im)
		wanted = append(wanted, placements...)
	}
	if g.track_opacity > 0 {
		top, bottom := g.track_top, g.track_top+g.track_height
		first, last := top/ch, (bottom-1)/ch
		track := scrollbar_image{width: g.width, color: track_color, opacity: g.track_opacity}
		if first == last {
			track.height = bottom - top
			place(ids[sb_track_top], track, scrollbar_placement{ids[sb_track_top], 1, g.left, top})
		} else {
			track.height = (first+1)*ch - top
			place(ids[sb_track_top], track, scrollbar_placement{ids[sb_track_top], 1, g.left, top})
			track.height = bottom - last*ch
			place(ids[sb_track_bottom], track, scrollbar_placement{ids[sb_track_bottom], 1, g.left, last * ch})
			if last-first > 1 {
				track.height = ch
				var middle []scrollbar_placement
				for y := first + 1; y < last; y++ {
					middle = append(middle, scrollbar_placement{ids[sb_track_middle], uint32(y - first), g.left, y * ch})
				}
				place(ids[sb_track_middle], track, middle...)
			}
		}
	}
	if len(marks.slots) > 0 || marks.current > -1 {
		mh := search_mark_height(ch)
		ps := search_mark_placements(marks, g, mh, ids[sb_match], ids[sb_current_match])
		n, ih := len(marks.slots), search_mark_image_height(mh)
		if n > 0 {
			place(ids[sb_match], search_mark_image(g.width, ih, mark_color, self.colors), ps[:n]...)
		}
		if marks.current > -1 {
			place(ids[sb_current_match], search_mark_image(g.width, current_mark_image_height(mh), current_mark_color, self.colors), ps[n:]...)
		}
	}
	place(ids[sb_handle], scrollbar_image{width: g.width, height: g.handle_height, radius: g.radius, color: handle_color, opacity: self.opts.handle_opacity},
		scrollbar_placement{ids[sb_handle], 1, g.left, g.handle_top})

	var b strings.Builder
	seen := make(map[[2]uint32]bool, len(wanted))
	if self.placed == nil {
		self.placed = map[[2]uint32]string{}
	}
	for _, p := range wanted {
		key := [2]uint32{p.id, p.placement}
		seen[key] = true
		col, row := p.x/cw, p.y/ch
		z := scrollbar_z_index
		switch p.id {
		case ids[sb_handle]:
			z++
		case ids[sb_match]:
			z += 2
		case ids[sb_current_match]:
			z += 3
		}
		cmd := fmt.Sprintf("\x1b_Ga=p,q=2,C=1,i=%d,p=%d,P=%d,Q=1,H=%d,V=%d,X=%d,Y=%d,z=%d\x1b\\",
			p.id, p.placement, ids[sb_anchor], col-anchor[0], row-anchor[1], p.x-col*cw, p.y-row*ch, z)
		if self.placed[key] != cmd {
			b.WriteString(cmd)
			self.placed[key] = cmd
		}
	}
	for key := range self.placed {
		if !seen[key] {
			fmt.Fprintf(&b, "\x1b_Ga=d,d=i,q=2,i=%d,p=%d\x1b\\", key[0], key[1])
			delete(self.placed, key)
		}
	}
	if b.Len() > 0 {
		term.write(b.String())
	}
}

// The geometry of the scrollbar for the frame, of the width when the mouse is
// over it, if wide is set, false if it is not shown when the mouse is over it,
// if hovering is set, or not
func (self *app) scrollbar_geometry(f *Frame, hovering, wide bool) (scrollbar_geometry, scroll_position, bool) {
	sb := &self.scrollbar
	if sb.opts == nil || self.cell_width <= 0 || self.cell_height <= 0 || self.start_line > -1 {
		return scrollbar_geometry{}, scroll_position{}, false
	}
	pos, ok := frame_position(f)
	// the scrollbar is shown while it has the marks of a search, as when scrolled
	if !ok || !sb.opts.shown(!pos.at_end || self.has_search_marks(), hovering) {
		return scrollbar_geometry{}, pos, false
	}
	g, ok := sb.opts.geometry(pos, wide, int(self.columns), len(self.painted), self.cell_width, self.cell_height)
	return g, pos, ok
}

// Draw the scrollbar of the frame, or delete it if it is not shown
func (self *app) paint_scrollbar(f *Frame) {
	sb := &self.scrollbar
	if sb.opts == nil {
		return
	}
	hovering := sb.hovering || sb.dragging
	g, pos, ok := self.scrollbar_geometry(f, hovering, hovering)
	if !ok {
		sb.hide(self.term, false)
		return
	}
	light := self.light.Load()
	// those of kitty.conf, unless set in pager.conf
	// those kitty reported, or of kitty.conf, unless set in pager.conf
	color := func(c style.AutoColorOrIndex, which kitty_color, kitty scrollbar_color) style.RGBA {
		if !c.IsAuto {
			return sb.colors.rgb(c.ColorOrIndex)
		}
		if ans, ok := sb.colors.kitty_color(which); ok {
			return ans
		}
		return sb.colors.resolve(kitty, light)
	}
	sb.draw(self.term, g, int(self.columns), len(self.painted), self.cell_width, self.cell_height,
		color(self.colors.scrollbar_handle, kitty_scrollbar_handle_color, sb.opts.handle_color),
		color(self.colors.scrollbar_track, kitty_scrollbar_track_color, sb.opts.track_color),
		self.scrollbar_search_marks(pos, g), self.colors.mark, self.colors.current_mark)
}

// Scroll to where the handle is at the fraction of the track, as dragging
// it does, 0 at the start of the input and 1 at its end
func (self *app) scroll_to_fraction(fraction float64, pos scroll_position) error {
	if self.following {
		self.stop_following()
	}
	if fraction >= 1 {
		return self.view.ScrollToEnd()
	}
	first := int(math.Round(max(0, fraction) * float64(max(0, pos.total-pos.shown))))
	if pos.rows {
		if ok, err := self.view.ScrollToCountedRow(first); ok || err != nil {
			return err
		}
		// the rows are not counted, as the input grew a lot or was replaced
		// since the frame was drawn, so the lines are scrolled to instead
		first = int(math.Round(max(0, fraction) * float64(max(0, self.view.NumLines()-1))))
	}
	return self.view.ScrollToLine(first)
}

// Show the pointer shape, as kitty does over its scrollbar, or the default
// of the window, if set is false
func (self *app) scrollbar_pointer(shape loop.PointerShape, set bool) {
	self.pointer.scrollbar, self.pointer.over_scrollbar = shape, set
	self.update_pointer()
}

// Set whether the mouse is over the scrollbar, drawing it again if that changed
func (self *app) set_scrollbar_hovering(hovering bool) error {
	sb := &self.scrollbar
	if !hovering {
		self.scrollbar_pointer(0, false)
	}
	if sb.hovering == hovering {
		return nil
	}
	sb.hovering = hovering
	return self.draw()
}

// Handle the mouse event with the scrollbar, as handle_scrollbar_mouse() in
// kitty/mouse.c does, returning whether it was handled by it, so that it is
// not handled by the mouse actions too
func (self *app) scrollbar_mouse(ev *loop.MouseEvent) (bool, error) {
	sb := &self.scrollbar
	if sb.opts == nil || !sb.opts.interactive {
		return false, nil
	}
	if sb.dragging {
		switch ev.Event_type {
		case loop.MOUSE_MOVE:
			return true, self.drag_scrollbar(ev.Pixel.Y)
		case loop.MOUSE_RELEASE:
			if ev.Buttons&loop.LEFT_MOUSE_BUTTON != 0 {
				sb.dragging = false
				g, _, ok := self.scrollbar_geometry(&self.frame, true, sb.hovering)
				over := ok && g.hit(ev.Pixel.X, ev.Pixel.Y) != scrollbar_hit_none
				if over {
					self.scrollbar_pointer(loop.DEFAULT_POINTER, true)
				}
				return true, self.set_scrollbar_hovering(over)
			}
		}
		return true, nil
	}
	if ev.Event_type == loop.MOUSE_LEAVE {
		return false, self.set_scrollbar_hovering(false)
	}
	if self.selection.IsActive() {
		// text is being selected, which the mouse moving over the scrollbar does not stop
		return false, nil
	}
	// the scrollbar that is shown, or would be if the mouse were over it, as
	// wide as it is drawn, wider if the mouse is over it
	g, pos, ok := self.scrollbar_geometry(&self.frame, true, sb.hovering)
	hit := scrollbar_hit_none
	if ok {
		hit = g.hit(ev.Pixel.X, ev.Pixel.Y)
	}
	if err := self.set_scrollbar_hovering(hit != scrollbar_hit_none); err != nil || hit == scrollbar_hit_none {
		return false, err
	}
	self.scrollbar_pointer(loop.DEFAULT_POINTER, true)
	if ev.Buttons&loop.LEFT_MOUSE_BUTTON == 0 {
		return true, nil
	}
	switch ev.Event_type {
	case loop.MOUSE_PRESS:
		if hit == scrollbar_hit_track && !sb.opts.jump_on_click {
			return true, nil
		}
		if err := self.apply_input_changes(); err != nil {
			return true, err
		}
		self.remember_position()
		if hit == scrollbar_hit_track {
			if err := self.scroll_to_fraction(float64(ev.Pixel.Y-g.track_top)/float64(max(1, g.track_height)), pos); err != nil {
				return true, err
			}
			if err := self.draw(); err != nil {
				return true, err
			}
		}
		// the position of the handle after the jump, which the drag starts from
		if p, ok := frame_position(&self.frame); ok {
			sb.drag_start = p.fraction
		}
		sb.dragging, sb.drag_start_y = true, ev.Pixel.Y
		self.scrollbar_pointer(loop.NS_RESIZE_POINTER, true)
	case loop.MOUSE_RELEASE:
		if hit == scrollbar_hit_track && !sb.opts.jump_on_click {
			if err := self.apply_input_changes(); err != nil {
				return true, err
			}
			pages := 1
			if ev.Pixel.Y < g.handle_top {
				pages = -1
			}
			if self.following {
				self.stop_following()
			}
			if err := self.view.ScrollPages(pages); err != nil {
				return true, err
			}
			return true, self.draw()
		}
	}
	return true, nil
}

// Drag the handle to the pixel of the window, as handle_scrollbar_drag() in kitty/mouse.c
func (self *app) drag_scrollbar(y int) error {
	sb := &self.scrollbar
	if err := self.apply_input_changes(); err != nil {
		return err
	}
	g, pos, ok := self.scrollbar_geometry(&self.frame, true, true)
	if !ok {
		return nil
	}
	available := g.track_height - g.handle_height
	if available <= 0 {
		return nil
	}
	fraction := min(1, max(0, sb.drag_start+float64(y-sb.drag_start_y)/float64(available)))
	if err := self.scroll_to_fraction(fraction, pos); err != nil {
		return err
	}
	return self.draw()
}
