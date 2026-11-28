// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package glyphs

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

var _ = fmt.Print

func parse_float(s string) (float64, error) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		// ParseFloat reports overflow as an error with a value of ±Inf
		return 0, err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("not a finite number: %s", s)
	}
	return v, nil
}

// parse_number parses a whole string as a number
func parse_number(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if end := scan_number(s, 0); end != len(s) {
		return 0, fmt.Errorf("not a number: %#v", s)
	}
	return parse_float(s)
}

// split_numbers splits a list of numbers separated by whitespace and/or commas
func split_numbers(s string) (ans []float64, err error) {
	p := path_data_parser{s: s}
	p.skip_wsp()
	for p.pos < len(p.s) {
		v, ok := p.number()
		if !ok {
			return ans, fmt.Errorf("invalid list of numbers: %#v", s)
		}
		ans = append(ans, v)
		p.skip_comma_wsp()
	}
	return
}

// Lengths {{{

type length_axis int

const (
	axis_x length_axis = iota
	axis_y
	axis_other
)

// viewport is the size used to resolve percentages
type viewport struct{ width, height float64 }

func (v viewport) reference(axis length_axis) float64 {
	switch axis {
	case axis_x:
		return v.width
	case axis_y:
		return v.height
	}
	return math.Sqrt(v.width*v.width+v.height*v.height) / math.Sqrt2
}

// parse_length parses an SVG length into user units, percentages are
// relative to the specified viewport dimension
func parse_length(s string, vp viewport, axis length_axis) (float64, error) {
	s = strings.TrimSpace(s)
	end := scan_number(s, 0)
	if end < 0 {
		return 0, fmt.Errorf("invalid length: %#v", s)
	}
	v, err := parse_float(s[:end])
	if err != nil {
		return 0, err
	}
	switch unit := strings.ToLower(strings.TrimSpace(s[end:])); unit {
	case "", "px":
		return v, nil
	case "%":
		return v / 100 * vp.reference(axis), nil
	case "pt":
		return v * 96 / 72, nil
	case "pc":
		return v * 16, nil
	case "in":
		return v * 96, nil
	case "cm":
		return v * 96 / 2.54, nil
	case "mm":
		return v * 96 / 25.4, nil
	default:
		return 0, unsupported("length unit: %s", unit)
	}
}

// parse_fraction parses a number or percentage, as used for gradient stop
// offsets and objectBoundingBox coordinates
func parse_fraction(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if pct, found := strings.CutSuffix(s, "%"); found {
		v, err := parse_number(pct)
		return v / 100, err
	}
	return parse_number(s)
}

// }}}

// Transforms {{{

func parse_transform(s string) (ans matrix, err error) {
	ans = identity
	p := path_data_parser{s: s}
	for {
		p.skip_comma_wsp()
		if p.pos >= len(p.s) {
			return
		}
		start := p.pos
		for p.pos < len(p.s) && (('a' <= p.s[p.pos] && p.s[p.pos] <= 'z') || ('A' <= p.s[p.pos] && p.s[p.pos] <= 'Z')) {
			p.pos++
		}
		name := p.s[start:p.pos]
		p.skip_wsp()
		if p.pos >= len(p.s) || p.s[p.pos] != '(' {
			return identity, fmt.Errorf("invalid transform: %#v", s)
		}
		p.pos++
		close_paren := strings.IndexByte(p.s[p.pos:], ')')
		if close_paren < 0 {
			return identity, fmt.Errorf("invalid transform: %#v", s)
		}
		args, err := split_numbers(p.s[p.pos : p.pos+close_paren])
		if err != nil {
			return identity, err
		}
		p.pos += close_paren + 1
		bad := func() (matrix, error) {
			return identity, fmt.Errorf("invalid arguments for %s in transform: %#v", name, s)
		}
		var m matrix
		switch name {
		case "matrix":
			if len(args) != 6 {
				return bad()
			}
			m = matrix{args[0], args[1], args[2], args[3], args[4], args[5]}
		case "translate":
			switch len(args) {
			case 1:
				m = matrix{a: 1, d: 1, e: args[0]}
			case 2:
				m = matrix{a: 1, d: 1, e: args[0], f: args[1]}
			default:
				return bad()
			}
		case "scale":
			switch len(args) {
			case 1:
				m = matrix{a: args[0], d: args[0]}
			case 2:
				m = matrix{a: args[0], d: args[1]}
			default:
				return bad()
			}
		case "rotate":
			if len(args) != 1 && len(args) != 3 {
				return bad()
			}
			rad := args[0] * math.Pi / 180
			c, s := math.Cos(rad), math.Sin(rad)
			m = matrix{a: c, b: s, c: -s, d: c}
			if len(args) == 3 {
				cx, cy := args[1], args[2]
				m = matrix{a: 1, d: 1, e: -cx, f: -cy}.then(m).then(matrix{a: 1, d: 1, e: cx, f: cy})
			}
		case "skewX":
			if len(args) != 1 {
				return bad()
			}
			m = matrix{a: 1, c: math.Tan(args[0] * math.Pi / 180), d: 1}
		case "skewY":
			if len(args) != 1 {
				return bad()
			}
			m = matrix{a: 1, b: math.Tan(args[0] * math.Pi / 180), d: 1}
		default:
			return bad()
		}
		// Transforms in the list are applied right to left
		ans = m.then(ans)
	}
}

