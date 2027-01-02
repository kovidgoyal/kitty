// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

func test_image(width, height int) *image.NRGBA {
	ans := image.NewNRGBA(image.Rect(0, 0, width, height))
	for i := range ans.Pix {
		ans.Pix[i] = 0xff
	}
	return ans
}

func png_data(t *testing.T, width, height int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, test_image(width, height)); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func open_data(t *testing.T, data []byte) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestPictureDetection(t *testing.T) {
	var jpg, anim bytes.Buffer
	if err := jpeg.Encode(&jpg, test_image(4, 3), nil); err != nil {
		t.Fatal(err)
	}
	pal := color.Palette{color.Transparent, color.White}
	// the first frame is smaller than the image
	if err := gif.EncodeAll(&anim, &gif.GIF{
		Image: []*image.Paletted{image.NewPaletted(image.Rect(1, 1, 3, 3), pal), image.NewPaletted(image.Rect(0, 0, 4, 3), pal)},
		Delay: []int{1, 1}, Config: image.Config{ColorModel: pal, Width: 4, Height: 3}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, data, expected string
	}{
		{"png", string(png_data(t, 4, 3)), "PNG 4x3"},
		{"jpeg", jpg.String(), "JPEG 4x3"},
		{"gif", anim.String(), "GIF 4x3"},
		{"ppm", "P6\n1 1\n255\n\xff\x00\x01", "PPM 1x1"},
		{"text ppm", "P3\n1 1\n255\n1 2 3\n", ""},
		{"text", "hello\nworld", ""},
		{"text like a bmp", "BM is how this text starts", ""},
		{"binary", "\x00\x01\x02\x03\xff", ""},
		{"empty", "", ""},
	} {
		f := open_data(t, []byte(c.data))
		if got, _ := kind_of_file(f, default_handling(t)); (got == kind_picture) != (c.expected != "") {
			t.Fatalf("%s: is of kind: %v", c.name, got)
		}
		if c.expected == "" {
			continue
		}
		p, err := read_picture(f, file_handling{})
		if err != nil {
			t.Fatalf("%s: %s", c.name, err)
		}
		if p.String() != c.expected || string(p.file) != c.data {
			t.Fatalf("%s: read as %s", c.name, p)
		}
		if px := p.at_level(0); len(px.data) != px.width*px.height*int(px.format)/8 {
			t.Fatalf("%s: %d bytes of pixels", c.name, len(px.data))
		}
	}
	// a char cut by the end of the data is text
	if is_binary([]byte("a\xe2\x82")) || !is_binary([]byte("a\xe2b")) {
		t.Fatal("UTF-8 text not detected")
	}
	// the size is checked before decoding, here of a header with no pixels
	if _, err := decode_picture([]byte("P6\n100000 100000\n255\n\xff")); err == nil {
		t.Fatal("a huge image was decoded")
	}
}

func TestPictureLevels(t *testing.T) {
	for _, c := range []struct {
		width, height int
		w, h          float64
		expected      int
	}{
		{100, 100, 100, 100, 0},
		{100, 100, 51, 51, 0},
		{100, 100, 50, 50, 1},
		{400, 400, 60, 60, 2},
		// more than the terminal supports, even at full size
		{20000, 10, 20000, 10, 1},
		{50000, 1, 10, 1, 12},
	} {
		p := picture{width: c.width, height: c.height}
		if got := p.level_for(c.w, c.h); got != c.expected {
			t.Fatalf("%+v: level: %d", c, got)
		}
	}
}

func picture_app(t *testing.T, width, height int) (*app, *sim_terminal) {
	t.Helper()
	p, err := decode_picture(png_data(t, width, height))
	if err != nil {
		t.Fatal(err)
	}
	s := NewSource()
	s.SetPicture(p)
	a := new_test_app(t, s, false)
	a.input_done.Store(true)
	// of a cell of 10x20 pixels
	term := new_sim_terminal(t, 10, 5)
	a.term = term
	resize_picture_app(t, a, 10, 5)
	return a, term
}

func resize_picture_app(t *testing.T, a *app, columns, rows uint) {
	t.Helper()
	if err := a.resize(loop.ScreenSize{WidthCells: columns, HeightCells: rows + status_rows, CellWidth: 10, CellHeight: 20}); err != nil {
		t.Fatal(err)
	}
}

func TestPictureShown(t *testing.T) {
	a, term := picture_app(t, 300, 200)
	check := func(transmissions int, expected ...string) {
		t.Helper()
		if d := cmp.Diff(expected, term.images_placed()); d != "" {
			t.Fatal(d)
		}
		if term.transmissions != transmissions {
			t.Fatalf("%d transmissions, not %d", term.transmissions, transmissions)
		}
	}
	do := func(action, args string) {
		t.Helper()
		if err := a.dispatch_action(action, args); err != nil {
			t.Fatal(err)
		}
	}
	// scaled down to the width of the window, halved
	fitted := "2 0,0 x=0,y=0,w=150,h=100,c=10,r=0,X=0,Y=0,z=0"
	check(1, fitted)
	if a.frame.Status != "PNG 300x200" || !a.frame.AtEnd {
		t.Fatalf("status: %s", a.frame.Status)
	}
	do("scroll_by", "1")
	do("toggle_line_numbers", "")
	check(1, fitted)
	// the full size, clipped to the window
	do("toggle_wrap", "")
	check(2, "1 0,0 x=0,y=0,w=100,h=100,c=0,r=0,X=0,Y=0,z=0")
	do("scroll_by", "2")
	do("scroll_sideways", "3")
	check(2, "1 0,0 x=30,y=40,w=100,h=100,c=0,r=0,X=0,Y=0,z=0")
	if a.frame.Status != "PNG 300x200 70%" {
		t.Fatalf("status: %s", a.frame.Status)
	}
	do("scroll_to", "end")
	do("scroll_sideways", "100")
	check(2, "1 0,0 x=200,y=100,w=100,h=100,c=0,r=0,X=0,Y=0,z=0")
	// going back does not transmit it again
	do("toggle_wrap", "")
	check(2, fitted)
	// unless the terminal deleted it, as when it was suspended
	a.images.lost()
	term.images = nil
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	check(3, fitted)
	resize_picture_app(t, a, 4, 5)
	check(4, "3 0,0 x=0,y=0,w=75,h=50,c=4,r=0,X=0,Y=0,z=0")

	// saved as the file it was read from
	path := filepath.Join(t.TempDir(), "saved")
	if err := a.save(path); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, a.src.Picture().file) {
		t.Fatalf("not saved: %s %v", a.message, err)
	}
	var b bytes.Buffer
	if err := a.dump(true, &b); err != nil {
		t.Fatal(err)
	}
	if g, ok := parse_graphics_command(string(bytes.TrimSuffix(b.Bytes(), []byte{'\n'}))); !ok || g["a"] != "T" || g["c"] != "4" || g["s"] != "75" {
		t.Fatalf("dumped as: %v", g)
	}

	// a tall image is scaled to the height, a small one is not scaled
	_, term = picture_app(t, 10, 150)
	check(1, "1 0,0 x=0,y=0,w=10,h=150,c=0,r=5,X=0,Y=0,z=0")
	_, term = picture_app(t, 30, 40)
	check(1, "1 0,0 x=0,y=0,w=30,h=40,c=0,r=0,X=0,Y=0,z=0")
}

