// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/style"
)

var _ = fmt.Print

func TestScrollbarOptions(t *testing.T) {
	kitty_conf := func(lines ...string) func(func(key, val string) error) error {
		return func(handler func(key, val string) error) error {
			for _, line := range lines {
				key, val, _ := strings.Cut(line, " ")
				if err := handler(key, val); err != nil {
					return err
				}
			}
			return nil
		}
	}
	o, err := scrollbar_options_for(Scrollbar_kitty, kitty_conf(
		"scrollbar hovered", "scrollbar_width 2", "scrollbar_gap x", "scrollbar_radius -1",
		"scrollbar_handle_color selection_background", "scrollbar_track_color #ff0000",
		"scrollbar_interactive no", "scrollbar_handle_color nonsense", "font_size 20"))
	expected := default_scrollbar_options()
	expected.visibility, expected.width, expected.radius, expected.interactive = scrollbar_hovered, 2, 0, false
	expected.handle_color = scrollbar_color{kind: scrollbar_color_selection_background}
	expected.track_color = scrollbar_color{kind: scrollbar_color_rgb, rgb: style.RGBA{Red: 0xff}}
	if o == nil || *o != expected {
		t.Fatalf("options read from kitty.conf: %+v", o)
	}
	// the values that are not valid are reported
	if err == nil || strings.Count(err.Error(), "\n") != 1 || !strings.Contains(err.Error(), "scrollbar_gap") || !strings.Contains(err.Error(), "nonsense") {
		t.Fatalf("errors of kitty.conf: %v", err)
	}
	for _, tc := range []struct {
		setting    Scrollbar_Choice_Type
		kitty      string
		visibility scrollbar_visibility
		shown      bool
	}{
		{Scrollbar_kitty, "never", 0, false},
		{Scrollbar_kitty, "scrolled-or-hovered", scrollbar_scrolled_or_hovered, true},
		{Scrollbar_yes, "never", scrollbar_always, true},
		{Scrollbar_yes, "hovered", scrollbar_always, true},
		{Scrollbar_no, "always", 0, false},
	} {
		o, err := scrollbar_options_for(tc.setting, kitty_conf("scrollbar "+tc.kitty))
		if err != nil || (o != nil) != tc.shown || o != nil && o.visibility != tc.visibility {
			t.Fatalf("scrollbar %v with %s in kitty.conf: %+v", tc.setting, tc.kitty, o)
		}
	}
	// a kitty.conf that does not exist, or cannot be read, has the defaults
	o, err = scrollbar_options_for(Scrollbar_kitty, func(func(key, val string) error) error { return fs.ErrNotExist })
	if o == nil || *o != default_scrollbar_options() || err != nil {
		t.Fatalf("options without kitty.conf: %+v %v", o, err)
	}
	o, err = scrollbar_options_for(Scrollbar_kitty, func(func(key, val string) error) error { return fs.ErrPermission })
	if o == nil || *o != default_scrollbar_options() || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("options with kitty.conf that cannot be read: %+v %v", o, err)
	}
	if o.hover_matters() == false {
		t.Fatal("the hover width of the defaults does not matter")
	}
	o.hover_width, o.track_hover_opacity = o.width, o.track_opacity
	if o.hover_matters() {
		t.Fatal("hovering matters without changing the scrollbar")
	}
}