// }}}

// Colors {{{

// rgba is a color with components in [0, 1]. is_fg means the foreground
// color of the terminal, with alpha a.
type rgba struct {
	r, g, b, a float64
	is_fg      bool
}

func hex_val(ch byte) int {
	switch {
	case '0' <= ch && ch <= '9':
		return int(ch - '0')
	case 'a' <= ch && ch <= 'f':
		return int(ch-'a') + 10
	case 'A' <= ch && ch <= 'F':
		return int(ch-'A') + 10
	}
	return -1
}

func parse_hex_color(h string) (ans rgba, err error) {
	digits := make([]float64, len(h))
	for i := range len(h) {
		v := hex_val(h[i])
		if v < 0 {
			return ans, fmt.Errorf("invalid color: #%s", h)
		}
		digits[i] = float64(v)
	}
	switch len(h) {
	case 3, 4:
		ans = rgba{r: digits[0] * 17 / 255, g: digits[1] * 17 / 255, b: digits[2] * 17 / 255, a: 1}
		if len(h) == 4 {
			ans.a = digits[3] * 17 / 255
		}
	case 6, 8:
		ans = rgba{r: (digits[0]*16 + digits[1]) / 255, g: (digits[2]*16 + digits[3]) / 255, b: (digits[4]*16 + digits[5]) / 255, a: 1}
		if len(h) == 8 {
			ans.a = (digits[6]*16 + digits[7]) / 255
		}
	default:
		return ans, fmt.Errorf("invalid color: #%s", h)
	}
	return
}

func clamp01(x float64) float64 { return math.Max(0, math.Min(1, x)) }

// parse_color_component parses a component of rgb(), either a number in
// [0, 255] or a percentage
func parse_color_component(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if pct, found := strings.CutSuffix(s, "%"); found {
		v, err := parse_number(pct)
		return clamp01(v / 100), err
	}
	v, err := parse_number(s)
	return clamp01(v / 255), err
}

func parse_alpha(s string) (float64, error) {
	v, err := parse_fraction(s)
	return clamp01(v), err
}

func split_color_args(s string) []string {
	s = strings.ReplaceAll(s, "/", " ")
	if strings.Contains(s, ",") {
		parts := strings.Split(s, ",")
		for i, p := range parts {
			parts[i] = strings.TrimSpace(p)
		}
		return parts
	}
	return strings.Fields(s)
}

func hsl_to_rgb(h, s, l float64) (r, g, b float64) {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	f := func(n float64) float64 {
		k := math.Mod(n+h/30, 12)
		a := s * math.Min(l, 1-l)
		return l - a*math.Max(-1, math.Min(k-3, math.Min(9-k, 1)))
	}
	return f(0), f(8), f(4)
}

