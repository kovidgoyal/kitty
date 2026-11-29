// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package glyphs

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

var _ = fmt.Print

func svg(body string, root_attrs ...string) string {
	attrs := `viewBox="0 0 10 10" fill="currentColor"`
	if len(root_attrs) > 0 {
		attrs = root_attrs[0]
	}
	return `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" ` + attrs + `>` + body + `</svg>`
}

func convert(t *testing.T, data string) *Glyph {
	t.Helper()
	g, err := FromSVG([]byte(data))
	if err != nil {
		t.Fatalf("Failed to convert %s with error: %s", data, err)
	}
	return g
}

func TestSVGConversion(t *testing.T) {
	ae := func(body, expected string, root_attrs ...string) {
		t.Helper()
		if diff := cmp.Diff(expected, convert(t, svg(body, root_attrs...)).Payload); diff != "" {
			t.Fatalf("Unexpected payload for %s:\n%s", body, diff)
		}
	}
	// Shapes, closes are omitted for fills
	ae(`<rect width="10" height="10" fill="red"/>`, `fill=nonzero,#ff0000:m0 0h10v10h-10`)
	// The initial fill is black, not currentColor, as specified by SVG
	ae(`<rect x="1" y="1" width="0" height="10"/><path d="M1 1L5 5"/>`, `fill=nonzero,#000000:m1 1 4 4`, `viewBox="0 0 10 10"`)
	ae(`<polygon points="1,1 9,1 5,9" fill="#123"/>`, `fill=nonzero,#112233:m1 1h8l-4 8`)
	ae(`<circle cx="5" cy="5" r="4" fill="blue"/>`, `fill=nonzero,#0000ff:m9 5c0 2.209-1.791 4-4 4-2.209 0-4-1.791-4-4 0-2.209 1.791-4 4-4 2.209 0 4 1.791 4 4`)
	// Path data with implicit commands, smooth curves and arcs
	ae(`<path d="m1 1 2 0 0 2zM5 5q1 0 1 1t1 1"/>`, `fill=nonzero,fg:m1 1h2v2m2 2q1 0 1 1 0 1 1 1`)
	ae(`<path d="M1 5a4 4 0 0 1 8 0"/>`, `fill=nonzero,fg:m1 5c0-2.209 1.791-4 4-4 2.209 0 4 1.791 4 4`)
	// Path data is used up to an error
	ae(`<path d="M1 1H5V5 x 7 7"/>`, `fill=nonzero,fg:m1 1h4v4`)
	// Strokes keep closes and use the SVG defaults for caps and joins
	ae(`<path d="M1 1H5V5Z" fill="none" stroke="red" stroke-width="2"/>`, `stroke=2/butt/miter4,#ff0000:m1 1h4v4z`)
	ae(`<line x1="1" y1="1" x2="9" y2="9" stroke="red" stroke-linecap="round" stroke-linejoin="bevel"/>`, `stroke=1/round/bevel,#ff0000:m1 1 8 8`)
	// Paint order
	ae(`<rect width="5" height="5" stroke="red" paint-order="stroke"/>`, `stroke=1/butt/miter4,#ff0000:m0 0h5v5h-5z|fill=nonzero,fg:m0 0h5v5h-5`)
	// Colors, opacity and currentColor, which is the foreground color by default
	ae(`<g fill="currentColor" fill-opacity="0.5"><rect width="5" height="5"/></g><rect x="6" width="4" height="5" style="color: rgb(0, 255, 0); fill: currentColor" opacity=".5"/>`,
		`fill=nonzero,fg@0.502:m0 0h5v5h-5|fill=nonzero,#00ff0080:m6 0h4v5h-4`)
	// Transforms are layer matrices
	ae(`<g transform="translate(1 2) scale(2)"><rect width="1" height="1"/></g>`, `fill=nonzero,fg,m2 0 0 2 1 2:m0 0h1v1h-1`)
	// CSS
	ae(`<style>.a { fill: red } #b, g > rect.c { fill: blue !important } rect { fill: green }</style><rect class="a" width="1" height="1"/><rect id="b" x="2" width="1" height="1" style="fill: yellow"/><g><rect class="c" x="4" width="1" height="1"/></g><rect x="6" width="1" height="1"/>`,
		`fill=nonzero,#ff0000:m0 0h1v1h-1|fill=nonzero,#0000ff:m2 0h1v1h-1m2-1h1v1h-1|fill=nonzero,#008000:m6 0h1v1h-1`)
	// Hidden elements, unknown elements and invalid values are ignored
	ae(`<rect width="1" height="1" display="none"/><g visibility="hidden"><rect width="2" height="2"/><rect visibility="visible" width="3" height="3" fill="red;x" stroke-miterlimit="0.5"/></g><foo><rect width="4" height="4"/></foo>`,
		`fill=nonzero,fg:m0 0h3v3h-3`)
	// use elements
	ae(`<defs><rect id="r" width="1" height="1"/></defs><use xlink:href="#r" x="2" fill="red"/><use href="#r" x="4" transform="scale(2)"/>`,
		`fill=nonzero,#ff0000,m1 0 0 1 2 0:m0 0h1v1h-1|fill=nonzero,fg,m2 0 0 2 8 0:m0 0h1v1h-1`)
	// Gradients
	ae(`<linearGradient id="g"><stop offset="0" stop-color="red"/><stop offset="50%" stop-color="blue" stop-opacity=".5"/><stop offset=".2" style="stop-color: currentColor"/></linearGradient><rect x="2" width="4" height="2" fill="url(#g)"/>`,
		`fill=nonzero,lin(0 0 1 0 m4 0 0 2 2 0/0 #ff0000/0.5 #0000ff80/0.5 fg):m2 0h4v2h-4`)
	ae(`<radialGradient id="a" gradientUnits="userSpaceOnUse" cx="5" cy="5" r="5" fx="5" fy="15" spreadMethod="reflect" gradientTransform="rotate(90)"><stop stop-color="red"/><stop offset="1" stop-color="blue"/></radialGradient><radialGradient id="b" xlink:href="#a" r="0"/><rect width="10" height="5" fill="url(#a)"/><rect y="5" width="10" height="5" fill="url(#b)"/>`,
		`fill=nonzero,rad(5 10 0 5 5 5 reflect m0 1 -1 0 0 0/0 #ff0000/1 #0000ff):m0 0h10v5h-10|fill=nonzero,#0000ff:m0 5h10v5h-10`)
	// Gradients with zero or one stops and references to elements that are not paint servers
	ae(`<linearGradient id="a"/><linearGradient id="b"><stop stop-color="red"/></linearGradient><rect id="r" width="1" height="1" fill="url(#a)"/><rect x="2" width="1" height="1" fill="url(#b)"/><rect x="4" width="1" height="1" fill="url(#r) blue"/><rect x="6" width="1" height="1" fill="url(#missing)"/>`,
		`fill=nonzero,#ff0000:m2 0h1v1h-1|fill=nonzero,#0000ff:m4 0h1v1h-1`)
	// Clip paths
	ae(`<clipPath id="c"><circle cx="5" cy="5" r="5"/></clipPath><g clip-path="url(#c)"><rect width="10" height="10"/><rect width="5" height="5" fill="red"/></g>`,
		`clip=2,nonzero:m10 5c0 2.761-2.239 5-5 5-2.761 0-5-2.239-5-5 0-2.761 2.239-5 5-5 2.761 0 5 2.239 5 5|fill=nonzero,fg:m0 0h10v10h-10|fill=nonzero,#ff0000:m0 0h5v5h-5`)
	ae(`<clipPath id="c" clipPathUnits="objectBoundingBox"><rect width=".5" height="1" clip-rule="evenodd"/></clipPath><rect x="2" width="4" height="4" clip-path="url(#c)"/>`,
		`clip=1,evenodd,m4 0 0 4 2 0:m0 0h.5v1h-.5|fill=nonzero,fg:m2 0h4v4h-4`)
	// A rectangular clip that contains the content does nothing, missing clip paths are ignored
	ae(`<clipPath id="c"><rect width="10" height="10"/></clipPath><g clip-path="url(#c)"><rect width="5" height="5" clip-path="url(#missing)"/></g>`, `fill=nonzero,fg:m0 0h5v5h-5`)
	// Content clipped away entirely or outside the viewBox is not drawn
	ae(`<clipPath id="c"><rect width="1" height="1"/></clipPath><rect x="5" width="1" height="1" clip-path="url(#c)"/><rect x="20" width="1" height="1"/><rect width="1" height="1"/>`, `fill=nonzero,fg:m0 0h1v1h-1`)
	// Subpaths outside the viewBox are culled
	ae(`<path d="M0 0H1V1H0ZM100 100H101V101H100Z"/>`, `fill=nonzero,fg:m0 0h1v1h-1`)
	// Opacity on non-overlapping content
	ae(`<g opacity=".5"><rect width="1" height="1"/><rect x="2" width="1" height="1" fill="red"/></g>`, `fill=nonzero,fg@0.502:m0 0h1v1h-1|fill=nonzero,#ff000080:m2 0h1v1h-1`)
	// Adjacent layers with the same paint are merged when they do not overlap
	ae(`<rect width="1" height="1"/><rect x="2" width="1" height="1"/><rect x=".5" width="1" height="1"/>`, `fill=nonzero,fg:m0 0h1v1h-1m2-1h1v1h-1|fill=nonzero,fg:m.5 0h1v1h-1`)
	// Opaque strokes are merged even when they overlap
	ae(`<path d="M0 0H5" stroke="red"/><path d="M0 0V5" stroke="red"/>`, `stroke=1/butt/miter4,#ff0000:m0 0h5m-5 0v5`)
	// Units and percentages
	ae(`<rect x="10%" width=".1in" height="50%"/>`, `fill=nonzero,fg:m1 0h9.6v5h-9.6`, `viewBox="0 0 10 10" fill="currentColor" preserveAspectRatio="xMinYMax slice"`)
	// Coordinates are quantized relative to the size of the viewBox
	ae(`<rect x="0.123456" width="100" height="100"/>`, `fill=nonzero,fg:m.12 0h100v100h-100`, `viewBox="0 0 100 100" fill="currentColor"`)
}

