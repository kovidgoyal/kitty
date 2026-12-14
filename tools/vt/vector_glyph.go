// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"encoding/binary"
	"math"
	"sync"
)

// Vector glyphs in the vg format of the glyph protocol: layers of SVG path
// data that are filled, stroked or used as clips, painted with the foreground
// color, a fixed color or a gradient. A port of the parsing in
// kitty/vector-glyph.c, rendering is not ported.

// Limits from the spec
const (
	vg_max_layers      = 128
	vg_max_clip_layers = 127
	vg_max_stops       = 16
	vg_min_stops       = 2
	vg_max_segments    = 2048
	// Total path length, in multiples of the viewBox size
	vg_max_path_length = 64.
	// The maximum factor by which a matrix may stretch or shrink lengths
	vg_max_matrix_scale    = 4096.
	vg_min_miter_limit     = 1
	vg_max_miter_limit     = 1000
	vg_default_miter_limit = 4

	glyph_block_first      = 0x100000
	glyph_block_last       = 0x1003ff
	glyph_block_size       = glyph_block_last - glyph_block_first + 1
	glyph_max_payload_size = 32 * 1024

	// The memory budget for all live glyphs, registered or bound to cells, across all screens. Registering new
	// glyphs fails when it is exceeded. A backstop, the per screen limits below are what normally apply.
	vg_memory_budget = 256 * 1024 * 1024
	// Limits on the glyphs a screen can keep alive: those registered plus those bound to text in the screen. Glyphs
	// used both ways are counted twice.
	vg_window_memory_limit_default = 32 * 1024 * 1024
	vg_window_glyph_limit_default  = 8192
)

// The memory counted for a glyph uses vg_c_glyph_size and vg_c_layer_size, the sizes of VGGlyph and VGLayer in C on
// the architecture, so that the limits are reached at the same point as in C. They are defined per architecture, in
// the vector_glyph_sizes*.go files.

// The per screen limits, changed only by tests
var vg_window_memory_limit, vg_window_glyph_limit uint64 = vg_window_memory_limit_default, vg_window_glyph_limit_default

func is_glyph_block_codepoint(cp rune) bool { return glyph_block_first <= cp && cp <= glyph_block_last }

type vg_error uint8

const (
	vg_ok vg_error = iota
	vg_malformed
	vg_too_large
)

type (
	vg_layer_kind uint8
	vg_fill_rule  uint8
	vg_cap        uint8
	vg_join       uint8
	vg_spread     uint8
	vg_paint_type uint8
	vg_verb       uint8
)

const (
	vg_layer_fill vg_layer_kind = iota
	vg_layer_stroke
	vg_layer_clip
)

const (
	vg_rule_nonzero vg_fill_rule = iota
	vg_rule_evenodd
)

const (
	vg_cap_round vg_cap = iota
	vg_cap_butt
	vg_cap_square
)

const (
	vg_join_round vg_join = iota
	vg_join_bevel
	vg_join_miter
)

const (
	vg_spread_pad vg_spread = iota
	vg_spread_reflect
	vg_spread_repeat
)

const (
	vg_paint_solid vg_paint_type = iota
	vg_paint_linear
	vg_paint_radial
)

const (
	vg_move vg_verb = iota
	vg_line
	vg_quad
	vg_cubic
	vg_close
)

func (v vg_verb) num_points() int {
	switch v {
	case vg_move, vg_line:
		return 1
	case vg_quad:
		return 2
	case vg_cubic:
		return 3
	}
	return 0
}

// An affine matrix, as SVG's matrix(a b c d e f): x' = a*x + c*y + e, y' = b*x + d*y + f
type vg_matrix struct{ a, b, c, d, e, f float64 }

var vg_identity_matrix = vg_matrix{a: 1, d: 1}

func (m *vg_matrix) apply(x, y float64) (float64, float64) {
	return m.a*x + m.c*y + m.e, m.b*x + m.d*y + m.f
}

// The smallest and largest factors by which the matrix scales lengths. Matches vg_matrix_singular_values()
func (m *vg_matrix) singular_values() (smallest, largest float64) {
	// The singular values of [a c; b d] are the square roots of the eigenvalues of its product with its transpose
	t := m.a*m.a + m.b*m.b + m.c*m.c + m.d*m.d
	det := m.a*m.d - m.b*m.c
	disc := math.Sqrt(math.Max(0, t*t-4*det*det))
	largest = math.Sqrt(math.Max(0, (t+disc)/2))
	// Computed via the determinant for accuracy when the matrix is close to singular
	if largest > 0 {
		smallest = math.Abs(det) / largest
	}
	return
}

