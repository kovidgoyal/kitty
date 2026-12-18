// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/style"
)

func TestRowEstimator(t *testing.T) {
	e := row_estimator{marks: []row_mark{{line: 2, row: 4}, {line: 10, row: 30}, {line: 20, row: 40}}, num_lines: 30, rows: 70}
	for _, c := range []struct {
		line int
		row  float64
	}{{0, 0}, {1, 2}, {2, 4}, {6, 17}, {10, 30}, {15, 35}, {20, 40}, {25, 55}, {30, 70}} {
		if r := e.row(c.line); r != c.row {
			t.Fatalf("the row of line %d is %v not %v", c.line, r, c.row)
		}
	}
	e = row_estimator{num_lines: 10, rows: 20}
	if r := e.row(5); r != 10 {
		t.Fatalf("the row of line 5 with no marks is %v", r)
	}
}

// The slots of the placements of the image of the scrollbar on the terminal,
// sorted, checking that they are at their slot of the track
func placed_marks(t *testing.T, a *app, term *sim_terminal, id uint32) (ans []int) {
	t.Helper()
	g, _, ok := a.scrollbar_geometry(&a.frame, false, false)
	if !ok {
		t.Fatal("the scrollbar is not shown")
	}
	mh := search_mark_height(sb_ch)
	for k := range term.images {
		if k[0] != fmt.Sprint(id) {
			continue
		}
		var p uint32
		fmt.Sscan(k[1], &p)
		x, y, _ := scrollbar_image_at(term, id, p)
		slot, top := (y-g.track_top)/mh, g.track_top+(y-g.track_top)/mh*mh
		if id == a.scrollbar.ids[sb_current_match] {
			// centered on its slot, see current_mark_top()
			slot = (y - g.track_top + mh/2) / mh
			top = current_mark_top(g, slot, mh)
		}
		if x != g.left || y != top || (id == a.scrollbar.ids[sb_match] && p != uint32(slot+1)) {
			t.Fatalf("the mark %d of %d is at %d,%d", p, id, x, y)
		}
		ans = append(ans, slot)
	}
	slices.Sort(ans)
	return
}

