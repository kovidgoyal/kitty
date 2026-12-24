// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/vt"
)

// A placement parsed from the escape code kitty writes for the pager
func test_placement(t *testing.T, keys string) placement {
	t.Helper()
	var g vt.GraphicsCommand
	p := vt.NewParser(&graphics_catcher{f: func(c *vt.GraphicsCommand) { g = *c }})
	p.Parse([]byte("\x1b_Ga=p,q=2,C=1,i=3,p=0," + keys + "\x1b\\"))
	if g.Action != 'p' {
		t.Fatalf("not parsed: %s", keys)
	}
	return placement{g: g}
}

type graphics_catcher struct {
	vt.NoopHandler
	f func(*vt.GraphicsCommand)
}

func (h *graphics_catcher) HandleGraphicsCommand(cmd *vt.GraphicsCommand, payload []byte) { h.f(cmd) }

func TestImageShown(t *testing.T) {
	const cw, ch, columns, height = 10, 20, 10, 5
	for _, c := range []struct {
		keys    string
		x, y    int
		ok      bool
		at      [2]int
		cmd     string
		comment string
	}{
		{"w=30,h=50,c=0,r=0", 2, 1, true, [2]int{2, 1}, "x=0,y=0,w=30,h=50,c=0,r=0,X=0,Y=0,z=0", "all of it shown"},
		{"w=30,h=50,c=0,r=0", 2, -1, true, [2]int{2, 0}, "x=0,y=20,w=30,h=30,c=0,r=0,X=0,Y=0,z=0", "the first row cut"},
		{"w=30,h=50,c=0,r=0", 2, 3, true, [2]int{2, 3}, "x=0,y=0,w=30,h=40,c=0,r=0,X=0,Y=0,z=0", "cut by the bottom"},
		{"w=30,h=50,c=0,r=0,k=1", 2, -1, true, [2]int{2, 0}, "x=0,y=20,w=30,h=30,c=0,r=0,X=0,Y=0,z=0,k=1", "clamped sampling is kept"},
		{"w=30,h=50,c=0,r=0,k=2", 2, 1, true, [2]int{2, 1}, "x=0,y=0,w=30,h=50,c=0,r=0,X=0,Y=0,z=0,k=2", "nearest sampling is kept"},
		{"w=30,h=50,c=0,r=0", 2, 5, false, [2]int{}, "", "below the view"},
		{"w=30,h=50,c=0,r=0", 2, -3, false, [2]int{}, "", "above the view"},
		{"w=30,h=50,c=0,r=0", 8, 0, true, [2]int{8, 0}, "x=0,y=0,w=20,h=50,c=0,r=0,X=0,Y=0,z=0", "cut by the right side"},
		// 35 pixels high and wide, the 15 pixels cut from the top are 17 of the 40 of the image
		{"x=0,y=0,w=40,h=40,r=2,Y=5,z=-1", 0, -1, true, [2]int{0, 0}, "x=0,y=17,w=40,h=23,c=0,r=1,X=0,Y=0,z=-1", "rows set, cut at the top"},
		{"x=0,y=0,w=40,h=40,r=2,Y=5", 0, 4, true, [2]int{0, 4}, "x=0,y=0,w=40,h=17,c=0,r=1,X=0,Y=5,z=0", "rows set, cut at the bottom"},
		// 40 pixels wide and 60 high
		{"x=4,y=0,w=20,h=30,c=4", -2, 0, true, [2]int{0, 0}, "x=14,y=0,w=10,h=30,c=2,r=0,X=0,Y=0,z=0", "columns set, cut at the left"},
		{"w=30,h=50,X=25,Y=40", 0, 0, true, [2]int{0, 0}, "x=0,y=0,w=30,h=50,c=0,r=0,X=9,Y=19,z=0", "offsets kept within the first cell"},
		{"x=0,y=0,w=200,h=400,c=5,r=9", 0, -4, true, [2]int{0, 0}, "x=0,y=178,w=200,h=222,c=5,r=5,X=0,Y=0,z=0", "box cut at the top"},
	} {
		p := test_placement(t, c.keys)
		s, ok := p.shown(c.x, c.y, columns, height, cw, ch)
		if ok != c.ok {
			t.Fatalf("%s: shown: %v", c.comment, ok)
		}
		if ok {
			if d := cmp.Diff(c.cmd, s.cmd); d != "" || s.x != c.at[0] || s.y != c.at[1] {
				t.Fatalf("%s: at %d,%d not %v\n%s", c.comment, s.x, s.y, c.at, d)
			}
		}
	}
}