// A color that is either the foreground color multiplied by alpha or a fixed sRGB color with alpha. Components are
// in [0, 1], not premultiplied.
type vg_color struct {
	is_fg      bool
	r, g, b, a float32
}

type vg_stop struct {
	offset float32
	color  vg_color
}

type vg_paint struct {
	kind vg_paint_type
	// For solid paints
	color vg_color
	// For linear gradients: x1 y1 x2 y2, for radial gradients: fx fy fr cx cy r
	params [6]float32
	spread vg_spread
	// Maps gradient space to the coordinates of the layer
	has_matrix bool
	matrix     vg_matrix
	stops      []vg_stop
}

type vg_layer struct {
	kind vg_layer_kind
	rule vg_fill_rule
	// For clip layers, the number of following layers that are clipped
	clip_count uint32
	// For stroke layers
	stroke_width, miter_limit float32
	cap                       vg_cap
	join                      vg_join
	// Maps the coordinates of the layer to the viewBox
	has_matrix bool
	matrix     vg_matrix
	// Unused for clip layers
	paint vg_paint
	// The path of the layer
	first_verb, num_verbs, first_point uint32
}

// A parsed glyph, shared by all registrations with the same payload and placement. Matches VGGlyph
type vg_glyph struct {
	refcnt    uint32
	placement GlyphPlacement
	layers    []vg_layer
	verbs     []vg_verb
	// Pairs of x, y in the coordinates of the layer that uses them
	points []float32
	// Whether any color is the foreground color and whether any color is a fixed color
	uses_fg, uses_fixed_color bool
	// The number of bytes of memory C uses for this glyph
	memory_size uint64
	// The serialized placement and payload, the identity of the glyph
	key string
}

// Glyphs are interned by their content, so that registering the same glyph again, at any codepoint in any screen,
// uses the same object. vg_live_memory is the memory of all live glyphs, whether registered or bound to cells.
var vg_interned = struct {
	sync.Mutex
	glyphs      map[string]*vg_glyph
	live_memory uint64
}{glyphs: map[string]*vg_glyph{}}

// The memory used by all live glyphs. Matches vg_live_glyph_memory()
func vg_live_glyph_memory() uint64 {
	vg_interned.Lock()
	defer vg_interned.Unlock()
	return vg_interned.live_memory
}

func (g *vg_glyph) incref() *vg_glyph {
	vg_interned.Lock()
	g.refcnt++
	vg_interned.Unlock()
	return g
}

// Release a reference, the glyph is forgotten when there are none left
func (g *vg_glyph) decref() {
	vg_interned.Lock()
	defer vg_interned.Unlock()
	if g.refcnt > 1 {
		g.refcnt--
		return
	}
	g.refcnt = 0
	if vg_interned.glyphs[g.key] == g {
		delete(vg_interned.glyphs, g.key)
		vg_interned.live_memory -= min(vg_interned.live_memory, g.memory_size)
	}
}

type vg_point struct{ x, y float64 }

type vg_path_state struct {
	// In the coordinates of the layer
	current, subpath_start vg_point
	// In viewBox coordinates, for measuring length
	current_vb, subpath_start_vb vg_point
	needs_implied_move           bool
	last_was_close               bool
}

type vg_parser struct {
	buf     []byte
	pos     int
	g       *vg_glyph
	err     vg_error
	err_msg string
	// The capacities C would have allocated for the verbs and points, to count the memory used as C does
	verbs_capacity, points_capacity uint32
	// The viewBox size and the region all points must lie in
	vb_size, min_x, max_x, min_y, max_y float64
	// Counts towards the limits
	num_segments                 uint32
	path_length, max_path_length float64
	// State for the layer currently being parsed
	layer_matrix vg_matrix
	stroke_cost  float64
}

func (p *vg_parser) fail(code vg_error, msg string) bool {
	p.err, p.err_msg = code, msg
	return false
}

func (p *vg_parser) malformed(msg string) bool { return p.fail(vg_malformed, msg) }
func (p *vg_parser) too_large(msg string) bool { return p.fail(vg_too_large, msg) }

// Tokens {{{
func can_start_number(ch byte) bool { return is_digit(ch) || ch == '+' || ch == '-' || ch == '.' }

func (p *vg_parser) skip_spaces(end int) {
	for p.pos < end && p.buf[p.pos] == ' ' {
		p.pos++
	}
}

// Skip the separator between numbers: spaces, with at most one comma. Returns true if a comma was skipped.
func (p *vg_parser) skip_comma_wsp(end int) bool {
	p.skip_spaces(end)
	if p.pos < end && p.buf[p.pos] == ',' {
		p.pos++
		p.skip_spaces(end)
		return true
	}
	return false
}

