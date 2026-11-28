// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package glyphs

import (
	"fmt"
	"math"
)

var _ = fmt.Print

type point struct{ x, y float64 }

// matrix is an affine matrix as SVG's matrix(a b c d e f):
// x' = a*x + c*y + e, y' = b*x + d*y + f
type matrix struct{ a, b, c, d, e, f float64 }

var identity = matrix{a: 1, d: 1}

func (m matrix) is_identity() bool { return m == identity }

func (m matrix) apply(p point) point {
	return point{m.a*p.x + m.c*p.y + m.e, m.b*p.x + m.d*p.y + m.f}
}

// then returns the matrix that applies m first and then o
func (m matrix) then(o matrix) matrix {
	return matrix{
		a: o.a*m.a + o.c*m.b,
		b: o.b*m.a + o.d*m.b,
		c: o.a*m.c + o.c*m.d,
		d: o.b*m.c + o.d*m.d,
		e: o.a*m.e + o.c*m.f + o.e,
		f: o.b*m.e + o.d*m.f + o.f,
	}
}

// singular_values returns the smallest and largest factors by which the
// matrix scales lengths
func (m matrix) singular_values() (smallest, largest float64) {
	t := m.a*m.a + m.b*m.b + m.c*m.c + m.d*m.d
	det := m.a*m.d - m.b*m.c
	disc := math.Sqrt(math.Max(0, t*t-4*det*det))
	largest = math.Sqrt(math.Max(0, (t+disc)/2))
	if largest > 0 {
		smallest = math.Abs(det) / largest
	}
	return
}

func (m matrix) invert() (ans matrix, ok bool) {
	det := m.a*m.d - m.b*m.c
	if det == 0 || math.IsNaN(det) || math.IsInf(det, 0) {
		return ans, false
	}
	id := 1 / det
	ans.a, ans.b, ans.c, ans.d = m.d*id, -m.b*id, -m.c*id, m.a*id
	ans.e = -(ans.a*m.e + ans.c*m.f)
	ans.f = -(ans.b*m.e + ans.d*m.f)
	return ans, true
}

// is_axis_aligned returns true if the matrix maps axis aligned rectangles to
// axis aligned rectangles
func (m matrix) is_axis_aligned() bool { return (m.b == 0 && m.c == 0) || (m.a == 0 && m.d == 0) }

type rect struct{ x0, y0, x1, y1 float64 }

func empty_rect() rect { return rect{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)} }

func (r rect) is_empty() bool { return !(r.x0 <= r.x1 && r.y0 <= r.y1) }
func (r rect) width() float64 { return r.x1 - r.x0 }
func (r rect) height() float64 {
	return r.y1 - r.y0
}

func (r *rect) add(p point) {
	r.x0, r.y0 = math.Min(r.x0, p.x), math.Min(r.y0, p.y)
	r.x1, r.y1 = math.Max(r.x1, p.x), math.Max(r.y1, p.y)
}

func (r rect) union(o rect) rect {
	if r.is_empty() {
		return o
	}
	if o.is_empty() {
		return r
	}
	return rect{math.Min(r.x0, o.x0), math.Min(r.y0, o.y0), math.Max(r.x1, o.x1), math.Max(r.y1, o.y1)}
}

// overlaps returns true if the interiors of the rectangles intersect
func (r rect) overlaps(o rect) bool {
	return !r.is_empty() && !o.is_empty() && r.x0 < o.x1 && o.x0 < r.x1 && r.y0 < o.y1 && o.y0 < r.y1
}

func (r rect) contains(o rect) bool {
	return o.is_empty() || (r.x0 <= o.x0 && r.y0 <= o.y0 && o.x1 <= r.x1 && o.y1 <= r.y1)
}

func (r rect) outset(by float64) rect {
	if r.is_empty() {
		return r
	}
	return rect{r.x0 - by, r.y0 - by, r.x1 + by, r.y1 + by}
}

// transformed returns the bounding box of the rectangle transformed by m
func (r rect) transformed(m matrix) (ans rect) {
	ans = empty_rect()
	if r.is_empty() {
		return
	}
	for _, p := range [4]point{{r.x0, r.y0}, {r.x1, r.y0}, {r.x0, r.y1}, {r.x1, r.y1}} {
		ans.add(m.apply(p))
	}
	return
}

type verb uint8

const (
	verb_move verb = iota
	verb_line
	verb_quad
	verb_cubic
	verb_close
)

func (v verb) num_points() int {
	switch v {
	case verb_move, verb_line:
		return 1
	case verb_quad:
		return 2
	case verb_cubic:
		return 3
	}
	return 0
}

