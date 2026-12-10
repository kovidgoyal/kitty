package vt

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"

	"github.com/kovidgoyal/imaging"
)

// Decoding PNG images, matches inflate_png() and inflate_png_inner() in graphics.c and png-reader.c, which use
// libpng and lcms2. The pixels are 8 bits per channel RGBA with straight alpha, 16 bit channels keep their high byte.
// Like in C the gamma of the image is applied, unless it has an sRGB chunk, and otherwise its embedded color profile
// is converted to sRGB. The text of errors differs from that of libpng.

// The color information of a PNG image, matches the use of png_get_sRGB(), png_get_gAMA() and png_get_iCCP() in
// inflate_png_inner()
type png_color_info struct {
	has_srgb, has_iccp bool
	gamma              float64 // zero if the image has no gAMA chunk
}

const png_signature_size = 8

// Read the chunks that precede the image data, like png_read_info() does, to find out how the colors of the image are
// described. Malformed data is not an error here as decoding reports it.
func read_png_color_info(data []byte) png_color_info {
	var ans png_color_info
	for pos := png_signature_size; pos+8 <= len(data); {
		size, name := uint64(binary.BigEndian.Uint32(data[pos:])), string(data[pos+4:pos+8])
		pos += 8
		if name == "IDAT" || name == "IEND" || uint64(len(data)-pos) < size {
			break
		}
		switch name {
		case "sRGB":
			ans.has_srgb = true
		case "iCCP":
			ans.has_iccp = true
		case "gAMA":
			if size == 4 {
				ans.gamma = float64(binary.BigEndian.Uint32(data[pos:])) / 100000
			}
		}
		pos += int(size) + 4 // the data and the CRC
	}
	return ans
}

// The exponent to apply to the encoded values of the image to display it on a screen with a gamma of 2.2, zero if no
// change is needed. Matches png_set_gamma(png, 2.2, image_gamma) and the condition for calling it.
func png_gamma_exponent(ci png_color_info) float64 {
	const screen_gamma = 2.2
	if ci.has_srgb || ci.gamma == 0 || math.Abs(ci.gamma-1.0/screen_gamma) <= 0.0001 {
		return 0
	}
	return 1 / (screen_gamma * ci.gamma)
}

// A table that maps an 8 bit value of a color channel to its value after applying the gamma exponent.
func png_gamma_table(exponent float64) *[256]uint8 {
	ans := new([256]uint8)
	for i := range ans {
		ans[i] = uint8(math.Floor(255*math.Pow(float64(i)/255, exponent) + 0.5))
	}
	return ans
}

// Convert the pixels of a color profile embedded in the image to sRGB with perceptual intent and no black point
// compensation, as the lcms2 transform in inflate_png_inner() does. Returns nil if the profile cannot be used, in which
// case C does not transform the colors either.
func convert_png_profile_to_srgb(data []byte) image.Image {
	img, err := imaging.Decode(bytes.NewReader(data), imaging.Backends(imaging.GO_IMAGE), imaging.AutoOrientation(false),
		imaging.RenderingIntent(imaging.Perceptual), imaging.BlackpointCompensation(false))
	if err != nil {
		return nil
	}
	return img
}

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
	ci := read_png_color_info(data)
	var gamma *[256]uint8
	if exponent := png_gamma_exponent(ci); exponent != 0 {
		gamma = png_gamma_table(exponent)
	} else if ci.has_iccp && !ci.has_srgb && ci.gamma == 0 {
		if converted := convert_png_profile_to_srgb(data); converted != nil && converted.Bounds().Size() == img.Bounds().Size() {
			img = converted
		}
	}
	return png_image_to_rgba(img, gamma), uint32(img.Bounds().Dx()), uint32(img.Bounds().Dy()), "", ""
}

// Map the color channels of c with gamma, if it is not nil
func apply_gamma(c color.NRGBA, gamma *[256]uint8) color.NRGBA {
	if gamma != nil {
		c.R, c.G, c.B = gamma[c.R], gamma[c.G], gamma[c.B]
	}
	return c
}