func (p *vg_parser) parse_num(end int, ans *float32, msg string) bool {
	v, pos, ok, overflow := glyph_parse_number_checked(p.buf[:end], p.pos)
	if ok {
		*ans, p.pos = v, pos
		return true
	}
	if overflow {
		return p.too_large("number does not fit in a 32-bit float")
	}
	return p.malformed(msg)
}

// Read a number. If after_separator is true the number may be preceded by a separator, otherwise only by spaces.
func (p *vg_parser) read_number(end int, after_separator bool, ans *float32) bool {
	if after_separator {
		p.skip_comma_wsp(end)
	} else {
		p.skip_spaces(end)
	}
	return p.parse_num(end, ans, "invalid or missing number")
}

func (p *vg_parser) read_numbers(end int, ans []float32) bool {
	for i := range ans {
		if !p.read_number(end, i > 0, &ans[i]) {
			return false
		}
	}
	return true
}

func (p *vg_parser) consume(end int, word string) bool {
	if p.pos+len(word) <= end && string(p.buf[p.pos:p.pos+len(word)]) == word {
		p.pos += len(word)
		return true
	}
	return false
}

func (p *vg_parser) read_matrix(end int, m *vg_matrix) bool {
	var v [6]float32
	if !p.read_numbers(end, v[:]) {
		return false
	}
	*m = vg_matrix{a: float64(v[0]), b: float64(v[1]), c: float64(v[2]), d: float64(v[3]), e: float64(v[4]), f: float64(v[5])}
	smallest, largest := m.singular_values()
	if !(smallest >= 1./vg_max_matrix_scale && largest <= vg_max_matrix_scale) {
		return p.malformed("matrix scales lengths by too much")
	}
	return true
}

func hex_digit(ch byte) int {
	switch {
	case is_digit(ch):
		return int(ch - '0')
	case 'a' <= ch && ch <= 'f':
		return int(ch-'a') + 10
	case 'A' <= ch && ch <= 'F':
		return int(ch-'A') + 10
	}
	return -1
}

// }}}

// Colors and paints {{{
func (p *vg_parser) read_solid_color(end int, c *vg_color) bool {
	*c = vg_color{}
	if p.consume(end, "fg") {
		c.is_fg = true
		c.a = 1
		if p.consume(end, "@") {
			var alpha float32
			if !p.parse_num(end, &alpha, "invalid foreground alpha") {
				return false
			}
			if !(0 <= alpha && alpha <= 1) {
				return p.malformed("foreground alpha out of range")
			}
			c.a = alpha
		}
		p.g.uses_fg = true
		return true
	}
	if p.consume(end, "#") {
		var digits [8]int
		n := 0
		for p.pos < end && n < 8 {
			if digits[n] = hex_digit(p.buf[p.pos]); digits[n] < 0 {
				break
			}
			n++
			p.pos++
		}
		if (n != 6 && n != 8) || (p.pos < end && hex_digit(p.buf[p.pos]) > -1) {
			return p.malformed("invalid hex color")
		}
		component := func(i int) float32 { return float32(digits[i]*16+digits[i+1]) / 255 }
		c.r, c.g, c.b, c.a = component(0), component(2), component(4), 1
		if n == 8 {
			c.a = component(6)
		}
		p.g.uses_fixed_color = true
		return true
	}
	return p.malformed("invalid color")
}

func (p *vg_parser) read_gradient(end int, paint *vg_paint) bool {
	num_params := 6
	if paint.kind == vg_paint_linear {
		num_params = 4
	}
	if !p.read_numbers(end, paint.params[:num_params]) {
		return false
	}
	if paint.kind == vg_paint_radial && (paint.params[2] < 0 || paint.params[5] < 0) {
		return p.malformed("negative radius in radial gradient")
	}
	had_comma := p.skip_comma_wsp(end)
	spread_found := true
	switch {
	case p.consume(end, "pad"):
		paint.spread = vg_spread_pad
	case p.consume(end, "reflect"):
		paint.spread = vg_spread_reflect
	case p.consume(end, "repeat"):
		paint.spread = vg_spread_repeat
	default:
		spread_found = false
	}
	if spread_found {
		had_comma = p.skip_comma_wsp(end)
	}
	if p.consume(end, "m") {
		paint.has_matrix = true
		if !p.read_matrix(end, &paint.matrix) {
			return false
		}
		had_comma = p.skip_comma_wsp(end)
	}
	if had_comma {
		return p.malformed("unexpected comma in gradient")
	}
	paint.stops = paint.stops[:0]
	for p.consume(end, "/") {
		if len(paint.stops) >= vg_max_stops {
			return p.too_large("too many gradient stops")
		}
		var s vg_stop
		p.skip_spaces(end)
		if !p.parse_num(end, &s.offset, "invalid gradient stop offset") {
			return false
		}
		if !(0 <= s.offset && s.offset <= 1) {
			return p.malformed("gradient stop offset out of range")
		}
		if len(paint.stops) > 0 && s.offset < paint.stops[len(paint.stops)-1].offset {
			return p.malformed("gradient stop offsets decrease")
		}
		before := p.pos
		p.skip_spaces(end)
		if p.pos == before {
			return p.malformed("no space between gradient stop offset and color")
		}
		if !p.read_solid_color(end, &s.color) {
			return false
		}
		paint.stops = append(paint.stops, s)
		p.skip_spaces(end)
	}
	if len(paint.stops) < vg_min_stops {
		return p.malformed("too few gradient stops")
	}
	if !p.consume(end, ")") {
		return p.malformed("gradient not terminated by )")
	}
	return true
}

