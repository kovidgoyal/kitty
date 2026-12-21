package images

import (
	"bytes"
	"fmt"
	"image/color"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// A 4x3 lossless JPEG XL image, red, with an opaque green pixel at (1, 1) and
// a half transparent blue pixel at (2, 2). Created with cjxl -d 0 -e 9.
var tiny_jxl = []byte{
	0xff, 0x0a, 0x10, 0x30, 0xb0, 0x12, 0x08, 0x00, 0x10, 0x00, 0x78, 0x00, 0x4b, 0x18, 0x8b, 0x15, 0xc2,
	0x09, 0x8c, 0xdb, 0x53, 0xf1, 0x05, 0x64, 0x00, 0xc8, 0xbf, 0xfe, 0xc3, 0xda, 0x26, 0x7f, 0xde, 0x59,
	0x3f, 0x67, 0x25, 0x0e, 0xc0, 0x22, 0x3a, 0x04,
}

func TestJXLDecoding(t *testing.T) {
	if mt := utils.GuessMimeType("image.jxl"); mt != "image/jxl" {
		t.Fatalf("Unexpected MIME type for .jxl: %#v", mt)
	}
	if !DecodableImageTypes["image/jxl"] {
		t.Fatal("image/jxl not in DecodableImageTypes")
	}
	img, _, err := OpenImageFromReader(bytes.NewReader(tiny_jxl))
	if err != nil {
		t.Fatal(err)
	}
	if img.Width != 4 || img.Height != 3 || len(img.Frames) != 1 {
		t.Fatalf("Unexpected image geometry: %dx%d with %d frames", img.Width, img.Height, len(img.Frames))
	}
	expected := map[[2]int]color.NRGBA{
		{0, 0}: {0xff, 0, 0, 0xff}, {1, 1}: {0, 0xff, 0, 0xff}, {2, 2}: {0, 0, 0xff, 0x80},
	}
	for pos, e := range expected {
		if c := color.NRGBAModel.Convert(img.Frames[0].Img.At(pos[0], pos[1])).(color.NRGBA); c != e {
			t.Fatalf("Pixel at %v is %v expected %v", pos, c, e)
		}
	}
	// This is the code path used by kitty to load background images
	var out bytes.Buffer
	if err = convert_image(bytes.NewReader(tiny_jxl), &out, "RGBA"); err != nil {
		t.Fatal(err)
	}
	// 8 byte header with little endian width and height followed by the pixel data
	expected_rgba := []byte{4, 0, 0, 0, 3, 0, 0, 0, 0xff, 0, 0, 0xff}
	if out.Len() != 8+4*3*4 || !bytes.Equal(out.Bytes()[:len(expected_rgba)], expected_rgba) {
		t.Fatalf("Unexpected RGBA conversion output of %d bytes: %v", out.Len(), out.Bytes()[:min(len(expected_rgba), out.Len())])
	}
}
