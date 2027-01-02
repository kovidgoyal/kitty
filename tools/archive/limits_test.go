// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

func make_tar(t *testing.T, headers ...tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range headers {
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.CopyN(w, strings.NewReader(strings.Repeat("x", int(h.Size))), h.Size); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The names listed before the error
func list_names(t *testing.T, ctx context.Context, a *Archive, max_unpacked int64) (names []string, err error) {
	t.Helper()
	err = a.List(ctx, max_unpacked, func(e Entry) bool { names = append(names, e.Name); return true })
	return
}

func TestListingLimits(t *testing.T) {
	defer func(orig int) { max_entries = orig }(max_entries)
	max_entries = 2
	files := make_tar(t, tar.Header{Name: "a"}, tar.Header{Name: "b"}, tar.Header{Name: "c"})
	for _, data := range [][]byte{files, zip_data(t, "a", "b", "c"), rar_data("a", "b", "c")} {
		names, err := list_names(t, t.Context(), open_archive(data), 0)
		if err == nil || !slices.Equal(names, []string{"a", "b"}) {
			t.Fatalf("the number of entries is not limited: %v %v", names, err)
		}
	}
	big := compressed(t, Gzip, make_tar(t, tar.Header{Name: "big", Size: 3 << 20}, tar.Header{Name: "b"}))
	names, err := list_names(t, t.Context(), open_archive(big), 1<<20)
	if err == nil || !strings.Contains(err.Error(), "first 1 MiB") || !slices.Equal(names, []string{"big"}) {
		t.Fatalf("what is decompressed is not limited: %v %v", names, err)
	}
	if names, err = list_names(t, t.Context(), open_archive(big), 0); err != nil || len(names) != 2 {
		t.Fatalf("limited without a limit: %v %v", names, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	a := open_archive(big)
	err = a.List(ctx, 0, func(e Entry) bool { cancel(); return true })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("listing was not cancelled: %v", err)
	}
	if r, err := a.Open(ctx, 1, "b"); !errors.Is(err, context.Canceled) {
		t.Fatalf("opening was not cancelled: %v %v", r, err)
	}
}

// Following a chain of links one by one takes time that is quadratic in its length
func TestHardLinkChain(t *testing.T) {
	headers := []tar.Header{{Name: "0", Size: 1}}
	for i := 1; i < 5000; i++ {
		headers = append(headers, tar.Header{Name: fmt.Sprint(i), Typeflag: tar.TypeLink, Linkname: fmt.Sprint(i - 1)})
	}
	walks := 0
	data := make_tar(t, headers...)
	a := New(counting_reader{bytes.NewReader(data), &walks}, int64(len(data)), Type{Container: Tar}, "")
	r, err := a.Open(t.Context(), len(headers)-1, fmt.Sprint(len(headers)-1))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if text, err := io.ReadAll(r); err != nil || string(text) != "x" || walks != 2 {
		t.Fatalf("read %q with %d walks: %v", text, walks, err)
	}
}

// Counts the reads of the start of the data
type counting_reader struct {
	io.ReaderAt
	count *int
}

func (self counting_reader) ReadAt(buf []byte, pos int64) (int, error) {
	if pos == 0 {
		*self.count++
	}
	return self.ReaderAt.ReadAt(buf, pos)
}

func TestChangedArchive(t *testing.T) {
	for _, data := range [][]byte{make_tar(t, tar.Header{Name: "a"}), zip_data(t, "a"), rar_data("a")} {
		if _, err := open_archive(data).Open(t.Context(), 0, "b"); !errors.Is(err, ErrChanged) {
			t.Fatalf("opened an entry with another name: %v", err)
		}
	}
}

// A RAR 5 archive with files that need a dictionary of 1 GiB, and have no data
func rar_with_large_dictionaries(count int) []byte {
	block := func(body []byte) []byte {
		b := append(binary.AppendUvarint(nil, uint64(len(body))), body...)
		return append(binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(b)), b...)
	}
	ans := append([]byte("Rar!\x1a\x07\x01\x00"), block([]byte{1, 0, 0})...)
	for range count {
		// the kind of block, its flags, and those of the file
		h := binary.AppendUvarint([]byte{2, 0, 0}, 1<<40)
		h = binary.AppendUvarint(append(h, 0), 1<<7|13<<10)
		ans = append(ans, block(append(h, 1, 1, 'f'))...)
	}
	return append(ans, block([]byte{5, 0, 0})...)
}

func TestRar(t *testing.T) {
	// takes minutes if the dictionary is cleared for each file
	data := rar_with_large_dictionaries(20000)
	if names, err := list_names(t, t.Context(), open_archive(data), 0); err != nil || len(names) != 20000 {
		t.Fatalf("listed %d files: %v", len(names), err)
	}
	// when it is corrupt nothing that large is allocated
	if names, err := list_names(t, t.Context(), open_archive(data[:len(data)-12]), 0); err == nil || len(names) != 0 {
		t.Fatalf("listed %d files: %v", len(names), err)
	}
	// files before the place where it is cut are listed
	data = rar_data("a", "b", "c")
	cut := data[:len(data)-30]
	if names, err := list_names(t, t.Context(), open_archive(cut), 0); err == nil || !slices.Equal(names, []string{"a", "b"}) {
		t.Fatalf("listed: %v %v", names, err)
	}
	// solid archives are read from the start
	a := open_archive(solid_rar(rar_data("a", "b", "c")))
	if files, err := a.rar(); err != nil || !files[1].Solid {
		t.Fatalf("not solid: %v", err)
	}
	if got := contents(t, a); !slices.Equal(got, []string{"a: data of a", "b: data of b", "c: data of c"}) {
		t.Fatalf("read: %q", got)
	}
	// the data that was listed is read, not what is at its path now, and special files are not read
	path := filepath.Join(t.TempDir(), "a.part1.rar")
	if err := os.WriteFile(path, rar_data("z"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(filepath.Dir(path), "a.part2.rar"), 0o600); err != nil {
		t.Fatal(err)
	}
	data = rar_data("a", "b")
	a = New(bytes.NewReader(data), int64(len(data)), Type{Container: Rar}, path)
	if got := contents(t, a); !slices.Equal(got, []string{"a: data of a", "b: data of b"}) {
		t.Fatalf("read: %q", got)
	}
}

// Set the flag that a file depends on those before it for all files of data from rar_data()
func solid_rar(data []byte) []byte {
	for pos := 7; pos+7 <= len(data); {
		b := data[pos:]
		size := int(binary.LittleEndian.Uint16(b[5:]))
		next := pos + size
		if b[2] == 0x74 {
			next += int(binary.LittleEndian.Uint32(b[7:]))
			b[3] |= 0x10
			binary.LittleEndian.PutUint16(b, uint16(crc32.ChecksumIEEE(b[2:size])))
		}
		pos = next
	}
	return data
}