// parse_color parses a CSS color. current_color is used for currentColor.
func parse_color(s string, current_color rgba) (ans rgba, err error) {
	s = strings.TrimSpace(s)
	ls := strings.ToLower(s)
	if h, found := strings.CutPrefix(s, "#"); found {
		return parse_hex_color(h)
	}
	if ls == "currentcolor" {
		return current_color, nil
	}
	if ls == "transparent" {
		return rgba{}, nil
	}
	if c, found := named_colors[ls]; found {
		return rgba{r: float64(c>>16) / 255, g: float64((c>>8)&0xff) / 255, b: float64(c&0xff) / 255, a: 1}, nil
	}
	open, close := strings.IndexByte(ls, '('), strings.LastIndexByte(ls, ')')
	if open < 0 || close != len(ls)-1 {
		return ans, fmt.Errorf("invalid color: %#v", s)
	}
	args := split_color_args(ls[open+1 : close])
	switch strings.TrimSpace(ls[:open]) {
	case "rgb", "rgba":
		if len(args) != 3 && len(args) != 4 {
			return ans, fmt.Errorf("invalid color: %#v", s)
		}
		ans.a = 1
		for i, dest := range []*float64{&ans.r, &ans.g, &ans.b} {
			if *dest, err = parse_color_component(args[i]); err != nil {
				return
			}
		}
		if len(args) == 4 {
			ans.a, err = parse_alpha(args[3])
		}
		return
	case "hsl", "hsla":
		if len(args) != 3 && len(args) != 4 {
			return ans, fmt.Errorf("invalid color: %#v", s)
		}
		h, err := parse_number(strings.TrimSuffix(args[0], "deg"))
		if err != nil {
			return ans, err
		}
		sat, err := parse_fraction(args[1])
		if err != nil {
			return ans, err
		}
		l, err := parse_fraction(args[2])
		if err != nil {
			return ans, err
		}
		ans.r, ans.g, ans.b = hsl_to_rgb(h, clamp01(sat), clamp01(l))
		ans.a = 1
		if len(args) == 4 {
			ans.a, err = parse_alpha(args[3])
		}
		return ans, err
	}
	return ans, unsupported("color: %s", s)
}

