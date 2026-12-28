// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/3rdparty/go/base64"
	"github.com/kovidgoyal/kitty/tools/pixelzstd"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/exp/rand"
)

var _ = fmt.Print

func from_full_apc_escape_code(raw string) *GraphicsCommand {
	return GraphicsCommandFromAPC([]byte(raw[2 : len(raw)-2]))
}

func TestGraphicsCommandSerialization(t *testing.T) {
	gc := &GraphicsCommand{}

	test_serialize := func(payload string, vals ...string) {
		expected := "\033_G" + strings.Join(vals, ",")
		if payload != "" {
			expected += ";" + base64.RawStdEncoding.EncodeToString([]byte(payload))
		}
		expected += "\033\\"
		if diff := cmp.Diff(expected, gc.AsAPC([]byte(payload))); diff != "" {
			t.Fatalf("Failed to write vals: %#v with payload: %#v\n%s", vals, payload, diff)
		}
	}

	test_chunked_payload := func(payload []byte) {
		c := &GraphicsCommand{}
		data := c.AsAPC([]byte(payload))
		encoded := strings.Builder{}
		compressed := false
		is_first := true
		for {
			idx := strings.Index(data, "\033_")
			if idx < 0 {
				break
			}
			l := strings.Index(data, "\033\\")
			apc := data[idx+2 : l]
			data = data[l+2:]
			g := GraphicsCommandFromAPC([]byte(apc))
			if is_first {
				compressed = g.Compression() != 0
				is_first = false
			}
			encoded.WriteString(g.ResponseMessage())
			if g.m == GRT_more_nomore {
				break
			}
		}
		if len(data) > 0 {
			t.Fatalf("Unparsed remnant: %#v", string(data))
		}
		decoded, err := base64.RawStdEncoding.DecodeString(encoded.String())
		if err != nil {
			t.Fatalf("Encoded data not valid base-64 with error: %v", err)
		}
		if compressed {
			b := bytes.Buffer{}
			b.Write(decoded)
			r, _ := zlib.NewReader(&b)
			o := bytes.Buffer{}
			if _, err = io.Copy(&o, r); err != nil {
				t.Fatal(err)
			}
			r.Close()
			decoded = o.Bytes()
		}
		if diff := cmp.Diff(payload, decoded); diff != "" {
			t.Fatalf("Decoded payload does not match original\nlen decoded=%d len payload=%d", len(decoded), len(payload))
		}
	}

	test_serialize("")
	gc.SetTransmission(GRT_transmission_sharedmem).SetAction(GRT_action_query).SetZIndex(-3).SetWidth(33).SetImageId(11)
	test_serialize("abcd", "a=q", "t=s", "w=33", "i=11", "z=-3")
	q := from_full_apc_escape_code(gc.AsAPC([]byte("abcd")))
	if diff := cmp.Diff(gc.AsAPC(nil), q.AsAPC(nil)); diff != "" {
		t.Fatalf("Parsing failed:\n%s", diff)
	}
	if diff := cmp.Diff(q.response_message, base64.RawStdEncoding.EncodeToString([]byte("abcd"))); diff != "" {
		t.Fatalf("Failed to parse payload:\n%s", diff)
	}

	for _, x := range []struct {
		f GRT_f
		s string
	}{{GRT_format_indexed, "f=8"}, {GRT_format_indexed_alpha, "f=16"}} {
		gc = &GraphicsCommand{}
		gc.SetFormat(x.f).SetDataWidth(2).SetDataHeight(1)
		test_serialize("ab", x.s, "s=2", "v=1")
		if q = from_full_apc_escape_code(gc.AsAPC(nil)); q.Format() != x.f {
			t.Fatalf("Failed to parse format %s, got: %s", x.s, q.Format())
		}
	}

	test_chunked_payload([]byte("abcd"))
	data := make([]byte, 8111)
	_, _ = rand.Read(data)
	test_chunked_payload(data)
	test_chunked_payload([]byte(strings.Repeat("a", 8007)))

}

func split_apcs(data string) (ans []*GraphicsCommand) {
	for _, apc := range strings.SplitAfter(data, "\033\\") {
		if apc != "" {
			ans = append(ans, from_full_apc_escape_code(apc))
		}
	}
	return
}

func TestGraphicsCommandZstd(t *testing.T) {
	const width, height = 64, 64
	for _, x := range []struct {
		format   GRT_f
		channels int
	}{{GRT_format_rgba, 4}, {GRT_format_rgb, 3}, {GRT_format_indexed_alpha, 2}, {GRT_format_indexed, 1}} {
		pixels := make([]byte, width*height*x.channels)
		for i := range pixels {
			pixels[i] = byte(i / (width * x.channels))
		}
		gc := &GraphicsCommand{UseZstd: true}
		gc.SetFormat(x.format).SetDataWidth(width).SetDataHeight(height)
		cmds := split_apcs(gc.AsAPC(pixels))
		if len(cmds) != 1 {
			t.Fatalf("Unexpected number of commands for %d channels: %d", x.channels, len(cmds))
		}
		o := cmds[0].Compression()
		if o != GRT_compression_zstd && o != GRT_compression_zstd_planar {
			t.Fatalf("Data with %d channels not compressed with zstd: %s", x.channels, o)
		}
		data, err := base64.RawStdEncoding.DecodeString(cmds[0].ResponseMessage())
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := pixelzstd.Decompress(data, uint64(len(pixels)), o.String()[0], width, x.channels)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(pixels, decoded) {
			t.Fatalf("Data with %d channels did not round trip", x.channels)
		}
		// data that is not the pixels of the image must not be compressed with zstd
		gc.SetDataHeight(height + 1)
		if o := split_apcs(gc.AsAPC(pixels))[0].Compression(); o != GRT_compression_zlib {
			t.Fatalf("Unexpected compression for data of the wrong size: %s", o)
		}
	}
}

func TestZstdSupportQueries(t *testing.T) {
	var z ZstdSupport
	out := strings.Builder{}
	if err := z.WriteQueries(&out, GraphicsCommand{}, 7); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff("\033_Ga=q,o=s,i=7,e=t\033\\\033_Ga=q,o=p,i=8,e=t\033\\", out.String()); diff != "" {
		t.Fatalf("Incorrect queries:\n%s", diff)
	}
	reply := func(keys string) bool {
		return z.HandleResponse(GraphicsCommandFromAPC([]byte("G" + keys)))
	}
	for _, x := range []struct {
		replies   []string
		supported bool
	}{
		{[]string{"i=7,e=t,o=s;OK", "i=8,e=t,o=p;OK"}, true},
		{[]string{"i=7,e=t,o=s;OK", "i=8,e=t;OK"}, false},
		{[]string{"i=7,e=t,o=s;OK"}, false},
		// a terminal that ignores e
		{[]string{"i=7;OK", "i=8;OK"}, false},
		{[]string{"i=7;ENODATA:no data", "i=8;ENODATA:no data"}, false},
	} {
		if err := z.WriteQueries(&out, GraphicsCommand{}, 7); err != nil {
			t.Fatal(err)
		}
		if reply("i=9;OK") {
			t.Fatal("Reply to some other command taken as a reply to a query")
		}
		for _, r := range x.replies {
			if !reply(r) {
				t.Fatalf("Reply not handled: %s", r)
			}
		}
		if z.Supported() != x.supported {
			t.Fatalf("Incorrect support for replies: %v", x.replies)
		}
	}
}