// path is a sequence of subpaths in absolute coordinates. Every subpath
// starts with a move.
type path struct {
	verbs []verb
	pts   []point
}

func (p *path) is_empty() bool { return len(p.verbs) == 0 }

func (p *path) move_to(pt point) {
	p.verbs = append(p.verbs, verb_move)
	p.pts = append(p.pts, pt)
}

func (p *path) line_to(pt point) {
	p.verbs = append(p.verbs, verb_line)
	p.pts = append(p.pts, pt)
}

func (p *path) quad_to(c, pt point) {
	p.verbs = append(p.verbs, verb_quad)
	p.pts = append(p.pts, c, pt)
}

func (p *path) cubic_to(c1, c2, pt point) {
	p.verbs = append(p.verbs, verb_cubic)
	p.pts = append(p.pts, c1, c2, pt)
}

func (p *path) close() { p.verbs = append(p.verbs, verb_close) }

func (p *path) append_path(o *path) {
	p.verbs = append(p.verbs, o.verbs...)
	p.pts = append(p.pts, o.pts...)
}

func (p *path) transformed(m matrix) *path {
	ans := &path{verbs: p.verbs, pts: make([]point, len(p.pts))}
	for i, pt := range p.pts {
		ans.pts[i] = m.apply(pt)
	}
	return ans
}

// for_each_segment calls f with the start point and the points of every verb
func (p *path) for_each_segment(f func(v verb, start point, pts []point)) {
	var cur, subpath_start point
	i := 0
	for _, v := range p.verbs {
		n := v.num_points()
		pts := p.pts[i : i+n]
		i += n
		f(v, cur, pts)
		switch v {
		case verb_move:
			cur, subpath_start = pts[0], pts[0]
		case verb_close:
			cur = subpath_start
		default:
			cur = pts[n-1]
		}
	}
}

// quad_extrema returns the parameters in (0, 1) at which the quadratic Bézier
// with the specified coordinates has an extremum
func quad_extrema(p0, p1, p2 float64) (ans []float64) {
	den := p0 - 2*p1 + p2
	if den != 0 {
		if t := (p0 - p1) / den; t > 0 && t < 1 {
			ans = append(ans, t)
		}
	}
	return
}

// cubic_extrema returns the parameters in (0, 1) at which the cubic Bézier
// with the specified coordinates has an extremum
func cubic_extrema(p0, p1, p2, p3 float64) (ans []float64) {
	// The derivative is a quadratic a*t^2 + b*t + c
	a := 3 * (-p0 + 3*p1 - 3*p2 + p3)
	b := 6 * (p0 - 2*p1 + p2)
	c := 3 * (p1 - p0)
	add := func(t float64) {
		if t > 0 && t < 1 {
			ans = append(ans, t)
		}
	}
	if math.Abs(a) < 1e-12 {
		if b != 0 {
			add(-c / b)
		}
		return
	}
	disc := b*b - 4*a*c
	if disc < 0 {
		return
	}
	sq := math.Sqrt(disc)
	add((-b + sq) / (2 * a))
	add((-b - sq) / (2 * a))
	return
}

func quad_at(p0, p1, p2 point, t float64) point {
	mt := 1 - t
	return point{mt*mt*p0.x + 2*mt*t*p1.x + t*t*p2.x, mt*mt*p0.y + 2*mt*t*p1.y + t*t*p2.y}
}

func cubic_at(p0, p1, p2, p3 point, t float64) point {
	mt := 1 - t
	a, b, c, d := mt*mt*mt, 3*mt*mt*t, 3*mt*t*t, t*t*t
	return point{a*p0.x + b*p1.x + c*p2.x + d*p3.x, a*p0.y + b*p1.y + c*p2.y + d*p3.y}
}

// bbox returns the exact bounding box of the geometry of the path, as
// defined by SVG, ignoring control points
func (p *path) bbox() rect {
	ans := empty_rect()
	p.for_each_segment(func(v verb, start point, pts []point) {
		switch v {
		case verb_move, verb_line:
			ans.add(pts[0])
		case verb_quad:
			ans.add(pts[1])
			for _, t := range append(quad_extrema(start.x, pts[0].x, pts[1].x), quad_extrema(start.y, pts[0].y, pts[1].y)...) {
				ans.add(quad_at(start, pts[0], pts[1], t))
			}
		case verb_cubic:
			ans.add(pts[2])
			for _, t := range append(cubic_extrema(start.x, pts[0].x, pts[1].x, pts[2].x), cubic_extrema(start.y, pts[0].y, pts[1].y, pts[2].y)...) {
				ans.add(cubic_at(start, pts[0], pts[1], pts[2], t))
			}
		}
	})
	return ans
}