func (p *vg_parser) read_paint(end int, paint *vg_paint) bool {
	*paint = vg_paint{}
	if p.consume(end, "lin(") {
		paint.kind = vg_paint_linear
		return p.read_gradient(end, paint)
	}
	if p.consume(end, "rad(") {
		paint.kind = vg_paint_radial
		return p.read_gradient(end, paint)
	}
	paint.kind = vg_paint_solid
	return p.read_solid_color(end, &paint.color)
}

// }}}

// Layer headers {{{
func (p *vg_parser) read_fill_rule(end int, rule *vg_fill_rule) bool {
	switch {
	case p.consume(end, "nonzero"):
		*rule = vg_rule_nonzero
	case p.consume(end, "evenodd"):
		*rule = vg_rule_evenodd
	default:
		return p.malformed("invalid fill rule")
	}
	return true
}

func (p *vg_parser) read_optional_layer_matrix(end int, layer *vg_layer) bool {
	if p.pos >= end {
		return true
	}
	if !p.consume(end, ",m") {
		return p.malformed("unexpected characters in layer header")
	}
	layer.has_matrix = true
	if !p.read_matrix(end, &layer.matrix) {
		return false
	}
	if p.pos != end {
		return p.malformed("unexpected characters after layer matrix")
	}
	return true
}

func (p *vg_parser) read_stroke_params(end int, layer *vg_layer) bool {
	if !p.parse_num(end, &layer.stroke_width, "invalid stroke width") {
		return false
	}
	if !(layer.stroke_width > 0) {
		return p.malformed("stroke width must be positive")
	}
	layer.cap, layer.join, layer.miter_limit = vg_cap_round, vg_join_round, vg_default_miter_limit
	if !p.consume(end, "/") {
		return true
	}
	switch {
	case p.consume(end, "round"):
		layer.cap = vg_cap_round
	case p.consume(end, "butt"):
		layer.cap = vg_cap_butt
	case p.consume(end, "square"):
		layer.cap = vg_cap_square
	default:
		return p.malformed("invalid stroke cap")
	}
	if !p.consume(end, "/") {
		return true
	}
	switch {
	case p.consume(end, "round"):
		layer.join = vg_join_round
	case p.consume(end, "bevel"):
		layer.join = vg_join_bevel
	case p.consume(end, "miter"):
		layer.join = vg_join_miter
		if p.pos < end && can_start_number(p.buf[p.pos]) {
			if !p.parse_num(end, &layer.miter_limit, "invalid miter limit") {
				return false
			}
			if !(vg_min_miter_limit <= layer.miter_limit && layer.miter_limit <= vg_max_miter_limit) {
				return p.malformed("miter limit out of range")
			}
		}
	default:
		return p.malformed("invalid stroke join")
	}
	return true
}

func (p *vg_parser) read_layer_header(end int, layer *vg_layer) bool {
	switch {
	case p.consume(end, "fill="):
		layer.kind = vg_layer_fill
		if !p.read_fill_rule(end, &layer.rule) {
			return false
		}
		if !p.consume(end, ",") {
			return p.malformed("missing color in fill layer")
		}
		if !p.read_paint(end, &layer.paint) {
			return false
		}
	case p.consume(end, "stroke="):
		layer.kind = vg_layer_stroke
		if !p.read_stroke_params(end, layer) {
			return false
		}
		if !p.consume(end, ",") {
			return p.malformed("missing color in stroke layer")
		}
		if !p.read_paint(end, &layer.paint) {
			return false
		}
	case p.consume(end, "clip="):
		layer.kind = vg_layer_clip
		var n float32
		if !p.parse_num(end, &n, "invalid clip layer count") {
			return false
		}
		if n != float32(math.Floor(float64(n))) || n < 1 || n > vg_max_clip_layers {
			return p.malformed("clip layer count out of range")
		}
		layer.clip_count = uint32(n)
		if !p.consume(end, ",") {
			return p.malformed("missing fill rule in clip layer")
		}
		if !p.read_fill_rule(end, &layer.rule) {
			return false
		}
	default:
		return p.malformed("unknown layer type")
	}
	return p.read_optional_layer_matrix(end, layer)
}

