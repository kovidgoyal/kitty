// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package glyphs

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

var _ = fmt.Print

// Limits of the glyph protocol, see kitty/vector-glyph.h and kitty/glyph-protocol.h
const (
	max_payload_size         = 32 * 1024
	max_layers               = 128
	max_clip_layers          = 127
	max_stops                = 16
	max_segments             = 2048
	max_path_length          = 64.
	max_matrix_scale         = 4096.
	max_viewbox_magnitude    = 1000000.
	max_viewbox_aspect_ratio = 4096.
	max_miter_limit          = 1000.
)

// Merging {{{

func (l *layer) header_key() string {
	var b strings.Builder
	write_header(&b, l)
	return b.String()
}

// can_merge returns true if the layer b, drawn after a, can be drawn in the
// same layer as a with identical results
func can_merge(a, b *layer) bool {
	if a.kind == layer_clip || b.kind == layer_clip || a.header_key() != b.header_key() {
		return false
	}
	if a.kind == layer_stroke && a.paint.is_opaque() {
		// The stroke of the combined path is the union of the strokes
		return true
	}
	// Combined fills can differ where the parts overlap, as the winding
	// numbers of the parts are added, and translucent parts are composited
	// with each other only when drawn separately
	for _, x := range a.bounds {
		for _, y := range b.bounds {
			if x.overlaps(y) {
				return false
			}
		}
	}
	return true
}

// merge_layers merges adjacent layers that can be drawn as one, reducing
// the number of layers and the size of the payload
func merge_layers(layers []*layer) (ans []*layer) {
	for _, l := range layers {
		if l.kind == layer_clip {
			l.clipped = merge_layers(l.clipped)
		}
		if n := len(ans); n > 0 && can_merge(ans[n-1], l) {
			prev := *ans[n-1]
			p := &path{}
			p.append_path(prev.path)
			p.append_path(l.path)
			prev.path = p
			prev.bounds = append(append([]rect{}, prev.bounds...), l.bounds...)
			ans[n-1] = &prev
			continue
		}
		ans = append(ans, l)
	}
	return
}

func flatten(layers []*layer) (ans []*layer) {
	for _, l := range layers {
		ans = append(ans, l)
		if l.kind == layer_clip {
			ans = append(ans, l.clipped...)
		}
	}
	return
}

// }}}

// Formatting {{{

func write_matrix(b *strings.Builder, m matrix) {
	b.WriteString("m")
	for i, v := range [6]float64{m.a, m.b, m.c, m.d, m.e, m.f} {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(fmt_float(v))
	}
}

func color_byte(x float64) int { return int(math.Round(clamp01(x) * 255)) }

func write_color(b *strings.Builder, c rgba) {
	if c.is_fg {
		b.WriteString("fg")
		if a := color_byte(c.a); a < 255 {
			b.WriteString("@")
			b.WriteString(strconv.FormatFloat(float64(a)/255, 'f', 3, 64))
		}
		return
	}
	fmt.Fprintf(b, "#%02x%02x%02x", color_byte(c.r), color_byte(c.g), color_byte(c.b))
	if a := color_byte(c.a); a < 255 {
		fmt.Fprintf(b, "%02x", a)
	}
}

func write_paint(b *strings.Builder, p paint) {
	switch p.kind {
	case paint_solid:
		write_color(b, p.color)
		return
	case paint_linear:
		b.WriteString("lin(")
	case paint_radial:
		b.WriteString("rad(")
	}
	for i, v := range p.params {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(fmt_float(v))
	}
	if p.spread != "pad" {
		b.WriteByte(' ')
		b.WriteString(p.spread)
	}
	if p.has_matrix {
		b.WriteByte(' ')
		write_matrix(b, p.matrix)
	}
	for _, s := range p.stops {
		b.WriteByte('/')
		b.WriteString(strconv.FormatFloat(s.offset, 'f', -1, 32))
		b.WriteByte(' ')
		write_color(b, s.color)
	}
	b.WriteByte(')')
}