func TestScrollbarGeometry(t *testing.T) {
	frame := func(first, last, num_lines int, at_end bool) *Frame {
		f := &Frame{NumLines: num_lines, AtEnd: at_end}
		for l := first; l <= last; l++ {
			f.Info = append(f.Info, RowInfo{Line: l})
		}
		return f
	}
	if _, ok := frame_position(frame(0, 4, 5, true)); ok {
		t.Fatal("a view that shows all of the input can be scrolled")
	}
	o := default_scrollbar_options()
	o.min_handle_height, o.gap = 0, 0.1
	for _, tc := range []struct {
		first, last, num_lines int
		at_end                 bool
	}{{0, 9, 100, false}, {10, 19, 100, false}, {37, 46, 100, false}, {90, 99, 100, true}, {500, 509, 1000, false}} {
		f := frame(tc.first, tc.last, tc.num_lines, tc.at_end)
		pos, ok := frame_position(f)
		if !ok {
			t.Fatalf("%v cannot be scrolled", tc)
		}
		// a window of 10 rows of 20 pixels, and a gap of 1 pixel, the
		// bottom of the handle is at the percentage of the status line
		g, ok := o.geometry(pos, false, 8, 10, 10, 20)
		if !ok {
			t.Fatalf("no room for the scrollbar of %v", tc)
		}
		percent := 100 * (tc.last + 1) / tc.num_lines
		if bottom := g.handle_top + g.handle_height - g.track_top; max(bottom*100/g.track_height-percent, percent-bottom*100/g.track_height) > 1 && !tc.at_end {
			t.Fatalf("the handle of %v ends at %d of %d not at %d%%", tc, bottom, g.track_height, percent)
		}
		if g.left != 80-5-1 || g.width != 5 || g.track_top != 1 || g.track_height != 198 {
			t.Fatalf("scrollbar of %v: %+v", tc, g)
		}
		// a tenth of the track, as kitty truncates
		if g.handle_height != 19 && tc.num_lines == 100 {
			t.Fatalf("the handle of %v is %d pixels high", tc, g.handle_height)
		}
		if g.hit(g.left+1, g.handle_top+1) != scrollbar_hit_handle || g.hit(g.left-g.hitbox-1, g.handle_top) != scrollbar_hit_none {
			t.Fatalf("hits of %+v", g)
		}
	}
	// the handle is not smaller than the minimum and the track is
	// wider when the mouse is over it
	o.min_handle_height = 1.5
	pos, _ := frame_position(frame(500, 509, 1000, false))
	g, _ := o.geometry(pos, true, 8, 10, 10, 20)
	if g.handle_height != 29 || g.width != 10 || g.left != 69 || g.handle_top != 1+85 {
		t.Fatalf("scrollbar with a minimum height: %+v", g)
	}
	if g.hit(g.left+1, 2) != scrollbar_hit_track || g.hit(79, 199) != scrollbar_hit_track || g.hit(79, 200) != scrollbar_hit_none {
		t.Fatalf("hits of %+v", g)
	}
}

func TestScrollbarImage(t *testing.T) {
	alpha := func(px []byte, w, x, y int) byte { return px[4*(y*w+x)+3] }
	im := scrollbar_image{width: 6, height: 20, color: style.RGBA{Red: 1, Green: 2, Blue: 3}, opacity: 0.5}
	px := im.pixels()
	if len(px) != 6*20*4 || !cmp.Equal(px[:4], []byte{1, 2, 3, 128}) || alpha(px, 6, 5, 19) != 128 {
		t.Fatalf("pixels of a rectangle: %v", px[:8])
	}
	im.radius, im.opacity = 3, 1
	px = im.pixels()
	if alpha(px, 6, 0, 0) != 0 || alpha(px, 6, 5, 19) != 0 || alpha(px, 6, 3, 10) != 255 || alpha(px, 6, 0, 10) != 255 {
		t.Fatalf("alpha of the corners and middle of a rounded rectangle: %d %d %d", alpha(px, 6, 0, 0), alpha(px, 6, 5, 19), alpha(px, 6, 3, 10))
	}
}