// Images placed in lines above the first line shown, which reach it, are
// shown, however far above the checkpoints the window is laid out from are
func TestImagesAbove(t *testing.T) {
	r := rand.New(rand.NewPCG(31, 32))
	var b strings.Builder
	const image_line, image_rows = 50, 30
	for i := range 200 {
		if i == image_line {
			fmt.Fprintf(&b, "\x1b_Ga=p,q=2,C=1,i=7,p=0,x=0,y=0,w=50,h=600,c=0,r=%d,X=0,Y=0,z=0\x1b\\", image_rows)
		}
		fmt.Fprintf(&b, "line %d\n", i)
	}
	s := new_source(r, 64, b.String())
	const columns, height = 20, 10
	ref := full_layout(t, s, columns)
	if len(ref.h.placements) != 1 {
		t.Fatalf("placements: %d", len(ref.h.placements))
	}
	p := &ref.h.placements[0]
	for top := 30; top < 100; top++ {
		v := NewView(s, false)
		// the window is laid out from the checkpoint for the line, not reused
		v.max_lag = 0
		v.SetCellSize(10, 20)
		if err := v.SetSize(columns, height); err != nil {
			t.Fatal(err)
		}
		if err := v.ScrollToLine(top); err != nil {
			t.Fatal(err)
		}
		f, err := v.Render()
		if err != nil {
			t.Fatal(err)
		}
		row := ref.line_start(v.line) + v.skip()
		want, ok := p.shown(p.col, p.row-row, columns, height, 10, 20)
		switch {
		case !ok && len(f.Images) != 0:
			t.Fatalf("top %d: images shown: %v", top, f.Images)
		case ok && (len(f.Images) != 1 || f.Images[0] != want):
			t.Fatalf("top %d: images shown: %#v not %#v", top, f.Images, want)
		}
	}
}

// The reach of images makes the checkpoints below them unsafe for as many lines as they can reach
func TestImageReach(t *testing.T) {
	s := NewSource()
	s.checkpoint_interval = 1
	s.Clear()
	s.Feed([]byte("a\n\x1b_Ga=p,i=1,w=10,h=10,r=3\x1b\\b\nc\nd\ne\n\x1b_Ga=p,U=1,i=2,c=2,r=1\x1b\\f\n"))
	var got []int
	for _, cp := range s.checkpoints {
		got = append(got, cp.image_lines)
	}
	// the image in line 1 reaches lines 2 and 3
	if d := cmp.Diff([]int{0, 0, 1, 2, 0, 0, 0}, got); d != "" {
		t.Fatal(d)
	}
	if v := s.VirtualPlacements(0); len(v) != 1 || !strings.Contains(virtual_placement(&v[0].Cmd), "U=1,q=2,i=2,") {
		t.Fatalf("virtual placements: %#v", v)
	}
	if ids := s.TerminalImages(); !slices.Equal(ids, []uint32{1, 2}) {
		t.Fatalf("terminal images: %v", ids)
	}
	// images the input does not transmit are not placed, unless they are the terminal's
	s.SetTerminalImages(false)
	s.Clear()
	s.Feed([]byte("a\n\x1b_Ga=p,i=1,w=10,h=10,r=3\x1b\\b\n"))
	if ids := s.TerminalImages(); len(ids) != 0 || len(s.scanner.placed) != 0 {
		t.Fatalf("terminal images: %v placed: %v", ids, s.scanner.placed)
	}
}