func write_header(b *strings.Builder, l *layer) {
	switch l.kind {
	case layer_fill:
		b.WriteString("fill=")
		b.WriteString(l.rule)
		b.WriteByte(',')
		write_paint(b, l.paint)
	case layer_stroke:
		b.WriteString("stroke=")
		b.WriteString(fmt_float(l.stroke_width))
		b.WriteByte('/')
		b.WriteString(l.linecap)
		b.WriteByte('/')
		b.WriteString(l.linejoin)
		if l.linejoin == "miter" {
			b.WriteString(fmt_float(math.Min(l.miter, max_miter_limit)))
		}
		b.WriteByte(',')
		write_paint(b, l.paint)
	case layer_clip:
		fmt.Fprintf(b, "clip=%d,%s", len(l.clipped), l.rule)
	}
	if !l.matrix.is_identity() {
		b.WriteString(",")
		write_matrix(b, l.matrix)
	}
}

// quantizer writes numbers that are integer multiples of 10^-decimals
type quantizer struct {
	decimals int
	step     float64
}

func new_quantizer(decimals int) quantizer {
	return quantizer{decimals, math.Pow(10, -float64(decimals))}
}

func (q quantizer) quantize(v float64) int64 { return int64(math.Round(v / q.step)) }
func (q quantizer) value(n int64) float64    { return float64(n) * q.step }

// format formats n * 10^-decimals as compactly as possible
func (q quantizer) format(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	if q.decimals > 0 {
		if len(s) <= q.decimals {
			s = strings.Repeat("0", q.decimals-len(s)+1) + s
		}
		ip, fp := s[:len(s)-q.decimals], strings.TrimRight(s[len(s)-q.decimals:], "0")
		if ip == "0" && fp != "" {
			ip = ""
		}
		s = ip
		if fp != "" {
			s += "." + fp
		}
	} else if q.decimals < 0 && n != 0 {
		s += strings.Repeat("0", -q.decimals)
	}
	if neg && s != "0" {
		s = "-" + s
	}
	return s
}

// }}}

// limits tracks the limits on the path data of a glyph, as checked by
// kitty when parsing it
type limits struct {
	vb_size, min_x, max_x, min_y, max_y float64
	num_segments                        int
	path_length, max_path_length        float64
}

func new_limits(vb [4]float64) *limits {
	size := math.Max(vb[2], vb[3])
	// Allow a little slack for differences in floating point rounding
	slack := size * 1e-4
	return &limits{
		vb_size: size, min_x: vb[0] - size + slack, max_x: vb[0] + vb[2] + size - slack,
		min_y: vb[1] - size + slack, max_y: vb[1] + vb[3] + size - slack,
		max_path_length: max_path_length * size * 0.999,
	}
}

func check_matrix(m matrix) error {
	small, large := m.singular_values()
	if !(small >= 1/max_matrix_scale && large <= max_matrix_scale) {
		return too_complex("transform scales by too much")
	}
	return nil
}

// path_writer writes the path data of a layer with relative commands,
// quantizing coordinates, while checking limits
type path_writer struct {
	b                        strings.Builder
	q                        quantizer
	lim                      *limits
	m                        matrix
	stroke_cost              float64
	is_stroke                bool
	cur, subpath_start       [2]int64
	cur_vb, subpath_start_vb point
	last_cmd                 byte
	last_num                 string
}

func (w *path_writer) to_vb(x, y int64) (ans point, err error) {
	// kitty stores points as 32-bit floats
	p := point{float64(float32(w.q.value(x))), float64(float32(w.q.value(y)))}
	ans = w.m.apply(p)
	if !(w.lim.min_x <= ans.x && ans.x <= w.lim.max_x && w.lim.min_y <= ans.y && ans.y <= w.lim.max_y) {
		return ans, too_complex("path point too far outside the viewBox")
	}
	return
}

func (w *path_writer) add_segment(length float64) error {
	w.lim.num_segments++
	if w.lim.num_segments > max_segments {
		return too_complex("too many path segments")
	}
	w.lim.path_length += length + w.stroke_cost
	if w.lim.path_length > w.lim.max_path_length {
		return too_complex("path too long")
	}
	return nil
}

func dist(a, b point) float64 { return math.Hypot(a.x-b.x, a.y-b.y) }

func (w *path_writer) write_cmd(cmd byte) {
	implicit := cmd == w.last_cmd || (cmd == 'l' && w.last_cmd == 'm')
	if !implicit || cmd == 'm' || cmd == 'z' {
		w.b.WriteByte(cmd)
		w.last_num = ""
	}
	if cmd == 'm' {
		w.last_cmd = 'm'
	} else {
		w.last_cmd = cmd
	}
}

