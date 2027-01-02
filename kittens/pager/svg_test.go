// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"strings"
	"testing"
)

var _ = fmt.Print

const svg_start = `<svg xmlns="http://www.w3.org/2000/svg" `

func gzipped(t *testing.T, text string) string {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestSVGDetection(t *testing.T) {
	doctype := `<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/svg11.dtd"`
	for _, c := range []struct {
		data            string
		is_svg, partial bool
	}{
		{`<svg>`, true, false},
		{"\xef\xbb\xbf\n" + svg_start, true, false},
		{`<?xml version="1.0"?>` + "\n<!-- <html> -->\n" + doctype + ">\n<svg:svg\n", true, false},
		{doctype + ` [ <!ENTITY a "b>"> <!ENTITY c "d"> ]>` + "<svg/>", true, false},
		{"<html><svg>", false, false},
		{"<!DOCTYPE html><svg>", false, false},
		{"<svgs>", false, false},
		{"text <svg>", false, false},
		{"", false, false},
		{"\n", false, false},
		{"<", false, true},
		{"<sv", false, true},
		{"<svg", false, true},
		{"<!-", false, true},
		{"<!DOC", false, true},
		{doctype + " [ <!ENTITY", false, true},
		{"<?xml?>\n", false, true},
		{"<!-- comment", false, true},
		{"<!-- " + strings.Repeat("a", sniff_size), false, false},
	} {
		root, partial := svg_root([]byte(c.data))
		if (root != nil) != c.is_svg || partial != c.partial {
			t.Fatalf("%q: detected as: %v %v", c.data, root != nil, partial)
		}
	}
	// waiting for more of it would have no timeout
	if _, _, partial := image_format_of([]byte("<!-- \x00\xff")); partial {
		t.Fatal("binary data waited for")
	}
	z := gzipped(t, svg_start+`width="1" height="1"/>`)
	for n, expected := range map[int]string{3: "", 10: "", len(z): svg_format} {
		if format, _, partial := image_format_of([]byte(z[:n])); format != expected || partial != (expected == "") {
			t.Fatalf("%d bytes of SVGZ detected as: %#v %v", n, format, partial)
		}
	}
	if format, _, partial := image_format_of([]byte(gzipped(t, "some text"))); format != "" || partial {
		t.Fatalf("compressed text detected as: %#v %v", format, partial)
	}
	for attrs, expected := range map[string]int{
		`viewBox="0 0 24 24"`:                            default_svg_size,
		`width="100%" height="100%"`:                     default_svg_size,
		`stroke-width="3"`:                               default_svg_size,
		`><rect width="3"/`:                              default_svg_size,
		`width="16" height='20px'`:                       0,
		`width="210mm" height="297mm"`:                   0,
		`width="100%" height="20"`:                       0,
		`width="50000" height="20"`:                      max_svg_size,
		`width="100in" height="20"`:                      max_svg_size,
		`data-x="a>b" width="1e999" viewBox="0 0 24 24"`: max_svg_size,
	} {
		if got := svg_fit_size([]byte(svg_start + attrs + ">")); got != expected {
			t.Fatalf("%s: rendered to fit in: %d not %d", attrs, got, expected)
		}
	}
}

func TestSVGKind(t *testing.T) {
	for _, c := range []struct {
		show_as, rsvg_convert string
		kind                  file_kind
	}{
		{"", "x", kind_picture},
		{"", "", kind_text},
		{"svg:image", "", kind_text},
		{"svg:text", "x", kind_text},
		{"svg:hex", "", kind_hex},
		{"*:text", "x", kind_text},
		{"*:hex svg:image", "x", kind_picture},
	} {
		h, err := parse_show_as(c.show_as)
		if err != nil {
			t.Fatal(err)
		}
		h.rsvg_convert = c.rsvg_convert
		data := svg_start + `width="1" height="1"/>`
		if kind, fallback := kind_of_file(open_data(t, []byte(data)), h); kind != c.kind || fallback != kind_text {
			t.Fatalf("%+v: file: %d %d", c, kind, fallback)
		}
		r, w := test_pipe(t)
		write_to_pipe(t, w, data)
		a := read_ahead{}
		if kind, fallback := a.kind_of_stream(r, h); kind != c.kind || fallback != kind_text {
			t.Fatalf("%+v: stream: %d %d", c, kind, fallback)
		}
	}
}

// An SVG image is rendered, or read as text if that fails
//
//kitty:race
func TestSVGInput(t *testing.T) {
	handling := default_handling(t)
	if handling.rsvg_convert = find_rsvg_convert(); handling.rsvg_convert == "" {
		t.Skip("rsvg-convert not available")
	}
	for _, c := range []struct {
		data, expected string
	}{
		{svg_start + `width="30" height="20"><rect width="30" height="20"/></svg>`, "SVG 30x20"},
		{svg_start + `viewBox="0 0 4 2"/>`, "SVG 1024x512"},
		{gzipped(t, svg_start+`width="30" height="20"/>`), "SVG 30x20"},
		{svg_start + `width="30" height="20"><rect`, ""},
	} {
		for _, is_stream := range []bool{false, true} {
			a := selection_app(t, "", 80, 5)
			a.input_done.Store(false)
			a.graphics_supported = true
			a.on_graphics_known()
			var f *os.File
			if is_stream {
				r, w := test_pipe(t)
				write_to_pipe(t, w, c.data)
				w.Close()
				f = r
			} else {
				f = open_data(t, []byte(c.data))
			}
			d := a.document
			a.start_reading(f, input_options{handling: handling})
			wait_until(t, a, "the image is read", d.input_done.Load)
			p := d.src.Picture()
			if c.expected == "" {
				if p != nil || source_data(d.src) != c.data {
					t.Fatalf("invalid image not shown as text: %#v", source_data(d.src))
				}
				continue
			}
			if p == nil {
				t.Fatalf("%s: not shown: %s", c.expected, a.message)
			}
			if p.String() != c.expected || string(p.file) != c.data {
				t.Fatalf("rendered as %s not %s", p, c.expected)
			}
		}
	}
}

// SVGZ images that are not rendered are shown as their decompressed text
func TestSVGZAsText(t *testing.T) {
	text := svg_start + `width="1" height="1"/>` + strings.Repeat("<!-- a -->\n", read_size/5)
	z := gzipped(t, text)
	for _, c := range []struct {
		name, show_as, rsvg_convert, data, expected string
		graphics, is_hex                            bool
	}{
		{"no rsvg-convert", "", "", z, text, true, false},
		{"as text", "svg:text", "x", z, text, true, false},
		{"no graphics", "", "x", z, text, false, false},
		{"fails to render", "", "/nonexistent/rsvg-convert", z, text, true, false},
		{"as hex", "svg:hex", "x", z, "", true, true},
		{"corrupt", "", "", z[:len(z)-6], "", true, true},
		{"corrupt with rsvg-convert", "", "x", z[:len(z)-6], "", true, true},
		{"other gzip", "", "x", gzipped(t, "text"), "text", true, false},
	} {
		for _, is_stream := range []bool{false, true} {
			h, err := parse_show_as(c.show_as)
			if err != nil {
				t.Fatal(err)
			}
			h.rsvg_convert = c.rsvg_convert
			a := selection_app(t, "", 80, 5)
			a.input_done.Store(false)
			a.graphics_supported = c.graphics
			a.on_graphics_known()
			f := open_data(t, []byte(c.data))
			if is_stream {
				r, w := test_pipe(t)
				write_to_pipe(t, w, c.data)
				w.Close()
				f = r
			}
			d := a.document
			a.start_reading(f, input_options{handling: h})
			wait_until(t, a, c.name+" is read", d.input_done.Load)
			if e := d.input_error.Load(); e != nil {
				t.Fatal(*e)
			}
			if d.src.Picture() != nil || d.hex_dumped.Load() != c.is_hex || (!c.is_hex && source_data(d.src) != c.expected) {
				t.Fatalf("%s: stream: %v: wrongly shown, as hex: %v", c.name, is_stream, d.hex_dumped.Load())
			}
		}
	}
}
