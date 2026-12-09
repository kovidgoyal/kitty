package vt

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
)

// Decoding PNG images, matches inflate_png() and inflate_png_inner() in graphics.c and png-reader.c, which use
// libpng. The pixels are 8 bits per channel RGBA with straight alpha, 16 bit channels keep their high byte.
// Unlike C the gamma of the image and its embedded color profile are not applied, so images that are not
// sRGB will look different, and the text of errors differs from that of libpng.

// Decode the PNG data, returning the RGBA pixels and the size of the image, matches inflate_png_inner()
func decode_png(data []byte) (pixels []byte, width, height uint32, code, msg string) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, "EBADPNG", err.Error()
	}
	// libpng uses too much memory for overly large images
	if cfg.Width > max_image_dimension || cfg.Height > max_image_dimension {
		return nil, 0, 0, "ENOMEM", "PNG image is too large"
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, "EBADPNG", err.Error()
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	ans := make([]byte, 4*w*h)
	switch img := img.(type) {
	case *image.NRGBA:
		for y := range h {
			copy(ans[4*w*y:4*w*(y+1)], img.Pix[y*img.Stride:])
		}
	case *image.NRGBA64:
		for y := range h {
			row := img.Pix[y*img.Stride:]
			for x := range 4 * w {
				ans[4*w*y+x] = row[2*x] // the high byte of each channel
			}
		}
	case *image.Gray:
		for y := range h {
			row := img.Pix[y*img.Stride:]
			for x := range w {
				i := 4*w*y + 4*x
				ans[i], ans[i+1], ans[i+2], ans[i+3] = row[x], row[x], row[x], 255
			}
		}
	case *image.Gray16:
		for y := range h {
			row := img.Pix[y*img.Stride:]
			for x := range w {
				i := 4*w*y + 4*x
				ans[i], ans[i+1], ans[i+2], ans[i+3] = row[2*x], row[2*x], row[2*x], 255
			}
		}
	default:
		// Palette, RGB and the rest, none of which has partially transparent pixels that are premultiplied in
		// a way that loses precision, as the palette entries are 8 bit and RGB images are opaque
		for y := range h {
			for x := range w {
				c := color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
				i := 4*w*y + 4*x
				ans[i], ans[i+1], ans[i+2], ans[i+3] = c.R, c.G, c.B, c.A
			}
		}
	}
	return ans, uint32(w), uint32(h), "", ""
}

// Replace the loaded data with the pixels of the PNG image that it is. Matches inflate_png()
func (self *graphics_manager) inflate_png() bool {
	ld := &self.currently_loading
	pixels, width, height, code, msg := decode_png(ld.buf)
	if code != "" {
		self.fail(code, "%s", msg)
		return false
	}
	self.free_load_data()
	ld.buf = pixels
	ld.buf_capacity = uint64(len(pixels))
	ld.data_sz = uint64(len(pixels))
	ld.width, ld.height = width, height
	return true
}
