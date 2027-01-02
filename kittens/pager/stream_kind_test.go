// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

func test_pipe(t *testing.T) (r, w *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return
}

func write_to_pipe(t *testing.T, w *os.File, data string) {
	t.Helper()
	if _, err := w.WriteString(data); err != nil {
		t.Fatal(err)
	}
}

// Detected from what comes first, with the pipe still open, so that waiting for more hangs
func TestStreamKind(t *testing.T) {
	random := make([]byte, 300)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range random {
		random[i] = byte(1 + r.IntN(255))
	}
	img := string(png_data(t, 4, 3))
	for _, c := range []struct {
		name, show_as, data string
		kind, fallback      file_kind
	}{
		{"text", "", "hello\n", kind_text, kind_text},
		{"start of a signature", "", "P", kind_text, kind_text},
		{"Latin-1", "", "caf\xe9 cr\xe8me", kind_text, kind_text},
		{"escape codes", "", "\x1b[31mred\x1b[m \x1b]8;;\a", kind_text, kind_text},
		{"cut char", "", "a\xe2\x80", kind_text, kind_text},
		{"NUL separated", "", "./a\x00./caf\xe9\x00\x00./dir/b\x00", kind_text, kind_text},
		{"ELF", "", "\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00", kind_hex, kind_hex},
		{"ELF as text", "binary:text", "\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00", kind_text, kind_text},
		{"random", "", "x" + string(random), kind_hex, kind_hex},
		{"tar", "", "name" + strings.Repeat("\x00", 100) + strings.Repeat("text ", 1000), kind_hex, kind_hex},
		{"png", "", img[:20], kind_picture, kind_hex},
		{"png by name", "png:text", img, kind_text, kind_hex},
		{"all images", "*:hex", img, kind_hex, kind_hex},
		{"jpeg", "", "\xff\xd8\xff\xe0", kind_picture, kind_hex},
		{"webp", "", "RIFF\x01\x02\x00\x00WEBPVP8L", kind_picture, kind_hex},
		{"other RIFF", "", "RIFF\x01\x02\x00\x00WAVEfmt \x10\x00\x00\x00", kind_hex, kind_hex},
		{"bmp", "", "BM\x01\x02\x00\x00\x00\x00\x00\x00\x36", kind_picture, kind_hex},
		{"text like bmp", "", "BMW is a car", kind_text, kind_text},
		{"ppm header", "", "P6\n# made by\n10 20\n255\n", kind_picture, kind_hex},
		{"text like ppm", "", "P6 is a name", kind_text, kind_text},
		{"text ppm", "", "P3\n1 1\n255\n1 2 3\n", kind_text, kind_text},
		{"text ppm by name", "ppm:image", "P3\n1 1\n255\n1 2 3\n", kind_picture, kind_text},
		{"pam", "", "P7\nWIDTH 2\n", kind_picture, kind_hex},
	} {
		h, err := parse_show_as(c.show_as)
		if err != nil {
			t.Fatal(err)
		}
		r, w := test_pipe(t)
		write_to_pipe(t, w, c.data)
		a := read_ahead{}
		if kind, fallback := a.kind_of_stream(r, h); kind != c.kind || fallback != c.fallback {
			t.Fatalf("%s: %d %d instead of %d %d", c.name, kind, fallback, c.kind, c.fallback)
		}
		if string(a.data) != c.data {
			t.Fatalf("%s: data lost: %q", c.name, a.data)
		}
	}
	// every format that can be decoded is detected
	for _, format := range image_format_names {
		found := format == svg_format
		for _, s := range image_signatures {
			found = found || s.format == format
		}
		for _, f := range netpbm_formats {
			found = found || f == format
		}
		if !found {
			t.Fatalf("no signature for %s", format)
		}
	}
}

// All the data is read, whatever it is shown as
//
//kitty:race
func TestStreamInput(t *testing.T) {
	img := string(png_data(t, 40, 30))
	text := "P6 1 1 is text\n"
	for _, c := range []struct {
		name     string
		pieces   []string
		graphics bool
		kind     file_kind
		error    bool
	}{
		{"image", []string{img[:1], img[1:3], img[3:50], img[50:]}, true, kind_picture, false},
		{"image without graphics", []string{img[:3], img[3:]}, false, kind_hex, false},
		{"cut image", []string{img[:50], img[50 : len(img)-20]}, true, kind_hex, true},
		{"text like an image", []string{text}, true, kind_text, true},
		{"text", []string{"one\n", "\x00\x00\x00\x00\x01"}, true, kind_text, false},
		{"empty", nil, true, kind_text, false},
	} {
		a := selection_app(t, "", 80, 5)
		a.input_done.Store(false)
		a.graphics_supported = c.graphics
		a.on_graphics_known()
		r, w := test_pipe(t)
		d := a.document
		a.start_reading(r, input_options{handling: default_handling(t)})
		for i, p := range c.pieces {
			write_to_pipe(t, w, p)
			if c.kind == kind_text && !c.error && i == 0 {
				wait_until(t, a, "the text is shown", func() bool { return source_data(d.src) == p })
			}
			if c.name == "image" && i == 2 {
				wait_until(t, a, "the image is read", d.reading_picture.Load)
				if s := a.status_text(""); !strings.Contains(s, "Reading the image") {
					t.Fatalf("status: %q", s)
				}
			}
		}
		w.Close()
		wait_until(t, a, c.name+" is read", d.input_done.Load)
		if e := d.input_error.Load(); e != nil {
			t.Fatal(*e)
		}
		all := strings.Join(c.pieces, "")
		if p := d.src.Picture(); (p != nil) != (c.kind == kind_picture) || (p != nil && string(p.file) != all) {
			t.Fatalf("%s: shown as a picture: %v", c.name, p != nil)
		}
		// the error becomes the message when the input is next drawn
		has_error := d.background_error.Load() != nil || strings.Contains(a.message, "Could not show the image")
		if d.hex_dumped.Load() != (c.kind == kind_hex) || has_error != c.error || d.reading_picture.Load() {
			t.Fatalf("%s: wrong state: %v %v", c.name, d.hex_dumped.Load(), a.message)
		}
		var b bytes.Buffer
		if _, err := d.src.WriteTo(&b); err != nil {
			t.Fatal(err)
		}
		switch got := b.String(); c.kind {
		case kind_text:
			if got != all {
				t.Fatalf("%s: text is: %q", c.name, got)
			}
		case kind_hex:
			if got = wcswidth.StripEscapeCodes(got); !strings.HasPrefix(got, "00000000  89 50 4e 47") || !strings.Contains(got, fmt.Sprintf("\n%08x  ", (len(all)-1)/16*16)) {
				t.Fatalf("%s: dump is: %q", c.name, got)
			}
		}
	}
}
