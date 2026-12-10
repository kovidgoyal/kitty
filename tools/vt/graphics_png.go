package vt

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"slices"

	"github.com/kovidgoyal/imaging"
)

// Decoding PNG images, matches inflate_png() and inflate_png_inner() in graphics.c and png-reader.c, which use
// libpng and lcms2. The pixels are 8 bits per channel RGBA with straight alpha.
// Like in C the gamma of the image is applied, unless it has an sRGB chunk, and otherwise its embedded color profile
// is converted to sRGB. The text of errors differs from that of libpng.

// The color information of a PNG image, matches the use of png_get_sRGB(), png_get_gAMA() and png_get_iCCP() in
// inflate_png_inner()
type png_color_info struct {
	has_srgb, has_iccp bool
	gamma              float64 // zero if the image has no gAMA chunk
	significant_bits   int     // maximum sBIT across the color channels of a 16-bit image
}

const png_signature_size = 8

// Read the chunks that precede the image data, like png_read_info() does, to find out how the colors of the image are
// described. Malformed data is not an error here as decoding reports it.
func read_png_color_info(data []byte) png_color_info {
	ans := png_color_info{significant_bits: 16}
	var color_channels, channels int
	for pos := png_signature_size; pos+8 <= len(data); {
		size, name := uint64(binary.BigEndian.Uint32(data[pos:])), string(data[pos+4:pos+8])
		pos += 8
		if name == "IDAT" || name == "IEND" || uint64(len(data)-pos) < size {
			break
		}
		switch name {
		case "IHDR":
			if size == 13 && data[pos+8] == 16 {
				switch data[pos+9] {
				case 0:
					color_channels, channels = 1, 1
				case 2:
					color_channels, channels = 3, 3
				case 4:
					color_channels, channels = 1, 2
				case 6:
					color_channels, channels = 3, 4
				}
			}
		case "sRGB":
			ans.has_srgb = true
		case "iCCP":
			ans.has_iccp = true
		case "gAMA":
			if size == 4 {
				ans.gamma = float64(binary.BigEndian.Uint32(data[pos:])) / 100000
			}
		case "sBIT":
			if color_channels != 0 && size == uint64(channels) {
				bits := data[pos : pos+channels]
				if slices.Min(bits) > 0 && slices.Max(bits) <= 16 {
					ans.significant_bits = int(slices.Max(bits[:color_channels]))
				}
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

type png_gamma_16_table struct {
	values []uint8
	shift  uint
}

// Match libpng's 16-to-8 gamma table. It uses up to 11 significant input bits and finds
// the boundary of each output shade by applying the inverse gamma to its upper midpoint.
func make_png_gamma_16_table(exponent float64, significant_bits int) *png_gamma_16_table {
	const gamma_scale, gamma_threshold, max_sample = 100000, 5000, 65535
	gamma_product := math.Round(gamma_scale / exponent)
	if math.Abs(gamma_product-gamma_scale) <= gamma_threshold {
		return nil // libpng skips correction when the image and screen gammas are close reciprocals
	}
	bits := min(11, max(8, significant_bits))
	values := make([]uint8, 1<<bits)
	correction := math.Round(gamma_scale * exponent)
	inverse := math.Round(gamma_scale*gamma_scale/correction) / gamma_scale
	next := 0
	for shade := range 255 {
		midpoint := float64(257*shade+128) / max_sample
		boundary := int(math.Round(max_sample * math.Pow(midpoint, inverse)))
		end := (boundary*(len(values)-1)+32768)/max_sample + 1
		for ; next < end; next++ {
			values[next] = uint8(shade)
		}
	}
	for ; next < len(values); next++ {
		values[next] = 255
	}
	return &png_gamma_16_table{values: values, shift: uint(16 - bits)}
}

func (table *png_gamma_16_table) sample(data []byte) uint8 {
	if table == nil {
		return data[0]
	}
	return table.correct(binary.BigEndian.Uint16(data))
}

func (table *png_gamma_16_table) correct(value uint16) uint8 {
	if table == nil {
		return uint8(value >> 8)
	}
	return table.values[value>>table.shift]
}

func (table *png_gamma_16_table) write_pixel(dst, src []byte) {
	dst[0] = table.sample(src)
	dst[1] = table.sample(src[2:])
	dst[2] = table.sample(src[4:])
	dst[3] = src[6]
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
	var gamma16 *png_gamma_16_table
	if exponent := png_gamma_exponent(ci); exponent != 0 {
		switch img.(type) {
		case *image.Gray16, *image.NRGBA64, *image.RGBA64:
			gamma16 = make_png_gamma_16_table(exponent, ci.significant_bits)
		default:
			gamma = png_gamma_table(exponent)
		}
	} else if ci.has_iccp && !ci.has_srgb && ci.gamma == 0 {
		if converted := convert_png_profile_to_srgb(data); converted != nil && converted.Bounds().Size() == img.Bounds().Size() {
			img = converted
		}
	}
	return png_image_to_rgba(img, gamma, gamma16), uint32(img.Bounds().Dx()), uint32(img.Bounds().Dy()), "", ""
}

// Map the color channels of c with gamma, if it is not nil
func apply_gamma(c color.NRGBA, gamma *[256]uint8) color.NRGBA {
	if gamma != nil {
		c.R, c.G, c.B = gamma[c.R], gamma[c.G], gamma[c.B]
	}
	return c
}

// Convert img to 8-bit RGBA with straight alpha, applying gamma correction before reducing the color samples.
func png_image_to_rgba(img image.Image, gamma *[256]uint8, gamma16 *png_gamma_16_table) []byte {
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
				gamma16.write_pixel(ans[4*w*y+4*x:], row[8*x:])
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
				i, v := 4*w*y+4*x, gamma16.sample(row[2*x:])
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
				p, i := row[8*x:8*x+8], 4*w*y+4*x
				if p[6] == 0xff && p[7] == 0xff {
					gamma16.write_pixel(ans[i:], p)
				} else {
					c := color.NRGBA64Model.Convert(img.RGBA64At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA64)
					ans[i], ans[i+1], ans[i+2], ans[i+3] = gamma16.correct(c.R), gamma16.correct(c.G), gamma16.correct(c.B), uint8(c.A>>8)
				}
			}
		}
	default:
		// The rest, which image/png does not produce
		for y := range h {
			for x := range w {
				pixel := img.At(b.Min.X+x, b.Min.Y+y)
				i := 4*w*y + 4*x
				if gamma16 != nil {
					c := color.NRGBA64Model.Convert(pixel).(color.NRGBA64)
					ans[i], ans[i+1], ans[i+2], ans[i+3] = gamma16.correct(c.R), gamma16.correct(c.G), gamma16.correct(c.B), uint8(c.A>>8)
				} else {
					c := apply_gamma(color.NRGBAModel.Convert(pixel).(color.NRGBA), gamma)
					ans[i], ans[i+1], ans[i+2], ans[i+3] = c.R, c.G, c.B, c.A
				}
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