// hull_bbox returns the bounding box of all points including control
// points, which contains the geometry even after it is transformed
func (p *path) hull_bbox() rect {
	ans := empty_rect()
	for _, pt := range p.pts {
		ans.add(pt)
	}
	return ans
}

// as_axis_aligned_rect returns the rectangle if the path consists of a single
// subpath that is an axis aligned rectangle
func (p *path) as_axis_aligned_rect() (ans rect, ok bool) {
	var corners []point
	closed := false
	for i, v := range p.verbs {
		switch v {
		case verb_move:
			if i != 0 {
				return
			}
			corners = append(corners, p.pts[0])
		case verb_line:
			if closed {
				return
			}
			corners = append(corners, p.pts[len(corners)])
		case verb_close:
			closed = true
		default:
			return
		}
	}
	if len(corners) == 5 && corners[4] == corners[0] {
		corners = corners[:4]
	}
	if len(corners) != 4 {
		return
	}
	for i := range 4 {
		a, b := corners[i], corners[(i+1)%4]
		if a.x != b.x && a.y != b.y {
			return
		}
	}
	ans = empty_rect()
	for _, c := range corners {
		ans.add(c)
	}
	// Each corner must be a corner of the bounding box
	for _, c := range corners {
		if (c.x != ans.x0 && c.x != ans.x1) || (c.y != ans.y0 && c.y != ans.y1) {
			return ans, false
		}
	}
	return ans, ans.width() > 0 && ans.height() > 0
}

// arc_to adds an elliptical arc as cubic Béziers, following the
// implementation notes of SVG 2
func (p *path) arc_to(start point, rx, ry, rotation_degrees float64, large_arc, sweep bool, end point) {
	if start == end {
		return
	}
	rx, ry = math.Abs(rx), math.Abs(ry)
	if rx == 0 || ry == 0 {
		p.line_to(end)
		return
	}
	phi := rotation_degrees * math.Pi / 180
	cos_phi, sin_phi := math.Cos(phi), math.Sin(phi)
	dx2, dy2 := (start.x-end.x)/2, (start.y-end.y)/2
	x1p, y1p := cos_phi*dx2+sin_phi*dy2, -sin_phi*dx2+cos_phi*dy2
	if lambda := (x1p*x1p)/(rx*rx) + (y1p*y1p)/(ry*ry); lambda > 1 {
		sl := math.Sqrt(lambda)
		rx *= sl
		ry *= sl
	}
	rx2, ry2 := rx*rx, ry*ry
	num := rx2*ry2 - rx2*y1p*y1p - ry2*x1p*x1p
	den := rx2*y1p*y1p + ry2*x1p*x1p
	coef := 0.0
	if den > 0 {
		coef = math.Sqrt(math.Max(0, num/den))
	}
	if large_arc == sweep {
		coef = -coef
	}
	cxp, cyp := coef*rx*y1p/ry, -coef*ry*x1p/rx
	cx := cos_phi*cxp - sin_phi*cyp + (start.x+end.x)/2
	cy := sin_phi*cxp + cos_phi*cyp + (start.y+end.y)/2
	ux, uy := (x1p-cxp)/rx, (y1p-cyp)/ry
	vx, vy := (-x1p-cxp)/rx, (-y1p-cyp)/ry
	theta1 := math.Atan2(uy, ux)
	dtheta := math.Atan2(ux*vy-uy*vx, ux*vx+uy*vy)
	if !sweep && dtheta > 0 {
		dtheta -= 2 * math.Pi
	} else if sweep && dtheta < 0 {
		dtheta += 2 * math.Pi
	}
	n := int(math.Ceil(math.Abs(dtheta)/(math.Pi/2) - 1e-9))
	n = max(1, min(4, n))
	seg := dtheta / float64(n)
	k := 4. / 3. * math.Tan(seg/4)
	at := func(t float64) point {
		return point{cx + rx*math.Cos(t)*cos_phi - ry*math.Sin(t)*sin_phi, cy + rx*math.Cos(t)*sin_phi + ry*math.Sin(t)*cos_phi}
	}
	deriv := func(t float64) point {
		return point{-rx*math.Sin(t)*cos_phi - ry*math.Cos(t)*sin_phi, -rx*math.Sin(t)*sin_phi + ry*math.Cos(t)*cos_phi}
	}
	for i := range n {
		t1 := theta1 + float64(i)*seg
		t2 := t1 + seg
		p1 := start
		if i > 0 {
			p1 = at(t1)
		}
		p2 := end
		if i < n-1 {
			p2 = at(t2)
		}
		d1, d2 := deriv(t1), deriv(t2)
		p.cubic_to(point{p1.x + k*d1.x, p1.y + k*d1.y}, point{p2.x - k*d2.x, p2.y - k*d2.y}, p2)
	}
}

