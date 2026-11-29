// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package glyphs

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

var _ = fmt.Print

// ErrUnsupported is wrapped by errors for SVG features that cannot be
// represented exactly in the vg format
var ErrUnsupported = errors.New("unsupported SVG feature")

// ErrTooComplex is wrapped by errors for images that exceed the limits of
// the glyph protocol
var ErrTooComplex = errors.New("too complex for the glyph protocol")

func unsupported(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnsupported}, args...)...)
}

func too_complex(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrTooComplex}, args...)...)
}

// Computed style {{{

type style struct {
	// inherited
	fill, stroke                 string
	fill_opacity, stroke_opacity float64
	fill_rule, clip_rule         string
	stroke_width                 string
	linecap, linejoin            string
	miterlimit                   float64
	dasharray                    string
	color                        rgba
	visible                      bool
	stroke_first                 bool
	has_markers                  bool
	// not inherited
	opacity                 float64
	clip_path, mask, filter string
	display_none            bool
	non_scaling_stroke      bool
	blend_mode              string
	stop_color              string
	stop_opacity            float64
}

func initial_style() *style {
	return &style{
		fill: "black", stroke: "none", fill_opacity: 1, stroke_opacity: 1, fill_rule: "nonzero", clip_rule: "nonzero",
		stroke_width: "1", linecap: "butt", linejoin: "miter", miterlimit: 4, dasharray: "none",
		// The initial color is the foreground color of the terminal, so
		// that symbolic icons using currentColor follow it
		color: rgba{is_fg: true, a: 1}, visible: true,
		opacity: 1, stop_color: "black", stop_opacity: 1,
	}
}

func parse_opacity(s string) (float64, error) {
	v, err := parse_fraction(s)
	return clamp01(v), err
}

// compute returns the computed style of n given the computed style of its parent
func compute_style(n *node, parent *style) (*style, error) {
	ans := *parent
	// reset the properties that are not inherited
	ans.opacity, ans.clip_path, ans.mask, ans.filter, ans.display_none = 1, "", "", "", false
	ans.non_scaling_stroke, ans.blend_mode, ans.stop_color, ans.stop_opacity = false, "", "black", 1
	inherited := map[string]bool{}
	for name, val := range n.specified {
		if val == "inherit" {
			inherited[name] = true
		}
	}
	// Properties whose value is inherit take the value of the parent
	get := func(name string) (string, bool) {
		v, ok := n.specified[name]
		if !ok || inherited[name] {
			return "", false
		}
		return v, true
	}
	var err error
	num := func(name string, dest *float64, parse func(string) (float64, error)) {
		if v, ok := get(name); ok && err == nil {
			// Invalid values are ignored, as specified by CSS
			if x, perr := parse(v); perr == nil {
				*dest = x
			}
		}
	}
	str := func(name string, dest *string, allowed ...string) {
		if v, ok := get(name); ok && err == nil {
			v = strings.ToLower(v)
			if len(allowed) > 0 {
				for _, a := range allowed {
					if a == v {
						*dest = v
						return
					}
				}
				err = unsupported("value for %s: %s", name, v)
				return
			}
			*dest = v
		}
	}
	// color first as other properties use it
	if v, ok := get("color"); ok {
		if ans.color, err = parse_color(v, parent.color); err != nil {
			return nil, err
		}
	}
	// Invalid paints are ignored, as specified by CSS
	if v, ok := get("fill"); ok && is_valid_paint(v) {
		ans.fill = v
	}
	if v, ok := get("stroke"); ok && is_valid_paint(v) {
		ans.stroke = v
	}
	num("fill-opacity", &ans.fill_opacity, parse_opacity)
	num("stroke-opacity", &ans.stroke_opacity, parse_opacity)
	num("opacity", &ans.opacity, parse_opacity)
	num("stop-opacity", &ans.stop_opacity, parse_opacity)
	num("stroke-miterlimit", &ans.miterlimit, func(s string) (float64, error) {
		v, err := parse_number(s)
		if err == nil && v < 1 {
			err = fmt.Errorf("stroke-miterlimit less than one: %v", v)
		}
		return v, err
	})
	str("fill-rule", &ans.fill_rule, "nonzero", "evenodd")
	str("clip-rule", &ans.clip_rule, "nonzero", "evenodd")
	str("stroke-linecap", &ans.linecap, "butt", "round", "square")
	str("stroke-linejoin", &ans.linejoin, "miter", "round", "bevel", "miter-clip", "arcs")
	if v, ok := get("stroke-width"); ok {
		ans.stroke_width = v
	}
	if v, ok := get("stroke-dasharray"); ok {
		ans.dasharray = v
	}
	if v, ok := get("stop-color"); ok {
		ans.stop_color = v
	}
	if v, ok := get("visibility"); ok {
		ans.visible = v != "hidden" && v != "collapse"
	}
	if v, ok := get("display"); ok {
		ans.display_none = v == "none"
	}
	for _, name := range [...]string{"clip-path", "mask", "filter"} {
		if v, ok := get(name); ok {
			if v == "none" {
				v = ""
			}
			switch name {
			case "clip-path":
				ans.clip_path = v
			case "mask":
				ans.mask = v
			case "filter":
				ans.filter = v
			}
		}
	}
	for _, name := range [...]string{"marker-start", "marker-mid", "marker-end", "marker"} {
		if v, ok := get(name); ok {
			ans.has_markers = v != "none" && v != ""
		}
	}
	if v, ok := get("vector-effect"); ok {
		ans.non_scaling_stroke = v == "non-scaling-stroke"
	}
	if v, ok := get("mix-blend-mode"); ok && v != "normal" {
		ans.blend_mode = v
	}
	if v, ok := get("paint-order"); ok {
		f := strings.Fields(v)
		// The default is fill stroke markers, only the relative order of
		// fill and stroke matters
		ans.stroke_first = false
		if len(f) > 0 && f[0] == "stroke" {
			ans.stroke_first = true
		} else if len(f) > 0 && f[0] == "markers" && (len(f) < 2 || f[1] == "stroke") {
			ans.stroke_first = true
		}
	}
	if _, ok := get("transform"); ok {
		return nil, unsupported("CSS transform property")
	}
	return &ans, err
}

