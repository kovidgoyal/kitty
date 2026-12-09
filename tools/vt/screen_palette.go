// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"math"
)

var _ = fmt.Print

// How the colors 16 to 255 of the palette that are not configured are made, see the palette_generate option of kitty
type PaletteGeneration uint8

const (
	// The colors of xterm, the 6x6x6 cube and the grayscale ramp
	PaletteGenerationFixed PaletteGeneration = iota
	// Interpolate between the background, the foreground and the other six colors of the first 8 in the Lab color
	// space, swapping the background and foreground in light themes
	PaletteGenerationLegacy
	// The same as legacy but light themes are not swapped
	PaletteGenerationSemantic
)

// Generating the palette in the Lab color space, see
// https://gist.github.com/jake-stewart/0a8ea46159a7da2c808e5be2177e1783
// It is a port of the code in kitty/colors.c, which uses single precision floats, with the same order of operations.
// Every product is converted to float32 to round it before it is added to something, as C does by default on x86,
// as otherwise the compiler can fuse the two operations on some CPUs.

type lab_color [3]float32

// powf() and cbrtf() are computed in double precision and rounded, which is the same as a correctly rounded result
func powf(x, y float32) float32 { return float32(math.Pow(float64(x), float64(y))) }
func cbrtf(x float32) float32   { return float32(math.Cbrt(float64(x))) }

func rgb_to_lab(color uint32) (ans lab_color) {
	linear := func(v uint32) float32 {
		c := float32(v&0xff) / 255
		if c > 0.04045 {
			return powf((c+0.055)/1.055, 2.4)
		}
		return c / 12.92
	}
	r, g, b := linear(color>>16), linear(color>>8), linear(color)
	x := (float32(r*0.4124564) + float32(g*0.3575761) + float32(b*0.1804375)) / 0.95047
	y := float32(r*0.2126729) + float32(g*0.7151522) + float32(b*0.0721750)
	z := (float32(r*0.0193339) + float32(g*0.1191920) + float32(b*0.9503041)) / 1.08883
	f := func(v float32) float32 {
		if v > 0.008856 {
			return cbrtf(v)
		}
		return float32(7.787*v) + 16.0/116.0
	}
	x, y, z = f(x), f(y), f(z)
	ans[0] = float32(116*y) - 16
	ans[1] = float32(500 * (x - y))
	ans[2] = float32(200 * (y - z))
	return
}

// The RGB color of the Lab color, as a palette entry marked as generated
func lab_to_generated_rgb(lab lab_color) uint32 {
	y := (lab[0] + 16) / 116
	x := lab[1]/500 + y
	z := y - lab[2]/200
	x3, y3, z3 := float32(float32(x*x)*x), float32(float32(y*y)*y), float32(float32(z*z)*z)
	f := func(v3, v float32) float32 {
		if v3 > 0.008856 {
			return v3
		}
		return (v - 16.0/116.0) / 7.787
	}
	x = f(x3, x) * 0.95047
	y = f(y3, y)
	z = f(z3, z) * 1.08883
	r := float32(x*3.2404542) - float32(y*1.5371385) - float32(z*0.4985314)
	g := float32(-x*0.9692660) + float32(y*1.8760108) + float32(z*0.0415560)
	b := float32(x*0.0556434) - float32(y*0.2040259) + float32(z*1.0572252)
	gamma := func(v float32) uint32 {
		if v > 0.0031308 {
			v = float32(1.055*powf(v, 1.0/2.4)) - 0.055
		} else {
			v = float32(12.92 * v)
		}
		return uint32(float32(min(max(v, 0), 1)*255) + 0.5)
	}
	return GENERATED_COLOR_MASK | gamma(r)<<16 | gamma(g)<<8 | gamma(b)
}

func lerp_lab(t float32, a, b lab_color) (ans lab_color) {
	for i := range ans {
		ans[i] = a[i] + float32(t*(b[i]-a[i]))
	}
	return
}

// The colors that the generated colors are interpolated between: the background, the six colors after the black of the
// palette and the foreground
func palette_base_colors(fg, bg uint32, color_table *[256]uint32, semantic bool) (ans [8]lab_color) {
	ans[0], ans[7] = rgb_to_lab(bg), rgb_to_lab(fg)
	for i := 1; i < 7; i++ {
		ans[i] = rgb_to_lab(color_table[i])
	}
	if is_light_theme := ans[7][0] < ans[0][0]; is_light_theme && !semantic {
		ans[0], ans[7] = ans[7], ans[0]
	}
	return
}