var named_colors = map[string]uint32{
	"aliceblue": 0xf0f8ff, "antiquewhite": 0xfaebd7, "aqua": 0x00ffff, "aquamarine": 0x7fffd4, "azure": 0xf0ffff,
	"beige": 0xf5f5dc, "bisque": 0xffe4c4, "black": 0x000000, "blanchedalmond": 0xffebcd, "blue": 0x0000ff,
	"blueviolet": 0x8a2be2, "brown": 0xa52a2a, "burlywood": 0xdeb887, "cadetblue": 0x5f9ea0, "chartreuse": 0x7fff00,
	"chocolate": 0xd2691e, "coral": 0xff7f50, "cornflowerblue": 0x6495ed, "cornsilk": 0xfff8dc, "crimson": 0xdc143c,
	"cyan": 0x00ffff, "darkblue": 0x00008b, "darkcyan": 0x008b8b, "darkgoldenrod": 0xb8860b, "darkgray": 0xa9a9a9,
	"darkgreen": 0x006400, "darkgrey": 0xa9a9a9, "darkkhaki": 0xbdb76b, "darkmagenta": 0x8b008b, "darkolivegreen": 0x556b2f,
	"darkorange": 0xff8c00, "darkorchid": 0x9932cc, "darkred": 0x8b0000, "darksalmon": 0xe9967a, "darkseagreen": 0x8fbc8f,
	"darkslateblue": 0x483d8b, "darkslategray": 0x2f4f4f, "darkslategrey": 0x2f4f4f, "darkturquoise": 0x00ced1, "darkviolet": 0x9400d3,
	"deeppink": 0xff1493, "deepskyblue": 0x00bfff, "dimgray": 0x696969, "dimgrey": 0x696969, "dodgerblue": 0x1e90ff,
	"firebrick": 0xb22222, "floralwhite": 0xfffaf0, "forestgreen": 0x228b22, "fuchsia": 0xff00ff, "gainsboro": 0xdcdcdc,
	"ghostwhite": 0xf8f8ff, "gold": 0xffd700, "goldenrod": 0xdaa520, "gray": 0x808080, "grey": 0x808080,
	"green": 0x008000, "greenyellow": 0xadff2f, "honeydew": 0xf0fff0, "hotpink": 0xff69b4, "indianred": 0xcd5c5c,
	"indigo": 0x4b0082, "ivory": 0xfffff0, "khaki": 0xf0e68c, "lavender": 0xe6e6fa, "lavenderblush": 0xfff0f5,
	"lawngreen": 0x7cfc00, "lemonchiffon": 0xfffacd, "lightblue": 0xadd8e6, "lightcoral": 0xf08080, "lightcyan": 0xe0ffff,
	"lightgoldenrodyellow": 0xfafad2, "lightgray": 0xd3d3d3, "lightgreen": 0x90ee90, "lightgrey": 0xd3d3d3, "lightpink": 0xffb6c1,
	"lightsalmon": 0xffa07a, "lightseagreen": 0x20b2aa, "lightskyblue": 0x87cefa, "lightslategray": 0x778899, "lightslategrey": 0x778899,
	"lightsteelblue": 0xb0c4de, "lightyellow": 0xffffe0, "lime": 0x00ff00, "limegreen": 0x32cd32, "linen": 0xfaf0e6,
	"magenta": 0xff00ff, "maroon": 0x800000, "mediumaquamarine": 0x66cdaa, "mediumblue": 0x0000cd, "mediumorchid": 0xba55d3,
	"mediumpurple": 0x9370db, "mediumseagreen": 0x3cb371, "mediumslateblue": 0x7b68ee, "mediumspringgreen": 0x00fa9a, "mediumturquoise": 0x48d1cc,
	"mediumvioletred": 0xc71585, "midnightblue": 0x191970, "mintcream": 0xf5fffa, "mistyrose": 0xffe4e1, "moccasin": 0xffe4b5,
	"navajowhite": 0xffdead, "navy": 0x000080, "oldlace": 0xfdf5e6, "olive": 0x808000, "olivedrab": 0x6b8e23,
	"orange": 0xffa500, "orangered": 0xff4500, "orchid": 0xda70d6, "palegoldenrod": 0xeee8aa, "palegreen": 0x98fb98,
	"paleturquoise": 0xafeeee, "palevioletred": 0xdb7093, "papayawhip": 0xffefd5, "peachpuff": 0xffdab9, "peru": 0xcd853f,
	"pink": 0xffc0cb, "plum": 0xdda0dd, "powderblue": 0xb0e0e6, "purple": 0x800080, "rebeccapurple": 0x663399,
	"red": 0xff0000, "rosybrown": 0xbc8f8f, "royalblue": 0x4169e1, "saddlebrown": 0x8b4513, "salmon": 0xfa8072,
	"sandybrown": 0xf4a460, "seagreen": 0x2e8b57, "seashell": 0xfff5ee, "sienna": 0xa0522d, "silver": 0xc0c0c0,
	"skyblue": 0x87ceeb, "slateblue": 0x6a5acd, "slategray": 0x708090, "slategrey": 0x708090, "snow": 0xfffafa,
	"springgreen": 0x00ff7f, "steelblue": 0x4682b4, "tan": 0xd2b48c, "teal": 0x008080, "thistle": 0xd8bfd8,
	"tomato": 0xff6347, "turquoise": 0x40e0d0, "violet": 0xee82ee, "wheat": 0xf5deb3, "white": 0xffffff,
	"whitesmoke": 0xf5f5f5, "yellow": 0xffff00, "yellowgreen": 0x9acd32,
}

// }}}

// parse_url parses url(#id) returning the id and the rest of the string,
// which is a fallback for paints
func parse_url(s string) (id, rest string, ok bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(strings.ToLower(s), "url(") {
		return
	}
	end := strings.IndexByte(s, ')')
	if end < 0 {
		return
	}
	ref := strings.Trim(strings.TrimSpace(s[4:end]), `"'`)
	id, ok = strings.CutPrefix(ref, "#")
	return id, strings.TrimSpace(s[end+1:]), ok
}