// }}}

// Path data {{{

// Track the capacities C grows its buffers to, as the memory counted for a glyph depends on them
func (p *vg_parser) ensure_space(num_points uint32) {
	g := p.g
	if uint32(len(g.verbs))+1 > p.verbs_capacity {
		p.verbs_capacity = max(64, p.verbs_capacity*2)
	}
	if n := uint32(len(g.points) / 2); n+num_points > p.points_capacity {
		p.points_capacity = max(128, max(p.points_capacity*2, n+num_points))
	}
}

func distance(a, b vg_point) float64 { return math.Hypot(a.x-b.x, a.y-b.y) }

func (p *vg_parser) add_segment(length float64) bool {
	if p.num_segments++; p.num_segments > vg_max_segments {
		return p.too_large("too many path segments")
	}
	p.path_length += length + p.stroke_cost
	if p.path_length > p.max_path_length {
		return p.too_large("path too long")
	}
	return true
}

// Add a verb and its points, which are in layer coordinates. Checks that the points are in bounds and returns the
// points converted to the viewBox coordinates in vb.
func (p *vg_parser) emit(verb vg_verb, pts []vg_point, vb []vg_point) bool {
	p.ensure_space(uint32(len(pts)))
	g := p.g
	g.verbs = append(g.verbs, verb)
	for i, pt := range pts {
		// The points are stored as floats so check bounds after rounding
		x, y := float32(pt.x), float32(pt.y)
		if math.IsInf(float64(x), 0) || math.IsNaN(float64(x)) || math.IsInf(float64(y), 0) || math.IsNaN(float64(y)) {
			return p.too_large("path coordinate too large")
		}
		vb[i].x, vb[i].y = p.layer_matrix.apply(float64(x), float64(y))
		if !(p.min_x <= vb[i].x && vb[i].x <= p.max_x && p.min_y <= vb[i].y && vb[i].y <= p.max_y) {
			return p.too_large("path point too far outside the viewBox")
		}
		g.points = append(g.points, x, y)
	}
	return true
}

func (p *vg_parser) emit_move(s *vg_path_state, pt vg_point) bool {
	var vb [1]vg_point
	if !p.emit(vg_move, []vg_point{pt}, vb[:]) || !p.add_segment(0) {
		return false
	}
	s.current, s.subpath_start = pt, pt
	s.current_vb, s.subpath_start_vb = vb[0], vb[0]
	s.needs_implied_move, s.last_was_close = false, false
	return true
}

// Called before every drawing command, drawing after a close starts a new subpath
func (p *vg_parser) start_drawing(s *vg_path_state) bool {
	if s.needs_implied_move {
		return p.emit_move(s, s.subpath_start)
	}
	return true
}

func (p *vg_parser) emit_line(s *vg_path_state, pt vg_point) bool {
	var vb [1]vg_point
	if !p.start_drawing(s) || !p.emit(vg_line, []vg_point{pt}, vb[:]) || !p.add_segment(distance(s.current_vb, vb[0])) {
		return false
	}
	s.current, s.current_vb, s.last_was_close = pt, vb[0], false
	return true
}

func (p *vg_parser) emit_quad(s *vg_path_state, c, pt vg_point) bool {
	var vb [2]vg_point
	if !p.start_drawing(s) || !p.emit(vg_quad, []vg_point{c, pt}, vb[:]) ||
		!p.add_segment(distance(s.current_vb, vb[0])+distance(vb[0], vb[1])) {
		return false
	}
	s.current, s.current_vb, s.last_was_close = pt, vb[1], false
	return true
}

func (p *vg_parser) emit_cubic(s *vg_path_state, c1, c2, pt vg_point) bool {
	var vb [3]vg_point
	if !p.start_drawing(s) || !p.emit(vg_cubic, []vg_point{c1, c2, pt}, vb[:]) ||
		!p.add_segment(distance(s.current_vb, vb[0])+distance(vb[0], vb[1])+distance(vb[1], vb[2])) {
		return false
	}
	s.current, s.current_vb, s.last_was_close = pt, vb[2], false
	return true
}

