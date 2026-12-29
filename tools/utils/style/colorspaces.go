// License: GPLv3 Copyright: 2025, Kovid Goyal, <kovid at kovidgoyal.net>

package style

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

var _ = fmt.Println

// Color space conversion functions for wide gamut color support
// Implements OKLCH, Display P3, and CIE LAB color formats with
// CSS Color Module Level 4 gamut mapping.

// srgbToLinear converts sRGB component (0-1) to linear light
func srgbToLinear(c float64) float64 {
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

// linearToSrgb converts linear light component (0-1) to sRGB
func linearToSrgb(c float64) float64 {
	if c <= 0.0031308 {
		return c * 12.92
	}
	return 1.055*math.Pow(c, 1.0/2.4) - 0.055
}

// oklabToLinearSrgb converts OKLab to linear sRGB
func oklabToLinearSrgb(l, a, b float64) (float64, float64, float64) {
	l_ := l + 0.3963377774*a + 0.2158037573*b
	m_ := l - 0.1055613458*a - 0.0638541728*b
	s_ := l - 0.0894841775*a - 1.2914855480*b

	l_cubed := l_ * l_ * l_
	m_cubed := m_ * m_ * m_
	s_cubed := s_ * s_ * s_

	r := +4.0767416621*l_cubed - 3.3077115913*m_cubed + 0.2309699292*s_cubed
	g := -1.2684380046*l_cubed + 2.6097574011*m_cubed - 0.3413193965*s_cubed
	b_val := -0.0041960863*l_cubed - 0.7034186147*m_cubed + 1.7076147010*s_cubed

	return r, g, b_val
}

// oklchToLinearSrgb converts OKLCH to linear sRGB (without gamut mapping)
func oklchToLinearSrgb(l, c, h float64) [3]float64 {
	// Convert OKLCH to OKLab
	hRad := h * math.Pi / 180.0
	r, g, b := oklabToLinearSrgb(l, c*math.Cos(hRad), c*math.Sin(hRad))
	return [3]float64{r, g, b}
}

// srgbToOklab converts sRGB to OKLab (for deltaE calculations)
func srgbToOklab(r, g, b float64) (float64, float64, float64) {
	return linearSrgbToOklab(srgbToLinear(r), srgbToLinear(g), srgbToLinear(b))
}

// linearSrgbToOklab converts linear sRGB to OKLab
func linearSrgbToOklab(rLin, gLin, bLin float64) (float64, float64, float64) {
	l_ := math.Cbrt(0.4122214708*rLin + 0.5363325363*gLin + 0.0514459929*bLin)
	m_ := math.Cbrt(0.2119034982*rLin + 0.6806995451*gLin + 0.1073969566*bLin)
	s_ := math.Cbrt(0.0883024619*rLin + 0.2817188376*gLin + 0.6299787005*bLin)

	l := 0.2104542553*l_ + 0.7936177850*m_ - 0.0040720468*s_
	a := 1.9779984951*l_ - 2.4285922050*m_ + 0.4505937099*s_
	bVal := 0.0259040371*l_ + 0.7827717662*m_ - 0.8086757660*s_

	return l, a, bVal
}

// deltaEOk calculates perceptual color difference in OKLab space
func deltaEOk(lab1, lab2 [3]float64) float64 {
	dl := lab1[0] - lab2[0]
	da := lab1[1] - lab2[1]
	db := lab1[2] - lab2[2]
	return math.Sqrt(dl*dl + da*da + db*db)
}

// clipToGamut clips the linear sRGB color to the gamut, returning also the
// deltaE OK between the result and the OKLCH color
func clipToGamut(rgb [3]float64, l, c, h float64) ([3]float64, float64) {
	for i, x := range rgb {
		rgb[i] = max(0, min(x, 1))
	}
	cl, ca, cb := linearSrgbToOklab(rgb[0], rgb[1], rgb[2])
	hRad := h * math.Pi / 180.0
	return rgb, deltaEOk([3]float64{cl, ca, cb}, [3]float64{l, c * math.Cos(hRad), c * math.Sin(hRad)})
}

func inGamut(rgb [3]float64) bool {
	for _, x := range rgb {
		if !(0 <= x && x <= 1) {
			return false
		}
	}
	return true
}

// gamutMapToLinearSrgb is the "Binary Search Gamut Mapping with Local MINDE"
// algorithm from CSS Color Module Level 4. The result is in linear light sRGB.
func gamutMapToLinearSrgb(l, c, h float64) [3]float64 {
	const jnd = 0.02       // Just Noticeable Difference in deltaE OK
	const epsilon = 0.0001 // Precision of the binary search
	isFinite := func(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }
	if !isFinite(l) || !isFinite(c) || !isFinite(h) || l <= 0 {
		return [3]float64{}
	}
	if l >= 1 {
		return [3]float64{1, 1, 1}
	}
	current := oklchToLinearSrgb(l, c, h)
	if inGamut(current) {
		return current
	}
	clipped, deltaE := clipToGamut(current, l, c, h)
	if deltaE < jnd {
		return clipped
	}
	minChroma, maxChroma := 0.0, c
	minInGamut := true
	for maxChroma-minChroma > epsilon {
		chroma := (minChroma + maxChroma) * 0.5
		current = oklchToLinearSrgb(l, chroma, h)
		if minInGamut && inGamut(current) {
			minChroma = chroma
			continue
		}
		clipped, deltaE = clipToGamut(current, l, chroma, h)
		if deltaE < jnd {
			if jnd-deltaE < epsilon {
				break
			}
			minInGamut = false
			minChroma = chroma
		} else {
			maxChroma = chroma
		}
	}
	return clipped
}

// oklchToSrgbGamutMap converts OKLCH to sRGB with CSS Color Module Level 4 gamut mapping
func oklchToSrgbGamutMap(l, c, h float64) (float64, float64, float64) {
	rgb := gamutMapToLinearSrgb(l, c, h)
	return linearToSrgb(rgb[0]), linearToSrgb(rgb[1]), linearToSrgb(rgb[2])
}

// labToOklch converts CIE LAB to OKLCH for gamut mapping. As in CSS, LAB colors
// are relative to the D50 white point.
func labToOklch(l, a, b float64) (float64, float64, float64) {
	// LAB to XYZ
	y := (l + 16) / 116
	x := a/500 + y
	z := y - b/200

	fInv := func(t float64) float64 {
		delta := 6.0 / 29.0
		if t > delta {
			return t * t * t
		}
		return 3 * delta * delta * (t - 4.0/29.0)
	}

	// D50 white point
	const xN = 0.3457 / 0.3585
	const zN = (1.0 - 0.3457 - 0.3585) / 0.3585

	x50 := xN * fInv(x)
	y50 := fInv(y)
	z50 := zN * fInv(z)

	// Bradford chromatic adaptation to D65
	xVal := +0.955473421488075*x50 - 0.02309845494876471*y50 + 0.06325924320057072*z50
	yVal := -0.0283697093338637*x50 + 1.0099953980813041*y50 + 0.021041441191917323*z50
	zVal := +0.012314014864481998*x50 - 0.020507649298898964*y50 + 1.330365926242124*z50

	// XYZ to linear sRGB
	rLin := (12831.0/3959.0)*xVal - (329.0/214.0)*yVal - (1974.0/3959.0)*zVal
	gLin := -(851781.0/878810.0)*xVal + (1648619.0/878810.0)*yVal + (36519.0/878810.0)*zVal
	bLin := (705.0/12673.0)*xVal - (2585.0/12673.0)*yVal + (705.0/667.0)*zVal

	// Convert to OKLab
	lOk, aOk, bOk := linearSrgbToOklab(rLin, gLin, bLin)

	// Convert OKLab to OKLCH
	c := math.Sqrt(aOk*aOk + bOk*bOk)
	h := math.Atan2(bOk, aOk) * 180.0 / math.Pi
	if h < 0 {
		h += 360
	}

	return lOk, c, h
}

// parseOklch parses OKLCH color: oklch(l c h) or oklch(l, c, h)
func parseOklch(spec string) (RGBA, error) {
	spec, found := strings.CutSuffix(spec, ")")
	if !found {
		return RGBA{}, errors.New("missing closing parenthesis")
	}
	// As in C, components after the third are ignored
	parts := splitColorComponents(spec)
	if len(parts) < 3 {
		return RGBA{}, errors.New("not enough parts")
	}

	// As in CSS, 100% is a lightness of 1 and a chroma of 0.4
	l, err := parseFloatValue(parts[0], 100)
	if err != nil {
		return RGBA{}, err
	}
	c, err := parseFloatValue(parts[1], 100/0.4)
	if err != nil {
		return RGBA{}, err
	}
	// The hue is an angle, it cannot be a percentage
	h, err := strconv.ParseFloat(parts[2], 64)
	if err != nil {
		return RGBA{}, err
	}

	// Validate for NaN and infinity
	if math.IsNaN(l) || math.IsInf(l, 0) ||
		math.IsNaN(c) || math.IsInf(c, 0) ||
		math.IsNaN(h) || math.IsInf(h, 0) {
		return RGBA{}, errors.New("invalid float value")
	}

	// Clamp to reasonable ranges
	l = max(0.0, min(l, 1.0))
	c = max(0.0, c)      // Chroma is unbounded
	h = math.Mod(h, 360) // Wrap hue to 0-360
	if h < 0 {
		h += 360
	}

	// Convert OKLCH to sRGB with gamut mapping
	r, g, b := oklchToSrgbGamutMap(l, c, h)
	return RGBA{as8bit(r), as8bit(g), as8bit(b), 0}, nil
}

func as8bit(x float64) uint8 { return uint8(math.Round(x * 255)) }

// parseLab parses LAB color: lab(l a b) or lab(l, a, b)
func parseLab(spec string) (RGBA, error) {
	spec, found := strings.CutSuffix(spec, ")")
	if !found {
		return RGBA{}, errors.New("missing closing parenthesis")
	}
	// As in C, components after the third are ignored
	parts := splitColorComponents(spec)
	if len(parts) < 3 {
		return RGBA{}, errors.New("not enough parts")
	}

	// As in CSS, 100% is a lightness of 100 and an a or b of 125
	l, err := parseFloatValue(parts[0], 1)
	if err != nil {
		return RGBA{}, err
	}
	a, err := parseFloatValue(parts[1], 100.0/125)
	if err != nil {
		return RGBA{}, err
	}
	b, err := parseFloatValue(parts[2], 100.0/125)
	if err != nil {
		return RGBA{}, err
	}

	// Validate for NaN and infinity
	if math.IsNaN(l) || math.IsInf(l, 0) ||
		math.IsNaN(a) || math.IsInf(a, 0) ||
		math.IsNaN(b) || math.IsInf(b, 0) {
		return RGBA{}, errors.New("invalid float value")
	}

	// As in CSS, the darkest and lightest colors are black and white
	if l <= 0 {
		return RGBA{}, nil
	}
	if l >= 100 {
		return RGBA{255, 255, 255, 0}, nil
	}

	// Convert LAB to OKLCH, then use gamut mapping to sRGB
	lOk, c, h := labToOklch(l, a, b)

	// Apply gamut mapping in OKLCH space
	r, g, bVal := oklchToSrgbGamutMap(lOk, c, h)
	return RGBA{as8bit(r), as8bit(g), as8bit(bVal), 0}, nil
}

// splitColorComponents splits color components by comma or space
func splitColorComponents(spec string) []string {
	return strings.FieldsFunc(spec, func(r rune) bool { return r == ',' || r == ' ' })
}

// parseFloatValue parses a float value, a percentage is divided by
// percentage_divider, as in the C parser
func parseFloatValue(s string, percentage_divider float64) (float64, error) {
	divisor := 1.0
	if strings.HasSuffix(s, "%") {
		s, divisor = s[:len(s)-1], percentage_divider
	}
	f, err := strconv.ParseFloat(s, 64)
	return f / divisor, err
}

// The color in OKLab, for perceptual comparisons, see DeltaE()
func (self RGBA) OKLab() [3]float64 {
	l, a, b := srgbToOklab(float64(self.Red)/255, float64(self.Green)/255, float64(self.Blue)/255)
	return [3]float64{l, a, b}
}

// The perceptual difference of the colors, the distance in OKLab, from 0 for
// the same color to about 1 for black and white
func (self RGBA) DeltaE(other RGBA) float64 { return deltaEOk(self.OKLab(), other.OKLab()) }

// The chroma of the color in OKLCH, 0 for grays, up to about 0.32 for the
// most saturated colors of sRGB
func (self RGBA) Chroma() float64 {
	lab := self.OKLab()
	return math.Hypot(lab[1], lab[2])
}

// The relative luminance of the color, as in WCAG 2, from 0 for black to 1 for white
func (self RGBA) Luminance() float64 {
	return 0.2126*srgbToLinear(float64(self.Red)/255) + 0.7152*srgbToLinear(float64(self.Green)/255) +
		0.0722*srgbToLinear(float64(self.Blue)/255)
}

// The contrast ratio of the colors, as in WCAG 2, from 1 to 21
func (self RGBA) Contrast(other RGBA) float64 {
	a, b := self.Luminance(), other.Luminance()
	return (max(a, b) + 0.05) / (min(a, b) + 0.05)
}

// The color mixed with the other, t of it and 1-t of the other, in sRGB
func (self RGBA) Mix(other RGBA, t float64) RGBA {
	t = min(1, max(0, t))
	m := func(a, b uint8) uint8 { return uint8(math.Round(float64(a)*t + float64(b)*(1-t))) }
	return RGBA{Red: m(self.Red, other.Red), Green: m(self.Green, other.Green), Blue: m(self.Blue, other.Blue)}
}
