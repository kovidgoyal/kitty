// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kovidgoyal/imaging"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

const anim_width, anim_height = 20, 10

// A GIF whose frames are of parts of it, with transparency and every kind of disposal
func test_animation(t *testing.T, num int) []byte {
	t.Helper()
	r := rand.New(rand.NewPCG(1, 2))
	pal := color.Palette{color.Transparent, color.White, color.NRGBA{255, 0, 0, 255}, color.NRGBA{0, 0, 255, 255}}
	g := gif.GIF{Config: image.Config{ColorModel: pal, Width: anim_width, Height: anim_height}}
	for i := range num {
		b := image.Rect(0, 0, anim_width, anim_height)
		if i > 0 {
			x, y := r.IntN(anim_width-1), r.IntN(anim_height-1)
			b = image.Rect(x, y, x+1+r.IntN(anim_width-x), y+1+r.IntN(anim_height-y))
		}
		f := image.NewPaletted(b, pal)
		for j := range f.Pix {
			f.Pix[j] = uint8(r.IntN(len(pal)))
		}
		g.Image, g.Delay = append(g.Image, f), append(g.Delay, 1+r.IntN(5))
		g.Disposal = append(g.Disposal, []byte{gif.DisposalNone, gif.DisposalBackground, gif.DisposalPrevious}[r.IntN(3)])
	}
	if num > 3 {
		// not shown
		g.Delay[2] = 0
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, &g); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The frames of an image on a terminal, in RGBA, and the keys of the commands that control it
type sim_animation struct {
	t             *testing.T
	width         int
	frames        [][]byte
	gaps          []int
	controls      []string
	num_unreplied int
}

func (self *sim_animation) write(text string) {
	self.t.Helper()
	for _, code := range strings.SplitAfter(text, "\x1b\\") {
		g, ok := parse_graphics_command(code)
		if !ok {
			continue
		}
		num := func(key string) int { n, _ := strconv.Atoi(g[key]); return n }
		switch g["a"] {
		case "a":
			if num("z") != 0 {
				self.gaps[num("r")-1] = num("z")
			} else {
				self.controls = append(self.controls, "s="+g["s"])
			}
			continue
		case "f":
		default:
			continue
		}
		_, payload, _ := strings.Cut(strings.TrimSuffix(code, "\x1b\\"), ";")
		data, err := base64.RawStdEncoding.DecodeString(payload)
		if err != nil {
			self.t.Fatal(err)
		}
		if g["X"] != "1" || g["f"] != "" || g["o"] != "" || len(data) != 4*num("s")*num("v") {
			self.t.Fatalf("unexpected frame: %v", g)
		}
		n := num("r")
		if n == len(self.frames)+1 {
			if num("c") != n-1 || g["q"] != "" {
				self.t.Fatalf("unexpected new frame: %v", g)
			}
			self.frames = append(self.frames, slices.Clone(self.frames[n-2]))
			self.gaps = append(self.gaps, num("z"))
			self.num_unreplied++
		} else if n != 1 || g["q"] != "2" {
			self.t.Fatalf("unexpected change to a frame: %v", g)
		}
		for y := range num("v") {
			copy(self.frames[n-1][4*((num("y")+y)*self.width+num("x")):], data[4*y*num("s"):4*(y+1)*num("s")])
		}
	}
}

// A terminal that also plays animations
type anim_terminal struct {
	*sim_terminal
	anim *sim_animation
}

func (self *anim_terminal) write(text string) {
	for _, code := range strings.SplitAfter(text, "\x1b\\") {
		if g, ok := parse_graphics_command(code); ok && (g["a"] == "f" || g["a"] == "a") {
			self.anim.write(code)
		} else {
			self.sim_terminal.write(code)
		}
	}
}

// Show the animation in a window of the size in cells of 1x2 pixels
func animation_app(t *testing.T, data []byte, columns, rows int) (*app, *anim_terminal) {
	t.Helper()
	p, err := decode_picture(data)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSource()
	s.SetPicture(p)
	a := new_test_app(t, s, false)
	a.input_done.Store(true)
	term := &anim_terminal{sim_terminal: new_sim_terminal(t, columns, rows), anim: &sim_animation{t: t}}
	a.term = term
	if err := a.resize(loop.ScreenSize{WidthCells: uint(columns), HeightCells: uint(rows + status_rows), CellWidth: 1, CellHeight: 2}); err != nil {
		t.Fatal(err)
	}
	an := a.images.animation
	if an == nil {
		t.Fatal("no animation started")
	}
	pixels, _, width, _, _ := s.ImagePixels(picture_key(int(an.id) - first_picture_id))
	term.anim.width, term.anim.frames, term.anim.gaps = int(width), [][]byte{slices.Clone(pixels)}, []int{0}
	return a, term
}

func frame_reply(t *testing.T, a *app, frame int, msg string) {
	t.Helper()
	gc := graphics.GraphicsCommandFromAPC(fmt.Appendf(nil, "Gi=%d,r=%d;%s", a.images.animation.id, frame, msg))
	if err := a.on_graphics_reply(gc); err != nil {
		t.Fatal(err)
	}
}

// Send frames until done, which is called in every step
func run_animation(t *testing.T, a *app, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		a.images.send_frames(a.term)
	}
}