// An image placed after the text that fills a row, which continues on the
// next row, is placed where the text after it starts, as kitty writes the
// placement before the cell where the image starts
func TestImageAtWrap(t *testing.T) {
	r := rand.New(rand.NewPCG(41, 42))
	s := new_source(r, 64, "abcd\x1b_Ga=p,i=1,w=10,h=10\x1b\\ef\nghij\x1b_Ga=p,i=2,w=10,h=10\x1b\\\n")
	w := full_layout(t, s, 4)
	var got [][2]int
	for _, p := range w.h.placements {
		got = append(got, [2]int{p.row, p.col})
	}
	// kitty does not write the placement of an image that starts after a full
	// row, as it is not shown, so one at the end of a line is at the start of
	// the row the line would wrap to
	if d := cmp.Diff([][2]int{{1, 0}, {3, 0}}, got); d != "" {
		t.Fatal(d)
	}
}

// Input that transmits its images, which are placed as the terminal would
// place them, wherever the windows that lay out the input start
func TestImagesTransmittedInInput(t *testing.T) {
	r := rand.New(rand.NewPCG(51, 52))
	pixels := func(n int) string { return base64.StdEncoding.EncodeToString(make([]byte, 3*n)) }
	var b strings.Builder
	for i := range 60 {
		switch i % 10 {
		case 1:
			// transmitted and placed, with the same id every time, which replaces the image
			fmt.Fprintf(&b, "\x1b_Ga=T,i=1,f=24,s=%d,v=1,c=2;%s\x1b\\", 1+i, pixels(1+i))
		case 3:
			// transmitted without an id, in chunks
			fmt.Fprintf(&b, "\x1b_Ga=T,f=24,s=2,v=1,m=1;%s\x1b\\\x1b_Gm=0;%s\x1b\\", pixels(1), pixels(1))
		case 5:
			fmt.Fprintf(&b, "\x1b_Ga=t,I=%d,f=24,s=1,v=1;%s\x1b\\", i, pixels(1))
		case 6:
			fmt.Fprintf(&b, "a\x1b_Ga=p,I=%d,r=2\x1b\\", i-1)
		case 8:
			// an image the terminal has, as kitty writes them for the scrollback
			b.WriteString("\x1b_Ga=p,q=2,C=1,i=300,p=0,x=0,y=0,w=30,h=50,c=0,r=0,X=0,Y=0,z=0\x1b\\")
		}
		fmt.Fprintf(&b, "line %d\n", i)
	}
	s := new_source(r, 1, b.String())
	desc := func(ps []placement, after int) (ans []string) {
		for _, p := range ps {
			if p.n > after {
				ans = append(ans, fmt.Sprintf("%d %d i=%d w=%d h=%d c=%d r=%d", p.n, p.image, p.g.Id, p.g.Width, p.g.Height, p.g.Num_cells, p.g.Num_lines))
			}
		}
		return
	}
	ref := full_layout(t, s, 20)
	all := desc(ref.h.placements, 0)
	if len(all) != 24 {
		t.Fatalf("placements: %d\n%s", len(all), strings.Join(all, "\n"))
	}
	// placements are numbered by the command that placed them, the source
	// rectangle is that of the image, images without an id get one, those
	// with a number have the id the terminal gives them
	if d := cmp.Diff([]string{
		"1 1 i=1 w=2 h=1 c=2 r=0", "3 2 i=4294967295 w=2 h=1 c=0 r=0", "5 3 i=2 w=1 h=1 c=0 r=2",
		"6 0 i=300 w=30 h=50 c=0 r=0", "7 4 i=1 w=12 h=1 c=2 r=0", "9 5 i=4294967294 w=2 h=1 c=0 r=0",
	}, all[:6]); d != "" {
		t.Fatal(d)
	}
	seen := map[uint64]bool{}
	for _, p := range ref.h.placements {
		if p.image != 0 {
			_, _, _, _, ok := s.ImagePixels(p.image)
			// only the last transmission of the image with id 1 is shown
			if ok != (p.g.Id != 1 || p.g.Width == 52) || seen[p.image] {
				t.Fatalf("placement %d of image %d: exists: %v, seen: %v", p.n, p.image, ok, seen[p.image])
			}
			seen[p.image] = true
		}
	}
	generation, _, _ := s.State()
	for _, cp := range s.checkpoints {
		w, err := new_window(s, generation, cp, layout{wrap: true, columns: 20}, vt.UnlimitedScrollback, nil)
		if err != nil {
			t.Fatal(err)
		}
		for w.parse_more() {
		}
		if d := cmp.Diff(desc(ref.h.placements, cp.graphics), desc(w.h.placements, 0)); d != "" {
			t.Fatalf("laid out from line %d:\n%s", cp.line, d)
		}
	}
}

