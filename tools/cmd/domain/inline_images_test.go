// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kovidgoyal/go-shm/v3"
	"github.com/kovidgoyal/kitty/tools/pixelzstd"
)

var _ = fmt.Print

func image_command(keys, payload string) string {
	return graphics_command_start + keys + ";" + base64.StdEncoding.EncodeToString([]byte(payload)) + string_terminator
}

// What is sent for a file that the client is not to read
func unreadable_image_command(keys string) string {
	return image_command(keys+",t=f,m=0", unreadable_image_file)
}

// A PNG image of noise, so that it is large, and the start of it, which is not a valid one
func noise_png(t *testing.T) (valid, truncated string) {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for i, x := 0, uint32(1); i < len(img.Pix); i++ {
		x = x*1664525 + 1013904223
		img.Pix[i] = byte(x >> 24)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.String(), b.String()[:b.Len()/2]
}

func TestInlineImages(t *testing.T) {
	large := strings.Repeat("0123456789abcdef", 1024)
	var noise bytes.Buffer // does not compress well
	for i := range 4096 {
		noise.WriteByte(byte(i * i >> 3))
	}
	var reads []string
	valid_png, truncated_png := noise_png(t)
	var tiny_png bytes.Buffer
	if err := png.Encode(&tiny_png, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write([]byte(large)) // 64x64 RGBA pixels
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"small": "123456789012", "large": large, "noise": noise.String(), "zlib": z.String(),
		"png": tiny_png.String(), "large png": valid_png, "truncated png": truncated_png,
	}
	read := func(tt byte, name string, offset, size uint32, max_to_read uint64) ([]byte, bool) {
		reads = append(reads, fmt.Sprintf("%c:%s:%d:%d:%d", tt, name, offset, size, max_to_read))
		data, found := files[name]
		return []byte(data[:min(uint64(len(data)), max_to_read)]), found
	}
	run := func(chunks ...string) string {
		reads = nil
		i := image_inliner{read: read}
		ans := ""
		for _, c := range chunks {
			ans += string(i.process([]byte(c)))
		}
		return ans + string(i.pending)
	}
	expect := func(got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("Unexpected output:\n%#v !=\n%#v", got, want)
		}
	}
	for _, x := range []struct{ data, want, read string }{
		{image_command("a=T,f=24,t=f,s=2,v=2,q=2", "small"), image_command("a=T,f=24,s=2,v=2,q=2,m=0", files["small"]), "f:small:0:0:12"},
		{image_command("t=s,O=3,s=1,v=3,S=12,i=7", "small"), image_command("s=1,v=3,i=7,m=0", files["small"]), "s:small:3:12:12"},
		{image_command("a=q,f=100,t=t,i=1", "png"), image_command("a=q,f=100,i=1,m=0", files["png"]), "t:png:0:0:400000000"},
		// the client reports the same error as if it could not read the file, whatever the reason
		{image_command("f=100,t=f,i=1", "missing"), unreadable_image_command("f=100,i=1"), "f:missing:0:0:400000000"},
		{image_command("f=100,t=f,i=1", "small"), unreadable_image_command("f=100,i=1"), "f:small:0:0:400000000"},
		{image_command("f=24,t=f,s=2,v=2,o=z,i=1", "small"), unreadable_image_command("f=24,s=2,v=2,o=z,i=1"), "f:small:0:0:400000000"},
		// too short
		{image_command("f=24,t=f,s=2,v=3", "small"), unreadable_image_command("f=24,s=2,v=3"), "f:small:0:0:18"},
		// only the pixels are read, as the client refuses more
		{image_command("f=8,t=f,s=2,v=2", "small"), image_command("f=8,s=2,v=2,m=0", files["small"][:4]), "f:small:0:0:4"},
		{"\x1b_Gt=f,f=100;!!\x1b\\", unreadable_image_command("f=100"), ""},
	} {
		data, want := "a\x1b[31m"+x.data+"b"+x.data+"\x1b", "a\x1b[31m"+x.want+"b"+x.want+"\x1b"
		expect(run(data), want)
		if x.read != "" {
			expect(strings.Join(reads, " "), x.read+" "+x.read)
		}
		for i := range data {
			expect(run(data[:i], data[i:]), want)
		}
		expect(run(strings.Split(data, "")...), want)
	}
	for _, x := range []string{
		"plain", "\x1b[m\x1b_", "\x1b_Ga=T,t=d,f=24;AAAA\x1b\\x", "\x1b_Ga=d\x1b\\", "\x1b_Gt=f;abc", "\x1b_@kitty-cmd{}\x1b\\",
		"\x1b_Gt=f;" + strings.Repeat("x", 2*max_file_graphics_command_size), "\x1b_G" + strings.Repeat("x", 2*max_file_graphics_command_size),
	} {
		expect(run(x), x)
		expect(run(strings.Split(x, "")...), x)
	}

	// chunks and compression
	decode := func(output string) (first_keys string, data []byte) {
		t.Helper()
		commands := strings.Split(strings.TrimSuffix(output, string_terminator), string_terminator)
		for i, c := range commands {
			keys, payload, _ := strings.Cut(strings.TrimPrefix(c, graphics_command_start), ";")
			more := "m=1"
			if i == len(commands)-1 {
				more = "m=0"
			}
			if i == 0 {
				first_keys = strings.TrimSuffix(keys, ","+more)
			} else {
				expect(keys, "a=f,q=1,"+more)
			}
			if len(payload) > graphics_chunk_size {
				t.Fatalf("The chunk is too large: %d", len(payload))
			}
			d, err := base64.StdEncoding.DecodeString(payload)
			if err != nil {
				t.Fatal(err)
			}
			data = append(data, d...)
		}
		return
	}
	keys, data := decode(run(image_command("a=f,q=1,t=f,f=32,s=64,v=64", "large")))
	keys, o, _ := strings.Cut(keys, ",o=")
	expect(keys, "a=f,q=1,f=32,s=64,v=64")
	data, err := pixelzstd.Decompress(data, uint64(len(large)), o[0], 64, 4)
	if err != nil {
		t.Fatal(err)
	}
	expect(string(data), large)
	// files that can be loaded are sent as they are, others are not sent
	for _, x := range []struct {
		keys, name string
		ok         bool
	}{
		{"a=f,q=1,f=100", "large png", true},
		{"a=f,q=1,f=100", "truncated png", false},
		{"a=f,q=1,f=100", "large", false},
		{"a=f,q=1,o=z,f=32,s=64,v=64", "zlib", true},
		{"a=f,q=1,o=z,f=32,s=9,v=9", "zlib", false},
		{"a=f,q=1,o=z,f=32,s=64,v=64", "noise", false},
	} {
		output := run(image_command(x.keys+",t=f", x.name))
		if !x.ok {
			expect(output, unreadable_image_command(x.keys))
			continue
		}
		keys, data = decode(output)
		expect(keys, x.keys)
		expect(string(data), files[x.name])
	}
}

