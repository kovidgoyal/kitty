// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math/rand/v2"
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
		{"w=30,h=50,c=0,r=0", 2, 5, false, [2]int{}, "", "below the view"},
		{"w=30,h=50,c=0,r=0", 2, -3, false, [2]int{}, "", "above the view"},
		{"w=30,h=50,c=0,r=0", 8, 0, true, [2]int{8, 0}, "x=0,y=0,w=20,h=50,c=0,r=0,X=0,Y=0,z=0", "cut by the right side"},
		// 35 pixels high and wide, the 15 pixels cut from the top are 17 of the 40 of the image
		{"x=0,y=0,w=40,h=40,r=2,Y=5,z=-1", 0, -1, true, [2]int{0, 0}, "x=0,y=17,w=40,h=23,c=0,r=1,X=0,Y=0,z=-1", "rows set, cut at the top"},
		{"x=0,y=0,w=40,h=40,r=2,Y=5", 0, 4, true, [2]int{0, 4}, "x=0,y=0,w=40,h=17,c=0,r=1,X=0,Y=5,z=0", "rows set, cut at the bottom"},
		// 40 pixels wide and 60 high
		{"x=4,y=0,w=20,h=30,c=4", -2, 0, true, [2]int{0, 0}, "x=14,y=0,w=10,h=30,c=2,r=0,X=0,Y=0,z=0", "columns set, cut at the left"},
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
	if v := s.VirtualPlacements(0); len(v) != 1 || !strings.Contains(v[0], "U=1,q=2,i=2,") {
		t.Fatalf("virtual placements: %#v", v)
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
