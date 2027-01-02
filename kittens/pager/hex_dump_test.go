// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

// Of the default value of show_as
func default_handling(t *testing.T) file_handling {
	t.Helper()
	ans, err := parse_show_as(NewConfig().Show_as)
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

func TestShowAs(t *testing.T) {
	img, text_img, binary := string(png_data(t, 4, 3)), "P3\n1 1\n255\n1 2 3\n", "\x7fELF\x00"
	for _, c := range []struct {
		show_as, data  string
		kind, fallback file_kind
	}{
		{"", img, kind_picture, kind_hex},
		{"", binary, kind_hex, kind_hex},
		{"png:hex", img, kind_hex, kind_hex},
		{"gif:hex", img, kind_picture, kind_hex},
		{"*:text", img, kind_text, kind_hex},
		{"*:hex PNG:image", img, kind_picture, kind_hex},
		{"png:text png:image", img, kind_picture, kind_hex},
		{"binary:text", binary, kind_text, kind_text},
		{"binary:text", img, kind_picture, kind_text},
		// images in text formats are images only if asked for by name
		{"*:image", text_img, kind_text, kind_text},
		{"ppm:image", text_img, kind_picture, kind_text},
		{"ppm:hex", text_img, kind_hex, kind_text},
		{"*:hex binary:hex", "text", kind_text, kind_text},
	} {
		h, err := parse_show_as(c.show_as)
		if err != nil {
			t.Fatal(err)
		}
		if kind, fallback := kind_of_file(open_data(t, []byte(c.data)), h); kind != c.kind || fallback != c.fallback {
			t.Fatalf("%q: %d %d instead of %d %d", c.show_as, kind, fallback, c.kind, c.fallback)
		}
	}
	for _, bad := range []string{"png", "png:", "png:jpeg", "svg:image", "binary:image", ":hex"} {
		if _, err := parse_show_as(bad); err == nil {
			t.Fatalf("no error for: %q", bad)
		}
	}
	// every format that can be decoded has a name
	for _, format := range []string{"png", "jpeg", "gif", "webp", "jxl", "tiff", "bmp", "pbm", "pgm", "ppm", "pam"} {
		if image_format_names[format] != format {
			t.Fatalf("no name for: %s", format)
		}
	}
}

func TestFileKind(t *testing.T) {
	for _, c := range []struct {
		name, data string
		expected   file_kind
	}{
		{"empty", "", kind_text},
		{"text", "hello\r\n\tworld\f", kind_text},
		{"UTF-8", "h\u00e9llo \u2014 w\u00f6rld", kind_text},
		{"Latin-1", "caf\xe9 cr\xe8me br\xfbl\xe9e", kind_text},
		{"escape codes", "\x1b[31mred\x1b[m\x1b]8;;\a caf\xe9", kind_text},
		{"ELF", "\x7fELF\x02\x01\x01\x00", kind_hex},
		{"control codes", strings.Repeat("\x01\x02ab\xff", 10), kind_hex},
		{"corrupt image", string(png_data(t, 4, 3)[:20]), kind_hex},
		{"image", string(png_data(t, 4, 3)), kind_picture},
		// a char cut by the end of what is looked at
		{"long text", "a" + strings.Repeat("\u2014", sniff_size), kind_text},
	} {
		if got, _ := kind_of_file(open_data(t, []byte(c.data)), default_handling(t)); got != c.expected {
			t.Fatalf("%s: detected as: %d", c.name, got)
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if got, _ := kind_of_file(r, default_handling(t)); got != kind_text {
		t.Fatalf("a pipe detected as: %d", got)
	}
}

func TestHexDump(t *testing.T) {
	data := make([]byte, 0, 1000)
	for i := range cap(data) {
		data = append(data, byte(i*7))
	}
	plain := func(d []byte) string { return wcswidth.StripEscapeCodes(string(d)) }
	// the same whatever the pieces it is read in
	whole := plain(new_hex_dumper(0).decode(data, true))
	h, pieces := new_hex_dumper(0), strings.Builder{}
	for rest, n := data, 1; len(rest) > 0; n += 3 {
		n = min(n, len(rest))
		pieces.WriteString(plain(h.decode(rest[:n], len(rest) == n)))
		rest = rest[n:]
	}
	if d := cmp.Diff(whole, pieces.String()); d != "" {
		t.Fatal(d)
	}
	if exe, err := exec.LookPath("hexdump"); err == nil {
		cmd := exec.Command(exe, "-C", "-v")
		cmd.Stdin = bytes.NewReader(data)
		if out, err := cmd.Output(); err == nil {
			// it ends with the size
			expected := string(out[:bytes.LastIndexByte(out[:len(out)-1], '\n')+1])
			if d := cmp.Diff(expected, whole); d != "" {
				t.Fatal(d)
			}
		}
	}

	// data after the end, when following, is in its own row, aligned
	h = new_hex_dumper(0x1ffffffff0)
	got := plain(h.decode([]byte("ab"), true)) + plain(h.decode(nil, true)) + plain(h.decode([]byte("cdefghijklmnop+"), true))
	expected := "" +
		"1ffffffff0  61 62                                             |ab|\n" +
		"1ffffffff2        63 64 65 66 67 68  69 6a 6b 6c 6d 6e 6f 70  |  cdefghijklmnop|\n" +
		"2000000000  2b                                                |+|\n"
	if d := cmp.Diff(expected, got); d != "" {
		t.Fatal(d)
	}

	// no more than the limit is dumped
	h = new_hex_dumper(0)
	h.limit = 20
	if got := plain(h.decode(data[:20], true)); strings.Count(got, "\n") != 2 || h.full() {
		t.Fatalf("data as large as the limit truncated: %s", got)
	}
	h = new_hex_dumper(0)
	h.limit = 20
	rows := strings.Split(plain(h.decode(data[:100], false)), "\n")
	if len(rows) != 4 || !strings.HasPrefix(rows[1], "00000010  70 77 7e 85     ") || !strings.HasPrefix(rows[2], "Only") || !h.full() || len(h.decode(data, true)) != 0 {
		t.Fatalf("limit not applied: %#v", rows)
	}
}

// A file is dumped as it is read, and F continues the dump as the file grows
func TestHexDumpInput(t *testing.T) {
	f := open_data(t, []byte("\x00abc"))
	s := NewSource()
	opts := input_options{}
	opts.kind, _ = kind_of_file(f, default_handling(t))
	opts.decoders = new_input_decoders(opts)
	offset := int64(-1)
	opts.stopped = func(o int64) { offset = o }
	if err := read_input(f, s, opts, func() {}); err != nil {
		t.Fatal(err)
	}
	g, err := os.OpenFile(f.Name(), os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = g.WriteString("def"); err != nil {
		t.Fatal(err)
	}
	if _, err = g.Seek(offset, 0); err != nil {
		t.Fatal(err)
	}
	opts.offset = offset
	opts.decoders = new_input_decoders(opts)
	if err = read_input(g, s, opts, func() {}); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if _, err = s.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	expected := "" +
		"00000000  00 61 62 63                                       |.abc|\n" +
		"00000004              64 65 66                              |    def|\n"
	if d := cmp.Diff(expected, wcswidth.StripEscapeCodes(b.String())); d != "" {
		t.Fatal(d)
	}
}