func TestSVGPlacement(t *testing.T) {
	ae := func(root_attrs string, vb [4]float64, fit, align_h, align_v string) {
		t.Helper()
		g := convert(t, svg(`<rect width="10" height="10"/>`, root_attrs))
		if diff := cmp.Diff([]any{vb, fit, align_h, align_v}, []any{g.ViewBox, g.Fit, g.AlignH, g.AlignV}); diff != "" {
			t.Fatalf("Unexpected placement for %s:\n%s", root_attrs, diff)
		}
	}
	ae(`viewBox="0 0 10 10"`, [4]float64{0, 0, 10, 10}, "contain", "center", "center")
	ae(`width="10" height="20px"`, [4]float64{0, 0, 10, 20}, "contain", "center", "center")
	ae(`viewBox="0 0 10 10" width="100" height="100" preserveAspectRatio="xMinYMax slice"`, [4]float64{0, 0, 10, 10}, "cover", "start", "end")
	ae(`viewBox="0 0 10 10" preserveAspectRatio="none"`, [4]float64{0, 0, 10, 10}, "stretch", "center", "center")
	// A viewport with a different aspect ratio shows more of the image
	ae(`viewBox="0 0 10 10" width="20" height="10"`, [4]float64{-5, 0, 20, 10}, "contain", "center", "center")
	ae(`viewBox="0 0 10 10" width="20" height="10" preserveAspectRatio="xMinYMin"`, [4]float64{0, 0, 20, 10}, "contain", "center", "center")
	ae(`viewBox="0 0 10 10" width="20" height="10" preserveAspectRatio="xMidYMid slice"`, [4]float64{0, 2.5, 10, 5}, "contain", "center", "center")
	g := convert(t, svg(`<rect width="10" height="10"/>`, `viewBox="0 0 10 10" width="20" height="10" preserveAspectRatio="none"`))
	if diff := cmp.Diff(`fill=nonzero,#000000,m2 0 0 1 0 0:m0 0h10v10h-10`, g.Payload); diff != "" {
		t.Fatal(diff)
	}
	if g.ViewBox != [4]float64{0, 0, 20, 10} {
		t.Fatalf("Unexpected viewBox: %v", g.ViewBox)
	}
	if diff := cmp.Diff("\x1b_25a1;r;cp=100001;fmt=vg;reply=2;vb=0 0 20 10;fit=contain;align=center,center;"+g.Payload+"\x1b\\", g.RegisterCommand(0x100001)); diff != "" {
		t.Fatal(diff)
	}
}