func (w *path_writer) write_num(n int64) {
	s := w.q.format(n)
	if w.last_num != "" {
		// A separator is needed unless the number starts with a sign or with
		// a . after a number that has a fractional part
		if !(s[0] == '-' || (s[0] == '.' && strings.Contains(w.last_num, "."))) {
			w.b.WriteByte(' ')
		}
	}
	w.b.WriteString(s)
	w.last_num = s
}

// write emits a command with absolute quantized points
func (w *path_writer) write(cmd byte, pts ...[2]int64) error {
	var vb [3]point
	for i, p := range pts {
		var err error
		if vb[i], err = w.to_vb(p[0], p[1]); err != nil {
			return err
		}
	}
	length := 0.
	prev := w.cur_vb
	for i := range pts {
		length += dist(prev, vb[i])
		prev = vb[i]
	}
	switch cmd {
	case 'm':
		length = 0
	case 'z':
		length = dist(w.cur_vb, w.subpath_start_vb)
	}
	if err := w.add_segment(length); err != nil {
		return err
	}
	if cmd == 'l' && len(pts) == 1 && pts[0][1] == w.cur[1] && pts[0][0] != w.cur[0] {
		w.write_cmd('h')
		w.write_num(pts[0][0] - w.cur[0])
	} else if cmd == 'l' && len(pts) == 1 && pts[0][0] == w.cur[0] && pts[0][1] != w.cur[1] {
		w.write_cmd('v')
		w.write_num(pts[0][1] - w.cur[1])
	} else {
		w.write_cmd(cmd)
		for _, p := range pts {
			w.write_num(p[0] - w.cur[0])
			w.write_num(p[1] - w.cur[1])
		}
	}
	switch cmd {
	case 'm':
		w.cur, w.subpath_start = pts[0], pts[0]
		w.cur_vb, w.subpath_start_vb = vb[0], vb[0]
	case 'z':
		w.cur, w.cur_vb = w.subpath_start, w.subpath_start_vb
	default:
		w.cur, w.cur_vb = pts[len(pts)-1], vb[len(pts)-1]
	}
	return nil
}

// write_path writes path data. Closes are omitted for fills, as fills
// implicitly close subpaths, as are segments that draw nothing.
func (w *path_writer) write_path(p *path) error {
	qp := func(pt point) [2]int64 { return [2]int64{w.q.quantize(pt.x), w.q.quantize(pt.y)} }
	// Collect the subpaths, dropping moves not followed by drawing
	i := 0
	var pending_move *[2]int64
	for vi, v := range p.verbs {
		n := v.num_points()
		pts := p.pts[i : i+n]
		i += n
		switch v {
		case verb_move:
			m := qp(pts[0])
			pending_move = &m
			continue
		case verb_close:
			if !w.is_stroke {
				continue
			}
			if pending_move != nil {
				// A zero length subpath, which draws caps when stroked
				if err := w.write('m', *pending_move); err != nil {
					return err
				}
				pending_move = nil
			}
			if err := w.write('z'); err != nil {
				return err
			}
			// Drawing after a close starts a new subpath at the same point
			if vi+1 < len(p.verbs) && p.verbs[vi+1] != verb_move {
				m := w.subpath_start
				pending_move = &m
			}
			continue
		}
		q := make([][2]int64, n)
		for j, pt := range pts {
			q[j] = qp(pt)
		}
		if !w.is_stroke {
			// Segments that end where they start and whose control points
			// are at the same place draw nothing in fills
			start := w.cur
			if pending_move != nil {
				start = *pending_move
			}
			degenerate := true
			for _, x := range q {
				if x != start {
					degenerate = false
					break
				}
			}
			if degenerate {
				continue
			}
		}
		if pending_move != nil {
			if err := w.write('m', *pending_move); err != nil {
				return err
			}
			pending_move = nil
		}
		var cmd byte
		switch v {
		case verb_line:
			cmd = 'l'
		case verb_quad:
			cmd = 'q'
		case verb_cubic:
			cmd = 'c'
		}
		if err := w.write(cmd, q...); err != nil {
			return err
		}
	}
	return nil
}

