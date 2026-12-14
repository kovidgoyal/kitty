// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"testing"
)

// The ops of the shared tests for the glyph protocol that are not methods of the screen, see run_op()
func glyph_test_op(t testing.TB, op test_op) (result any, handled bool) {
	t.Helper()
	switch op.name {
	case "vg_set_window_limits":
		vg_window_memory_limit, vg_window_glyph_limit = vg_window_memory_limit_default, vg_window_glyph_limit_default
		if len(op.args) > 0 {
			vg_window_memory_limit = uint64(op_arg[uint](t, op, 0))
		}
		if len(op.args) > 1 {
			vg_window_glyph_limit = uint64(op_arg[uint](t, op, 1))
		}
		return nil, true
	case "parse_vg":
		var vb [4]float32
		for i, v := range decode_op_arg[[]float64](t, op, 1) {
			vb[i] = float32(v)
		}
		placement := GlyphPlacement{ViewBox: vb, Fit: GlyphFitContain, AlignH: GlyphAlignCenter, AlignV: GlyphAlignCenter}
		g, err, msg := vg_parse([]byte(op_arg[string](t, op, 0)), &placement)
		if g == nil {
			reason := "malformed_payload"
			if err == vg_too_large {
				reason = "outline_too_large"
			}
			return map[string]any{"error": reason + ": " + msg}, true
		}
		defer g.decref()
		return g.test_value(), true
	}
	return nil, false
}

// Restore the limits changed by the vg_set_window_limits op
func reset_glyph_test_state() {
	vg_window_memory_limit, vg_window_glyph_limit = vg_window_memory_limit_default, vg_window_glyph_limit_default
}

func decode_op_arg[T any](t testing.TB, op test_op, i int) (ans T) {
	t.Helper()
	if i >= len(op.args) {
		t.Fatalf("%s: missing argument %d", op.name, i)
	}
	if err := strict_unmarshal(op.args[i], &ans); err != nil {
		t.Fatalf("%s: invalid argument %d: %s", op.name, i, err)
	}
	return
}

// C formats numbers with %.6g
func format_g6(x float64) string { return strconv.FormatFloat(x, 'g', 6, 64) }

func (c vg_color) test_value() any {
	if c.is_fg {
		if c.a == 1 {
			return "fg"
		}
		return "fg@" + format_g6(float64(c.a))
	}
	return []float64{float64(c.r), float64(c.g), float64(c.b), float64(c.a)}
}

func (m *vg_matrix) test_value() any { return []float64{m.a, m.b, m.c, m.d, m.e, m.f} }

func (p *vg_paint) test_value() any {
	if p.kind == vg_paint_solid {
		return p.color.test_value()
	}
	n, kind := 6, "rad"
	if p.kind == vg_paint_linear {
		n, kind = 4, "lin"
	}
	params := make([]float64, n)
	for i := range params {
		params[i] = float64(p.params[i])
	}
	stops := make([]any, len(p.stops))
	for i, s := range p.stops {
		stops[i] = []any{float64(s.offset), s.color.test_value()}
	}
	var matrix any
	if p.has_matrix {
		matrix = p.matrix.test_value()
	}
	return map[string]any{"type": kind, "params": params, "spread": []string{"pad", "reflect", "repeat"}[p.spread], "matrix": matrix, "stops": stops}
}

// The path of the layer as absolute SVG path commands
func (g *vg_glyph) path_test_value(l *vg_layer) string {
	parts := []string{}
	pts := g.points[2*l.first_point:]
	for _, v := range g.verbs[l.first_verb : l.first_verb+l.num_verbs] {
		parts = append(parts, string("MLQCZ"[v]))
		for range 2 * v.num_points() {
			parts = append(parts, format_g6(float64(pts[0])))
			pts = pts[1:]
		}
	}
	return strings.Join(parts, " ")
}

// The glyph as given by parse_vg() in Python
func (g *vg_glyph) test_value() map[string]any {
	layers := make([]any, len(g.layers))
	for i := range g.layers {
		l := &g.layers[i]
		var matrix any
		if l.has_matrix {
			matrix = l.matrix.test_value()
		}
		d := map[string]any{"kind": []string{"fill", "stroke", "clip"}[l.kind], "path": g.path_test_value(l), "matrix": matrix}
		if l.kind != vg_layer_stroke {
			d["rule"] = []string{"nonzero", "evenodd"}[l.rule]
		}
		if l.kind == vg_layer_clip {
			d["clip_count"] = l.clip_count
		} else {
			d["paint"] = l.paint.test_value()
		}
		if l.kind == vg_layer_stroke {
			d["width"] = float64(l.stroke_width)
			d["cap"] = []string{"round", "butt", "square"}[l.cap]
			d["join"] = []string{"round", "bevel", "miter"}[l.join]
			d["miter_limit"] = float64(l.miter_limit)
		}
		layers[i] = d
	}
	return map[string]any{"layers": layers, "uses_fg": g.uses_fg, "uses_fixed_color": g.uses_fixed_color, "num_verbs": len(g.verbs)}
}

// The bound_glyphs and glyph_usage checks
func (st *screen_test_state) check_glyphs(step screen_test_step) {
	t, s, msg := st.t, st.s, st.msg
	t.Helper()
	for _, item := range step.Bound_glyphs {
		var x, y uint
		var want *string
		if json.Unmarshal(item[0], &x) != nil || json.Unmarshal(item[1], &y) != nil || json.Unmarshal(item[2], &want) != nil {
			t.Fatalf("%s: invalid bound_glyphs item: %s", msg, item)
		}
		var got *string
		if g := s.cell_registered_glyph(&s.linebuf.cells_for_line_readonly(y)[x]); g != nil {
			p := string(g.payload())
			got = &p
		}
		if (want == nil) != (got == nil) || (want != nil && *want != *got) {
			str := func(p *string) string {
				if p == nil {
					return "null"
				}
				return *p
			}
			t.Errorf("%s bound_glyphs: %d, %d: expected %s got %s", msg, x, y, str(want), str(got))
		}
	}
	if step.Glyph_usage != nil {
		// only the keys given are checked, the memory only on 64 bit systems, as it is counted with the sizes of C
		// structs, see vg_c_glyph_size
		count, memory := s.text_cache.bound_glyph_usage()
		r := s.glyph_registry()
		usage := map[string]int{"registered": int(r.num_registered), "bound": int(count), "registered_memory": int(r.memory), "bound_memory": int(memory)}
		got, want := map[string]int{}, map[string]int{}
		for k, v := range step.Glyph_usage {
			val, ok := usage[k]
			if !ok {
				t.Fatalf("%s: unknown glyph_usage key: %s", msg, k)
			}
			if strings.HasSuffix(k, "_memory") && strconv.IntSize != 64 {
				continue
			}
			got[k], want[k] = val, v
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s glyph_usage: expected %v got %v", msg, want, got)
		}
	}
}