// The control point distance for approximating a quarter circle with a cubic
const kappa = 0.5522847498307936

// add_ellipse adds a closed ellipse made of four cubics
func (p *path) add_ellipse(cx, cy, rx, ry float64) {
	kx, ky := rx*kappa, ry*kappa
	p.move_to(point{cx + rx, cy})
	p.cubic_to(point{cx + rx, cy + ky}, point{cx + kx, cy + ry}, point{cx, cy + ry})
	p.cubic_to(point{cx - kx, cy + ry}, point{cx - rx, cy + ky}, point{cx - rx, cy})
	p.cubic_to(point{cx - rx, cy - ky}, point{cx - kx, cy - ry}, point{cx, cy - ry})
	p.cubic_to(point{cx + kx, cy - ry}, point{cx + rx, cy - ky}, point{cx + rx, cy})
	p.close()
}

// add_rect adds a closed, possibly rounded, rectangle drawn clockwise
// starting at the top left, as specified by SVG
func (p *path) add_rect(x, y, w, h, rx, ry float64) {
	if rx <= 0 || ry <= 0 {
		p.move_to(point{x, y})
		p.line_to(point{x + w, y})
		p.line_to(point{x + w, y + h})
		p.line_to(point{x, y + h})
		p.close()
		return
	}
	kx, ky := rx*kappa, ry*kappa
	p.move_to(point{x + rx, y})
	p.line_to(point{x + w - rx, y})
	p.cubic_to(point{x + w - rx + kx, y}, point{x + w, y + ry - ky}, point{x + w, y + ry})
	p.line_to(point{x + w, y + h - ry})
	p.cubic_to(point{x + w, y + h - ry + ky}, point{x + w - rx + kx, y + h}, point{x + w - rx, y + h})
	p.line_to(point{x + rx, y + h})
	p.cubic_to(point{x + rx - kx, y + h}, point{x, y + h - ry + ky}, point{x, y + h - ry})
	p.line_to(point{x, y + ry})
	p.cubic_to(point{x, y + ry - ky}, point{x + rx - kx, y}, point{x + rx, y})
	p.close()
}

// SVG path data parsing {{{

type path_data_parser struct {
	s   string
	pos int
}