func is_valid_paint(v string) bool {
	v = strings.TrimSpace(v)
	if v == "none" || strings.HasPrefix(v, "context-") {
		return true
	}
	if _, fallback, ok := parse_url(v); ok {
		return fallback == "" || is_valid_paint(fallback)
	}
	_, err := parse_color(v, rgba{})
	// Unsupported colors are valid, so that they are reported
	return err == nil || errors.Is(err, ErrUnsupported)
}

// style_of computes the style of n with inheritance along its ancestors in
// the document, used for elements that are not rendered directly, such as
// gradient stops and clip paths
func (c *converter) style_of(n *node) (*style, error) {
	if s, ok := c.style_cache[n]; ok {
		return s, nil
	}
	parent := initial_style()
	if n.parent != nil {
		var err error
		if parent, err = c.style_of(n.parent); err != nil {
			return nil, err
		}
	}
	s, err := compute_style(n, parent)
	if err == nil {
		c.style_cache[n] = s
	}
	return s, err
}

// }}}

// Paints {{{

type paint_kind int

const (
	paint_none paint_kind = iota
	paint_solid
	paint_linear
	paint_radial
)

type stop struct {
	offset float64
	color  rgba
}

type paint struct {
	kind  paint_kind
	color rgba
	// x1 y1 x2 y2 for linear and fx fy fr cx cy r for radial gradients
	params     []float64
	spread     string
	has_matrix bool
	// maps gradient space to the coordinates of the layer
	matrix matrix
	stops  []stop
}

func (p paint) with_opacity(o float64) paint {
	if o == 1 {
		return p
	}
	if p.kind == paint_solid {
		p.color.a *= o
	} else {
		stops := make([]stop, len(p.stops))
		for i, s := range p.stops {
			s.color.a *= o
			stops[i] = s
		}
		p.stops = stops
	}
	return p
}

func (p paint) is_opaque() bool {
	return p.kind == paint_solid && p.color.a >= 1
}

func (p paint) is_invisible() bool {
	switch p.kind {
	case paint_none:
		return true
	case paint_solid:
		return p.color.a <= 0
	}
	for _, s := range p.stops {
		if s.color.a > 0 {
			return false
		}
	}
	return true
}

// gradient_attr returns the value of an attribute of a gradient, following
// the chain of gradients referenced by href
func (c *converter) gradient_chain(n *node) (chain []*node) {
	seen := map[*node]bool{}
	for n != nil && !seen[n] && len(chain) < 32 {
		seen[n] = true
		chain = append(chain, n)
		id, found := strings.CutPrefix(strings.TrimSpace(n.href()), "#")
		if !found {
			break
		}
		next := c.ids[id]
		if next == nil || (next.tag != "linearGradient" && next.tag != "radialGradient") {
			break
		}
		n = next
	}
	return
}

