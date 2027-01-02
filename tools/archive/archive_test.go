// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package archive

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zip"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

var _ = fmt.Print

// The output of: printf 'some text\n' | bzip2, as Go cannot compress it
const bzip2_text = "QlpoOTFBWSZTWRBpYvUAAANRgAAQQAACAoxAIAAiAxqEMCJy1xgeLuSKcKEgINLF6g=="

func tar_data(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range []tar.Header{
		{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "dir/a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5},
		{Name: "sym", Typeflag: tar.TypeSymlink, Linkname: "dir/a"},
		{Name: "hard", Typeflag: tar.TypeLink, Linkname: "dir/a"},
		{Name: "lost", Typeflag: tar.TypeLink, Linkname: "missing"},
		// the same name again
		{Name: "dir/a", Typeflag: tar.TypeReg, Mode: 0o644, Size: 5},
	} {
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := fmt.Fprintf(w, "data%d", b.Len()/2000); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A RAR 4 archive with the data stored, not compressed
func rar_data(names ...string) []byte {
	block := func(kind byte, flags uint16, body []byte, data string) []byte {
		b := binary.LittleEndian.AppendUint16([]byte{kind}, flags)
		b = binary.LittleEndian.AppendUint16(b, uint16(7+len(body)))
		b = append(b, body...)
		ans := binary.LittleEndian.AppendUint16(nil, uint16(crc32.ChecksumIEEE(b)))
		return append(append(ans, b...), data...)
	}
	ans := append([]byte("Rar!\x1a\x07\x00"), block(0x73, 0, make([]byte, 6), "")...)
	for _, name := range names {
		data := "data of " + name
		h := binary.LittleEndian.AppendUint32(nil, uint32(len(data)))
		h = binary.LittleEndian.AppendUint32(h, uint32(len(data)))
		h = append(h, 3) // Unix
		h = binary.LittleEndian.AppendUint32(h, crc32.ChecksumIEEE([]byte(data)))
		h = binary.LittleEndian.AppendUint32(h, 0)
		h = append(h, 20, 0x30)
		h = binary.LittleEndian.AppendUint16(h, uint16(len(name)))
		h = binary.LittleEndian.AppendUint32(h, 0o100644)
		ans = append(ans, block(0x74, 0x8000, append(h, name...), data)...)
	}
	return append(ans, block(0x7b, 0x4000, nil, "")...)
}

func zip_data(t *testing.T, names ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, name := range names {
		f, err := w.Create(name)
		if err == nil && !strings.HasSuffix(name, "/") {
			_, err = io.WriteString(f, "data of "+name)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func compressed(t *testing.T, c Compression, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	var w io.WriteCloser
	var err error
	switch c {
	case Gzip:
		w = gzip.NewWriter(&b)
	case Xz:
		w, err = xz.NewWriter(&b)
	case Zstd:
		w, err = zstd.NewWriter(&b)
	default:
		return data
	}
	if err == nil {
		_, err = w.Write(data)
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func open_archive(data []byte) *Archive {
	r := bytes.NewReader(data)
	return New(r, r.Size(), Detect(r, r.Size()), "")
}

// The entries, and the data of those that are files
func contents(t *testing.T, a *Archive) (ans []string) {
	t.Helper()
	var entries []Entry
	if err := a.List(t.Context(), 0, func(e Entry) bool { entries = append(entries, e); return true }); err != nil {
		t.Fatal(err)
	}
	for i, e := range entries {
		desc := e.Name
		if e.LinkTarget != "" {
			desc += " -> " + e.LinkTarget
		}
		if e.IsFile() {
			r, err := a.Open(t.Context(), i, e.Name)
			if err != nil {
				desc += ": " + err.Error()
			} else {
				data, err := io.ReadAll(r)
				if err == nil {
					err = r.Close()
				}
				if err != nil {
					t.Fatal(err)
				}
				desc += ": " + string(data)
			}
		}
		ans = append(ans, desc)
	}
	return
}

func TestArchiveContents(t *testing.T) {
	tar_contents := []string{
		"dir/", "dir/a: data0", "sym -> dir/a", "hard -> dir/a: data0",
		"lost -> missing: the file it is a link to, missing, is not in the archive", "dir/a: data1",
	}
	for _, c := range []Compression{Uncompressed, Gzip, Xz, Zstd} {
		data := compressed(t, c, tar_data(t))
		if got := Detect(bytes.NewReader(data), int64(len(data))); got != (Type{Tar, c}) {
			t.Fatalf("detected as: %v", got)
		}
		if d := cmp.Diff(tar_contents, contents(t, open_archive(data))); d != "" {
			t.Fatalf("compression %v: %s", c, d)
		}
	}
	if d := cmp.Diff([]string{"a: data of a", "b/c: data of b/c"}, contents(t, open_archive(rar_data("a", "b/c")))); d != "" {
		t.Fatal(d)
	}
	a := open_archive(zip_data(t, "a", "b/", "../c"))
	if d := cmp.Diff([]string{"a: data of a", "b/", "../c: data of ../c"}, contents(t, a)); d != "" {
		t.Fatal(d)
	}
	for _, a := range []*Archive{a, open_archive(tar_data(t))} {
		for _, n := range []int{-1, 100} {
			if r, err := a.Open(t.Context(), n, "x"); err == nil {
				r.Close()
				t.Fatalf("opened an entry that does not exist: %d", n)
			}
		}
	}

	// what is before the place where it is cut is listed
	var names []string
	err := open_archive(tar_data(t)[:700]).List(t.Context(), 0, func(e Entry) bool { names = append(names, e.Name); return true })
	if err == nil || len(names) != 1 {
		t.Fatalf("cut archive: %v %v", names, err)
	}
}

func TestEncryptedZip(t *testing.T) {
	data := zip_data(t, "a")
	// the flags in the header of the file, and in the directory
	data[6] |= 1
	data[bytes.Index(data, []byte("PK\x01\x02"))+8] |= 1
	if _, err := open_archive(data).Open(t.Context(), 0, "a"); !errors.Is(err, ErrEncrypted) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDetect(t *testing.T) {
	bz, err := base64.StdEncoding.DecodeString(bzip2_text)
	if err != nil {
		t.Fatal(err)
	}
	long := []byte(strings.Repeat("some text\n", 100))
	for name, tc := range map[string]struct {
		data     []byte
		expected Type
	}{
		"empty":              {nil, Type{}},
		"text":               {long, Type{}},
		"NUL bytes":          {make([]byte, 2048), Type{}},
		"text like bzip2":    {[]byte("BZh9 is not it"), Type{}},
		"corrupt gzip":       {[]byte("\x1f\x8b\x08 this is not compressed"), Type{}},
		"zip":                {zip_data(t, "a"), Type{Container: Zip}},
		"empty zip":          {zip_data(t), Type{Container: Zip}},
		"rar":                {rar_data("a"), Type{Container: Rar}},
		"bzip2":              {bz, Type{Compression: Bzip2}},
		"gzip":               {compressed(t, Gzip, long), Type{Compression: Gzip}},
		"gzip of little":     {compressed(t, Gzip, []byte("x")), Type{Compression: Gzip}},
		"gzip of nothing":    {compressed(t, Gzip, nil), Type{Compression: Gzip}},
		"xz":                 {compressed(t, Xz, long), Type{Compression: Xz}},
		"zstd":               {compressed(t, Zstd, long), Type{Compression: Zstd}},
		"compressed tar":     {compressed(t, Zstd, tar_data(t)), Type{Tar, Zstd}},
		"zip that is gziped": {compressed(t, Gzip, zip_data(t, "a")), Type{Compression: Gzip}},
	} {
		if got := Detect(bytes.NewReader(tc.data), int64(len(tc.data))); got != tc.expected {
			t.Fatalf("%s: detected as %v", name, got)
		}
		// the same as it comes in pieces, never as something else before it is known
		if tc.expected == (Type{}) {
			continue
		}
		for n := 1; n <= len(tc.data); n++ {
			got, partial := DetectStart(tc.data[:n], n == len(tc.data))
			if !partial && got != tc.expected {
				t.Fatalf("%s: detected from %d bytes as %v", name, n, got)
			}
			if !partial {
				break
			}
		}
	}
	d, err := Decompress(bytes.NewReader(bz), Bzip2)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := io.ReadAll(d); err != nil || string(text) != "some text\n" {
		t.Fatalf("bzip2: %q %v", text, err)
	}
}

func TestDisplayName(t *testing.T) {
	for name, expected := range map[string]string{
		"a/b c": "a/b c", "x\x1b]52;\x07\n": "x␛]52;␇␤", "caf\xe9": "636166E9",
	} {
		if got := DisplayName(name); got != expected {
			t.Fatalf("%q != %q", got, expected)
		}
	}
}