func (p *vg_parser) emit_close(s *vg_path_state) bool {
	// A close right after another closes nothing
	if s.last_was_close {
		return true
	}
	if !p.emit(vg_close, nil, nil) || !p.add_segment(distance(s.current_vb, s.subpath_start_vb)) {
		return false
	}
	s.current, s.current_vb = s.subpath_start, s.subpath_start_vb
	s.needs_implied_move, s.last_was_close = true, true
	return true
}

// Convert an arc to cubic Béziers, following the implementation notes of SVG 2
func (p *vg_parser) emit_arc(s *vg_path_state, rx, ry, rotation_degrees float64, large_arc, sweep bool, end vg_point) bool {
	start := s.current
	if start.x == end.x && start.y == end.y {
		return true // draws nothing
	}
	rx, ry = math.Abs(rx), math.Abs(ry)
	if rx == 0 || ry == 0 {
		return p.emit_line(s, end)
	}
	phi := rotation_degrees * math.Pi / 180.
	cos_phi, sin_phi := math.Cos(phi), math.Sin(phi)
	dx2, dy2 := (start.x-end.x)/2, (start.y-end.y)/2
	x1p, y1p := cos_phi*dx2+sin_phi*dy2, -sin_phi*dx2+cos_phi*dy2
	// Scale up radii that are too small
	if lambda := (x1p*x1p)/(rx*rx) + (y1p*y1p)/(ry*ry); lambda > 1 {
		sl := math.Sqrt(lambda)
		rx *= sl
		ry *= sl
	}
	rx2, ry2 := rx*rx, ry*ry
	num, den := rx2*ry2-rx2*y1p*y1p-ry2*x1p*x1p, rx2*y1p*y1p+ry2*x1p*x1p
	coef := 0.
	if den > 0 {
		coef = math.Sqrt(math.Max(0, num/den))
	}
	if large_arc == sweep {
		coef = -coef
	}
	cxp, cyp := coef*rx*y1p/ry, -coef*ry*x1p/rx
	cx, cy := cos_phi*cxp-sin_phi*cyp+(start.x+end.x)/2, sin_phi*cxp+cos_phi*cyp+(start.y+end.y)/2
	ux, uy, vx, vy := (x1p-cxp)/rx, (y1p-cyp)/ry, (-x1p-cxp)/rx, (-y1p-cyp)/ry
	theta1 := math.Atan2(uy, ux)
	dtheta := math.Atan2(ux*vy-uy*vx, ux*vx+uy*vy)
	if !sweep && dtheta > 0 {
		dtheta -= 2 * math.Pi
	} else if sweep && dtheta < 0 {
		dtheta += 2 * math.Pi
	}
	// One cubic for each quarter turn or part of one
	n := max(1, min(4, int(math.Ceil(math.Abs(dtheta)/(math.Pi/2)-1e-9))))
	seg := dtheta / float64(n)
	k := 4. / 3. * math.Tan(seg/4)
	point := func(t float64) vg_point {
		return vg_point{cx + rx*math.Cos(t)*cos_phi - ry*math.Sin(t)*sin_phi, cy + rx*math.Cos(t)*sin_phi + ry*math.Sin(t)*cos_phi}
	}
	deriv := func(t float64) vg_point {
		return vg_point{-rx*math.Sin(t)*cos_phi - ry*math.Cos(t)*sin_phi, -rx*math.Sin(t)*sin_phi + ry*math.Cos(t)*cos_phi}
	}
	for i := range n {
		t1 := theta1 + float64(i)*seg
		t2 := t1 + seg
		p1, d1, d2 := start, deriv(t1), deriv(t2)
		if i > 0 {
			p1 = point(t1)
		}
		p2 := end
		if i != n-1 {
			p2 = point(t2)
		}
		c1, c2 := vg_point{p1.x + k*d1.x, p1.y + k*d1.y}, vg_point{p2.x - k*d2.x, p2.y - k*d2.y}
		if !p.emit_cubic(s, c1, c2, p2) {
			return false
		}
	}
	return true
}

func (p *vg_parser) read_flag(end int, flag *bool) bool {
	p.skip_comma_wsp(end)
	if p.pos < end && (p.buf[p.pos] == '0' || p.buf[p.pos] == '1') {
		*flag = p.buf[p.pos] == '1'
		p.pos++
		return true
	}
	return p.malformed("invalid arc flag")
}

// The number of arguments of a path command, -1 for an invalid command
func num_args_for_command(cmd byte) int {
	switch cmd | 0x20 {
	case 'm', 'l', 't':
		return 2
	case 'h', 'v':
		return 1
	case 'c':
		return 6
	case 's', 'q':
		return 4
	case 'a':
		return 7
	case 'z':
		return 0
	}
	return -1
}