// The rows of a long line, which the layout cache has checkpoints in, are laid
// out from those checkpoints, unless an image placed before one reaches it
func TestImagesAboveWithLayoutCache(t *testing.T) {
	const x_per_row = 20
	image := func(rows int) string {
		return fmt.Sprintf("\x1b_Ga=p,q=2,C=1,i=7,p=0,x=0,y=0,w=50,h=600,c=0,r=%d,X=0,Y=0,z=0\x1b\\", rows)
	}
	// an image at the start of the long line, and one in it, before its first
	// checkpoint, that reaches the rows of its second one
	first := row_checkpoint_interval - 200
	text := "a\n" + image(30) + strings.Repeat("x", first) + image(1000) + strings.Repeat("x", 4*row_checkpoint_interval) + "\nb\n"
	s := NewSource()
	s.Feed([]byte(text))
	v := NewView(s, false)
	v.max_lag = 0
	v.SetCellSize(10, 20)
	if err := v.SetSize(x_per_row, 10); err != nil {
		t.Fatal(err)
	}
	// lays out all of the long line, as the images in it can reach the line after it
	if err := v.ScrollToLine(2); err != nil {
		t.Fatal(err)
	}
	cps := v.cache().checkpoints
	if len(cps) < 3 {
		t.Fatalf("checkpoints: %d", len(cps))
	}
	image_row := first / x_per_row
	for _, c := range cps {
		if want := c.row >= image_row+1000; c.clear_of_images != want {
			t.Fatalf("checkpoint at row %d is clear of images: %v", c.row, c.clear_of_images)
		}
	}
	// the rows after a checkpoint clear of the images
	far := 4 * row_checkpoint_interval / x_per_row
	for _, row := range []int{10, image_row + 900, image_row + 1100, far} {
		cp := v.checkpoint_for(1, row)
		switch {
		case row < 30 && cp.graphics > 0, row < image_row+1000 && cp.graphics > 1, !cp.clear_of_images && cp.graphics > 0:
			t.Fatalf("row %d is laid out from after an image that reaches it: %#v", row, cp)
		case row == far && (cp.line != 1 || cp.row < image_row+1000):
			t.Fatalf("row %d is not laid out from the layout cache: %#v", row, cp)
		}
	}
}

// A window laid out from a checkpoint that an image placed before it reaches
// does not know of the image, so no checkpoint it adds to the layout cache in
// the rows the image can reach is clear of images
func TestImagesReachCheckpointsOfLaterWindows(t *testing.T) {
	const columns = 20
	at := row_checkpoint_interval - 200
	text := "a\n" + strings.Repeat("x", at) + "\x1b_Ga=p,q=2,C=1,i=7,p=0,x=0,y=0,w=50,h=600,c=0,r=1000,X=0,Y=0,z=0\x1b\\" +
		strings.Repeat("x", 4*row_checkpoint_interval) + "\nb\n"
	s := NewSource()
	s.Feed([]byte(text))
	generation, _, _ := s.State()
	_, start, ok := s.CheckpointForLine(generation, 1)
	if !ok || !start.clear_of_images {
		t.Fatalf("checkpoint of the line: %#v", start)
	}
	cache := new_layout_cache()
	l := layout{wrap: true, columns: columns}
	w, err := new_window(s, generation, start, l, 100, cache)
	if err != nil {
		t.Fatal(err)
	}
	image_row := at / columns
	w.parse_to_row(image_row + 100)
	if len(cache.checkpoints) != 1 || cache.checkpoints[0].clear_of_images {
		t.Fatalf("checkpoints: %#v", cache.checkpoints)
	}
	// the rest of the line, laid out from the checkpoint after the image
	if w, err = new_window(s, generation, cache.checkpoints[0], l, 100, cache); err != nil {
		t.Fatal(err)
	}
	w.parse_to_end()
	if len(cache.checkpoints) < 3 {
		t.Fatalf("checkpoints: %d", len(cache.checkpoints))
	}
	for _, c := range cache.checkpoints {
		if c.row < image_row+1000 && c.clear_of_images {
			t.Fatalf("the checkpoint at row %d is clear of the image placed at row %d", c.row, image_row)
		}
	}
}