// The files of programs are read, and removed, by the daemon when the client is on another computer
//
//kitty:race
func TestDomainInlineImages(t *testing.T) {
	d := run_daemon(t)
	c := d.connect(func(h *HelloArgs) { h.InlineImages = true })
	pixels := strings.Repeat("abcd", 12)
	m, err := shm.CreateTemp("kitty-domain-test-", uint64(len(pixels)))
	if err != nil {
		t.Skipf("cannot create shared memory: %s", err)
	}
	name := m.Name()
	copy(m.Slice(), pixels)
	_ = m.Close()
	defer func() { _ = shm.ShmUnlink(name) }()
	image := filepath.Join(t.TempDir(), "image")
	if err = os.WriteFile(image, []byte(pixels), 0o600); err != nil {
		t.Fatal(err)
	}
	encode := func(x string) string { return base64.StdEncoding.EncodeToString([]byte(x)) }
	uid, conn := c.run(`printf '\033_Ga=T,f=24,s=4,v=4,q=2,t=s;%s\033\\one' "$SHM"; printf '\033_Ga=T,f=24,s=4,v=4,q=2,t=f;%.4s' "$IMAGE"
read x; printf '%s\033\\two' "${IMAGE#????}"; read x`,
		func(a *NewWindowArgs) { a.Env = append(a.Env, "SHM="+encode(name), "IMAGE="+encode(image)) })
	want := image_command("a=T,f=24,s=4,v=4,q=2,m=0", pixels)
	if got := read_until(t, conn, "one"); got != want+"one" {
		t.Fatalf("Unexpected output: %#v", got)
	}
	eventually(t, "the shared memory to be removed", func() bool {
		m, err := shm.Open(name, 0)
		if err == nil {
			_ = m.Close()
		}
		return err != nil
	})
	eventually(t, "the start of the command", func() bool {
		w := d.find_window(uid)
		w.mu.Lock()
		defer w.mu.Unlock()
		return !w.parser.InGroundState()
	})
	// the start of the command is in the state
	conn, _ = c.attach(uid)
	write(t, conn, "\r")
	if got := read_until(t, conn, "two"); !strings.Contains(got, want) || strings.Contains(got, "t=f") {
		t.Fatalf("Unexpected output: %#v", got)
	}
	if _, err = os.Stat(image); err != nil {
		t.Fatal(err)
	}
}

func TestIndexGraphicsCommand(t *testing.T) {
	for _, data := range []string{
		"", "\x1b", "\x1b_", "\x1b_G", "a\x1b_Ga=T", "\x1b_x\x1b_G", "\x1b_\x1b_G", "\x1b\x1b_G",
		"snake_case\x1b[m_G", strings.Repeat("\x1b[31m_", 40) + "\x1b_G",
	} {
		if expected, actual := strings.Index(data, graphics_command_start), index_graphics_command([]byte(data)); expected != actual {
			t.Errorf("Failed for %q: expected: %d != actual: %d", data, expected, actual)
		}
	}
}