func (p *vg_parser) parse_path(end int) bool {
	var s vg_path_state
	// The second control point of the previous cubic and the control point of the previous quadratic
	var last_cubic_ctrl, last_quad_ctrl vg_point
	var prev_cmd byte
	p.skip_spaces(end)
	if p.pos >= end || (p.buf[p.pos]|0x20) != 'm' {
		return p.malformed("path data must start with a moveto")
	}
	for {
		p.skip_spaces(end)
		if p.pos >= end {
			break
		}
		cmd := p.buf[p.pos]
		p.pos++
		nargs := num_args_for_command(cmd)
		if nargs < 0 {
			return p.malformed("invalid path command")
		}
		relative := cmd >= 'a'
		first_set := true
		for {
			var a [7]float32
			large_arc, sweep := false, false
			if cmd == 'a' || cmd == 'A' {
				if !p.read_number(end, !first_set, &a[0]) || !p.read_number(end, true, &a[1]) || !p.read_number(end, true, &a[2]) {
					return false
				}
				if !p.read_flag(end, &large_arc) || !p.read_flag(end, &sweep) {
					return false
				}
				if !p.read_number(end, true, &a[5]) || !p.read_number(end, true, &a[6]) {
					return false
				}
			} else if nargs > 0 {
				if !p.read_number(end, !first_set, &a[0]) {
					return false
				}
				for i := 1; i < nargs; i++ {
					if !p.read_number(end, true, &a[i]) {
						return false
					}
				}
			}
			cur := s.current
			ox, oy := 0., 0.
			if relative {
				ox, oy = cur.x, cur.y
			}
			at := func(i int) vg_point { return vg_point{float64(a[i]) + ox, float64(a[i+1]) + oy} }
			effective := cmd | 0x20
			// The extra pairs of a moveto are linetos
			if effective == 'm' && !first_set {
				effective = 'l'
			}
			ok := true
			switch effective {
			case 'm':
				ok = p.emit_move(&s, at(0))
			case 'l':
				ok = p.emit_line(&s, at(0))
			case 'h':
				ok = p.emit_line(&s, vg_point{float64(a[0]) + ox, cur.y})
			case 'v':
				ok = p.emit_line(&s, vg_point{cur.x, float64(a[0]) + oy})
			case 'c':
				last_cubic_ctrl = at(2)
				ok = p.emit_cubic(&s, at(0), last_cubic_ctrl, at(4))
			case 's':
				c1 := cur
				if pc := prev_cmd | 0x20; pc == 'c' || pc == 's' {
					c1 = vg_point{2*cur.x - last_cubic_ctrl.x, 2*cur.y - last_cubic_ctrl.y}
				}
				last_cubic_ctrl = at(0)
				ok = p.emit_cubic(&s, c1, last_cubic_ctrl, at(2))
			case 'q':
				last_quad_ctrl = at(0)
				ok = p.emit_quad(&s, last_quad_ctrl, at(2))
			case 't':
				if pc := prev_cmd | 0x20; pc == 'q' || pc == 't' {
					last_quad_ctrl = vg_point{2*cur.x - last_quad_ctrl.x, 2*cur.y - last_quad_ctrl.y}
				} else {
					last_quad_ctrl = cur
				}
				ok = p.emit_quad(&s, last_quad_ctrl, at(0))
			case 'a':
				ok = p.emit_arc(&s, float64(a[0]), float64(a[1]), float64(a[2]), large_arc, sweep, at(5))
			case 'z':
				ok = p.emit_close(&s)
			}
			if !ok {
				return false
			}
			prev_cmd = cmd
			first_set = false
			if nargs == 0 {
				break
			}
			// Implicit repetition of the command if another set of arguments follows
			before := p.pos
			had_comma := p.skip_comma_wsp(end)
			if p.pos < end && can_start_number(p.buf[p.pos]) {
				p.pos = before
				continue
			}
			if had_comma {
				return p.malformed("comma not followed by a number")
			}
			p.pos = before
			break
		}
	}
	return true
}

// }}}

func (p *vg_parser) parse_layer(start, end int) bool {
	g := p.g
	if len(g.layers) >= vg_max_layers {
		return p.too_large("too many layers")
	}
	g.layers = append(g.layers, vg_layer{})
	layer := &g.layers[len(g.layers)-1]
	colon := -1
	for i := start; i < end; i++ {
		if p.buf[i] == ':' {
			colon = i
			break
		}
	}
	if colon < 0 {
		return p.malformed("layer has no path data")
	}
	p.pos = start
	if !p.read_layer_header(colon, layer) {
		return false
	}
	p.layer_matrix = vg_identity_matrix
	if layer.has_matrix {
		p.layer_matrix = layer.matrix
	}
	p.stroke_cost = 0
	if layer.kind == vg_layer_stroke {
		_, largest := p.layer_matrix.singular_values()
		p.stroke_cost = float64(layer.stroke_width) * largest
		if p.stroke_cost > p.vb_size {
			return p.malformed("stroke too wide")
		}
	}
	layer.first_verb = uint32(len(g.verbs))
	layer.first_point = uint32(len(g.points) / 2)
	p.pos = colon + 1
	if !p.parse_path(end) {
		return false
	}
	layer.num_verbs = uint32(len(g.verbs)) - layer.first_verb
	return true
}

