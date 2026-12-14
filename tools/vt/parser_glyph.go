// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"errors"
	"fmt"
	"math"
)

var _ = fmt.Print

// Every glyph protocol APC code starts with this
const glyph_protocol_prefix = "25a1;"

const (
	glyph_max_grapheme_codepoints  = 32
	glyph_max_viewbox_magnitude    = 1000000
	glyph_max_viewbox_aspect_ratio = 4096
)

type GlyphVerb byte

const (
	GlyphSupport  GlyphVerb = 's'
	GlyphQuery    GlyphVerb = 'q'
	GlyphRegister GlyphVerb = 'r'
	GlyphClear    GlyphVerb = 'c'
)

type GlyphPayloadFormat string

const (
	// No fmt key, which the spec says means glyf
	GlyphFormatUnspecified GlyphPayloadFormat = ""
	GlyphFormatVG          GlyphPayloadFormat = "vg"
	GlyphFormatGlyf        GlyphPayloadFormat = "glyf"
	GlyphFormatColrV0      GlyphPayloadFormat = "colrv0"
	GlyphFormatColrV1      GlyphPayloadFormat = "colrv1"
	// A format name that is not one of the above
	GlyphFormatUnknown GlyphPayloadFormat = "unknown"
)

type GlyphReplyLevel uint8

const (
	GlyphReplyNone     GlyphReplyLevel = 0
	GlyphReplyAll      GlyphReplyLevel = 1
	GlyphReplyFailures GlyphReplyLevel = 2
)

type GlyphFit string

const (
	GlyphFitContain GlyphFit = "contain"
	GlyphFitCover   GlyphFit = "cover"
	GlyphFitStretch GlyphFit = "stretch"
)

type GlyphAlign string

const (
	GlyphAlignStart  GlyphAlign = "start"
	GlyphAlignCenter GlyphAlign = "center"
	GlyphAlignEnd    GlyphAlign = "end"
)

// How the viewBox of a glyph is placed in the area its character is rendered
// into, as with the preserveAspectRatio of SVG
type GlyphPlacement struct {
	// x, y, width, height of the viewBox
	ViewBox        [4]float32
	Fit            GlyphFit
	AlignH, AlignV GlyphAlign
}

// A glyph protocol command. Keys with invalid values do not make the command
// invalid, they are recorded so that a reply describing the error can be sent.
type GlyphCommand struct {
	Verb GlyphVerb

	// The cp key: HasCP is true if it is present, CPValid if its value is a
	// Unicode scalar value, in which case it is CP
	HasCP, CPValid bool
	CP             rune

	// The grapheme key, as for cp. The codepoints are set only if all are valid.
	HasGrapheme, GraphemeValid bool
	Grapheme                   []rune

	Format GlyphPayloadFormat
	Reply  GlyphReplyLevel

	// The vb, fit and align keys. PlacementValid is false if any of them has
	// an invalid value, HasViewBox is true if the vb key is present. The viewBox
	// is zero if the vb key is absent or invalid.
	HasViewBox, PlacementValid bool
	Placement                  GlyphPlacement

	// True if the command has a payload, the last field of a register command
	HasPayload bool
}

var (
	errNotGlyphMessage = errors.New("not a glyph protocol message")
	errInvalidVerb     = errors.New("invalid verb")
	errUnknownVerb     = errors.New("unknown verb")
)

func is_digit(ch byte) bool { return '0' <= ch && ch <= '9' }

// Parse a number as defined for SVG path data: an optional sign, then digits,
// digits with a fraction or a fraction alone, then an optional exponent. A .
// must be followed by a digit. Returns the number and the position after it,
// or pos if there is no number. It does not parse numbers that do not fit in a
// float32.
func glyph_parse_number(buf []byte, pos int) (float32, int, bool) {
	val, i, ok, _ := glyph_parse_number_checked(buf, pos)
	return val, i, ok
}