func chain_attr(chain []*node, name string) (string, bool) {
	for _, n := range chain {
		if v, ok := n.attr(name); ok {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

func (c *converter) gradient_stops(chain []*node) (ans []stop, err error) {
	for _, n := range chain {
		has_stops := false
		for _, child := range n.children {
			if child.tag != "stop" {
				continue
			}
			has_stops = true
			st, err := c.style_of(child)
			if err != nil {
				return nil, err
			}
			offset := 0.
			if v, ok := child.attr("offset"); ok {
				if offset, err = parse_fraction(v); err != nil {
					return nil, fmt.Errorf("invalid gradient stop offset: %w", err)
				}
			}
			offset = clamp01(offset)
			if len(ans) > 0 {
				offset = math.Max(offset, ans[len(ans)-1].offset)
			}
			col, err := parse_color(st.stop_color, st.color)
			if err != nil {
				return nil, err
			}
			col.a *= st.stop_opacity
			ans = append(ans, stop{offset, col})
		}
		if has_stops {
			break
		}
	}
	return
}

// gradient resolves a gradient for an element whose geometry has the
// specified bounding box
func (c *converter) gradient(n *node, bbox rect) (ans paint, err error) {
	chain := c.gradient_chain(n)
	stops, err := c.gradient_stops(chain)
	if err != nil {
		return
	}
	switch len(stops) {
	case 0:
		return paint{kind: paint_none}, nil
	case 1:
		return paint{kind: paint_solid, color: stops[0].color}, nil
	}
	if len(stops) > max_stops {
		return ans, too_complex("gradient has %d stops", len(stops))
	}
	ans.stops = stops
	units, _ := chain_attr(chain, "gradientUnits")
	obb := units != "userSpaceOnUse"
	if obb && (bbox.is_empty() || bbox.width() <= 0 || bbox.height() <= 0) {
		// SVG specifies that such elements are not painted
		return paint{kind: paint_none}, nil
	}
	val := func(name, def string, axis length_axis) (float64, error) {
		v, ok := chain_attr(chain, name)
		if !ok {
			v = def
		}
		if obb {
			return parse_fraction(v)
		}
		return parse_length(v, c.viewport, axis)
	}
	type param struct {
		name, def string
		axis      length_axis
	}
	var params []param
	if n.tag == "linearGradient" {
		ans.kind = paint_linear
		params = []param{{"x1", "0%", axis_x}, {"y1", "0%", axis_y}, {"x2", "100%", axis_x}, {"y2", "0%", axis_y}}
	} else {
		ans.kind = paint_radial
		cx, _ := chain_attr(chain, "cx")
		cy, _ := chain_attr(chain, "cy")
		params = []param{{"fx", cx, axis_x}, {"fy", cy, axis_y}, {"fr", "0%", axis_other}, {"cx", "50%", axis_x}, {"cy", "50%", axis_y}, {"r", "50%", axis_other}}
		if params[0].def == "" {
			params[0].def = "50%"
		}
		if params[1].def == "" {
			params[1].def = "50%"
		}
	}
	ans.params = make([]float64, len(params))
	for i, p := range params {
		if ans.params[i], err = val(p.name, p.def, p.axis); err != nil {
			return ans, fmt.Errorf("invalid value for gradient attribute %s: %w", p.name, err)
		}
	}
	if ans.kind == paint_radial {
		fx, fy, fr, cx, cy, r := ans.params[0], ans.params[1], ans.params[2], ans.params[3], ans.params[4], ans.params[5]
		if r <= 0 {
			// SVG specifies that the area is painted with the last stop
			return paint{kind: paint_solid, color: stops[len(stops)-1].color}, nil
		}
		if fr < 0 {
			return ans, fmt.Errorf("negative focal radius in radial gradient")
		}
		// As done by librsvg, a focal point outside the circle is moved
		// onto it
		if dx, dy := fx-cx, fy-cy; dx*dx+dy*dy > r*r {
			scale := r / math.Hypot(dx, dy)
			ans.params[0], ans.params[1] = cx+dx*scale, cy+dy*scale
		}
	}
	ans.spread = "pad"
	if v, ok := chain_attr(chain, "spreadMethod"); ok {
		switch v {
		case "pad", "reflect", "repeat":
			ans.spread = v
		default:
			return ans, fmt.Errorf("invalid gradient spreadMethod: %s", v)
		}
	}
	m := identity
	if v, ok := chain_attr(chain, "gradientTransform"); ok {
		if m, err = parse_transform(v); err != nil {
			return
		}
	}
	if obb {
		m = m.then(matrix{a: bbox.width(), d: bbox.height(), e: bbox.x0, f: bbox.y0})
	}
	if !m.is_identity() {
		ans.has_matrix, ans.matrix = true, m
	}
	return ans, nil
}

func (c *converter) resolve_paint(spec string, st *style, bbox rect) (paint, error) {
	spec = strings.TrimSpace(spec)
	if spec == "none" || spec == "" {
		return paint{kind: paint_none}, nil
	}
	if id, fallback, ok := parse_url(spec); ok {
		target := c.ids[id]
		if target == nil {
			if fallback != "" {
				return c.resolve_paint(fallback, st, bbox)
			}
			return paint{kind: paint_none}, nil
		}
		switch target.tag {
		case "linearGradient", "radialGradient":
			return c.gradient(target, bbox)
		case "pattern", "meshgradient", "meshGradient", "solidcolor", "solidColor", "hatch":
			return paint{}, unsupported("%s paint server", target.tag)
		}
		// References to elements that are not paint servers are errors,
		// for which the fallback is used, as done by librsvg
		if fallback != "" {
			return c.resolve_paint(fallback, st, bbox)
		}
		return paint{kind: paint_none}, nil
	}
	if strings.HasPrefix(spec, "context-") || strings.HasPrefix(spec, "icc-color") {
		return paint{}, unsupported("paint: %s", spec)
	}
	col, err := parse_color(spec, st.color)
	if err != nil {
		return paint{}, err
	}
	return paint{kind: paint_solid, color: col}, nil
}

// }}}

// Layers {{{

type layer_kind int

const (
	layer_fill layer_kind = iota
	layer_stroke
	layer_clip
)

type layer struct {
	kind                layer_kind
	rule                string
	stroke_width, miter float64
	linecap, linejoin   string
	paint               paint
	matrix              matrix
	path                *path
	// Conservative bounds of the parts of the layer in viewBox coordinates.
	// There are multiple parts after merging layers.
	bounds []rect
	// The layers a clip layer applies to
	clipped []*layer
}

func (l *layer) total_bounds() (ans rect) {
	ans = empty_rect()
	for _, b := range l.bounds {
		ans = ans.union(b)
	}
	return
}

// for_each_paint_layer calls f for every layer that is not a clip layer
func for_each_paint_layer(layers []*layer, f func(*layer)) {
	for _, l := range layers {
		if l.kind == layer_clip {
			for_each_paint_layer(l.clipped, f)
		} else {
			f(l)
		}
	}
}

func bounds_of(layers []*layer) (ans rect) {
	ans = empty_rect()
	for_each_paint_layer(layers, func(l *layer) { ans = ans.union(l.total_bounds()) })
	return
}

func any_clips(layers []*layer) bool {
	for _, l := range layers {
		if l.kind == layer_clip {
			return true
		}
	}
	return false
}

// paint_layers_disjoint returns true if no two paint layers overlap
func paint_layers_disjoint(layers []*layer) bool {
	var all []rect
	for_each_paint_layer(layers, func(l *layer) { all = append(all, l.bounds...) })
	for i := range all {
		for j := i + 1; j < len(all); j++ {
			if all[i].overlaps(all[j]) {
				return false
			}
		}
	}
	return true
}

// apply_opacity applies group opacity to the layers. This can be done
// exactly only when the layers do not overlap, as otherwise the overlapping
// parts would be composited with each other before applying opacity.
func apply_opacity(layers []*layer, opacity float64) ([]*layer, error) {
	if opacity >= 1 || len(layers) == 0 {
		return layers, nil
	}
	if opacity <= 0 {
		return nil, nil
	}
	n := 0
	for_each_paint_layer(layers, func(*layer) { n++ })
	if n > 1 && !paint_layers_disjoint(layers) {
		return nil, unsupported("opacity on overlapping content")
	}
	for_each_paint_layer(layers, func(l *layer) { l.paint = l.paint.with_opacity(opacity) })
	return layers, nil
}

// }}}

type converter struct {
	root        *node
	ids         map[string]*node
	viewbox     rect
	viewport    viewport
	style_cache map[*node]*style
	// elements being rendered via use, to detect cycles
	in_use map[*node]bool
}

// Elements that are never rendered directly and contain nothing that is
var non_rendering_elements = map[string]bool{
	"defs": true, "title": true, "desc": true, "metadata": true, "style": true, "script": true,
	"linearGradient": true, "radialGradient": true, "stop": true, "clipPath": true, "mask": true,
	"pattern": true, "filter": true, "marker": true, "symbol": true, "font": true, "font-face": true,
	"glyph": true, "missing-glyph": true, "cursor": true, "view": true, "meshgradient": true,
	"meshGradient": true, "solidcolor": true, "solidColor": true, "hatch": true,
}

var shape_elements = map[string]bool{
	"path": true, "rect": true, "circle": true, "ellipse": true, "line": true, "polyline": true, "polygon": true,
}

func (c *converter) length_attr(n *node, name string, axis length_axis, def float64) (float64, error) {
	v, ok := n.attr(name)
	if !ok || strings.TrimSpace(v) == "" {
		return def, nil
	}
	ans, err := parse_length(v, c.viewport, axis)
	if err != nil {
		return 0, fmt.Errorf("invalid value for the %s attribute of %s: %w", name, n.tag, err)
	}
	return ans, nil
}

// shape_path returns the geometry of a shape element in its user space
func (c *converter) shape_path(n *node) (ans *path, err error) {
	ans = &path{}
	l := func(name string, axis length_axis) float64 {
		if err != nil {
			return 0
		}
		var v float64
		v, err = c.length_attr(n, name, axis, 0)
		return v
	}
	switch n.tag {
	case "path":
		// An error in path data means the path is rendered up to the error
		ans, _ = parse_path_data(n.attrs["d"])
	case "rect":
		x, y, w, h := l("x", axis_x), l("y", axis_y), l("width", axis_x), l("height", axis_y)
		_, has_rx := n.attr("rx")
		_, has_ry := n.attr("ry")
		rx, ry := l("rx", axis_x), l("ry", axis_y)
		if err != nil || w <= 0 || h <= 0 {
			return
		}
		if has_rx && !has_ry {
			ry = rx
		} else if has_ry && !has_rx {
			rx = ry
		}
		rx, ry = math.Min(math.Max(rx, 0), w/2), math.Min(math.Max(ry, 0), h/2)
		ans.add_rect(x, y, w, h, rx, ry)
	case "circle":
		cx, cy, r := l("cx", axis_x), l("cy", axis_y), l("r", axis_other)
		if err == nil && r > 0 {
			ans.add_ellipse(cx, cy, r, r)
		}
	case "ellipse":
		cx, cy := l("cx", axis_x), l("cy", axis_y)
		_, has_rx := n.attr("rx")
		_, has_ry := n.attr("ry")
		rx, ry := l("rx", axis_x), l("ry", axis_y)
		if has_rx && !has_ry {
			ry = rx
		} else if has_ry && !has_rx {
			rx = ry
		}
		if err == nil && rx > 0 && ry > 0 {
			ans.add_ellipse(cx, cy, rx, ry)
		}
	case "line":
		x1, y1, x2, y2 := l("x1", axis_x), l("y1", axis_y), l("x2", axis_x), l("y2", axis_y)
		if err == nil {
			ans.move_to(point{x1, y1})
			ans.line_to(point{x2, y2})
		}
	case "polyline", "polygon":
		// As with path data, the points up to an error are used
		nums, _ := split_numbers(n.attrs["points"])
		for i := 0; i+1 < len(nums); i += 2 {
			if i == 0 {
				ans.move_to(point{nums[0], nums[1]})
			} else {
				ans.line_to(point{nums[i], nums[i+1]})
			}
		}
		if n.tag == "polygon" && !ans.is_empty() {
			ans.close()
		}
	}
	return
}

// stroke_outset returns how far the stroke extends beyond the geometry, in
// the coordinates of the layer
func stroke_outset(width float64, linecap, linejoin string, miter float64) float64 {
	f := 1.
	if linejoin == "miter" {
		f = math.Max(f, miter)
	}
	if linecap == "square" {
		f = math.Max(f, math.Sqrt2)
	}
	return width / 2 * f
}

func (c *converter) render_shape(n *node, st *style, ctm matrix) (ans []*layer, err error) {
	if !st.visible {
		return nil, nil
	}
	p, err := c.shape_path(n)
	if err != nil || p.is_empty() {
		return nil, err
	}
	bbox := p.bbox()
	hull := p.hull_bbox()
	var fill, stroke *layer
	if n.tag != "line" {
		pt, err := c.resolve_paint(st.fill, st, bbox)
		if err != nil {
			return nil, err
		}
		if pt = pt.with_opacity(st.fill_opacity); !pt.is_invisible() {
			fill = &layer{kind: layer_fill, rule: st.fill_rule, paint: pt, matrix: ctm, path: p, bounds: []rect{hull.transformed(ctm)}}
		}
	}
	pt, err := c.resolve_paint(st.stroke, st, bbox)
	if err != nil {
		return nil, err
	}
	if pt = pt.with_opacity(st.stroke_opacity); !pt.is_invisible() {
		width, err := parse_length(st.stroke_width, c.viewport, axis_other)
		if err != nil {
			return nil, fmt.Errorf("invalid stroke-width: %w", err)
		}
		if width > 0 {
			if d := strings.TrimSpace(st.dasharray); d != "none" && d != "" {
				nums, err := split_numbers(d)
				if err != nil {
					return nil, fmt.Errorf("invalid stroke-dasharray: %w", err)
				}
				total := 0.
				for _, x := range nums {
					if x < 0 {
						total = 0
						break
					}
					total += x
				}
				// A dash array with negative values or summing to zero is
				// ignored, as specified by SVG
				if total > 0 {
					return nil, unsupported("stroke-dasharray")
				}
			}
			if st.non_scaling_stroke {
				return nil, unsupported("non-scaling-stroke")
			}
			linejoin := st.linejoin
			switch linejoin {
			case "miter-clip", "arcs":
				return nil, unsupported("stroke-linejoin: %s", linejoin)
			}
			miter := st.miterlimit
			if miter < 1 {
				return nil, fmt.Errorf("invalid stroke-miterlimit: %v", miter)
			}
			stroke = &layer{
				kind: layer_stroke, paint: pt, matrix: ctm, path: p, stroke_width: width, linecap: st.linecap, linejoin: linejoin, miter: miter,
				bounds: []rect{hull.outset(stroke_outset(width, st.linecap, linejoin, miter)).transformed(ctm)},
			}
		}
	}
	if st.has_markers && n.tag != "rect" && n.tag != "circle" && n.tag != "ellipse" {
		return nil, unsupported("markers")
	}
	if st.stroke_first {
		fill, stroke = stroke, fill
	}
	for _, l := range []*layer{fill, stroke} {
		if l != nil {
			ans = append(ans, l)
		}
	}
	return
}

// clip_layer creates the clip layer for the clipPath with the specified id,
// applied to an element whose user space is mapped by ctm and whose
// geometry has the specified bounding box. Returns nil if everything is
// clipped away.
func (c *converter) clip_layer(spec string, ctm matrix, bbox func() (rect, error)) (*layer, error) {
	id, _, ok := parse_url(spec)
	if !ok {
		return nil, unsupported("clip-path: %s", spec)
	}
	cp := c.ids[id]
	if cp == nil || cp.tag != "clipPath" {
		return nil, fmt.Errorf("clip-path does not reference a clipPath: %s", spec)
	}
	cp_style, err := c.style_of(cp)
	if err != nil {
		return nil, err
	}
	if cp_style.clip_path != "" {
		return nil, unsupported("clipPath with a clip-path")
	}
	m := identity
	if v, ok := cp.attr("transform"); ok {
		if m, err = parse_transform(v); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(cp.attrs["clipPathUnits"]) == "objectBoundingBox" {
		b, err := bbox()
		if err != nil {
			return nil, err
		}
		if b.is_empty() || b.width() <= 0 || b.height() <= 0 {
			return nil, nil
		}
		m = m.then(matrix{a: b.width(), d: b.height(), e: b.x0, f: b.y0})
	}
	clip_ctm := m.then(ctm)
	combined := &path{}
	var parts []rect
	rule := ""
	var add_child func(child *node, parent_style *style, extra matrix, depth int) error
	add_child = func(child *node, parent_style *style, extra matrix, depth int) error {
		if non_rendering_elements[child.tag] {
			return nil
		}
		st, err := compute_style(child, parent_style)
		if err != nil {
			return err
		}
		if st.display_none {
			return nil
		}
		if st.clip_path != "" {
			return unsupported("clip-path on a child of a clipPath")
		}
		t := identity
		if v, ok := child.attr("transform"); ok {
			if t, err = parse_transform(v); err != nil {
				return err
			}
		}
		t = t.then(extra)
		switch {
		case shape_elements[child.tag]:
		case child.tag == "use" && depth == 0:
			target, x, y, err := c.use_target(child)
			if err != nil || target == nil {
				return err
			}
			if !shape_elements[target.tag] {
				return unsupported("use of a %s in a clipPath", target.tag)
			}
			return add_child(target, st, matrix{a: 1, d: 1, e: x, f: y}.then(t), depth+1)
		case child.tag == "text":
			if child.has_text() {
				return unsupported("text")
			}
			return nil
		default:
			return unsupported("%s in a clipPath", child.tag)
		}
		if !st.visible {
			return nil
		}
		p, err := c.shape_path(child)
		if err != nil || p.is_empty() {
			return err
		}
		if rule != "" && rule != st.clip_rule {
			return unsupported("clipPath with children with different clip-rules")
		}
		rule = st.clip_rule
		p = p.transformed(t)
		parts = append(parts, p.hull_bbox())
		combined.append_path(p)
		return nil
	}
	for _, child := range cp.children {
		if err := add_child(child, cp_style, identity, 0); err != nil {
			return nil, err
		}
	}
	if combined.is_empty() {
		return nil, nil
	}
	// The union of the children is the clip, which is the same as the
	// combined path only when they do not overlap
	for i := range parts {
		for j := i + 1; j < len(parts); j++ {
			if parts[i].overlaps(parts[j]) {
				return nil, unsupported("clipPath with overlapping children")
			}
		}
	}
	return &layer{kind: layer_clip, rule: rule, matrix: clip_ctm, path: combined, bounds: []rect{combined.hull_bbox().transformed(clip_ctm)}}, nil
}

func (c *converter) apply_clip(layers []*layer, spec string, ctm matrix, bbox func() (rect, error)) ([]*layer, error) {
	if len(layers) == 0 {
		return nil, nil
	}
	clip, err := c.clip_layer(spec, ctm, bbox)
	if err != nil || clip == nil {
		return nil, err
	}
	content := bounds_of(layers)
	clip_bounds := clip.total_bounds()
	if !clip_bounds.overlaps(content) {
		return nil, nil
	}
	// A rectangular clip that contains all the content does nothing
	if clip.matrix.is_axis_aligned() {
		if r, ok := clip.path.as_axis_aligned_rect(); ok && r.transformed(clip.matrix).contains(content) {
			return layers, nil
		}
	}
	if any_clips(layers) {
		return nil, unsupported("nested clip paths")
	}
	clip.clipped = layers
	return []*layer{clip}, nil
}

// references returns true if spec is a URL referencing an element with the
// specified tag. Values that are not URLs return unsupported_other.
func (c *converter) references(spec, tag string, unsupported_other bool) bool {
	id, _, ok := parse_url(spec)
	if !ok {
		return unsupported_other
	}
	target := c.ids[id]
	return target != nil && target.tag == tag
}

func (c *converter) use_target(n *node) (target *node, x, y float64, err error) {
	id, found := strings.CutPrefix(strings.TrimSpace(n.href()), "#")
	if !found {
		return nil, 0, 0, unsupported("use of an external resource")
	}
	if target = c.ids[id]; target == nil {
		return nil, 0, 0, nil
	}
	if x, err = c.length_attr(n, "x", axis_x, 0); err == nil {
		y, err = c.length_attr(n, "y", axis_y, 0)
	}
	return
}

// render returns the layers for an element and its descendants
func (c *converter) render(n *node, parent_style *style, parent_ctm matrix) (ans []*layer, err error) {
	if non_rendering_elements[n.tag] {
		return nil, nil
	}
	st, err := compute_style(n, parent_style)
	if err != nil || st.display_none {
		return nil, err
	}
	ctm := parent_ctm
	if v, ok := n.attr("transform"); ok {
		t, err := parse_transform(v)
		if err != nil {
			return nil, err
		}
		ctm = t.then(parent_ctm)
	}
	var bbox func() (rect, error)
	switch {
	case shape_elements[n.tag]:
		if ans, err = c.render_shape(n, st, ctm); err != nil {
			return nil, err
		}
		bbox = func() (rect, error) {
			p, err := c.shape_path(n)
			if err != nil {
				return rect{}, err
			}
			return p.bbox(), nil
		}
	case n.tag == "g" || n.tag == "a" || (n.tag == "svg" && n == c.root):
		for _, child := range n.children {
			layers, err := c.render(child, st, ctm)
			if err != nil {
				return nil, err
			}
			ans = append(ans, layers...)
		}
	case n.tag == "use":
		target, x, y, err := c.use_target(n)
		if err != nil || target == nil {
			return nil, err
		}
		switch target.tag {
		case "symbol", "svg":
			return nil, unsupported("use of a %s", target.tag)
		}
		if c.in_use[target] {
			return nil, fmt.Errorf("use elements form a cycle")
		}
		for a := n.parent; a != nil; a = a.parent {
			if a == target {
				return nil, fmt.Errorf("use element references its ancestor")
			}
		}
		c.in_use[target] = true
		ans, err = c.render(target, st, matrix{a: 1, d: 1, e: x, f: y}.then(ctm))
		delete(c.in_use, target)
		if err != nil {
			return nil, err
		}
	case n.tag == "text":
		if n.has_text() {
			return nil, unsupported("text")
		}
		return nil, nil
	case n.tag == "switch" || n.tag == "image" || n.tag == "foreignObject" || n.tag == "svg":
		return nil, unsupported("%s element", n.tag)
	case strings.HasPrefix(n.tag, "animate") || n.tag == "set":
		return nil, unsupported("animation")
	default:
		// Unknown elements are not rendered, as specified by SVG
		return nil, nil
	}
	if len(ans) == 0 {
		return nil, nil
	}
	// As done by librsvg, references to missing elements or elements of
	// the wrong type are ignored
	if st.filter != "" && c.references(st.filter, "filter", true) {
		return nil, unsupported("filter")
	}
	if st.mask != "" && c.references(st.mask, "mask", true) {
		return nil, unsupported("mask")
	}
	if st.blend_mode != "" {
		return nil, unsupported("mix-blend-mode")
	}
	if ans, err = apply_opacity(ans, st.opacity); err != nil {
		return nil, err
	}
	if st.clip_path != "" && c.references(st.clip_path, "clipPath", true) {
		if bbox == nil {
			bbox = func() (rect, error) { return rect{}, unsupported("objectBoundingBox clipPath on a container") }
		}
		if ans, err = c.apply_clip(ans, st.clip_path, ctm, bbox); err != nil {
			return nil, err
		}
	}
	// Layers that are entirely outside the viewBox are not visible
	if !bounds_of(ans).overlaps(c.viewbox) {
		return nil, nil
	}
	return ans, nil
}

// Placement {{{

func parse_preserve_aspect_ratio(s string) (fit, align_h, align_v string, err error) {
	fit, align_h, align_v = "contain", "center", "center"
	f := strings.Fields(s)
	if len(f) > 0 && f[0] == "defer" {
		f = f[1:]
	}
	if len(f) == 0 {
		return
	}
	if f[0] == "none" {
		return "stretch", align_h, align_v, nil
	}
	if len(f[0]) != 8 || f[0][0] != 'x' || f[0][4] != 'Y' {
		return fit, align_h, align_v, fmt.Errorf("invalid preserveAspectRatio: %s", s)
	}
	conv := func(x string) (string, error) {
		switch x {
		case "Min":
			return "start", nil
		case "Mid":
			return "center", nil
		case "Max":
			return "end", nil
		}
		return "", fmt.Errorf("invalid preserveAspectRatio: %s", s)
	}
	if align_h, err = conv(f[0][1:4]); err != nil {
		return
	}
	if align_v, err = conv(f[0][5:8]); err != nil {
		return
	}
	if len(f) > 1 && f[1] == "slice" {
		fit = "cover"
	}
	return
}

// }}}

// Glyph is an image converted to the vg format of the glyph protocol
type Glyph struct {
	// x, y, width, height
	ViewBox        [4]float64
	Fit            string
	AlignH, AlignV string
	Payload        string
}

// fit_viewport handles a viewport, specified by the width and height of the
// root element, whose aspect ratio differs from that of the viewBox. Such
// images are rendered at the aspect ratio of the viewport, showing more or
// less than the viewBox, so the viewBox is changed to the area shown, as
// placed by preserveAspectRatio. Returns the matrix to apply to the content.
func (g *Glyph) fit_viewport(root *node) (ans matrix) {
	ans = identity
	var size [2]float64
	for i, name := range []string{"width", "height"} {
		v, ok := root.attr(name)
		if !ok || strings.HasSuffix(strings.TrimSpace(v), "%") {
			return
		}
		var err error
		if size[i], err = parse_length(v, viewport{}, axis_x); err != nil || size[i] <= 0 {
			return
		}
	}
	w, h := size[0], size[1]
	vb := &g.ViewBox
	if math.Abs(w*vb[3]-h*vb[2]) <= 1e-6*w*vb[3] {
		return
	}
	if g.Fit == "stretch" {
		ans = matrix{a: w / vb[2], d: h / vb[3], e: -vb[0] * w / vb[2], f: -vb[1] * h / vb[3]}
		*vb = [4]float64{0, 0, w, h}
	} else {
		scale := math.Min(w/vb[2], h/vb[3])
		if g.Fit == "cover" {
			scale = math.Max(w/vb[2], h/vb[3])
		}
		nw, nh := w/scale, h/scale
		shift := func(align string, extra float64) float64 {
			switch align {
			case "center":
				return extra / 2
			case "end":
				return extra
			}
			return 0
		}
		*vb = [4]float64{vb[0] - shift(g.AlignH, nw-vb[2]), vb[1] - shift(g.AlignV, nh-vb[3]), nw, nh}
	}
	g.Fit, g.AlignH, g.AlignV = "contain", "center", "center"
	return
}

// FromSVG converts an SVG image to the vg format. Fails if the image uses
// features that cannot be represented exactly or is too complex. Errors
// wrap ErrUnsupported and ErrTooComplex for these cases.
func FromSVG(data []byte) (ans *Glyph, err error) {
	if len(data) > 2 && data[0] == 0x1f && data[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		if data, err = io.ReadAll(io.LimitReader(gz, 64*1024*1024)); err != nil {
			return nil, err
		}
	}
	root, err := parse_xml(data)
	if err != nil {
		return nil, err
	}
	if err = cascade(root); err != nil {
		return nil, err
	}
	c := converter{root: root, ids: map[string]*node{}, style_cache: map[*node]*style{}, in_use: map[*node]bool{}}
	root.walk(func(n *node) {
		if id, ok := n.attr("id"); ok {
			if _, exists := c.ids[id]; !exists {
				c.ids[id] = n
			}
		}
	})
	ans = &Glyph{}
	if ans.Fit, ans.AlignH, ans.AlignV, err = parse_preserve_aspect_ratio(root.attrs["preserveAspectRatio"]); err != nil {
		return nil, err
	}
	root_ctm := identity
	// The size of the user space, used for percentages
	var user_space viewport
	if vb, ok := root.attr("viewBox"); ok && strings.TrimSpace(vb) != "" {
		nums, err := split_numbers(vb)
		if err != nil || len(nums) != 4 || nums[2] <= 0 || nums[3] <= 0 {
			return nil, fmt.Errorf("invalid viewBox: %s", vb)
		}
		copy(ans.ViewBox[:], nums)
		user_space = viewport{nums[2], nums[3]}
		root_ctm = ans.fit_viewport(root)
	} else {
		for i, name := range []string{"width", "height"} {
			v, ok := root.attr(name)
			if !ok || strings.HasSuffix(strings.TrimSpace(v), "%") {
				return nil, unsupported("svg without a viewBox and size")
			}
			if ans.ViewBox[2+i], err = parse_length(v, viewport{}, axis_x); err != nil {
				return nil, err
			}
		}
	}
	vb := ans.ViewBox
	if !(vb[2] > 0 && vb[3] > 0) {
		return nil, fmt.Errorf("svg has zero size")
	}
	if math.Max(vb[2], vb[3]) > max_viewbox_aspect_ratio*math.Min(vb[2], vb[3]) {
		return nil, too_complex("viewBox aspect ratio")
	}
	for _, x := range vb {
		if math.Abs(x) > max_viewbox_magnitude {
			return nil, too_complex("viewBox too large")
		}
	}
	c.viewbox = rect{vb[0], vb[1], vb[0] + vb[2], vb[1] + vb[3]}
	c.viewport = user_space
	if c.viewport.width == 0 {
		c.viewport = viewport{vb[2], vb[3]}
	}
	layers, err := c.render(root, initial_style(), root_ctm)
	if err != nil {
		return nil, err
	}
	if ans.Payload, err = serialize(layers, ans.ViewBox); err != nil {
		return nil, err
	}
	return ans, nil
}

// FromSVGFile converts the SVG or SVGZ file at path, see FromSVG()
func FromSVGFile(path string) (*Glyph, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return FromSVG(data)
}

func fmt_float(v float64) string {
	if math.Abs(v) < 1e-10 {
		// floating point noise, such as from the cosine of 90 degrees, and -0
		v = 0
	}
	return strconv.FormatFloat(float64(float32(v)), 'f', -1, 32)
}

// Serialize returns the vb, fit and align keys of the register command for
// the glyph, followed by its payload, in the form used in the register
// command: vb=x y w h;fit=...;align=h,v;payload
func (g *Glyph) Serialize() string {
	return fmt.Sprintf("vb=%s %s %s %s;fit=%s;align=%s,%s;%s",
		fmt_float(g.ViewBox[0]), fmt_float(g.ViewBox[1]), fmt_float(g.ViewBox[2]), fmt_float(g.ViewBox[3]),
		g.Fit, g.AlignH, g.AlignV, g.Payload)
}

// RegisterCommand returns the escape code to register the glyph for the
// specified codepoint, which must be in the registration block
func (g *Glyph) RegisterCommand(cp rune) string {
	return fmt.Sprintf("\x1b_25a1;r;cp=%x;fmt=vg;reply=2;%s\x1b\\", cp, g.Serialize())
}
