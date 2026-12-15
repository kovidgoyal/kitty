// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// The states of the graphics manager that the shared tests do not reach, as they are specific to this implementation

func TestBlendPixels(t *testing.T) {
	// The expected values were calculated with exact arithmetic, see blend_pixel_over_straight() in simd-string.h
	for _, tc := range []struct{ dst, src, want [4]byte }{
		{[4]byte{10, 20, 30, 255}, [4]byte{200, 100, 50, 128}, [4]byte{105, 60, 40, 255}},
		// the colors are 139.91 and 128.75, which are rounded to nearest
		{[4]byte{0, 255, 0, 200}, [4]byte{255, 0, 0, 100}, [4]byte{115, 140, 0, 222}},
		{[4]byte{200, 30, 5, 60}, [4]byte{90, 10, 250, 77}, [4]byte{129, 17, 164, 119}},
		// both fully transparent leaves the destination unchanged
		{[4]byte{1, 2, 3, 0}, [4]byte{4, 5, 6, 0}, [4]byte{1, 2, 3, 0}},
	} {
		got := tc.dst
		blend_pixel_over_straight(got[:], tc.src[:])
		if got != tc.want {
			t.Errorf("%v over %v: expected %v got %v", tc.src, tc.dst, tc.want, got)
		}
	}
	dst := []byte{10, 20, 30}
	blend_pixel_over_opaque(dst, []byte{200, 100, 50, 128}, 3)
	if want := []byte{105, 60, 40}; !slices.Equal(dst, want) {
		t.Errorf("opaque: expected %v got %v", want, dst)
	}
	dst4 := []byte{10, 20, 30, 7}
	blend_pixel_over_opaque(dst4, []byte{200, 100, 50, 128}, 4)
	if want := []byte{105, 60, 40, 255}; !slices.Equal(dst4, want) {
		t.Errorf("opaque with alpha: expected %v got %v", want, dst4)
	}
}

func TestTrimPredicates(t *testing.T) {
	ref := []*image_ref{{}}
	for _, tc := range []struct {
		name                 string
		img                  graphics_image
		add_trim, quota_trim bool
	}{
		{"not loaded", graphics_image{client_id: 1, refs: ref}, true, true},
		{"loaded, no id, no refs", graphics_image{root_frame_data_loaded: true}, true, true},
		{"loaded, an id, no refs", graphics_image{root_frame_data_loaded: true, client_id: 1}, false, true},
		{"loaded, an id, refs", graphics_image{root_frame_data_loaded: true, client_id: 1, refs: ref}, false, false},
		{"loaded, no id, refs", graphics_image{root_frame_data_loaded: true, refs: ref}, false, false},
	} {
		if got := add_trim_predicate(&tc.img); got != tc.add_trim {
			t.Errorf("%s: add_trim_predicate: expected %v", tc.name, tc.add_trim)
		}
		if got := trim_predicate(&tc.img); got != tc.quota_trim {
			t.Errorf("%s: trim_predicate: expected %v", tc.name, tc.quota_trim)
		}
	}
}