// As glyph_parse_number(), also returning whether parsing failed because the number does not fit in a float32
func glyph_parse_number_checked(buf []byte, pos int) (_ float32, _ int, ok, overflow bool) {
	i := pos
	negative := false
	if i < len(buf) && (buf[i] == '+' || buf[i] == '-') {
		negative = buf[i] == '-'
		i++
	}
	// Up to 19 significant digits fit in a uint64, further digits only change the exponent
	var mantissa uint64
	significant_digits := 0
	// The number of digits is bounded by the size of the buffer, so this cannot overflow
	var exponent int64
	has_int_digits, has_frac_digits := false, false
	for ; i < len(buf) && is_digit(buf[i]); i++ {
		has_int_digits = true
		if significant_digits < 19 {
			if mantissa != 0 || buf[i] != '0' {
				mantissa = mantissa*10 + uint64(buf[i]-'0')
				significant_digits++
			}
		} else {
			exponent++
		}
	}
	if i < len(buf) && buf[i] == '.' {
		// A . must be followed by a digit, so 1. is not a number
		if i+1 >= len(buf) || !is_digit(buf[i+1]) {
			return 0, pos, false, false
		}
		for i++; i < len(buf) && is_digit(buf[i]); i++ {
			has_frac_digits = true
			if significant_digits < 19 {
				if mantissa != 0 || buf[i] != '0' {
					mantissa = mantissa*10 + uint64(buf[i]-'0')
					significant_digits++
				}
				exponent--
			}
		}
	}
	if !has_int_digits && !has_frac_digits {
		return 0, pos, false, false
	}
	// An exponent is only consumed if it has at least one digit
	if i < len(buf) && (buf[i] == 'e' || buf[i] == 'E') {
		e := i + 1
		exp_negative := false
		if e < len(buf) && (buf[e] == '+' || buf[e] == '-') {
			exp_negative = buf[e] == '-'
			e++
		}
		if e < len(buf) && is_digit(buf[e]) {
			var explicit_exponent int64
			for ; e < len(buf) && is_digit(buf[e]); e++ {
				// Saturate at a value larger than any possible number of digits
				// in the buffer, so that the sum with the exponent from the
				// digits still overflows or underflows correctly
				if explicit_exponent < math.MaxInt32 {
					explicit_exponent = explicit_exponent*10 + int64(buf[e]-'0')
				}
			}
			if exp_negative {
				explicit_exponent = -explicit_exponent
			}
			exponent += explicit_exponent
			i = e
		}
	}
	val := 0.
	if mantissa != 0 {
		switch {
		case exponent < -400:
		case exponent <= 400:
			val = float64(mantissa) * math.Pow(10, float64(exponent))
		default:
			val = math.Inf(1)
		}
	}
	if math.IsInf(val, 0) || val > math.MaxFloat32 {
		return 0, pos, false, true
	}
	if negative {
		val = -val
	}
	return float32(val), i, true, false
}

// The codepoint in the hex digits of f, which must be a Unicode scalar value
func parse_hex_codepoint(f []byte) (rune, bool) {
	if len(f) == 0 || len(f) > 8 {
		return 0, false
	}
	var val uint32
	for _, ch := range f {
		var d byte
		switch {
		case is_digit(ch):
			d = ch - '0'
		case 'a' <= ch && ch <= 'f':
			d = ch - 'a' + 10
		case 'A' <= ch && ch <= 'F':
			d = ch - 'A' + 10
		default:
			return 0, false
		}
		val = val<<4 | uint32(d)
	}
	if val > 0x10ffff || (0xd800 <= val && val <= 0xdfff) {
		return 0, false
	}
	return rune(val), true
}

func (self *GlyphCommand) parse_grapheme(f []byte) {
	self.HasGrapheme, self.GraphemeValid, self.Grapheme = true, false, nil
	var ans []rune
	for item := range bytes.SplitSeq(f, []byte{','}) {
		if len(ans) >= glyph_max_grapheme_codepoints {
			return
		}
		cp, ok := parse_hex_codepoint(item)
		if !ok {
			return
		}
		ans = append(ans, cp)
	}
	self.GraphemeValid, self.Grapheme = true, ans
}

func parse_glyph_format(f []byte) GlyphPayloadFormat {
	switch string(f) {
	case "vg":
		return GlyphFormatVG
	case "glyf":
		return GlyphFormatGlyf
	case "colrv0":
		return GlyphFormatColrV0
	case "colrv1":
		return GlyphFormatColrV1
	}
	return GlyphFormatUnknown
}

// Parse a viewBox, which is zero if it is invalid
func parse_viewbox(f []byte) ([4]float32, bool) {
	if vb, ok := parse_viewbox_values(f); ok {
		return vb, true
	}
	return [4]float32{}, false
}

func parse_viewbox_values(f []byte) (vb [4]float32, ok bool) {
	pos := 0
	for n := range vb {
		if n > 0 {
			// values are separated by commas or spaces
			before := pos
			for pos < len(f) && f[pos] == ' ' {
				pos++
			}
			if pos < len(f) && f[pos] == ',' {
				pos++
				for pos < len(f) && f[pos] == ' ' {
					pos++
				}
			}
			if pos == before {
				return vb, false
			}
		}
		if vb[n], pos, ok = glyph_parse_number(f, pos); !ok || math.Abs(float64(vb[n])) > glyph_max_viewbox_magnitude {
			return vb, false
		}
	}
	if pos != len(f) || !(vb[2] > 0 && vb[3] > 0) {
		return vb, false
	}
	// The limits on path data are relative to the larger side of the viewBox,
	// so with fit=cover or stretch and an extreme aspect ratio the path data
	// can be huge relative to the area the glyph is rendered into
	return vb, max(vb[2], vb[3]) <= glyph_max_viewbox_aspect_ratio*min(vb[2], vb[3])
}