// When lines are not wrapped, an image placed in the part of a long line that
// is skipped, as it is outside the band, is shown where it reaches the band
func TestImagesInSkippedPartOfLine(t *testing.T) {
	// a long line that takes up few columns, with an image wider than it
	// after the first step of parsing in the line, see window.parse_more()
	text := "a\nxx" + strings.Repeat("x\b", parse_step) + "\x1b_Ga=p,q=2,C=1,i=7,p=0,x=0,y=0,w=50,h=10,c=400,r=1,X=0,Y=0,z=0\x1b\\" +
		strings.Repeat("x\b", row_checkpoint_interval) + "yy\n" + strings.Repeat("b", 400) + "\n"
	s := new_source(rand.New(rand.NewPCG(41, 42)), 64, text)
	v := NewView(s, false)
	v.max_lag = 0
	v.SetCellSize(10, 20)
	if err := v.SetSize(20, 5); err != nil {
		t.Fatal(err)
	}
	if err := v.SetWrap(false); err != nil {
		t.Fatal(err)
	}
	for _, x := range []int{0, 300, 0, 300} {
		if err := v.ScrollSideways(x - v.X()); err != nil {
			t.Fatal(err)
		}
		f, err := v.Render()
		if err != nil {
			t.Fatal(err)
		}
		if len(f.Images) != 1 || f.Images[0].y != 1 {
			t.Fatalf("at column %d images shown: %#v", v.X(), f.Images)
		}
	}
	if info := v.cache().lines[1]; info == nil || len(info.placements) != 1 {
		t.Fatalf("the line is not known: %#v", info)
	}
}

// When the input starts again, as a followed file is truncated, its images are
// those of the new input, even when they have the ids of the old ones
func TestImagesOfInputStartedAgain(t *testing.T) {
	s := NewSource()
	transmit := func(rgb byte) string {
		return "\x1b_Ga=T,q=2,i=5,f=24,s=1,v=1;" + base64.StdEncoding.EncodeToString([]byte{rgb, rgb, rgb}) + "\x1b\\"
	}
	virtual := "\x1b_Ga=p,U=1,q=2,i=5,p=1,c=1,r=1\x1b\\"
	s.Feed([]byte("a" + transmit(1) + virtual + "b\n"))
	a := new_test_app(t, s, false)
	term := new_sim_terminal(t, 10, 3)
	a.term = term
	a.columns = 10
	a.view.SetCellSize(10, 20)
	if err := a.view.SetSize(10, 3); err != nil {
		t.Fatal(err)
	}
	a.input_changed.Store(true)
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if len(term.images) != 1 || term.image(5) != "f=24,s=1,v=1 [1 1 1]" || len(term.virtual) != 1 {
		t.Fatalf("images: %v %q virtual: %v", term.images, term.image(5), term.virtual)
	}
	for k := range term.images {
		if pid, _ := strconv.Atoi(k[1]); pid <= first_placement_id {
			t.Fatalf("the placement id %d can be that of a virtual placement of the input", pid)
		}
	}
	s.Clear()
	s.Feed([]byte("c" + transmit(2) + virtual + "d\n"))
	a.input_changed.Store(true)
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if len(term.images) != 1 || term.image(5) != "f=24,s=1,v=1 [2 2 2]" || len(term.virtual) != 2 {
		t.Fatalf("images: %v %q virtual: %v", term.images, term.image(5), term.virtual)
	}
}