// The 8 bit RGBA pixels with straight alpha of img. If gamma is not nil it maps the 8 bit values of the color channels
// to the values to use, 16 bit channels are reduced to their high byte first, as libpng does.
func png_image_to_rgba(img image.Image, gamma *[256]uint8) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	ans := make([]byte, 4*w*h)
	switch img := img.(type) {
	case *image.NRGBA:
		for y := range h {
			copy(ans[4*w*y:4*w*(y+1)], img.Pix[y*img.Stride:])
		}
		if gamma != nil {
			for i := 0; i < len(ans); i += 4 {
				ans[i], ans[i+1], ans[i+2] = gamma[ans[i]], gamma[ans[i+1]], gamma[ans[i+2]]
			}
		}
	case *image.NRGBA64:
		for y := range h {
			row := img.Pix[y*img.Stride:]
			for x := range w {
				for c := range 4 {
					i := 4*w*y + 4*x + c
					ans[i] = row[8*x+2*c] // the high byte of each channel
					if gamma != nil && c < 3 {
						ans[i] = gamma[ans[i]]
					}
				}
			}
		}
	case *image.Gray:
		for y := range h {
			row := img.Pix[y*img.Stride:]
			for x := range w {
				i, v := 4*w*y+4*x, row[x]
				if gamma != nil {
					v = gamma[v]
				}
				ans[i], ans[i+1], ans[i+2], ans[i+3] = v, v, v, 255
			}
		}
	case *image.Gray16:
		for y := range h {
			row := img.Pix[y*img.Stride:]
			for x := range w {
				i, v := 4*w*y+4*x, row[2*x]
				if gamma != nil {
					v = gamma[v]
				}
				ans[i], ans[i+1], ans[i+2], ans[i+3] = v, v, v, 255
			}
		}
	case *image.Paletted:
		// The palette is converted once, with the gamma applied, indices that are not in it are transparent black
		var table [256]color.NRGBA
		for i, c := range img.Palette[:min(len(img.Palette), len(table))] {
			table[i] = apply_gamma(color.NRGBAModel.Convert(c).(color.NRGBA), gamma)
		}
		for y := range h {
			row := img.Pix[y*img.Stride:]
			for x := range w {
				c, i := table[row[x]], 4*w*y+4*x
				ans[i], ans[i+1], ans[i+2], ans[i+3] = c.R, c.G, c.B, c.A
			}
		}
	case *image.RGBA:
		// Opaque in the images that image/png decodes, but not necessarily in those with a converted color profile
		for y := range h {
			row := img.Pix[y*img.Stride:]
			for x := range w {
				p := row[4*x : 4*x+4 : 4*x+4]
				c := color.NRGBA{p[0], p[1], p[2], p[3]}
				if c.A != 255 {
					c = color.NRGBAModel.Convert(color.RGBA{p[0], p[1], p[2], p[3]}).(color.NRGBA)
				}
				c, i := apply_gamma(c, gamma), 4*w*y+4*x
				ans[i], ans[i+1], ans[i+2], ans[i+3] = c.R, c.G, c.B, c.A
			}
		}
	case *image.RGBA64:
		for y := range h {
			row := img.Pix[y*img.Stride:]
			for x := range w {
				p := row[8*x : 8*x+8 : 8*x+8]
				// the high byte of each channel
				c := color.NRGBA{p[0], p[2], p[4], p[6]}
				if p[6] != 0xff || p[7] != 0xff {
					c = color.NRGBAModel.Convert(img.RGBA64At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
				}
				c, i := apply_gamma(c, gamma), 4*w*y+4*x
				ans[i], ans[i+1], ans[i+2], ans[i+3] = c.R, c.G, c.B, c.A
			}
		}
	default:
		// The rest, which image/png does not produce
		for y := range h {
			for x := range w {
				c := apply_gamma(color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA), gamma)
				i := 4*w*y + 4*x
				ans[i], ans[i+1], ans[i+2], ans[i+3] = c.R, c.G, c.B, c.A
			}
		}
	}
	return ans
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