func TestScrollbarColors(t *testing.T) {
	c := terminal_colors{}
	fg, sel := scrollbar_color{kind: scrollbar_color_foreground}, scrollbar_color{kind: scrollbar_color_selection_background}
	if c.resolve(fg, true) != (style.RGBA{}) || c.resolve(sel, false).Red != 0xdd {
		t.Fatal("colors before the terminal replied")
	}
	reply := func(payload string) (handled, last bool) { return c.on_reply([]byte(payload)) }
	handled := func(payload string) bool { h, _ := reply(payload); return h }
	if handled("12;rgb:ffff/ffff/ffff") || !handled("10;rgb:ffff/0000/0000") || !handled("17;?") {
		t.Fatal("replies not recognized")
	}
	if !handled("11;rgb:0000/0000/ffff") || !handled("19;rgb:0000/ffff/0000") {
		t.Fatal("replies of the background and selection foreground not recognized")
	}
	if fg, bg := c.default_colors(true); fg != (style.RGBA{Red: 0xff}) || bg != (style.RGBA{Blue: 0xff}) || c.selection_foreground != (style.RGBA{Green: 0xff}) {
		t.Fatalf("the colors of the terminal: %v %v %v", fg, bg, c.selection_foreground)
	}
	if c.resolve(fg, true) != (style.RGBA{Red: 0xff}) || c.resolve(sel, true) != (style.RGBA{Red: 0xff}) {
		t.Fatal("the foreground is not used for colors the terminal has")
	}
	reply("17;rgb:00/80/00")
	if c.resolve(sel, true) != (style.RGBA{Green: 0x80}) {
		t.Fatalf("selection background: %v", c.resolve(sel, true))
	}
	// the 16 colors of themes and those of the palette that are special in indexed images
	if q := query_terminal_colors(); !strings.HasSuffix(q, "\x1b]4;0;?;1;?;2;?;3;?;4;?;5;?;6;?;7;?;8;?;9;?;10;?;11;?;12;?;13;?;14;?;15;?;248;?;249;?;250;?;251;?;252;?;253;?;254;?;255;?\x1b\\") {
		t.Fatalf("query of the palette: %q", q)
	}
	if c.palette_color(255) != (style.RGBA{Red: 0xee, Green: 0xee, Blue: 0xee}) {
		t.Fatalf("palette color before the terminal replied: %v", c.palette_color(255))
	}
	// the kitty specific colors, queried before the palette, whose last reply ends the replies
	if q := query_terminal_colors(); !strings.Contains(q, "\x1b]21;url_color=?;scrollbar_handle_color=?;scrollbar_track_color=?;active_tab_foreground=?;active_tab_background=?;inactive_tab_foreground=?;inactive_tab_background=?\x1b\\\x1b]4;") {
		t.Fatalf("query of the kitty specific colors: %q", q)
	}
	if h, last := reply("21;url_color=rgb:12/34/56;scrollbar_handle_color=;unknown=eHg;scrollbar_track_color=nonsense"); !h || last {
		t.Fatal("the reply of the kitty specific colors not recognized")
	}
	if u, ok := c.kitty_color(kitty_url_color); !ok || u != (style.RGBA{Red: 0x12, Green: 0x34, Blue: 0x56}) {
		t.Fatalf("url_color: %v %v", u, ok)
	}
	if _, ok := c.kitty_color(kitty_scrollbar_handle_color); ok {
		t.Fatal("an undefined scrollbar_handle_color is used")
	}
	if _, ok := c.kitty_color(kitty_scrollbar_track_color); ok {
		t.Fatal("an invalid scrollbar_track_color is used")
	}
	// the reply for the last color queried is the last
	if h, last := reply("4;3;rgb:ff/00/00"); !h || last || c.palette_color(3) != (style.RGBA{Red: 0xff}) {
		t.Fatal("palette reply not recognized")
	}
	if h, last := reply("4;255;rgb:12/34/56"); !h || !last {
		t.Fatal("the last palette reply not recognized")
	}
	if handled("4;256;rgb:12/34/56") {
		t.Fatal("a reply for a color not in the palette")
	}
	if c.palette_color(255) != (style.RGBA{Red: 0x12, Green: 0x34, Blue: 0x56}) {
		t.Fatalf("palette color from the reply: %v", c.palette_color(255))
	}
	if !handled("4;255;?") || c.palette_color(255) != (style.RGBA{Red: 0xee, Green: 0xee, Blue: 0xee}) {
		t.Fatalf("palette color the terminal does not have: %v", c.palette_color(255))
	}
}

const sb_columns, sb_rows, sb_cw, sb_ch = 10, 5, 10, 20