func TestAppScrollbarSearchMarks(t *testing.T) {
	opts := default_scrollbar_options()
	opts.gap = 0
	a, term := scrollbar_app(t, 100, opts)
	sb := &a.scrollbar
	draw := func() {
		t.Helper()
		if err := a.draw(); err != nil {
			t.Fatal(err)
		}
	}
	search := func(query string) *Search {
		t.Helper()
		s, err := NewSearch(a.src, query, false)
		if err != nil {
			t.Fatal(err)
		}
		run_search(t, s)
		a.clear_search()
		a.search.Store(s)
		a.highlight_matches(s)
		draw()
		return s
	}
	// the slot of a line, at the end of the input, which the scrollbar is not shown at when not scrolled
	if err := a.dispatch_action("scroll_to", "end"); err != nil {
		t.Fatal(err)
	}
	draw()
	if _, _, ok := a.scrollbar_geometry(&a.frame, false, false); ok {
		t.Fatal("the scrollbar is shown at the end without a search")
	}
	pos, _ := frame_position(&a.frame)
	if !pos.rows {
		t.Fatal("the rows are not counted")
	}
	num_slots := sb_rows * sb_ch / search_mark_height(sb_ch)
	slot := func(line int) int { return line * num_slots / pos.total }
	search("line 1")
	want := []int{}
	for _, line := range []int{1, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19} {
		if n := slot(line); len(want) == 0 || want[len(want)-1] != n {
			want = append(want, n)
		}
	}
	if d := cmp.Diff(want, placed_marks(t, a, term, sb.ids[sb_match])); d != "" {
		t.Fatalf("the marks of the matches, shown at the end:\n%s", d)
	}
	if m := placed_marks(t, a, term, sb.ids[sb_current_match]); len(m) != 0 {
		t.Fatalf("the mark of the current match without one: %v", m)
	}
	transmissions := term.transmissions
	// the current match
	if err := a.view.ShowMatch(Match{Line: 15, Start: 0, End: 6}); err != nil {
		t.Fatal(err)
	}
	draw()
	if d := cmp.Diff([]int{slot(15)}, placed_marks(t, a, term, sb.ids[sb_current_match])); d != "" {
		t.Fatalf("the mark of the current match:\n%s", d)
	}
	if term.transmissions != transmissions+1 {
		t.Fatalf("the mark of the current match transmitted %d images", term.transmissions-transmissions)
	}
	// the marks are above the handle, the current one above the others, and
	// a pixel less high than a slot, so that those of adjacent slots are apart
	z := func(id uint32, p int) (ans int) {
		t.Helper()
		k := [2]string{fmt.Sprint(id), fmt.Sprint(p)}
		if _, ok := term.images[k]; !ok {
			t.Fatalf("image %v is not placed", k)
		}
		fmt.Sscanf(term.images[k].cmd[strings.Index(term.images[k].cmd, "z="):], "z=%d", &ans)
		return
	}
	if h, m, c := z(sb.ids[sb_handle], 1), z(sb.ids[sb_match], want[0]+1), z(sb.ids[sb_current_match], 1); !(h < m && m < c) {
		t.Fatalf("the z-index of the handle: %d, of the marks: %d, of the current mark: %d", h, m, c)
	}
	if im := sb.images[sb.ids[sb_match]]; im.height != search_mark_height(sb_ch)-1 {
		t.Fatalf("the image of the marks is %d pixels high", im.height)
	}
	// the handle in the color of kitty.conf, unless the pager has one, and the
	// track, of a color of the palette, in that of the terminal
	if im := sb.images[sb.ids[sb_handle]]; im.color != sb.colors.resolve(sb.opts.handle_color, false) {
		t.Fatalf("the color of the handle of kitty.conf: %v", im.color)
	}
	// that kitty reported, which can be other than that of kitty.conf
	if err := a.on_escape_code(loop.OSC, []byte("21;scrollbar_handle_color=rgb:00/00/ff")); err != nil {
		t.Fatal(err)
	}
	if im := sb.images[sb.ids[sb_handle]]; im.color != (style.RGBA{Blue: 0xff}) {
		t.Fatalf("the color of the handle kitty reported: %v", im.color)
	}
	a.colors.scrollbar_handle = style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{Color: style.RGBA{Red: 0xff}}}
	a.colors.scrollbar_track = style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{IsIndex: true, Index: 2}}
	track_opacity := sb.opts.track_opacity
	sb.opts.track_opacity = 0.5
	draw()
	if im := sb.images[sb.ids[sb_handle]]; im.color != (style.RGBA{Red: 0xff}) {
		t.Fatalf("the color of the handle of the pager: %v", im.color)
	}
	if im := sb.images[sb.ids[sb_track_top]]; im.color != sb.colors.palette_color(2) {
		t.Fatalf("the color of the track of the pager: %v", im.color)
	}
	a.colors.scrollbar_handle.IsAuto, a.colors.scrollbar_track.IsAuto = true, true
	sb.colors.has_kitty_colors[kitty_scrollbar_handle_color] = false
	sb.opts.track_opacity = track_opacity
	draw()
	// the colors of the palette of the terminal are drawn by it, except the special ones
	g, _, _ := a.scrollbar_geometry(&a.frame, false, false)
	mark_color := func(index uint8) {
		a.conf.Dark_search_bg = style.AutoColorOrIndex{ColorOrIndex: style.ColorOrIndex{IsIndex: true, Index: index}}
		a.update_colors()
		draw()
	}
	mark_color(3)
	if im, want := term.image(sb.ids[sb_match]), fmt.Sprintf("f=16,s=%d,v=2 %v", g.width, slices.Repeat([]byte{3, 255}, 2*g.width)); im != want {
		t.Fatalf("the image of the marks of a color of the palette: %s", im)
	}
	mark_color(255)
	if im := term.image(sb.ids[sb_match]); !strings.HasPrefix(im, fmt.Sprintf("f=,s=%d,v=2 [238 238 238 255 ", g.width)) {
		t.Fatalf("the image of the marks of a special color of the palette: %s", im)
	}
	// in the color the terminal replied its palette has
	if err := a.on_escape_code(loop.OSC, []byte("4;255;rgb:12/34/56")); err != nil {
		t.Fatal(err)
	}
	if im := term.image(sb.ids[sb_match]); !strings.HasPrefix(im, fmt.Sprintf("f=,s=%d,v=2 [18 52 86 255 ", g.width)) {
		t.Fatalf("the image of the marks of a special color of the palette of the terminal: %s", im)
	}
	if len(placed_marks(t, a, term, sb.ids[sb_match])) != len(want) {
		t.Fatal("the marks are not placed again after the image changed")
	}
	// another search, with many more matches, has no more marks than slots,
	// and re-uses the images of the marks
	transmissions = term.transmissions
	search("line")
	if m := placed_marks(t, a, term, sb.ids[sb_match]); len(m) != num_slots || m[0] != 0 || m[len(m)-1] != num_slots-1 {
		t.Fatalf("the marks of the matches of every line: %v", m)
	}
	if term.transmissions != transmissions {
		t.Fatalf("the other search transmitted %d images", term.transmissions-transmissions)
	}
	// no marks without the option, nor after the search is cleared
	a.conf.Scrollbar_search_marks = false
	if err := a.dispatch_action("scroll_to", "end"); err != nil {
		t.Fatal(err)
	}
	draw()
	if _, _, ok := a.scrollbar_geometry(&a.frame, false, false); ok {
		t.Fatal("the scrollbar is shown at the end without the marks")
	}
	a.conf.Scrollbar_search_marks = true
	if err := a.dispatch_action("scroll_by", "-50"); err != nil {
		t.Fatal(err)
	}
	draw()
	if len(placed_marks(t, a, term, sb.ids[sb_match])) != num_slots {
		t.Fatal("the marks are not shown again")
	}
	a.clear_search()
	draw()
	if m := placed_marks(t, a, term, sb.ids[sb_match]); len(m) != 0 {
		t.Fatalf("the marks after the search is cleared: %v", m)
	}
	check_scrollbar(t, a, term, "search cleared")
}