func is_wsp(ch byte) bool { return ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\f' }

func (p *path_data_parser) skip_wsp() {
	for p.pos < len(p.s) && is_wsp(p.s[p.pos]) {
		p.pos++
	}
}

// skip_comma_wsp skips whitespace with at most one comma
func (p *path_data_parser) skip_comma_wsp() {
	p.skip_wsp()
	if p.pos < len(p.s) && p.s[p.pos] == ',' {
		p.pos++
		p.skip_wsp()
	}
}

func is_digit(ch byte) bool { return '0' <= ch && ch <= '9' }

// scan_number returns the end of the number starting at pos in s, or -1 if
// there is no number there. Uses the SVG grammar for numbers.
func scan_number(s string, pos int) int {
	i := pos
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := 0
	for i < len(s) && is_digit(s[i]) {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		j := i + 1
		frac := 0
		for j < len(s) && is_digit(s[j]) {
			j++
			frac++
		}
		if digits > 0 || frac > 0 {
			i = j
			digits += frac
		}
	}
	if digits == 0 {
		return -1
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		k := j
		for k < len(s) && is_digit(s[k]) {
			k++
		}
		if k > j {
			i = k
		}
	}
	return i
}

func (p *path_data_parser) number() (float64, bool) {
	end := scan_number(p.s, p.pos)
	if end < 0 {
		return 0, false
	}
	v, err := parse_float(p.s[p.pos:end])
	if err != nil {
		return 0, false
	}
	p.pos = end
	return v, true
}

func (p *path_data_parser) flag() (bool, bool) {
	if p.pos < len(p.s) && (p.s[p.pos] == '0' || p.s[p.pos] == '1') {
		p.pos++
		return p.s[p.pos-1] == '1', true
	}
	return false, false
}

func (p *path_data_parser) at_number() bool {
	if p.pos >= len(p.s) {
		return false
	}
	ch := p.s[p.pos]
	return is_digit(ch) || ch == '+' || ch == '-' || ch == '.'
}

// parse_path_data parses SVG path data. As specified by SVG, on error the
// path up to the error is returned, err describes the error.
func parse_path_data(d string) (ans *path, err error) {
	ans = &path{}
	p := path_data_parser{s: d}
	var cur, subpath_start, last_ctrl point
	var prev_cmd byte
	need_move := false
	ensure_start := func() {
		// Drawing after a close starts a new subpath at the start of the previous one
		if need_move {
			ans.move_to(cur)
			need_move = false
		}
	}
	p.skip_wsp()
	if p.pos >= len(p.s) {
		return
	}
	if p.s[p.pos]|0x20 != 'm' {
		return ans, fmt.Errorf("path data does not start with a moveto")
	}
	var args [7]float64
	for {
		p.skip_wsp()
		if p.pos >= len(p.s) {
			return
		}
		cmd := p.s[p.pos]
		nargs := 0
		switch cmd | 0x20 {
		case 'm', 'l', 't':
			nargs = 2
		case 'h', 'v':
			nargs = 1
		case 'c':
			nargs = 6
		case 's', 'q':
			nargs = 4
		case 'a':
			nargs = 7
		case 'z':
			nargs = 0
		default:
			return ans, fmt.Errorf("invalid path command: %c", cmd)
		}
		p.pos++
		relative := cmd >= 'a'
		first := true
		for {
			if nargs > 0 {
				p.skip_wsp()
				for i := range nargs {
					if i > 0 {
						p.skip_comma_wsp()
					}
					var ok bool
					if (cmd|0x20) == 'a' && (i == 3 || i == 4) {
						var f bool
						if f, ok = p.flag(); f {
							args[i] = 1
						} else {
							args[i] = 0
						}
					} else {
						args[i], ok = p.number()
					}
					if !ok {
						return ans, fmt.Errorf("invalid or missing number in path data at: %d", p.pos)
					}
				}
			}
			ox, oy := 0., 0.
			if relative {
				ox, oy = cur.x, cur.y
			}
			effective := cmd | 0x20
			if effective == 'm' && !first {
				effective = 'l'
			}
			pc := prev_cmd | 0x20
			switch effective {
			case 'm':
				cur = point{args[0] + ox, args[1] + oy}
				subpath_start = cur
				ans.move_to(cur)
				need_move = false
			case 'l':
				ensure_start()
				cur = point{args[0] + ox, args[1] + oy}
				ans.line_to(cur)
			case 'h':
				ensure_start()
				cur = point{args[0] + ox, cur.y}
				ans.line_to(cur)
			case 'v':
				ensure_start()
				cur = point{cur.x, args[0] + oy}
				ans.line_to(cur)
			case 'c':
				ensure_start()
				last_ctrl = point{args[2] + ox, args[3] + oy}
				end := point{args[4] + ox, args[5] + oy}
				ans.cubic_to(point{args[0] + ox, args[1] + oy}, last_ctrl, end)
				cur = end
			case 's':
				ensure_start()
				c1 := cur
				if pc == 'c' || pc == 's' {
					c1 = point{2*cur.x - last_ctrl.x, 2*cur.y - last_ctrl.y}
				}
				last_ctrl = point{args[0] + ox, args[1] + oy}
				end := point{args[2] + ox, args[3] + oy}
				ans.cubic_to(c1, last_ctrl, end)
				cur = end
			case 'q':
				ensure_start()
				last_ctrl = point{args[0] + ox, args[1] + oy}
				end := point{args[2] + ox, args[3] + oy}
				ans.quad_to(last_ctrl, end)
				cur = end
			case 't':
				ensure_start()
				c := cur
				if pc == 'q' || pc == 't' {
					c = point{2*cur.x - last_ctrl.x, 2*cur.y - last_ctrl.y}
				}
				last_ctrl = c
				end := point{args[0] + ox, args[1] + oy}
				ans.quad_to(c, end)
				cur = end
			case 'a':
				ensure_start()
				end := point{args[5] + ox, args[6] + oy}
				ans.arc_to(cur, args[0], args[1], args[2], args[3] != 0, args[4] != 0, end)
				cur = end
			case 'z':
				if !need_move {
					ans.close()
				}
				cur = subpath_start
				need_move = true
			}
			prev_cmd = cmd
			first = false
			if nargs == 0 {
				break
			}
			before := p.pos
			p.skip_comma_wsp()
			if !p.at_number() {
				p.pos = before
				break
			}
		}
	}
}

// }}}