func TestZeroCellSizeIsOne(t *testing.T) {
	s, err := NewScreen(10, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	// a screen that does not know the size of its cells must not divide by zero when placing an image
	s.HandleGraphicsCommand(&GraphicsCommand{Action: 'T', Id: 1, Format: graphics_format_rgb, Data_width: 1, Data_height: 1}, []byte{1, 2, 3})
	if c := s.grman.image_count(); c != 1 {
		t.Fatalf("expected one image got %d", c)
	}
}

func TestGraphicsCommandsDirtyTheScreenAsInC(t *testing.T) {
	s, err := NewScreen(10, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	px := []byte{1, 2, 3}
	run := func(cmd GraphicsCommand, payload []byte) bool {
		s.IsDirty = false
		s.HandleGraphicsCommand(&cmd, payload)
		return s.IsDirty
	}
	rgb := GraphicsCommand{Id: 1, Format: graphics_format_rgb, Data_width: 1, Data_height: 1}
	rgb.Action = 't'
	if run(rgb, px) {
		t.Error("loading a new image dirtied the screen")
	}
	// replacing an image that exists, which removes what it showed, does
	if !run(rgb, px) {
		t.Error("replacing an image did not dirty the screen")
	}
	if !run(GraphicsCommand{Action: 'p', Id: 1}, nil) {
		t.Error("placing an image did not dirty the screen")
	}
	if !run(GraphicsCommand{Action: 'd', Delete_action: 'a'}, nil) {
		t.Error("deleting placements did not dirty the screen")
	}
	// deleting the placements of an image by number never dirties the screen
	if run(GraphicsCommand{Action: 'd', Delete_action: 'n', Image_number: 1}, nil) {
		t.Error("deleting by number dirtied the screen")
	}
}

func png_chunk(name string, data ...byte) []byte {
	ans := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	ans = append(ans, name...)
	ans = append(ans, data...)
	return binary.BigEndian.AppendUint32(ans, crc32.ChecksumIEEE(ans[4:]))
}

// A PNG image that is a row of pixels with the given palette indices, the chunks before the palette and the alphas of
// the entries of the palette
func palette_png(t *testing.T, palette, alphas, indices []byte, before_palette ...[]byte) []byte {
	var raw bytes.Buffer
	w := zlib.NewWriter(&raw)
	if _, err := w.Write(append([]byte{0}, indices...)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	ihdr := binary.BigEndian.AppendUint32(nil, uint32(len(indices)))
	ihdr = append(binary.BigEndian.AppendUint32(ihdr, 1), 8, 3, 0, 0, 0)
	ans := append([]byte("\x89PNG\r\n\x1a\n"), png_chunk("IHDR", ihdr...)...)
	for _, x := range before_palette {
		ans = append(ans, x...)
	}
	ans = append(ans, png_chunk("PLTE", palette...)...)
	ans = append(ans, png_chunk("tRNS", alphas...)...)
	return append(append(ans, png_chunk("IDAT", raw.Bytes()...)...), png_chunk("IEND")...)
}

// The shared tests cannot have a palette with a gamma as libpng does not apply the gamma to the entries of the palette,
// but the colors of the image should not depend on how it is stored.
func TestPNGPaletteGamma(t *testing.T) {
	gamma := png_chunk("gAMA", binary.BigEndian.AppendUint32(nil, 100000)...)
	for name, tc := range map[string]struct {
		before_palette [][]byte
		want           []byte
	}{
		"no gamma":  {nil, []byte{20, 100, 200, 255, 60, 60, 60, 90}},
		"linear":    {[][]byte{gamma}, []byte{80, 167, 228, 255, 132, 132, 132, 90}},
		"with sRGB": {[][]byte{png_chunk("sRGB", 0), gamma}, []byte{20, 100, 200, 255, 60, 60, 60, 90}},
	} {
		data := palette_png(t, []byte{20, 100, 200, 60, 60, 60}, []byte{255, 90}, []byte{0, 1}, tc.before_palette...)
		pixels, w, h, code, msg := decode_png(data)
		if code != "" || w != 2 || h != 1 || !slices.Equal(pixels, tc.want) {
			t.Errorf("%s: expected %v got %v, %dx%d %s %s", name, tc.want, pixels, w, h, code, msg)
		}
	}
}

// Hides the concrete type of an image, so that png_image_to_rgba converts it pixel by pixel
type opaque_image_type struct{ image.Image }

func TestPNGImageToRGBAFastPaths(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	rect := image.Rect(1, 2, 6, 5) // not at the origin, to exercise the offsets
	pal := color.Palette{color.NRGBA{1, 2, 3, 255}, color.NRGBA{200, 100, 50, 128}, color.NRGBA{9, 9, 9, 0}}
	paletted, rgba, rgba64 := image.NewPaletted(rect, pal), image.NewRGBA(rect), image.NewRGBA64(rect)
	nrgba, nrgba64, gray, gray16 := image.NewNRGBA(rect), image.NewNRGBA64(rect), image.NewGray(rect), image.NewGray16(rect)
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			paletted.SetColorIndex(x, y, uint8(r.IntN(len(pal))))
			// mostly opaque, with some translucent and transparent pixels
			a := []uint8{255, 255, 128, 0}[r.IntN(4)]
			rgba.Set(x, y, color.NRGBA{uint8(r.IntN(256)), uint8(r.IntN(256)), uint8(r.IntN(256)), a})
			c64 := color.NRGBA64{uint16(r.IntN(65536)), uint16(r.IntN(65536)), uint16(r.IntN(65536)), uint16(a) * 257}
			rgba64.Set(x, y, c64)
			// the generic path premultiplies 16-bit colors, losing precision for nearly transparent pixels, which the fast path keeps
			c64.A = max(c64.A, 128*257)
			nrgba64.Set(x, y, c64)
			nrgba.Set(x, y, color.NRGBA{uint8(r.IntN(256)), uint8(r.IntN(256)), uint8(r.IntN(256)), a})
			gray.SetGray(x, y, color.Gray{uint8(r.IntN(256))})
			gray16.SetGray16(x, y, color.Gray16{uint16(r.IntN(65536))})
		}
	}
	// a file gamma of 0.9 makes the exponent about 0.5
	gamma, gamma16 := png_gamma_table(90000), make_png_gamma_16_table(90000, 16)
	for _, tc := range []struct {
		img     image.Image
		gamma   *[256]uint8
		gamma16 *png_gamma_16_table
	}{
		{paletted, nil, nil}, {paletted, gamma, nil},
		{rgba, nil, nil}, {rgba, gamma, nil},
		{rgba64, nil, nil}, {rgba64, nil, gamma16},
		{nrgba, nil, nil}, {nrgba, gamma, nil},
		{nrgba64, nil, nil}, {nrgba64, nil, gamma16},
		{gray, nil, nil}, {gray, gamma, nil},
		{gray16, nil, nil}, {gray16, nil, gamma16},
	} {
		expected := png_image_to_rgba(opaque_image_type{tc.img}, tc.gamma, tc.gamma16)
		actual := png_image_to_rgba(tc.img, tc.gamma, tc.gamma16)
		if !slices.Equal(expected, actual) {
			t.Fatalf("%T with gamma: %v: expected %v got %v", tc.img, tc.gamma != nil || tc.gamma16 != nil, expected, actual)
		}
	}
}

func TestGraphicsCommandErrorsAreLogged(t *testing.T) {
	var logged []string
	gm := new_graphics_manager(&ImageFilePolicy{LogError: func(msg string) { logged = append(logged, msg) }})
	for _, g := range []GraphicsCommand{{Action: 'Z'}, {Action: 'd', Delete_action: 'W'}, {Action: 'p'}, {Action: 'q'}} {
		gm.handle_command(&g, nil, &Cursor{}, cell_pixel_size{width: 1, height: 1})
	}
	expected := []string{
		"Unknown graphics command action: Z", "Unknown graphics command delete action: W",
		"Put graphics command without image id or number", "Query graphics command without image id",
	}
	if !slices.Equal(logged, expected) {
		t.Fatalf("expected %q got %q", expected, logged)
	}
}

func TestGrantImageReadToken(t *testing.T) {
	s, err := NewScreen(10, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	s.Output = &out
	for _, token := range [][]byte{nil, make([]byte, max_image_read_token_size+1)} {
		if s.GrantImageReadToken(token) == nil {
			t.Fatalf("a token of %d bytes was accepted", len(token))
		}
	}
	if out.Len() != 0 || s.main_grman.read_token != nil || s.alt_grman.read_token != nil {
		t.Fatalf("a refused token was granted: %q", out.String())
	}
	token := make([]byte, max_image_read_token_size)
	if err := s.GrantImageReadToken(token); err != nil {
		t.Fatal(err)
	}
	if !s.main_grman.is_read_token(token) || !s.alt_grman.is_read_token(token) {
		t.Fatalf("the token was not granted to both screens")
	}
}

// Decoding a large PNG with transparency, as from an image viewer
func BenchmarkDecodePNG(b *testing.B) {
	img := image.NewNRGBA(image.Rect(0, 0, 1024, 1024))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * 7 / 3)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, _, _, code, msg := decode_png(buf.Bytes()); code != "" {
			b.Fatal(code, msg)
		}
	}
}