// The generated color idx, which is at least 16, as an entry for the palette
func generated_palette_color(base *[8]lab_color, idx uint) uint32 {
	if idx < 232 {
		i := idx - 16
		r, g, b := i/36, (i%36)/6, i%6
		tr := float32(r) / 5
		c0, c1 := lerp_lab(tr, base[0], base[1]), lerp_lab(tr, base[2], base[3])
		c2, c3 := lerp_lab(tr, base[4], base[5]), lerp_lab(tr, base[6], base[7])
		tg := float32(g) / 5
		c4, c5 := lerp_lab(tg, c0, c1), lerp_lab(tg, c2, c3)
		return lab_to_generated_rgb(lerp_lab(float32(b)/5, c4, c5))
	}
	return lab_to_generated_rgb(lerp_lab(float32(idx-232+1)/25, base[0], base[7]))
}

func is_generated_color(c uint32) bool { return c&GENERATED_COLOR_MASK == GENERATED_COLOR_MASK }

// Fill in the entries of the palette that are marked as generated, for the foreground and background colors given. If
// only is not nil, only the entries set in it are generated, unless the palette is fixed.
func (self *ColorProfile) fill_generated_colors(fg, bg uint32, table *[256]uint32, only *[4]uint64) {
	if self.PaletteGeneration == PaletteGenerationFixed {
		for i := 16; i < len(table); i++ {
			if is_generated_color(table[i]) {
				table[i] = default_color_table[i]
			}
		}
		return
	}
	base := palette_base_colors(fg, bg, table, self.PaletteGeneration == PaletteGenerationSemantic)
	for i := uint(16); i < uint(len(table)); i++ {
		if is_generated_color(table[i]) && (only == nil || only[i>>6]>>(i&63)&1 != 0) {
			table[i] = generated_palette_color(&base, i)
		}
	}
}

// The RGB value of the color of the program, or the color given as the default if it has not set it, which is as in C
// the index if it is not a color.
func (self *ColorProfile) dynamic_color_rgb(entry, defval DynamicColor) uint32 {
	switch entry.Type {
	case COLOR_NOT_SET:
		return defval.RGB
	case COLOR_IS_INDEX:
		return self.PaletteColor(uint8(entry.RGB & 0xff))
	}
	return entry.RGB
}

// Generate the colors of the palette that are not configured, from the configured foreground and background. The
// host calls this, via Resolve(), after changing the configured colors.
func (self *ColorProfile) resolve_configured() {
	fg := self.dynamic_color_rgb(self.Configured.DefaultFG, self.Configured.DefaultFG)
	bg := self.dynamic_color_rgb(self.Configured.DefaultBG, self.Configured.DefaultBG)
	self.fill_generated_colors(fg, bg, &self.OrigColorTable, nil)
}

// Make the colors that are not changed by the program the configured colors, and generate the colors the program set to
// the generated value from its foreground and background.
func (self *ColorProfile) resolve_current() {
	has_overrides := false
	for _, m := range self.ColorTableMask {
		has_overrides = has_overrides || m != 0
	}
	for i := range self.ColorTable {
		if self.ColorTableMask[i>>6]>>(i&63)&1 == 0 {
			self.ColorTable[i] = self.OrigColorTable[i]
		}
	}
	if has_overrides {
		fg := self.dynamic_color_rgb(self.Overridden.DefaultFG, self.Configured.DefaultFG)
		bg := self.dynamic_color_rgb(self.Overridden.DefaultBG, self.Configured.DefaultBG)
		self.fill_generated_colors(fg, bg, &self.ColorTable, &self.ColorTableMask)
	}
}

// The generated color idx from the current foreground and background
func (self *ColorProfile) generated_color(idx uint8) uint32 {
	if self.PaletteGeneration == PaletteGenerationFixed {
		return default_color_table[idx]
	}
	fg := self.dynamic_color_rgb(self.Overridden.DefaultFG, self.Configured.DefaultFG)
	bg := self.dynamic_color_rgb(self.Overridden.DefaultBG, self.Configured.DefaultBG)
	base := palette_base_colors(fg, bg, &self.ColorTable, self.PaletteGeneration == PaletteGenerationSemantic)
	return generated_palette_color(&base, uint(idx))
}