func parse_glyph_fit(f []byte) (GlyphFit, bool) {
	switch string(f) {
	case "contain":
		return GlyphFitContain, true
	case "cover":
		return GlyphFitCover, true
	case "stretch":
		return GlyphFitStretch, true
	}
	return "", false
}

func parse_glyph_align_value(f []byte) (GlyphAlign, bool) {
	// baseline is not valid for a viewBox
	switch string(f) {
	case "start":
		return GlyphAlignStart, true
	case "center":
		return GlyphAlignCenter, true
	case "end":
		return GlyphAlignEnd, true
	}
	return "", false
}

func parse_glyph_align(f []byte) (h, v GlyphAlign, ok bool) {
	hf, vf, found := bytes.Cut(f, []byte{','})
	if !found {
		return "", "", false
	}
	if h, ok = parse_glyph_align_value(hf); !ok {
		return "", "", false
	}
	v, ok = parse_glyph_align_value(vf)
	return h, v, ok
}

func (self *GlyphCommand) parse_key_value(key, val []byte) {
	p := &self.Placement
	var ok bool
	switch string(key) {
	case "cp":
		self.HasCP = true
		self.CP, self.CPValid = parse_hex_codepoint(val)
	case "grapheme":
		self.parse_grapheme(val)
	case "fmt":
		self.Format = parse_glyph_format(val)
	case "reply":
		// Unknown values fall back to replying to everything
		switch string(val) {
		case "0":
			self.Reply = GlyphReplyNone
		case "2":
			self.Reply = GlyphReplyFailures
		default:
			self.Reply = GlyphReplyAll
		}
	case "vb":
		self.HasViewBox = true
		if p.ViewBox, ok = parse_viewbox(val); !ok {
			self.PlacementValid = false
		}
	case "fit":
		if fit, ok := parse_glyph_fit(val); ok {
			p.Fit = fit
		} else {
			self.PlacementValid = false
		}
	case "align":
		if h, v, ok := parse_glyph_align(val); ok {
			p.AlignH, p.AlignV = h, v
		} else {
			self.PlacementValid = false
		}
	}
	// Other keys are ignored, as the spec requires, this includes width, as
	// the width of a character is determined by the text sizing protocol
}

// Parse the body of an APC code, which must start with glyph_protocol_prefix.
// An error means the code is not a glyph protocol message and must be
// ignored. The payload, which is valid as long as buf is, is the last field of
// a register command.
func parse_glyph_command(buf []byte) (cmd GlyphCommand, payload []byte, err error) {
	cmd.Reply = GlyphReplyAll
	cmd.PlacementValid = true
	cmd.Placement = GlyphPlacement{Fit: GlyphFitContain, AlignH: GlyphAlignCenter, AlignV: GlyphAlignCenter}
	rest, found := bytes.CutPrefix(buf, []byte(glyph_protocol_prefix))
	if !found {
		return cmd, nil, errNotGlyphMessage
	}
	// The verb is the first field
	verb, rest, has_fields := bytes.Cut(rest, []byte{';'})
	if len(verb) != 1 {
		return cmd, nil, errInvalidVerb
	}
	switch cmd.Verb = GlyphVerb(verb[0]); cmd.Verb {
	case GlyphSupport, GlyphQuery, GlyphRegister, GlyphClear:
	default:
		return cmd, nil, errUnknownVerb
	}
	if !has_fields {
		return cmd, nil, nil
	}
	if cmd.Verb == GlyphRegister {
		// The payload is the last field, identified by position not content,
		// as it can contain = characters
		cmd.HasPayload = true
		i := bytes.LastIndexByte(rest, ';') + 1
		payload = rest[i:]
		rest = rest[:max(i-1, 0)]
	}
	for len(rest) > 0 {
		var field []byte
		field, rest, _ = bytes.Cut(rest, []byte{';'})
		// Fields without = are not valid key=value pairs, ignore them
		if key, val, found := bytes.Cut(field, []byte{'='}); found {
			cmd.parse_key_value(key, val)
		}
	}
	return cmd, payload, nil
}

func (self *Parser) dispatch_glyph_code(buf []byte) {
	cmd, payload, err := parse_glyph_command(buf)
	if err != nil {
		self.errorf("Ignoring APC escape code that is not a valid glyph protocol message: %s", err)
		return
	}
	self.glyph = cmd
	self.h.HandleGlyphCommand(&self.glyph, payload)
}
