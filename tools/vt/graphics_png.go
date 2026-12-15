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
	has_srgb, has_iccp, has_gamma bool
	gamma                         uint32 // the value of the gAMA chunk, the gamma times 100000
	significant_bits              int    // maximum sBIT across the color channels of a 16-bit image
}

const png_signature_size = 8

// Read the chunks that precede the image data, like png_read_info() does, to find out how the colors of the image are
// described. Malformed data is not an error here as decoding reports it. Like libpng, the color chunks are ignored
// after a PLTE chunk, as are sRGB, sBIT and gAMA chunks with invalid contents. A gAMA chunk with a value that is valid in
// a PNG but that libpng does not support still hides later gAMA chunks and the color profile.
func read_png_color_info(data []byte) png_color_info {
	ans := png_color_info{significant_bits: 16}
	var color_channels, channels int // only set for 16-bit images, as sBIT only matters for them
	has_palette, has_sbit := false, false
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
		case "PLTE":
			has_palette = true
		case "sRGB":
			// the rendering intents are 0 to 3
			if !has_palette && size == 1 && data[pos] <= 3 {
				ans.has_srgb = true
			}
		case "iCCP":
			if !has_palette {
				ans.has_iccp = true
			}
		case "gAMA":
			// PNG integers are at most 2³¹-1
			if !has_palette && !ans.has_gamma && size == 4 && binary.BigEndian.Uint32(data[pos:]) <= math.MaxInt32 {
				ans.has_gamma, ans.gamma = true, binary.BigEndian.Uint32(data[pos:])
			}
		case "sBIT":
			if !has_palette && !has_sbit && color_channels != 0 && size == uint64(channels) {
				bits := data[pos : pos+channels]
				if slices.Min(bits) > 0 && slices.Max(bits) <= 16 {
					has_sbit, ans.significant_bits = true, int(slices.Max(bits[:color_channels]))
				}
			}
		}
		pos += int(size) + 4 // the data and the CRC
	}
	return ans
}

// libpng represents gammas as fixed point numbers, the value times 100000, and rounds the results of its floating point
// calculations with them like the functions below, from png.c, do. The floating point operations are kept separate,
// with conversions, so that they are not fused and round like in C.
const (
	png_fp_1                  = 100000
	png_gamma_threshold_fixed = 5000   // PNG_GAMMA_THRESHOLD_FIXED
	png_screen_gamma          = 220000 // the screen gamma of 2.2 in inflate_png_inner()
	png_min_supported_gamma   = 1000   // the range of gammas that png_set_gamma_fixed() accepts
	png_max_supported_gamma   = 10000000
)

func png_muldiv(a, times, divisor float64) float64 { return math.Floor(a*times/divisor + 0.5) }
func png_reciprocal(a float64) float64             { return math.Floor(1e10/a + 0.5) }
func png_reciprocal2(a, b float64) float64         { return math.Floor(1e15/a/b + 0.5) }

func png_gamma_significant(gamma float64) bool {
	return gamma < png_fp_1-png_gamma_threshold_fixed || gamma > png_fp_1+png_gamma_threshold_fixed
}

// The fixed point gamma of the image that libpng corrects for, or zero if it does not change the image. Matches
// png_set_gamma(png, 2.2, image_gamma) and the condition for calling it in inflate_png_inner(), and the check
// whether gamma correction is needed in png_init_read_transformations().
func png_file_gamma(ci png_color_info) float64 {
	if ci.has_srgb || !ci.has_gamma {
		return 0
	}
	g := float64(ci.gamma) * 1e-5 // png_get_gAMA()
	if g == 0 || math.Abs(g-1.0/2.2) <= 0.0001 {
		return 0
	}
	// convert_gamma_value() takes values below 128 to be floating point and the rest to already be fixed point
	if g < 128 {
		g *= png_fp_1
	}
	g = math.Floor(g + 0.5)
	if g < png_min_supported_gamma || g > png_max_supported_gamma || !png_gamma_significant(png_muldiv(png_screen_gamma, g, png_fp_1)) {
		return 0
	}
	return g
}

// A table that maps an 8 bit value of a color channel to its value after gamma correction, matches png_build_8bit_table()
// with png_reciprocal2(file_gamma, screen_gamma), nil if it does not change the values.
func png_gamma_table(file_gamma float64) *[256]uint8 {
	gamma := png_reciprocal2(file_gamma, png_screen_gamma)
	if !png_gamma_significant(gamma) {
		return nil
	}
	ans := new([256]uint8)
	for i := range ans {
		ans[i] = uint8(i)
		if i > 0 && i < 255 {
			ans[i] = uint8(math.Floor(float64(255*math.Pow(float64(i)/255, gamma*1e-5)) + 0.5))
		}
	}
	return ans
}

type png_gamma_16_table struct {
	values []uint8
	shift  uint
}

// Match libpng's 16-to-8 gamma table, built by png_build_16to8_table(). It uses up to 11 significant input bits and
// finds the boundary of each output shade by applying the inverse gamma, rounded to fixed point, to its upper midpoint.
func make_png_gamma_16_table(file_gamma float64, significant_bits int) *png_gamma_16_table {
	const max_sample = 65535
	inverse := png_reciprocal(png_reciprocal2(file_gamma, png_screen_gamma)) * 1e-5
	bits := min(11, max(8, significant_bits))
	values := make([]uint8, 1<<bits)
	next := 0
	for shade := range 255 {
		// png_gamma_16bit_correct(), the midpoint is always strictly between 0 and max_sample
		midpoint := float64(257*shade+128) / max_sample
		boundary := int(math.Floor(float64(max_sample*math.Pow(midpoint, inverse)) + 0.5))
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
	if file_gamma := png_file_gamma(ci); file_gamma != 0 {
		switch img.(type) {
		case *image.Gray16, *image.NRGBA64, *image.RGBA64:
			gamma16 = make_png_gamma_16_table(file_gamma, ci.significant_bits)
		default:
			gamma = png_gamma_table(file_gamma)
		}
	} else if ci.has_iccp && !ci.has_srgb && !ci.has_gamma {
		if converted := convert_png_profile_to_srgb(data); converted != nil && converted.Bounds().Size() == img.Bounds().Size() {
			img = converted
		}
	}
	width, height = uint32(img.Bounds().Dx()), uint32(img.Bounds().Dy())
	if nrgba, ok := img.(*image.NRGBA); ok && nrgba.Rect.Min == (image.Point{}) && nrgba.Stride == 4*int(width) && len(nrgba.Pix) == 4*int(width*height) {
		// the pixels were decoded for this call, and are in the format
		// needed, so use them rather than a copy
		apply_gamma_to_rgba(nrgba.Pix, gamma)
		return nrgba.Pix, width, height, "", ""
	}
	return png_image_to_rgba(img, gamma, gamma16), width, height, "", ""
}

// Map the color channels of the RGBA pixels with gamma, if it is not nil
func apply_gamma_to_rgba(pixels []byte, gamma *[256]uint8) {
	if gamma != nil {
		for i := 0; i+3 < len(pixels); i += 4 {
			pixels[i], pixels[i+1], pixels[i+2] = gamma[pixels[i]], gamma[pixels[i+1]], gamma[pixels[i+2]]
		}
	}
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
		apply_gamma_to_rgba(ans, gamma)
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