// cull_subpaths removes the subpaths of a layer that are entirely outside
// the visible area, which is in viewBox coordinates. This is exact, as a
// closed path has a winding number of zero everywhere outside its convex
// hull, so such subpaths change nothing inside the visible area.
func cull_subpaths(l *layer, visible rect) *path {
	outset := 0.
	if l.kind == layer_stroke {
		outset = stroke_outset(l.stroke_width, l.linecap, l.linejoin, l.miter)
	}
	ans := &path{}
	start_verb, start_pt := 0, 0
	culled := false
	flush := func(end_verb, end_pt int) {
		if end_verb == start_verb {
			return
		}
		sp := path{verbs: l.path.verbs[start_verb:end_verb], pts: l.path.pts[start_pt:end_pt]}
		if sp.hull_bbox().outset(outset).transformed(l.matrix).overlaps(visible) {
			ans.append_path(&sp)
		} else {
			culled = true
		}
	}
	pt := 0
	for i, v := range l.path.verbs {
		if v == verb_move {
			flush(i, pt)
			start_verb, start_pt = i, pt
		}
		pt += v.num_points()
	}
	flush(len(l.path.verbs), pt)
	if !culled {
		return l.path
	}
	return ans
}

// decimals_for returns the number of decimals to use for the coordinates of
// a layer so that the error in viewBox coordinates is at most max_error
func decimals_for(m matrix, max_error float64) int {
	_, scale := m.singular_values()
	return int(math.Ceil(-math.Log10(max_error / scale)))
}

func serialize_layers(layers []*layer, vb [4]float64, max_error float64) (string, error) {
	lim := new_limits(vb)
	var b strings.Builder
	for i, l := range layers {
		if i > 0 {
			b.WriteByte('|')
		}
		if err := check_matrix(l.matrix); err != nil {
			return "", err
		}
		if l.paint.has_matrix {
			if err := check_matrix(l.paint.matrix); err != nil {
				return "", err
			}
		}
		write_header(&b, l)
		b.WriteByte(':')
		w := path_writer{q: new_quantizer(decimals_for(l.matrix, max_error)), lim: lim, m: l.matrix, is_stroke: l.kind == layer_stroke}
		if w.is_stroke {
			_, scale := l.matrix.singular_values()
			w.stroke_cost = float64(float32(l.stroke_width)) * scale
			if w.stroke_cost > lim.vb_size {
				return "", too_complex("stroke too wide")
			}
		}
		if err := w.write_path(l.path); err != nil {
			return "", err
		}
		if w.b.Len() == 0 {
			// Path data must start with a moveto
			w.b.WriteString("m0 0")
		}
		b.WriteString(w.b.String())
	}
	return b.String(), nil
}

// drop_empty removes layers that draw nothing, after removing the subpaths
// that are not visible. A clip layer with an empty path clips away everything.
func drop_empty(layers []*layer, visible rect) (ans []*layer) {
	for _, l := range layers {
		if l.path = cull_subpaths(l, visible); l.path.is_empty() {
			continue
		}
		if l.kind == layer_clip {
			if l.clipped = drop_empty(l.clipped, visible); len(l.clipped) == 0 {
				continue
			}
		}
		ans = append(ans, l)
	}
	return
}

func serialize(layers []*layer, vb [4]float64) (string, error) {
	layers = flatten(merge_layers(drop_empty(layers, rect{vb[0], vb[1], vb[0] + vb[2], vb[1] + vb[3]})))
	if len(layers) == 0 {
		return "", fmt.Errorf("the image is empty")
	}
	if len(layers) > max_layers {
		return "", too_complex("%d layers", len(layers))
	}
	for _, l := range layers {
		if l.kind == layer_clip && len(l.clipped) > max_clip_layers {
			return "", too_complex("%d clipped layers", len(l.clipped))
		}
	}
	size := math.Max(vb[2], vb[3])
	var ans string
	var err error
	// Use a coarser precision if the payload is too large, up to an error
	// of a quarter of a pixel when the image is rendered at 512 pixels
	for _, max_error := range []float64{size / 4096, size / 2048} {
		if ans, err = serialize_layers(layers, vb, max_error); err != nil {
			return "", err
		}
		if len(ans) <= max_payload_size {
			return ans, nil
		}
	}
	return "", too_complex("payload too large: %d bytes", len(ans))
}