func (p *vg_parser) validate_clips() bool {
	layers := p.g.layers
	for i, l := range layers {
		if l.kind != vg_layer_clip {
			continue
		}
		if i+int(l.clip_count) >= len(layers) {
			return p.malformed("clip layer applies to layers that do not exist")
		}
		for j := i + 1; j <= i+int(l.clip_count); j++ {
			if layers[j].kind == vg_layer_clip {
				return p.malformed("clip layers cannot be clipped")
			}
		}
	}
	return true
}

func (p *vg_parser) parse(payload []byte) bool {
	if len(payload) > glyph_max_payload_size {
		return p.too_large("payload too large")
	}
	for _, ch := range payload {
		if ch < 0x20 || ch > 0x7e || ch == ';' {
			return p.malformed("payload contains invalid characters")
		}
	}
	start := 0
	for i := 0; i <= len(payload); i++ {
		if i == len(payload) || payload[i] == '|' {
			if !p.parse_layer(start, i) {
				return false
			}
			start = i + 1
		}
	}
	return p.validate_clips()
}

// The payload the glyph was parsed from. Matches vg_payload()
func (g *vg_glyph) payload() []byte { return []byte(g.key[vg_key_placement_size:]) }

// The size of the placement at the start of the key of a glyph
const vg_key_placement_size = 4*4 + 3*4

// The identity of a glyph: its placement and payload, serialized as in C
func vg_content_key(payload []byte, placement *GlyphPlacement) string {
	enum_value := func(x string) uint32 {
		switch GlyphFit(x) {
		case GlyphFitContain:
			return 0
		case GlyphFitCover:
			return 1
		case GlyphFitStretch:
			return 2
		}
		switch GlyphAlign(x) {
		case GlyphAlignStart:
			return 0
		case GlyphAlignCenter:
			return 1
		case GlyphAlignEnd:
			return 2
		}
		return 0
	}
	key := make([]byte, 0, 4*4+3*4+len(payload))
	for _, v := range placement.ViewBox {
		key = binary.LittleEndian.AppendUint32(key, math.Float32bits(v))
	}
	for _, x := range []string{string(placement.Fit), string(placement.AlignH), string(placement.AlignV)} {
		key = binary.LittleEndian.AppendUint32(key, enum_value(x))
	}
	return string(append(key, payload...))
}

// Parse a vg payload. On success returns a new reference to a glyph, which is shared with all other glyphs with the
// same payload and placement. On failure returns nil, the error and its message. Matches vg_parse()
func vg_parse(payload []byte, placement *GlyphPlacement) (*vg_glyph, vg_error, string) {
	key := vg_content_key(payload, placement)
	vg_interned.Lock()
	if e := vg_interned.glyphs[key]; e != nil {
		e.refcnt++
		vg_interned.Unlock()
		return e, vg_ok, ""
	}
	vg_interned.Unlock()
	g := &vg_glyph{refcnt: 1, key: key, placement: *placement}
	p := &vg_parser{buf: payload, g: g}
	vb := placement.ViewBox
	p.vb_size = float64(max(vb[2], vb[3]))
	p.min_x = float64(vb[0]) - p.vb_size
	p.max_x = float64(vb[0]) + float64(vb[2]) + p.vb_size
	p.min_y = float64(vb[1]) - p.vb_size
	p.max_y = float64(vb[1]) + float64(vb[3]) + p.vb_size
	p.max_path_length = vg_max_path_length * p.vb_size
	if !p.parse(payload) {
		return nil, p.err, p.err_msg
	}
	g.memory_size = uint64(vg_c_glyph_size + len(g.layers)*vg_c_layer_size + int(p.verbs_capacity) + int(p.points_capacity)*2*4 + len(key))
	vg_interned.Lock()
	defer vg_interned.Unlock()
	if e := vg_interned.glyphs[key]; e != nil {
		// Parsed concurrently in another goroutine
		e.refcnt++
		return e, vg_ok, ""
	}
	vg_interned.glyphs[key] = g
	vg_interned.live_memory += g.memory_size
	return g, vg_ok, ""
}