// The terminal ends up with the frames of the animation as they are in full
//
//kitty:race
func TestAnimation(t *testing.T) {
	data := test_animation(t, 30)
	for _, level := range []int{0, 1} {
		a, term := animation_app(t, data, anim_width>>level, 5)
		an, sim := a.images.animation, term.anim
		if int(an.id) != first_picture_id+level {
			t.Fatalf("shown at the wrong size: %d", an.id)
		}
		replied := 1
		run_animation(t, a, func() bool {
			limit := max_frames_in_flight
			if replied == 1 {
				limit = 1
			}
			if sim.num_unreplied > limit {
				t.Fatalf("%d frames sent without waiting for replies", sim.num_unreplied)
			}
			if sim.num_unreplied > 0 {
				sim.num_unreplied--
				replied++
				frame_reply(t, a, replied, "OK")
			}
			return an.finished && sim.num_unreplied == 0
		})
		if fmt.Sprint(sim.controls) != "[s=2 s=3]" {
			t.Fatalf("controlled with: %v", sim.controls)
		}
		expected, err := decode_all_frames(data)
		if err != nil {
			t.Fatal(err)
		}
		expected.Coalesce()
		n, last, gap := 0, []byte(nil), 0
		check_gap := func() {
			if n > 0 && sim.gaps[n-1] != gap {
				t.Fatalf("frame %d is shown for %dms not %d", n, sim.gaps[n-1], gap)
			}
		}
		for i, f := range expected.Frames {
			if f.Delay <= 0 {
				continue
			}
			w, h := a.src.Picture().size_at_level(level)
			pixels := imaging.AsRGBAData8(f.Image)
			if level > 0 {
				pixels = imaging.AsRGBAData8(imaging.ResizeWithOpacity(f.Image, w, h, imaging.Box, false))
			}
			if bytes.Equal(pixels, last) {
				// the same as the one before, which is shown for longer
				gap += int(f.Delay.Milliseconds())
				continue
			}
			check_gap()
			if n >= len(sim.frames) || !bytes.Equal(sim.frames[n], pixels) {
				t.Fatalf("level %d: frame %d is not as expected", level, i)
			}
			n, last, gap = n+1, pixels, int(f.Delay.Milliseconds())
		}
		check_gap()
		if n != len(sim.frames) || n < 25 {
			t.Fatalf("%d frames sent instead of %d", len(sim.frames), n)
		}
	}
}

func TestAnimationFramesMerged(t *testing.T) {
	img := func(c color.Color) image.Image { return imaging.New(4, 4, c) }
	frame := func(n int, c color.Color) *imaging.Frame {
		return &imaging.Frame{Number: uint(n), Image: img(c), Delay: 10 * time.Millisecond, Replace: true}
	}
	p := &picture{width: 4, height: 4}
	anim := &imaging.Image{Frames: []*imaging.Frame{frame(1, color.White), frame(2, color.White), frame(3, color.Black), frame(4, color.Black)}}
	var got []string
	for f := range p.animation_frames(anim, 0, imaging.AsRGBAData8(img(color.White))) {
		got = append(got, fmt.Sprint(f.number, f.rect, len(f.data), f.gap))
	}
	if expected := []string{"1 (0,0)-(0,0) 0 20", "2 (0,0)-(4,4) 64 20"}; !slices.Equal(got, expected) {
		t.Fatalf("%v", got)
	}
	// a change in the middle
	a, b := make([]byte, 4*5*4), make([]byte, 4*5*4)
	b[4*(5*1+3)], b[4*(5*2+1)+3] = 1, 1
	if r := changed_part(a, b, 5); r != image.Rect(1, 1, 4, 3) {
		t.Fatalf("changed part: %s", r)
	}
}

func TestAnimationStops(t *testing.T) {
	data := test_animation(t, 30)
	a, term := animation_app(t, data, anim_width, 5)
	an, sim := a.images.animation, term.anim
	// a terminal that does not reply gets only one frame
	run_animation(t, a, func() bool { return sim.num_unreplied > 0 })
	a.images.send_frames(a.term)
	if len(sim.frames) != 2 {
		t.Fatalf("%d frames sent without a reply", len(sim.frames))
	}
	// a reply to a frame that was not sent, of a previous animation
	frame_reply(t, a, 17, "ENOENT:gone")
	if an.finished || an.loaded != 0 {
		t.Fatal("reply to another frame used")
	}
	frame_reply(t, a, 2, "OK")
	run_animation(t, a, func() bool { return len(sim.frames) == 2+max_frames_in_flight })
	// no more are sent after an error, those sent are played
	frame_reply(t, a, 3, "ENOSPC:full")
	if !an.finished || !an.stopped || sim.controls[len(sim.controls)-1] != "s=3" {
		t.Fatalf("not stopped by an error: %v", sim.controls)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if a.images.animation != an {
		t.Fatal("started again after an error")
	}
	// starts again at another size, whose image replaces the other one
	term.anim = &sim_animation{t: t, frames: [][]byte{nil}, gaps: []int{0}}
	if err := a.resize(loop.ScreenSize{WidthCells: anim_width / 2, HeightCells: 6, CellWidth: 1, CellHeight: 2}); err != nil {
		t.Fatal(err)
	}
	if n := a.images.animation; n == an || n.id != an.id+1 || len(term.transmitted) != 1 {
		t.Fatalf("images on the terminal: %d", len(term.transmitted))
	}
	n := a.images.animation
	a.images.lost()
	if a.images.animation != nil || !n.stopped {
		t.Fatal("not stopped")
	}
}