// An image is read as one only once the terminal is known to support them
//
//kitty:race
func TestPictureInput(t *testing.T) {
	good := png_data(t, 4, 3)
	for _, c := range []struct {
		data      []byte
		reply     string
		is_shown  bool
		has_error bool
	}{
		{good, "OK", true, false},
		{good, "ENOTSUPPORTED", false, false},
		{good, "", false, false},
		{good[:len(good)-20], "OK", false, true},
	} {
		a := new_test_app(t, NewSource(), false)
		f := open_data(t, c.data)
		done := make(chan bool)
		go func() { done <- a.read_picture_input(f, a.document, input_options{}) }()
		if c.reply != "" {
			gc := graphics.GraphicsCommandFromAPC(fmt.Appendf(nil, "Gi=%d;%s", graphics_query_id, c.reply))
			if gc == nil {
				t.Fatal("reply not parsed")
			}
			if err := a.on_graphics_reply(gc); err != nil {
				t.Fatal(err)
			}
		}
		a.on_graphics_known()
		if got := <-done; got != c.is_shown || (a.src.Picture() != nil) != c.is_shown {
			t.Fatalf("%q: shown: %v", c.reply, got)
		}
		if (a.background_error.Load() != nil) != c.has_error {
			t.Fatalf("%q: error: %v", c.reply, a.background_error.Load())
		}
		if !c.is_shown {
			// it is then read as text, from its start
			if err := read_input(f, a.src, input_options{}, func() {}); err != nil {
				t.Fatal(err)
			}
			if _, size, _ := a.src.State(); size != int64(len(c.data)) {
				t.Fatalf("%d bytes read as text", size)
			}
		}
	}
}