func TestSVGInputFormats(t *testing.T) {
	// gzip compressed, entities from the DOCTYPE, foreign namespaces and latin1
	data := `<?xml version="1.0" encoding="iso-8859-1"?>
<!DOCTYPE svg [ <!ENTITY ns_svg "http://www.w3.org/2000/svg"> <!ENTITY color "red"> ]>
<svg xmlns="&ns_svg;" xmlns:i="http://example.com/i" viewBox="0 0 10 10"><title>caf` + "\xe9" + `</title><i:x><rect width="5" height="5"/></i:x><rect width="1" height="1" fill="&color;"/></svg>`
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	g, err := FromSVG(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(`fill=nonzero,#ff0000:m0 0h1v1h-1`, g.Payload); diff != "" {
		t.Fatal(diff)
	}
}

func TestSVGConversionFailures(t *testing.T) {
	fails := func(body string, expected error, root_attrs ...string) {
		t.Helper()
		_, err := FromSVG([]byte(svg(body, root_attrs...)))
		if err == nil {
			t.Fatalf("Converting %s did not fail", body)
		}
		if expected != nil && !errors.Is(err, expected) {
			t.Fatalf("Converting %s failed with an unexpected error: %s", body, err)
		}
	}
	rect := `<rect width="5" height="5"/>`
	fails(`<filter id="f"/><rect width="1" height="1" filter="url(#f)"/>`, ErrUnsupported)
	fails(`<mask id="m"/><rect width="1" height="1" mask="url(#m)"/>`, ErrUnsupported)
	fails(`<text>hello</text>`, ErrUnsupported)
	fails(`<image href="x.png" width="1" height="1"/>`, ErrUnsupported)
	fails(`<path d="M0 0H5" stroke="red" stroke-dasharray="1 1"/>`, ErrUnsupported)
	fails(`<pattern id="p"/><rect width="1" height="1" fill="url(#p)"/>`, ErrUnsupported)
	fails(`<g opacity=".5"><rect width="2" height="2"/><rect width="1" height="1" fill="red"/></g>`, ErrUnsupported)
	fails(`<rect width="2" height="2" stroke="red" opacity=".5"/>`, ErrUnsupported)
	fails(`<clipPath id="c"><rect width="2" height="2"/><rect x="1" width="2" height="2"/></clipPath><rect width="5" height="5" clip-path="url(#c)"/>`, ErrUnsupported)
	fails(`<clipPath id="c"><circle r="2"/></clipPath><clipPath id="d"><circle cx="3" r="2"/></clipPath><g clip-path="url(#c)"><rect width="5" height="5" clip-path="url(#d)"/></g>`, ErrUnsupported)
	fails(`<style>@media print { rect { fill: red } }</style>`+rect, ErrUnsupported)
	fails(`<style>rect:hover { fill: red }</style>`+rect, ErrUnsupported)
	fails(rect, ErrUnsupported, `width="100%" height="100%"`)
	fails(`<text> </text>`, nil)
	fails(`<rect width="1" height="1" fill="none"/>`, nil)
	fails(`<rect`, nil)
	// Limits of the glyph protocol
	var b strings.Builder
	for i := range 129 {
		fmt.Fprintf(&b, `<rect x="%d" width="1" height="1" fill="#%06x"/>`, i%10, i)
	}
	fails(b.String(), ErrTooComplex)
	b.Reset()
	b.WriteString(`<path d="M0 0`)
	for range 2100 {
		b.WriteString(` L1 1 L0 0`)
	}
	b.WriteString(`" stroke="red"/>`)
	fails(b.String(), ErrTooComplex)
	fails(`<path d="M0 0L5 5L50 50" fill="none" stroke="red"/>`, ErrTooComplex)
	fails(rect, ErrTooComplex, `viewBox="0 0 10000 1"`)
	fails(`<rect width="10" height="10" transform="scale(0.0001)"/>`, ErrTooComplex)
}

func TestPathData(t *testing.T) {
	ae := func(d string, expected string) {
		t.Helper()
		p, _ := parse_path_data(d)
		var b strings.Builder
		i := 0
		for _, v := range p.verbs {
			b.WriteByte("MLQCZ"[v])
			for _, pt := range p.pts[i : i+v.num_points()] {
				fmt.Fprintf(&b, " %g,%g", math.Round(pt.x*1000)/1000, math.Round(pt.y*1000)/1000)
			}
			i += v.num_points()
			b.WriteByte(' ')
		}
		if diff := cmp.Diff(expected, strings.TrimSpace(b.String())); diff != "" {
			t.Fatalf("Unexpected path for %s:\n%s", d, diff)
		}
	}
	ae(`M1,2 3 4`, `M 1,2 L 3,4`)
	ae(`m1 2 3 4z l1 1`, `M 1,2 L 4,6 Z M 1,2 L 2,3`)
	ae(`M0 0h1.5.5v-1e1`, `M 0,0 L 1.5,0 L 2,0 L 2,-10`)
	ae(`M0 0C1 1 2 1 3 0S5-1 6 0`, `M 0,0 C 1,1 2,1 3,0 C 4,-1 5,-1 6,0`)
	ae(`M0 0s1 1 2 0`, `M 0,0 C 0,0 1,1 2,0`)
	ae(`M0 0Q1 1 2 0T4 0`, `M 0,0 Q 1,1 2,0 Q 3,-1 4,0`)
	ae(`M0 0a1 1 0 00 2 0`, `M 0,0 C 0,0.552 0.448,1 1,1 C 1.552,1 2,0.552 2,0`)
	ae(`M0 0A0 1 0 0 0 2 0`, `M 0,0 L 2,0`)
	ae(`M0 0zz`, `M 0,0 Z`)
	ae(`M 1 1 L 2`, `M 1,1`)
	ae(`L 1 1`, ``)
}

func TestValues(t *testing.T) {
	m, err := parse_transform(`translate(1,2) rotate(90 1 1) skewX(0)`)
	if err != nil {
		t.Fatal(err)
	}
	p := m.apply(point{2, 1})
	if math.Abs(p.x-2) > 1e-9 || math.Abs(p.y-4) > 1e-9 {
		t.Fatalf("Unexpected transformed point: %v", p)
	}
	if _, err := parse_transform(`scale(1, 2, 3)`); err == nil {
		t.Fatal("Invalid transform parsed")
	}
	for spec, expected := range map[string]rgba{
		"#f00": {r: 1, a: 1}, "#ff000080": {r: 1, a: 128. / 255}, "Red": {r: 1, a: 1}, "rgb(100%, 0%, 0%)": {r: 1, a: 1},
		"rgba(255 0 0 / 0.5)": {r: 1, a: 0.5}, "hsl(120, 100%, 50%)": {g: 1, a: 1}, "transparent": {}, "currentColor": {is_fg: true, a: 1},
	} {
		c, err := parse_color(spec, rgba{is_fg: true, a: 1})
		if err != nil {
			t.Fatalf("Failed to parse color %s: %s", spec, err)
		}
		if diff := cmp.Diff(expected, c, cmp.AllowUnexported(rgba{}), cmp.Comparer(func(a, b float64) bool { return math.Abs(a-b) < 1e-9 })); diff != "" {
			t.Fatalf("Unexpected color for %s:\n%s", spec, diff)
		}
	}
	for _, spec := range []string{"#ff", "nocolor", "rgb(1, 2)"} {
		if _, err := parse_color(spec, rgba{}); err == nil {
			t.Fatalf("Invalid color %s parsed", spec)
		}
	}
	for n, expected := range map[int64]string{0: "0", 5: ".05", -5: "-.05", 100: "1", -1234: "-12.34", 120: "1.2"} {
		if actual := new_quantizer(2).format(n); actual != expected {
			t.Fatalf("Unexpected formatting of %d: %s != %s", n, expected, actual)
		}
	}
	if actual := new_quantizer(-1).format(12); actual != "120" {
		t.Fatalf("Unexpected formatting with negative decimals: %s", actual)
	}
}

func TestProtocol(t *testing.T) {
	for payload, expected := range map[string][2]bool{
		"25a1;s;fmt=vg": {true, true}, "25a1;s;fmt=glyf,vg": {true, true}, "25a1;s;fmt=glyf": {true, false},
		"25a1;s": {true, false}, "25a1;q;cp=41": {false, false}, "25a1;sx": {false, false}, "Gi=1;OK": {false, false},
	} {
		is_reply, vg := ParseSupportReply([]byte(payload))
		if actual := [2]bool{is_reply, vg}; actual != expected {
			t.Fatalf("Unexpected result for %s: %v", payload, actual)
		}
	}
	r, ok := ParseReply([]byte("25a1;r;cp=100003;status=1;reason=no_space"))
	if diff := cmp.Diff(Reply{Verb: 'r', Codepoint: 0x100003, Reason: "no_space"}, r); !ok || diff != "" {
		t.Fatalf("Failed to parse reply: %s", diff)
	}
	if r, ok = ParseReply([]byte("25a1;c;cp=100000;status=0")); !ok || !r.OK || r.Verb != 'c' {
		t.Fatalf("Failed to parse reply: %#v", r)
	}
	if _, ok = ParseReply([]byte("25a1;s;fmt=vg")); ok {
		t.Fatal("Support reply parsed as a register reply")
	}
	if actual := ClearCommand(0x100002); actual != "\x1b_25a1;c;cp=100002;reply=0\x1b\\" {
		t.Fatalf("Unexpected clear command: %#v", actual)
	}
}