// A pager showing lines of text, with the scrollbar of the options
func scrollbar_app(t *testing.T, num_lines int, opts scrollbar_options) (*app, *sim_terminal) {
	t.Helper()
	var b strings.Builder
	for i := range num_lines {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return scrollbar_app_of(t, b.String(), opts)
}

// A pager showing the data, with the scrollbar of the options
func scrollbar_app_of(t *testing.T, data string, opts scrollbar_options) (*app, *sim_terminal) {
	t.Helper()
	s := NewSource()
	s.Feed([]byte(data))
	a := new_test_app(t, s, false)
	a.input_done.Store(true)
	a.scrollbar.opts = &opts
	term := new_sim_terminal(t, sb_columns, sb_rows)
	a.term = term
	a.set_size(loop.ScreenSize{WidthCells: sb_columns, HeightCells: sb_rows + 1, CellWidth: sb_cw, CellHeight: sb_ch})
	if err := a.view.SetSize(sb_columns, sb_rows); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	return a, term
}

// The pixel of the window the image of the scrollbar is placed at, false if it is not
func scrollbar_image_at(term *sim_terminal, id, placement uint32) (x, y int, ok bool) {
	key := [2]string{fmt.Sprint(id), fmt.Sprint(placement)}
	cx, cy, ok := term.image_cell(key)
	if !ok {
		return
	}
	var dx, dy int
	fmt.Sscanf(term.images[key].cmd, "X=%d,Y=%d", &dx, &dy)
	return cx*sb_cw + dx, cy*sb_ch + dy, true
}

// Check that the scrollbar on the terminal is that of the geometry of the
// frame drawn, returning the top of the handle
func check_scrollbar(t *testing.T, a *app, term *sim_terminal, what string) int {
	t.Helper()
	sb := &a.scrollbar
	hovering := sb.hovering || sb.dragging
	g, _, shown := a.scrollbar_geometry(&a.frame, hovering, hovering)
	x, y, placed := scrollbar_image_at(term, sb.ids[sb_handle], 1)
	if placed != shown {
		t.Fatalf("%s: the handle is placed: %v, shown: %v", what, placed, shown)
	}
	if !shown {
		for k := range term.images {
			if k[0] == fmt.Sprint(sb.ids[sb_anchor]) {
				t.Fatalf("%s: the anchor is placed without the scrollbar", what)
			}
		}
		return -1
	}
	if x != g.left || y != g.handle_top {
		t.Fatalf("%s: the handle is at %d,%d not %d,%d", what, x, y, g.left, g.handle_top)
	}
	if ax, ay, _ := term.image_cell([2]string{fmt.Sprint(sb.ids[sb_anchor]), "1"}); ax != sb_columns-1 || ay != sb_rows {
		t.Fatalf("%s: the anchor is at %d,%d", what, ax, ay)
	}
	if im := sb.images[sb.ids[sb_handle]]; im.width != g.width || im.height != g.handle_height {
		t.Fatalf("%s: the image of the handle is %dx%d", what, im.width, im.height)
	}
	if g.track_opacity > 0 {
		// the track is its top, middle and bottom, which cover it
		var covered []int
		for _, id := range []uint32{sb.ids[sb_track_top], sb.ids[sb_track_middle], sb.ids[sb_track_bottom]} {
			for p := uint32(1); ; p++ {
				x, y, ok := scrollbar_image_at(term, id, p)
				if !ok {
					break
				}
				if x != g.left {
					t.Fatalf("%s: the track %d,%d is at %d", what, id, p, x)
				}
				covered = append(covered, y, y+sb.images[id].height)
			}
		}
		if len(covered) != 2*sb_rows {
			t.Fatalf("%s: the parts of the track: %v", what, covered)
		}
		lo, hi := covered[0], covered[1]
		for i := 0; i < len(covered); i += 2 {
			lo, hi = min(lo, covered[i]), max(hi, covered[i+1])
		}
		if lo != g.track_top || hi != g.track_top+g.track_height {
			t.Fatalf("%s: the track is from %d to %d", what, lo, hi)
		}
	}
	return y
}

func TestAppScrollbar(t *testing.T) {
	opts := default_scrollbar_options()
	opts.visibility, opts.min_handle_height, opts.track_opacity, opts.gap = scrollbar_always, 0, 0.5, 0.2
	a, term := scrollbar_app(t, 100, opts)
	if top := check_scrollbar(t, a, term, "start"); top != 2 {
		t.Fatalf("the handle at the start is at %d", top)
	}
	transmissions := term.transmissions
	// scrolling moves the handle, without transmitting images again
	if err := a.dispatch_action("scroll_by", "50"); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	// the track is 96 pixels high, with the gaps, the handle 4, at 50/95 of the rest
	if top := check_scrollbar(t, a, term, "scrolled"); top != 2+48 || term.transmissions != transmissions {
		t.Fatalf("the handle after scrolling is at %d, with %d transmissions", top, term.transmissions-transmissions)
	}
	if s := a.status_text(a.frame.Status); !strings.Contains(s, "55") {
		t.Fatalf("status: %s", s)
	}
	// smooth scrolling does not move the scrollbar with the region
	a.smooth.supported = true
	for _, px := range []float64{7, 7, 30, -11} {
		if err := a.scroll_smoothly(false, px); err != nil {
			t.Fatal(err)
		}
		check_scrollbar(t, a, term, fmt.Sprintf("smooth scroll by %v", px))
	}
	// the colors of the terminal
	if err := a.on_escape_code(loop.OSC, []byte("10;rgb:ff/00/00")); err != nil {
		t.Fatal(err)
	}
	if c := a.scrollbar.images[a.scrollbar.ids[sb_handle]].color; c != (style.RGBA{Red: 0xff}) {
		t.Fatalf("the color of the handle is %v", c)
	}
	check_scrollbar(t, a, term, "color changed")
	// all is drawn again after a resize
	a.set_size(loop.ScreenSize{WidthCells: sb_columns, HeightCells: sb_rows + 1, CellWidth: sb_cw, CellHeight: sb_ch})
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	check_scrollbar(t, a, term, "resized")
	// the scrollbar is not shown over the help, and is shown again after it
	if err := a.show_help(); err != nil {
		t.Fatal(err)
	}
	check_scrollbar(t, a.help, term, "help")
	if err := a.help.dispatch_action("quit", ""); err != nil {
		t.Fatal(err)
	}
	if a.help != nil {
		t.Fatal("the help was not closed")
	}
	check_scrollbar(t, a, term, "help closed")
	// at the end the handle is at the bottom
	if err := a.dispatch_action("scroll_to", "end"); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if top := check_scrollbar(t, a, term, "end"); top != 100-2-4 {
		t.Fatalf("the handle at the end is at %d", top)
	}
	// it is hidden when it is shown only when not at the end
	a.scrollbar.opts.visibility = scrollbar_scrolled
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	check_scrollbar(t, a, term, "hidden at the end")
	if err := a.dispatch_action("scroll_by", "-3"); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	check_scrollbar(t, a, term, "shown again")
}

func TestAppScrollbarMouse(t *testing.T) {
	opts := default_scrollbar_options()
	opts.visibility, opts.min_handle_height = scrollbar_hovered, 1
	a, term := scrollbar_app(t, 100, opts)
	ev := func(etype loop.MouseEventType, buttons loop.MouseButtonFlag, x, y int) *loop.MouseEvent {
		return &loop.MouseEvent{Event_type: etype, Buttons: buttons, Cell: struct{ X, Y int }{x / sb_cw, y / sb_ch}, Pixel: struct{ X, Y int }{x, y}}
	}
	send := func(e *loop.MouseEvent) {
		t.Helper()
		if err := a.on_mouse_event(e); err != nil {
			t.Fatal(err)
		}
	}
	first_line := func() int { return a.frame.Info[0].Line }
	check_scrollbar(t, a, term, "not hovered")
	// hovering shows it, at the hover width
	send(ev(loop.MOUSE_MOVE, 0, 98, 50))
	if !a.scrollbar.hovering || check_scrollbar(t, a, term, "hovered") != 1 || a.scrollbar.images[a.scrollbar.ids[sb_handle]].width != sb_cw {
		t.Fatal("hovering does not show the scrollbar")
	}
	if !cmp.Equal(term.pointers, []loop.PointerShape{loop.DEFAULT_POINTER}) {
		t.Fatalf("pointers: %v", term.pointers)
	}
	// dragging the handle, of 19 pixels, in the track of 98, scrolls by 95
	// lines for each 79 pixels
	send(ev(loop.MOUSE_PRESS, loop.LEFT_MOUSE_BUTTON, 98, 5))
	send(ev(loop.MOUSE_MOVE, loop.LEFT_MOUSE_BUTTON, 98, 45))
	if first_line() != 48 || !a.selection.IsEmpty() {
		t.Fatalf("dragging the handle down by half scrolled to %d", first_line())
	}
	// beyond the window, to the end
	send(ev(loop.MOUSE_MOVE, loop.LEFT_MOUSE_BUTTON, 20, 500))
	if !a.frame.AtEnd || check_scrollbar(t, a, term, "dragged to the end") != 1+79 {
		t.Fatalf("dragging to the end scrolled to %d", first_line())
	}
	if !cmp.Equal(term.pointers, []loop.PointerShape{loop.NS_RESIZE_POINTER}) {
		t.Fatalf("pointers while dragging: %v", term.pointers)
	}
	// released away from the scrollbar, which is hidden again
	send(ev(loop.MOUSE_RELEASE, loop.LEFT_MOUSE_BUTTON, 20, 500))
	if a.scrollbar.dragging || a.scrollbar.hovering || len(term.pointers) != 0 {
		t.Fatalf("the drag did not end: %v", term.pointers)
	}
	check_scrollbar(t, a, term, "released")
	// clicking the track jumps to where it is clicked
	send(ev(loop.MOUSE_PRESS, loop.LEFT_MOUSE_BUTTON, 95, 25))
	send(ev(loop.MOUSE_RELEASE, loop.LEFT_MOUSE_BUTTON, 95, 25))
	if first_line() != 23 {
		t.Fatalf("clicking the track scrolled to %d", first_line())
	}
	// or by a page towards it
	a.scrollbar.opts.jump_on_click = false
	send(ev(loop.MOUSE_PRESS, loop.LEFT_MOUSE_BUTTON, 95, 90))
	send(ev(loop.MOUSE_RELEASE, loop.LEFT_MOUSE_BUTTON, 95, 90))
	// a page overlaps the previous one by a row
	if first_line() != 23+sb_rows-1 {
		t.Fatalf("clicking the track below the handle scrolled to %d", first_line())
	}
	send(ev(loop.MOUSE_LEAVE, 0, 0, 0))
	if a.scrollbar.hovering || len(term.pointers) != 0 {
		t.Fatal("the mouse leaving the window does not stop hovering")
	}
	check_scrollbar(t, a, term, "left")
	// a selection is made over the scrollbar when it does not take the mouse
	a.scrollbar.opts.interactive = false
	send(ev(loop.MOUSE_PRESS, loop.LEFT_MOUSE_BUTTON, 95, 25))
	send(ev(loop.MOUSE_MOVE, loop.LEFT_MOUSE_BUTTON, 25, 65))
	send(ev(loop.MOUSE_RELEASE, loop.LEFT_MOUSE_BUTTON, 25, 65))
	if a.selection.IsEmpty() || a.scrollbar.hovering {
		t.Fatal("the scrollbar that is not interactive took the mouse")
	}
}

// An image of a pixel with the id, transmitted and placed
func image_with_id(id uint32) string {
	return fmt.Sprintf("\x1b_Ga=T,q=2,i=%d,f=24,s=1,v=1;AAAA\x1b\\", id)
}

func TestAppScrollbarImageIds(t *testing.T) {
	opts := default_scrollbar_options()
	opts.visibility, opts.track_opacity = scrollbar_always, 0.5
	// the input has an image with the first id the scrollbar would have, and
	// one without an id, which vt.Images gives the largest id
	data := image_with_id(scrollbar_max_id) + "\x1b_Ga=T,q=2,f=24,s=1,v=1;AAAA\x1b\\" + strings.Repeat("line\n", 50)
	a, term := scrollbar_app_of(t, data, opts)
	sb := &a.scrollbar
	if a.src.ImageIdsUsed(sb.ids[:]...) || !a.src.ImageIdsUsed(scrollbar_max_id) {
		t.Fatalf("the scrollbar has the ids of images of the input: %v", sb.ids)
	}
	check_scrollbar(t, a, term, "ids chosen")
	// input with an image with the id of the handle, which is drawn with other ids
	handle := sb.ids[sb_handle]
	a.src.Feed([]byte(image_with_id(handle) + "end\n"))
	a.input_changed.Store(true)
	if err := a.dispatch_action("scroll_to", "end"); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if a.src.ImageIdsUsed(sb.ids[:]...) {
		t.Fatalf("the scrollbar has the ids of images of the input: %v", sb.ids)
	}
	if _, ok := term.images[[2]string{fmt.Sprint(handle), fmt.Sprint(first_placement_id + a.images.next_id)}]; !ok {
		t.Fatalf("the image of the input is not shown: %v", term.images_placed())
	}
	check_scrollbar(t, a, term, "ids changed")
}

func TestAppScrollbarKeepsImages(t *testing.T) {
	opts := default_scrollbar_options()
	opts.visibility = scrollbar_hovered
	a, term := scrollbar_app(t, 100, opts)
	hover := func(x int) {
		t.Helper()
		if err := a.on_mouse_event(&loop.MouseEvent{Event_type: loop.MOUSE_MOVE, Pixel: struct{ X, Y int }{x, 50}}); err != nil {
			t.Fatal(err)
		}
		check_scrollbar(t, a, term, fmt.Sprintf("hovering at %d", x))
	}
	hover(98)
	transmissions := term.transmissions
	hover(10)
	hover(98)
	if term.transmissions != transmissions {
		t.Fatalf("showing the scrollbar again transmitted %d images", term.transmissions-transmissions)
	}
	// the help, and after the terminal deleted the images, as it does when
	// the pager resumes after it was suspended
	if err := a.show_help(); err != nil {
		t.Fatal(err)
	}
	a.help.scrollbar.opts.visibility = scrollbar_always
	if err := a.help.draw(); err != nil {
		t.Fatal(err)
	}
	check_scrollbar(t, a.help, term, "help")
	term.transmitted, term.images = nil, nil
	a.scrollbars_lost()
	if err := a.help.draw(); err != nil {
		t.Fatal(err)
	}
	check_scrollbar(t, a.help, term, "help after resuming")
}
