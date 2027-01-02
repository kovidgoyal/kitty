// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/pixelzstd"
)

var _ = fmt.Print

func zlib_compressed(t testing.TB, data []byte) []byte {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A PNG image of a single color and its pixels
func solid_png(t testing.TB, width, height int, value byte) (data, pixels []byte) {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for i := range img.Pix {
		img.Pix[i] = value
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes(), img.Pix
}

// A graphics command with the data, in chunks
func graphics_command_with_data(keys string, data []byte) []byte {
	enc := base64.StdEncoding.EncodeToString(data)
	var ans []byte
	for first := true; first || enc != ""; first = false {
		chunk, more := enc[:min(len(enc), 4096)], 0
		if enc = enc[len(chunk):]; enc != "" {
			more = 1
		}
		if !first {
			keys = "q=2"
		}
		ans = fmt.Appendf(ans, "\x1b_G%s,m=%d;%s\x1b\\", keys, more, chunk)
	}
	return ans
}

// Pixels for which the filter helps
func gradient_pixels(width, height, channels int, seed byte) []byte {
	ans := make([]byte, 0, width*height*channels)
	for y := range height {
		for x := range width {
			v := seed + byte(3*x+y*y)
			ans = append(ans, []byte{v, v + 1, v + 2, 0xff}[:channels]...)
		}
	}
	return ans
}

func zstd_compressed(t testing.TB, data []byte, width, channels int) (string, []byte) {
	c, o, ok := pixelzstd.Compress(data, width, channels, pixelzstd.Default)
	if !ok {
		t.Fatal("the data did not compress")
	}
	return string(rune(o)), c
}

// Data received with o=s and o=p is kept and sent as it was received, raw pixels are compressed when sent
func TestWriteStateZstdImages(t *testing.T) {
	const width, height = 41, 23
	rgba, rgb := gradient_pixels(width, height, 4, 1), gradient_pixels(width, height, 3, 2)
	po, planar := zstd_compressed(t, rgba, width, 4)
	if po != "p" {
		t.Fatalf("The filter was not used: %s", po)
	}
	// with one channel there is no filter
	_, plain := zstd_compressed(t, rgb, len(rgb), 1)
	po2, patch := zstd_compressed(t, rgb[:16*16*3], 16, 3)
	keys := fmt.Sprintf("q=2,s=%d,v=%d", width, height)
	var input []byte
	input = append(input, graphics_command_with_data("a=t,i=1,o=p,"+keys, planar)...)
	input = append(input, graphics_command_with_data("a=f,i=1,z=50,f=24,s=16,v=16,x=3,y=2,c=1,q=2,o="+po2, patch)...)
	input = append(input, graphics_command_with_data("a=t,i=2,o=s,f=24,"+keys, plain)...)
	input = append(input, graphics_command_with_data("a=t,i=3,f=24,"+keys, rgb)...)
	// without an id the data is sent with the placement
	input = append(input, graphics_command_with_data("a=T,C=1,o=p,"+keys, planar)...)
	if !check_state_round_trip(t, "zstd images", 20, 6, 10, string(input)) {
		t.Fatal("not checked")
	}
	s, err := NewScreen(20, 6, 10)
	if err != nil {
		t.Fatal(err)
	}
	s.CellWidth, s.CellHeight = 10, 20
	new_test_parser(s).Parse(input)
	state := s.WriteState(test_token)
	sent := func(keys string, data []byte) int {
		return strings.Count(state, fmt.Sprintf("%s,q=2,m=0;%s\x1b\\", keys, base64.StdEncoding.EncodeToString(data)))
	}
	o3, c3 := zstd_compressed(t, rgb, width, 3)
	for _, x := range []struct {
		keys  string
		data  []byte
		count int
	}{
		{"a=t,s=41,v=23,i=1,f=32,o=p", planar, 1},
		{"a=f,i=1,z=50,s=16,v=16,x=3,y=2,c=1,X=1,f=24,o=" + po2, patch, 1},
		{"a=t,s=41,v=23,i=2,f=24,o=s", plain, 1},
		{"a=t,s=41,v=23,i=3,f=24,o=" + o3, c3, 1},
		{",f=32,o=p", planar, 2},
	} {
		if n := sent(x.keys, x.data); n != x.count {
			t.Fatalf("%q is sent %d times instead of %d in: %q", x.keys, n, x.count, state)
		}
	}
}

// The data of images is kept as it was received, and decoded when the pixels are needed
func TestImageDataStorage(t *testing.T) {
	const width, height = 64, 32
	const size = 4 * width * height
	s, err := NewScreen(20, 5, 10)
	if err != nil {
		t.Fatal(err)
	}
	s.CellWidth, s.CellHeight = 10, 20
	png_data, png_pixels := solid_png(t, width, height, 200)
	raw := bytes.Repeat([]byte{1, 2, 3, 4}, width*height)
	compressed := zlib_compressed(t, raw)
	file_data := png_data
	s.ImageFilePolicy.ReadData = func(byte, string, uint32, uint32, uint64) ([]byte, bool, bool, bool) {
		return bytes.Clone(file_data), true, true, false
	}
	p := new_test_parser(s)
	gm := s.grman
	keys := fmt.Sprintf("q=2,s=%d,v=%d", width, height)
	p.Parse(graphics_command_with_data("a=t,i=1,f=32,o=z,"+keys, compressed))
	p.Parse(graphics_command_with_data("a=t,i=2,f=100,q=2", png_data))
	p.Parse(graphics_command_with_data(fmt.Sprintf("a=t,i=3,f=100,o=z,S=%d,q=2", len(png_data)), zlib_compressed(t, png_data)))
	p.Parse(graphics_command_with_data("a=t,i=4,f=100,t=f,q=2", []byte("/x")))
	// incompressible data, and compressed data that is larger than the pixels
	p.Parse(graphics_command_with_data("a=t,i=5,f=32,s=1,v=1,q=2", []byte{9, 9, 9, 9}))
	p.Parse(graphics_command_with_data("a=t,i=6,f=32,o=z,s=1,v=1,q=2", zlib_compressed(t, []byte{8, 8, 8, 8})))
	// queries store nothing
	p.Parse(graphics_command_with_data("a=q,i=7,f=32,o=z,"+keys, compressed))

	stored := func(id uint32, frame uint32) cached_image_data {
		t.Helper()
		img := gm.img_by_client_id(id)
		if img == nil {
			t.Fatalf("No image: %d", id)
		}
		f := img.frame_for_number(frame)
		if f == nil {
			t.Fatalf("Image %d has no frame %d", id, frame)
		}
		return gm.cache[image_and_frame{img.internal_id, f.id}]
	}
	check := func(id, frame uint32, encoding image_encoding, data, pixels []byte) {
		t.Helper()
		d := stored(id, frame)
		if d.encoding != encoding {
			t.Fatalf("image %d frame %d: unexpected encoding: %d", id, frame, d.encoding)
		}
		if !bytes.Equal(d.data, data) || (encoding != image_raw && cap(d.data) > 2*len(d.data)+64) {
			t.Fatalf("image %d frame %d: unexpected stored data of length %d and capacity %d", id, frame, len(d.data), cap(d.data))
		}
		got, ok := gm.read_from_cache(image_and_frame{gm.img_by_client_id(id).internal_id, gm.img_by_client_id(id).frame_for_number(frame).id})
		if !ok || !bytes.Equal(got, pixels) {
			t.Fatalf("image %d frame %d: unexpected pixels", id, frame)
		}
	}
	check(1, 1, image_zlib, compressed, raw)
	for id := range uint32(3) {
		check(2+id, 1, image_png, png_data, png_pixels)
	}
	check(5, 1, image_raw, []byte{9, 9, 9, 9}, []byte{9, 9, 9, 9})
	check(6, 1, image_raw, []byte{8, 8, 8, 8}, []byte{8, 8, 8, 8})
	// limits count the size of the pixels, as in C
	if gm.stored_size() != 4*size+8 {
		t.Fatalf("Unexpected size: %d", gm.stored_size())
	}

	// frames are kept as they were received too
	patch := bytes.Repeat([]byte{5, 6, 7, 255}, 16*16)
	p.Parse(graphics_command_with_data("a=f,i=1,c=1,x=2,y=3,s=16,v=16,o=z,q=2", zlib_compressed(t, patch)))
	check(1, 2, image_zlib, zlib_compressed(t, patch), patch)

	// composing keeps the pixels of the source, and of the destination
	p.Parse([]byte("\x1b_Ga=c,i=1,r=2,c=1,w=4,h=4,q=2\x1b\\"))
	for frame := uint32(1); frame <= 2; frame++ {
		if d := stored(1, frame); d.encoding != image_raw || len(d.data) == 0 {
			t.Fatalf("frame %d is not raw after composing", frame)
		}
	}
	// editing a frame changes its pixels
	p.Parse(graphics_command_with_data("a=f,i=2,r=1,s=1,v=1,X=1,q=2", []byte{1, 2, 3, 4}))
	edited := bytes.Clone(png_pixels)
	copy(edited, []byte{1, 2, 3, 4})
	check(2, 1, image_raw, edited, edited)

	// compressed data that is drawn over a long chain of frames is stored as
	// the pixels of the whole frame, and the chain is not decoded again for
	// every frame that is drawn over it
	full := bytes.Repeat([]byte{3, 3, 3, 255}, width*height)
	p.Parse(graphics_command_with_data("a=t,i=8,f=32,o=z,"+keys, zlib_compressed(t, full)))
	for base := 1; base <= 2; base++ {
		p.Parse(graphics_command_with_data(fmt.Sprintf("a=f,i=8,c=%d,f=32,o=z,%s", base, keys), zlib_compressed(t, full)))
	}
	check(8, 1, image_raw, full, full)
	check(8, 2, image_raw, full, full)
	check(8, 3, image_raw, full, full)

	// deleting a frame keeps the pixels of the frames it is drawn over, which all the frames drawn over it need
	p.Parse(graphics_command_with_data("a=t,i=9,f=32,o=z,"+keys, zlib_compressed(t, full)))
	for base := 1; base <= 2; base++ {
		p.Parse(graphics_command_with_data(fmt.Sprintf("a=f,i=9,c=%d,f=32,o=z,s=16,v=16,q=2", base), zlib_compressed(t, patch)))
	}
	p.Parse([]byte("\x1b_Ga=d,d=f,i=9,r=2,q=2\x1b\\"))
	check(9, 1, image_raw, full, full)

	// removing images removes all their data
	p.Parse([]byte("\x1b_Ga=d,d=A,q=2\x1b\\"))
	for id := 1; id <= 9; id++ {
		p.Parse(fmt.Appendf(nil, "\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", id))
	}
	if gm.stored_size() != 0 || len(gm.cache) != 0 {
		t.Fatalf("Data remains: %d bytes in %d entries", gm.stored_size(), len(gm.cache))
	}
}

// The data of images that was received compressed is sent as it was received
func TestWriteStateImageData(t *testing.T) {
	const width, height = 40, 20
	png_data, _ := solid_png(t, width, height, 77)
	raw := bytes.Repeat([]byte{1, 2, 3}, width*height)
	compressed := zlib_compressed(t, raw)
	keys := fmt.Sprintf("q=2,s=%d,v=%d", width, height)
	var input []byte
	input = append(input, graphics_command_with_data("a=t,i=1,f=24,o=z,"+keys, compressed)...)
	input = append(input, graphics_command_with_data("a=f,i=1,f=100,z=50,q=2", png_data)...)
	input = append(input, graphics_command_with_data("a=T,i=2,f=100,C=1,q=2", png_data)...)
	// without an id the data is sent with the placement
	input = append(input, graphics_command_with_data("a=T,f=24,o=z,C=1,"+keys, compressed)...)
	if !check_state_round_trip(t, "compressed images", 20, 6, 10, string(input)) {
		t.Fatal("not checked")
	}
	s, err := NewScreen(20, 6, 10)
	if err != nil {
		t.Fatal(err)
	}
	s.CellWidth, s.CellHeight = 10, 20
	new_test_parser(s).Parse(input)
	state := s.WriteState(test_token)
	for _, x := range []struct {
		keys  string
		data  []byte
		count int
	}{
		{"a=t,s=40,v=20,i=1,f=24,o=z", compressed, 1},
		{"a=f,i=1,z=50,s=40,v=20,f=100", png_data, 1},
		{"a=t,s=40,v=20,i=2,f=100", png_data, 1},
		{",f=24,o=z", compressed, 2},
	} {
		sent := fmt.Sprintf("%s,q=2,m=0;%s\x1b\\", x.keys, base64.StdEncoding.EncodeToString(x.data))
		if n := strings.Count(state, sent); n != x.count {
			t.Fatalf("%q is sent %d times instead of %d in: %q", sent, n, x.count, state)
		}
	}
}

// Data that compression makes larger is sent as it is, as terminals refuse
// compressed data that is much larger than the pixels
func TestWriteStateIncompressibleData(t *testing.T) {
	s, err := NewScreen(20, 6, 10)
	if err != nil {
		t.Fatal(err)
	}
	pixels := []byte{0x3a, 0x91, 0x07, 0xfe}
	new_test_parser(s).Parse(graphics_command_with_data("a=t,i=1,s=1,v=1,q=2", pixels))
	want := fmt.Sprintf("a=t,s=1,v=1,i=1,f=32,q=2,m=0;%s\x1b\\", base64.StdEncoding.EncodeToString(pixels))
	if state := s.WriteState(test_token); !strings.Contains(state, want) {
		t.Fatalf("%q is not in: %q", want, state)
	}
}

// Frames that are only a part of the image are sent as such
func TestWriteStateFrames(t *testing.T) {
	pixels := func(width, height, bpp int, seed byte) []byte {
		b := make([]byte, width*height*bpp)
		for i := range b {
			b[i] = seed + byte(i*7)
		}
		return b
	}
	cmd := func(keys string, width, height, bpp int, seed byte) string {
		return string(graphics_command_with_data(fmt.Sprintf("%s,f=%d,s=%d,v=%d,q=2", keys, 8*bpp, width, height), pixels(width, height, bpp, seed)))
	}
	png_data, _ := solid_png(t, 3, 2, 99)
	png_frame := func(keys string) string { return string(graphics_command_with_data(keys+",f=100,q=2", png_data)) }
	for _, c := range []struct {
		name, input string
	}{
		{"over the first frame", cmd("a=t,i=1", 8, 8, 3, 1) + cmd("a=f,i=1,c=1,x=2,y=3", 3, 2, 3, 50)},
		{"over a frame that is over another", cmd("a=t,i=1", 8, 8, 4, 1) + cmd("a=f,i=1,c=1,x=2,y=3", 3, 2, 4, 50) +
			cmd("a=f,i=1,c=2,x=4,y=4", 4, 4, 4, 90) + cmd("a=f,i=1,c=2,X=1", 2, 2, 3, 130)},
		{"background color", cmd("a=t,i=1", 8, 8, 4, 1) + cmd("a=f,i=1,x=1,y=1,Y=4278190335", 3, 2, 4, 50) +
			cmd("a=f,i=1,x=2,Y=16711935,X=1", 3, 2, 3, 70) + cmd("a=f,i=1", 2, 2, 4, 80)},
		{"PNG", cmd("a=t,i=1", 8, 8, 4, 1) + png_frame("a=f,i=1,c=1,x=5,y=6") + png_frame("a=f,i=1,Y=255")},
		{"deleted base", cmd("a=t,i=1", 8, 8, 4, 1) + cmd("a=f,i=1,c=1,x=2", 3, 2, 4, 50) + cmd("a=f,i=1,c=2,y=2", 3, 2, 4, 60) +
			"\x1b_Ga=d,d=f,i=1,r=2,q=2\x1b\\"},
		// the frame that becomes the first one is only a part of the image
		{"deleted first frame", cmd("a=t,i=1", 8, 8, 4, 1) + cmd("a=f,i=1,x=1,Y=65535", 3, 2, 4, 50) + cmd("a=f,i=1,c=2,y=2", 3, 2, 4, 60) +
			"\x1b_Ga=d,d=f,i=1,r=1,q=2\x1b\\"},
		{"edited base", cmd("a=t,i=1", 8, 8, 4, 1) + cmd("a=f,i=1,c=1,x=2", 3, 2, 4, 50) + cmd("a=f,i=1,r=1,x=5", 2, 2, 4, 60)},
	} {
		if !check_state_round_trip(t, c.name, 20, 6, 10, c.input) {
			t.Fatalf("%s: not checked", c.name)
		}
	}
	s, err := NewScreen(20, 6, 10)
	if err != nil {
		t.Fatal(err)
	}
	s.CellWidth, s.CellHeight = 10, 20
	new_test_parser(s).Parse([]byte(cmd("a=t,i=1", 80, 80, 3, 1) + cmd("a=f,i=1,c=1", 1, 1, 3, 2)))
	if state := s.WriteState(test_token); !strings.Contains(state, "a=f,i=1,z=40,s=1,v=1,c=1,X=1,f=24,") {
		t.Fatalf("The frame is not sent as it is stored: %q", state)
	}
}

// Images whose ids were removed, as they are from those restored by WriteState(),
// are restored, with temporary ids that are removed again
func TestWriteStateRemovedIds(t *testing.T) {
	px := func(width, height int, seed byte) string {
		return base64.StdEncoding.EncodeToString(gradient_pixels(width, height, 3, seed))
	}
	image := func(id, width int, keys string) string {
		return fmt.Sprintf("\x1b_Ga=T,f=24,i=%d,s=%d,v=20,C=1,q=2%s;%s\x1b\\", id, width, keys, px(width, 20, byte(id)))
	}
	remove := func(id int) string { return fmt.Sprintf("\x1bP@kitty-image|tk|u%016x|i=%d\x1b\\", 0, id) }
	several_placements := image(1, 10, ",p=3") + "\x1b[2;5H\x1b_Ga=p,i=1,p=4,z=2,C=1,q=2\x1b\\" + remove(1)
	animated := image(2, 11, "") + fmt.Sprintf("\x1b_Ga=f,i=2,f=24,s=11,v=20,z=50,q=2;%s\x1b\\", px(11, 20, 9)) +
		"\x1b_Ga=a,i=2,s=3,v=3,c=2,q=2\x1b\\" + remove(2)
	// the parent has two placements, the child is relative to the second one
	relative := image(3, 12, ",p=1") + "\x1b[3;1H\x1b_Ga=p,i=3,p=2,C=1,q=2\x1b\\" +
		image(4, 13, ",P=3,Q=2,H=2,V=1") + remove(3) + remove(4)
	single := image(5, 14, "") + remove(5)
	// with the transient usage hint, on some or all of the frames
	transient := image(6, 15, ",N=1") + image(7, 16, "") + image(8, 17, ",N=1") + remove(8) +
		fmt.Sprintf("\x1b_Ga=f,i=6,f=24,s=15,v=20,q=2;%s\x1b\\\x1b_Ga=f,i=7,f=24,s=16,v=20,N=1,q=2;%s\x1b\\", px(15, 20, 1), px(16, 20, 2)) +
		fmt.Sprintf("\x1b_Ga=f,i=7,f=24,s=16,v=20,q=2;%s\x1b\\", px(16, 20, 3))
	for name, input := range map[string]string{
		"several placements": several_placements,
		"animation":          animated,
		"relative":           relative,
		"single placement":   single,
		"transient":          transient,
		// a frame drawn over another one that is made transient later
		"made transient":    image(9, 15, "") + fmt.Sprintf("\x1b_Ga=f,i=9,f=24,s=2,v=2,c=1,q=2;%s\x1b\\\x1b_Ga=f,i=9,r=1,f=24,s=2,v=2,N=1,q=2;%s\x1b\\", px(2, 2, 1), px(2, 2, 2)),
		"alternate screen":  several_placements + "\x1b[?1049h" + animated,
		"with named images": image(4294967295, 10, "") + "\x1b[2;2H" + several_placements,
		"scrolled off":      several_placements + strings.Repeat("\n", 20) + "text",
	} {
		if !check_state_round_trip(t, name, 20, 6, 10, input) {
			t.Fatalf("%s: not checked", name)
		}
	}
}

// Large images are sent blank and filled after all the text, the visible ones first
func TestWriteStateDeferringImages(t *testing.T) {
	const width, height = 200, 100
	pixels := func(seed uint64) []byte {
		ans := make([]byte, width*height*4)
		r := rand.New(rand.NewPCG(seed, seed))
		for i := range ans {
			ans[i] = byte(r.Uint32())
		}
		return ans
	}
	image := func(keys string, seed uint64) string {
		return string(graphics_command_with_data(fmt.Sprintf("a=T,s=%d,v=%d,c=4,r=2,C=1,q=2%s", width, height, keys), pixels(seed)))
	}
	payload := func(seed uint64) string { return base64.StdEncoding.EncodeToString(pixels(seed))[:64] }
	scrolled := image(",i=1", 1) + strings.Repeat("\n", 8)
	visible := "\x1b[2;1H" + image("", 2) + "\x1b[5;1Hlast text"
	alt := "\x1b[?1049h" + image(",i=3", 3) + "\x1b[1;3r\x1b[?6h\x1b[2;2H\x1b[31;4ha\x1b]8;;http://moose.com\x1b\\\x1b[>29;4:3:3:3:3 q"
	// the child is made on a row that stays on the screen, but is shown in the history, next to its parent
	relative := image(",i=1", 1) + "\x1b[6;10H" + image(",i=4,P=1,H=8,V=1", 4) + "\x1b[5;1H" + image(",i=2", 2) + "\x1b[6;1H\n\n\nlast text"
	for name, c := range map[string]struct {
		input string
		// the images whose data is sent after everything else, in order
		filled_order []uint64
	}{
		"main screen": {input: scrolled + visible, filled_order: []uint64{2, 1}},
		// those of the screen in use first
		"alternate screen": {input: scrolled + visible + alt, filled_order: []uint64{3, 2, 1}},
		"unused alternate": {input: alt + "\x1b[?1049l\x1b[1;1H" + image(",i=5", 5) + "\x1b[6;1Hlast text", filled_order: []uint64{5, 3}},
		"relative":         {input: relative, filled_order: []uint64{2, 4, 1}},
		"transient": {input: image(",i=1,N=1", 1) + image(",i=2", 2) + "last text" + fmt.Sprintf("\x1b_Ga=f,i=1,f=32,s=%d,v=%d,q=2;%s\x1b\\", width, height, base64.StdEncoding.EncodeToString(pixels(3))) +
			string(graphics_command_with_data(fmt.Sprintf("a=f,i=2,s=%d,v=%d,N=1,q=2", width, height), pixels(4))), filled_order: []uint64{1, 2}},
	} {
		if !check_state_round_trip(t, name, 20, 6, 10, c.input) {
			t.Fatalf("%s: not checked", name)
		}
		s, err := NewScreen(20, 6, 10)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		s.CellWidth, s.CellHeight = 10, 20
		new_test_parser(s).Parse([]byte(c.input))
		state := s.write_state(test_token, min_deferred_image_size, []byte("\x1b]2;EXTRA\x1b\\"))
		previous := strings.Index(state, "EXTRA")
		if text := strings.LastIndex(state, "last text"); text < 0 || previous < text {
			t.Fatalf("%s: the extra data is not after the text", name)
		}
		if strings.Contains(state, "\x1b[?2026h") {
			t.Fatalf("%s: screens are switched to fill images", name)
		}
		for _, seed := range c.filled_order {
			pos := strings.Index(state, payload(seed))
			if pos < previous {
				t.Fatalf("%s: the data of image %d is not in the expected place", name, seed)
			}
			previous = pos
		}
		// the handles are random, programs must not be able to guess them
		handle := regexp.MustCompile(`@kitty-image\|tk\|s([0-9a-f]{16})`)
		first := handle.FindStringSubmatch(state)
		second := handle.FindStringSubmatch(s.write_state(test_token, min_deferred_image_size, nil))
		if first == nil || second == nil || first[1] == second[1] {
			t.Fatalf("%s: unexpected handles: %v %v", name, first, second)
		}
		b, err := NewScreen(20, 6, 10)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(b.Close)
		b.CellWidth, b.CellHeight = 10, 20
		parse_in_reads(new_test_parser(b), state)
		if want, got := state_dump(s)+cells_dump(s), state_dump(b)+cells_dump(b); want != got {
			t.Fatalf("%s: the state of the screen is not reproduced\nwant:\n%.3000s\ngot:\n%.3000s", name, want, got)
		}
		for _, img := range slices.Concat(b.main_grman.images, b.alt_grman.images) {
			if img.handle != 0 {
				t.Fatalf("%s: an image is left with a handle", name)
			}
		}
	}
}

// The output of the program can be parsed between the data of images that is
// filled later, including commands that use those images
func TestWriteStateOutputBetweenImageData(t *testing.T) {
	const width, height = 80, 60
	noise := func(seed uint64) []byte {
		ans := make([]byte, width*height*4)
		r := rand.New(rand.NewPCG(seed, seed))
		for i := range ans {
			ans[i] = byte(r.Uint32())
		}
		return ans
	}
	image := func(keys string, seed uint64) string {
		return string(graphics_command_with_data(fmt.Sprintf("%s,f=32,s=%d,v=%d,q=2", keys, width, height), noise(seed)))
	}
	input := image("a=T,i=1,C=1", 1) + image("a=f,i=1,z=50", 2) + image("a=f,i=1,z=60", 3) + "\x1b_Ga=a,i=1,s=3,q=2\x1b\\" +
		image("a=T,i=2,C=1", 4) + image("a=t,i=3", 5) + image("a=T,i=4,C=1", 6)
	upload := image("a=f,i=4", 7)
	split := strings.Index(upload, "\x1b\\") + 2
	outputs := []string{
		"some text",
		// compose a frame from another, and edit one
		"\x1b_Ga=c,i=1,r=2,c=3,w=5,h=5,C=1,q=2\x1b\\",
		string(graphics_command_with_data("a=f,i=1,r=3,x=2,y=3,s=1,v=1,f=32,q=2", []byte{1, 2, 3, 4})),
		// a new frame drawn over an existing one, and deleting a frame
		string(graphics_command_with_data("a=f,i=1,c=3,s=1,v=1,f=32,q=2", []byte{5, 6, 7, 8})),
		"\x1b_Ga=d,d=f,i=1,r=2,q=2\x1b\\\x1b_Ga=a,i=1,s=1,c=2,q=2\x1b\\",
		// replacing and deleting images
		image("a=t,i=2", 8) + "\x1b_Ga=d,d=I,i=3,q=2\x1b\\",
		// an upload of the program, with other output between its chunks
		upload[:split], "\x1b[?1049h", "\x1b[?1049l" + upload[split:],
	}
	new_screen := func() *Screen {
		s, err := NewScreen(20, 6, 10)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		s.CellWidth, s.CellHeight = 10, 20
		return s
	}
	// how much of the data of images is parsed before each output
	for _, pieces := range []int{0, 1, 3} {
		a, b := new_screen(), new_screen()
		program := new_test_parser(a)
		program.Parse([]byte(input))
		state, deferred := a.WriteStateDeferringImages(test_token, nil)
		a.TakeImageAccesses()
		client := new_test_parser(b)
		client.Parse([]byte(state))
		if deferred.Size() < 6*width*height*4 {
			t.Fatalf("Not enough data is deferred: %d", deferred.Size())
		}
		for _, output := range outputs {
			for range pieces {
				client.Parse([]byte(deferred.Next(1)))
			}
			program.Parse([]byte(output))
			client.Parse([]byte(deferred.Use(a.TakeImageAccesses())))
			client.Parse([]byte(output))
		}
		client.Parse([]byte(deferred.All()))
		if !deferred.IsEmpty() || deferred.Size() != 0 {
			t.Fatal("Data remains")
		}
		if want, got := state_dump(a)+cells_dump(a), state_dump(b)+cells_dump(b); want != got {
			t.Fatalf("%d pieces: the screens differ\nwant:\n%.3000s\ngot:\n%.3000s", pieces, want, got)
		}
	}
}

// The transmission of a frame of an image that was removed is not restored, as
// that would send an error to the program
func TestWriteStateFrameOfRemovedImage(t *testing.T) {
	s, err := NewScreen(20, 6, 10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	new_test_parser(s).Parse([]byte("\x1b[?1049h\x1b_Ga=t,i=1,f=24,s=1,v=1,q=2;AAAA\x1b\\\x1b_Ga=f,i=1,f=24,s=2,v=2,m=1;AAAA\x1b\\\x1bc"))
	if state := s.WriteState(test_token); strings.Contains(state, "a=f") {
		t.Fatalf("The frame is in the state: %q", state)
	}
}

// A frame that is being transmitted is restored, also to the screen not in use
func TestWriteStateUnfinishedFrame(t *testing.T) {
	image := base64.StdEncoding.EncodeToString(gradient_pixels(20, 10, 3, 1))
	frame := base64.StdEncoding.EncodeToString(gradient_pixels(20, 10, 3, 2))
	first, rest := frame[:400], frame[400:]
	transmit := func(keys string) string { return fmt.Sprintf("\x1b_Ga=t,f=24,s=20,v=10,q=2,%s;%s\x1b\\", keys, image) }
	for name, c := range map[string]struct{ start, end string }{
		"by number": {
			transmit("I=7") + "\x1b_Ga=f,I=7,f=24,s=20,v=10,m=1,q=2;" + first + "\x1b\\",
			"\x1b_Ga=f,m=0,q=2;" + rest + "\x1b\\"},
		"main screen": {
			transmit("i=1") + "\x1b_Ga=f,i=1,f=24,s=20,v=10,m=1,q=2;" + first + "\x1b\\\x1b[?1049h",
			"\x1b[?1049l\x1b_Ga=f,m=0,q=2;" + rest + "\x1b\\"},
		"alternate screen and the one in use": {
			transmit("i=1") + "\x1b[?47h" + transmit("i=2") + "\x1b_Ga=f,i=2,f=24,s=20,v=10,m=1,q=2;" + first + "\x1b\\" +
				"\x1b[?47l\x1b_Ga=f,i=1,f=24,s=20,v=10,m=1,q=2;" + first + "\x1b\\",
			"\x1b_Gm=0,q=2;" + rest + "\x1b\\\x1b[?47h\x1b_Gm=0,q=2;" + rest + "\x1b\\\x1b[?47l"},
	} {
		screen := func() *Screen {
			s, err := NewScreen(20, 6, 10)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			s.CellWidth, s.CellHeight = 10, 20
			return s
		}
		frames := func(s *Screen) (ans int) {
			for _, gm := range []*graphics_manager{s.main_grman, s.alt_grman} {
				for _, img := range gm.images {
					ans += len(img.extra_frames)
				}
			}
			return
		}
		a := screen()
		parser := new_test_parser(a)
		parser.Parse([]byte(c.start))
		for _, state := range []string{a.WriteState(test_token), a.write_state(test_token, 0, nil)} {
			original, b := screen(), screen()
			new_test_parser(original).Parse([]byte(c.start + c.end))
			bp := new_test_parser(b)
			parse_in_reads(bp, state)
			bp.Parse([]byte(c.end))
			if frames(original) == 0 || frames(b) != frames(original) {
				t.Fatalf("%s: %d frames instead of %d", name, frames(b), frames(original))
			}
			if want, got := state_dump(original), state_dump(b); want != got {
				t.Fatalf("%s: the state of the screen is not reproduced\nwant:\n%.3000s\ngot:\n%.3000s", name, want, got)
			}
		}
	}
}

func compute_frame_changes(s *Screen) {
	for {
		job, ok := s.NextFrameChangesJob(time.Now().Add(time.Hour))
		if !ok {
			return
		}
		s.StoreFrameChanges(job.Compute())
	}
}

// A client that attaches is sent only what changed in frames that are not drawn
// over another one, which remain independent of each other
func TestWriteStateFrameChanges(t *testing.T) {
	const width, height = 80, 40
	r := rand.New(rand.NewPCG(1, 2))
	noise := func(bpp int) []byte {
		ans := make([]byte, width*height*bpp)
		for i := range ans {
			ans[i] = byte(r.Uint32())
		}
		return ans
	}
	changed := func(pixels []byte, bpp, x, y int) []byte {
		ans := bytes.Clone(pixels)
		for row := y; row < y+3; row++ {
			for i := (row*width + x) * bpp; i < (row*width+x+5)*bpp; i++ {
				ans[i] ^= 0x55
			}
		}
		return ans
	}
	cmd := func(keys string, bpp int, pixels []byte) string {
		return string(graphics_command_with_data(fmt.Sprintf("%s,f=%d,s=%d,v=%d,q=2", keys, 8*bpp, width, height), pixels))
	}
	screen := func(input string) *Screen {
		s, err := NewScreen(20, 6, 10)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		s.CellWidth, s.CellHeight = 10, 20
		new_test_parser(s).Parse([]byte(input))
		return s
	}
	for _, bpp := range []int{3, 4} {
		a, b := noise(bpp), noise(bpp)
		frames := [][]byte{
			changed(a, bpp, 0, 0),
			changed(a, bpp, 75, 37), // the bottom right corner
			changed(a, bpp, 75, 37), // the same as the previous one
			b,                       // everything changed
			changed(a, bpp, 30, 20), // close to the first frame, not the previous one
		}
		input := cmd("a=t,i=1", bpp, a)
		for _, f := range frames {
			input += cmd("a=f,i=1", bpp, f)
		}
		for name, c := range map[string]struct{ input, edit string }{
			"main screen": {input, "\x1b[m"},
			// a=c cannot be used on the screen that is not in use
			"unused screen": {"\x1b[?1049h" + input + "\x1b[?1049l", "\x1b[?1049h"},
		} {
			name = fmt.Sprintf("%s %d", name, bpp)
			if !check_state_round_trip(t, name, 20, 6, 10, c.input) {
				t.Fatalf("%s: not checked", name)
			}
			original := screen(c.input)
			// until the frames are compared they are sent whole
			// each change is followed by an edit of one pixel
			if state := original.write_state(test_token, 0, nil); strings.Contains(state, ",s=1,v=1,X=1,m=") {
				t.Fatalf("%s: changes were sent without being computed", name)
			}
			compute_frame_changes(original)
			state := original.write_state(test_token, 0, nil)
			// only two of the images are sent whole
			if limit := 3 * len(a) * 4 / 3; len(state) > limit {
				t.Fatalf("%s: the state is %d bytes, more than %d", name, len(state), limit)
			}
			// changing a frame does not change those that were sent relative to it
			edit := c.edit + cmd("a=f,i=1,r=1,X=1", bpp, noise(bpp)) + cmd("a=f,i=1,r=2,X=1", bpp, noise(bpp))
			restored := screen(state)
			new_test_parser(original).Parse([]byte(edit))
			new_test_parser(restored).Parse([]byte(edit))
			if want, got := state_dump(original), state_dump(restored); want != got {
				t.Fatalf("%s: frames are not independent\nwant:\n%.3000s\ngot:\n%.3000s", name, want, got)
			}
		}
	}
}

// A frame drawn over a transient one becomes transient, so changes are not sent
// relative to it for frames that are not
func TestWriteStateFrameChangesOfTransientFrames(t *testing.T) {
	const width, height = 80, 40
	r := rand.New(rand.NewPCG(1, 2))
	pixels := make([]byte, width*height*3)
	for i := range pixels {
		pixels[i] = byte(r.Uint32())
	}
	cmd := func(keys string) string {
		return string(graphics_command_with_data(fmt.Sprintf("%s,f=24,s=%d,v=%d,q=2", keys, width, height), pixels))
	}
	screen := func(input string) *Screen {
		s, err := NewScreen(20, 6, 10)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		s.CellWidth, s.CellHeight = 10, 20
		new_test_parser(s).Parse([]byte(input))
		return s
	}
	original := screen(cmd("a=t,i=1,N=1") + cmd("a=f,i=1"))
	compute_frame_changes(original)
	if want, got := state_dump(original), state_dump(screen(original.write_state(test_token, 0, nil))); want != got {
		t.Fatalf("the state is not reproduced\nwant:\n%.3000s\ngot:\n%.3000s", want, got)
	}
}

// Changes computed from pixels that have changed since are not used
//
//kitty:race
func TestWriteStateStaleFrameChanges(t *testing.T) {
	const width, height = 80, 40
	// noise, so that changes are much smaller than whole frames
	frame := func(keys string, seed uint64) string {
		r := rand.New(rand.NewPCG(1, 2))
		pixels := make([]byte, width*height*3)
		for i := range pixels {
			pixels[i] = byte(r.Uint32())
		}
		pixels[3*seed] ^= 0xff
		return string(graphics_command_with_data(fmt.Sprintf("%s,f=24,s=%d,v=%d,q=2", keys, width, height), pixels))
	}
	input := frame("a=t,i=1", 1) + frame("a=f,i=1", 1) + frame("a=f,i=1", 1)
	// editing the first frame, the previous one and the frame itself, deleting frames
	for _, edit := range []string{
		frame("a=f,i=1,r=1,X=1", 90), frame("a=f,i=1,r=2,X=1", 90), frame("a=f,i=1,r=3,X=1", 90),
		"\x1b_Ga=d,d=f,i=1,r=1,q=2\x1b\\", "\x1b_Ga=d,d=f,i=1,r=2,q=2\x1b\\",
	} {
		for _, edit_while_computing := range []bool{false, true} {
			s, err := NewScreen(20, 6, 10)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			s.CellWidth, s.CellHeight = 10, 20
			p := new_test_parser(s)
			p.Parse([]byte(input))
			if edit_while_computing {
				job, ok := s.NextFrameChangesJob(time.Now().Add(time.Hour))
				if !ok {
					t.Fatal("No job")
				}
				done := make(chan FrameChanges)
				go func() { done <- job.Compute() }()
				p.Parse([]byte(edit))
				s.StoreFrameChanges(<-done)
			} else {
				compute_frame_changes(s)
				p.Parse([]byte(edit))
			}
			for range 2 {
				restored, err := NewScreen(20, 6, 10)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(restored.Close)
				restored.CellWidth, restored.CellHeight = 10, 20
				parse_in_reads(new_test_parser(restored), s.write_state(test_token, 0, nil))
				if want, got := state_dump(s), state_dump(restored); want != got {
					t.Fatalf("Not reproduced after %q\nwant:\n%.3000s\ngot:\n%.3000s", edit[:20], want, got)
				}
				compute_frame_changes(s)
			}
		}
	}
}

// What the daemon does not send, it does not compute or keep
func TestFrameChangesNotKept(t *testing.T) {
	const width, height = 80, 80
	r := rand.New(rand.NewPCG(1, 2))
	noise := func(num int) []byte {
		ans := make([]byte, num)
		for i := range ans {
			ans[i] = byte(r.Uint32())
		}
		return ans
	}
	screen := func(input string) *Screen {
		s, err := NewScreen(20, 6, 10)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		s.CellWidth, s.CellHeight = 10, 20
		new_test_parser(s).Parse([]byte(input))
		return s
	}
	cmd := func(keys string, side int, data []byte) string {
		return string(graphics_command_with_data(fmt.Sprintf("%s,f=24,s=%d,v=%d,q=2", keys, side, side), data))
	}
	transmit := cmd("a=t,i=1", width, noise(width*height*3))

	// frames that are only a part of the image would be stored whole by the client
	part := noise(40 * 40 * 3)
	input := transmit + cmd("a=f,i=1,x=1", 40, part)
	part[0] ^= 0xff
	s := screen(input + cmd("a=f,i=1,x=1", 40, part))
	compute_frame_changes(s)
	if restored := screen(s.write_state(test_token, 0, nil)); state_dump(s) != state_dump(restored) {
		t.Fatalf("Partial frames are not reproduced:\n%.3000s\n%.3000s", state_dump(s), state_dump(restored))
	}

	// a change that is not smaller than its raw frame, as all but the last row differs
	const small = 40
	first := noise(small * small * 3)
	second := append(noise(small*(small-1)*3), first[small*(small-1)*3:]...)
	s = screen(cmd("a=t,i=1", small, first) + cmd("a=f,i=1", small, second))
	before := s.ImageDataMemory()
	compute_frame_changes(s)
	if after := s.ImageDataMemory(); after != before {
		t.Fatalf("Changes that are not sent use %d bytes", after-before)
	}

	// removed images are not waiting to be compared
	new_test_parser(s).Parse([]byte(cmd("a=f,i=1", small, noise(small*small*3)) + "\x1b_Ga=d,d=I,i=1,q=2\x1b\\"))
	if s.HasFrameChangesToCompute() {
		t.Fatal("A removed image is still to be compared")
	}
}
