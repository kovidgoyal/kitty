// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/archive"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/ulikunitz/xz"
	"golang.org/x/image/tiff"
	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// A pager showing the path
func path_app(t *testing.T, path string) *app {
	t.Helper()
	a := selection_app(t, "", 60, 20)
	a.file_opts.input.handling = default_handling(t)
	a.file_opts.input.handling.other_files = true
	a.on_graphics_known()
	a.set_files([]string{path})
	a.files.files[0].doc = nil
	if err := a.show_file(0); err != nil {
		t.Fatal(err)
	}
	wait_for_input(t, a)
	return a
}

//kitty:race
func TestFolder(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.MkdirAll(filepath.Join(base, "Sub", "deep"), 0o700))
	check(os.WriteFile(filepath.Join(base, "b.txt"), []byte("b\n"), 0o600))
	check(os.WriteFile(filepath.Join(base, "Sub", "x\x1by"), []byte("x\n"), 0o600))
	check(os.WriteFile(filepath.Join(base, "a.zip"), []byte(test_zip(t, test_file{"z", "z\n"})), 0o600))
	check(os.Symlink("Sub", filepath.Join(base, "link")))
	check(os.Symlink("missing", filepath.Join(base, "m")))
	check(unix.Mkfifo(filepath.Join(base, "fifo"), 0o600))
	const text = "a.zip\nb.txt\nfifo\nlink -> Sub\nm -> missing\nSub/\n"
	a := path_app(t, base)
	expect_shown(t, a, base, text)
	var urls []string
	for _, r := range a.frame.Info {
		for _, l := range r.links {
			urls = append(urls, strings.TrimPrefix(l.url, archive_entry_scheme))
		}
	}
	// neither the FIFO nor the broken symlink
	if got := strings.Join(urls, " "); got != "0 1 3 5" {
		t.Fatalf("the links are: %s", got)
	}
	if _, err := a.open_url("archive-entry:2", "", 1); err == nil {
		t.Fatal("opened a FIFO")
	}
	open_link(t, a, "archive-entry:5")
	expect_shown(t, a, base+"/Sub", "deep/\nx␛y\n")
	open_link(t, a, "archive-entry:1")
	expect_shown(t, a, base+"/Sub/x\x1by", "x\n")
	check(a.man_back(2))
	expect_shown(t, a, base, text)
	open_link(t, a, "archive-entry:3")
	expect_shown(t, a, base+"/link", "deep/\nx␛y\n")
	press(t, a, "ctrl+t")
	// an archive in the folder
	open_link(t, a, "archive-entry:0")
	expect_shown(t, a, base+"/a.zip", "z\n")
	open_link(t, a, "archive-entry:0")
	expect_shown(t, a, base+"/a.zip::z", "z\n")
	check(a.man_back(2))
	expect_shown(t, a, base, text)
	// it is listed again when reloaded
	check(os.Remove(filepath.Join(base, "fifo")))
	check(a.edit_file(""))
	expect_shown(t, a, base, strings.Replace(text, "fifo\n", "", 1))
	// secure mode shows what was given, but opens nothing else
	a = path_app(t, base+"/Sub")
	a.disabled = feature_examine
	d := a.document
	if msg, err := a.open_url("archive-entry:1", "", 1); err != nil || msg != disabled_message || a.document != d {
		t.Fatalf("opened a file in secure mode: %q %v", msg, err)
	}
	// what cannot be opened any more is told of, without quitting
	a = path_app(t, base+"/Sub")
	check(os.Remove(filepath.Join(base, "Sub", "x\x1by")))
	press(t, a, "c", "j", "enter")
	if !strings.Contains(a.message, "no such file") || a.name != base+"/Sub" {
		t.Fatalf("opened a removed file: %q %s", a.message, a.name)
	}
	a = path_app(t, filepath.Join(base, "Sub", "deep"))
	expect_shown(t, a, filepath.Join(base, "Sub", "deep"), "")
}

//kitty:race
func TestFolderInArchive(t *testing.T) {
	var b strings.Builder
	w := tar.NewWriter(&b)
	for _, name := range []string{"./", "./top", "./d/", "./d/a", "./d/e/", "./d/e/f", "./dd"} {
		h := tar.Header{Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: 2}
		if strings.HasSuffix(name, "/") {
			h.Typeflag, h.Size = tar.TypeDir, 0
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := io.WriteString(w, "x\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	a, path := archive_app(t, "a.tar", b.String())
	open_link(t, a, "archive-entry:2")
	expect_shown(t, a, path+"::./d/", "./d/a\n./d/e/\n./d/e/f\n")
	// by its link
	press(t, a, "c", "j", "enter")
	expect_shown(t, a, path+"::./d/e/", "./d/e/f\n")
	open_link(t, a, "archive-entry:5")
	expect_shown(t, a, path+"::./d/e/f", "x\n")
	n := len(a.files.files)
	if err := a.man_back(3); err != nil || a.name != path {
		t.Fatalf("went back to: %s %v", a.name, err)
	}
	// it is the same file, which goes back to where it was opened from last
	open_link(t, a, "archive-entry:5")
	if len(a.files.files) != n {
		t.Fatalf("the files are: %s", a.files_text())
	}
	press(t, a, "ctrl+t")
	if a.name != path {
		t.Fatalf("went back to: %s", a.name)
	}
	open_link(t, a, "archive-entry:0")
	expect_shown(t, a, path+"::./", "./top\n./d/\n./d/a\n./d/e/\n./d/e/f\n./dd\n")
}

// A folder can be listed while the archive is still being read
//
//kitty:race
func TestFolderOfArchiveBeingRead(t *testing.T) {
	l := new_file_listing(nil, "")
	l.add(archive.Entry{Name: "d/a"})
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := l.write_archive_folder(t.Context(), w, "d")
		_ = w.Close()
		done <- err
	}()
	buf := make([]byte, 256)
	if _, err := r.Read(buf); err != nil {
		t.Fatal(err)
	}
	l.add(archive.Entry{Name: "x"})
	l.add(archive.Entry{Name: "d/b"})
	l.set_complete(fmt.Errorf("it is cut"))
	rest, err := io.ReadAll(r)
	if err != nil || string(without_entry_links(rest)) != "d/b\n" {
		t.Fatalf("read: %q %v", rest, err)
	}
	select {
	case err = <-done:
		// not all that is in the folder was found
		if err == nil || err.Error() != "it is cut" {
			t.Fatalf("the error is: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("listing the folder did not end")
	}
}

func make_fifo(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

// What is at a path can be replaced by a FIFO, opening which waits for a writer
//
//kitty:race
func TestReplacedByFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a")
	if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := path_app(t, filepath.Dir(path))
	folder := a.document
	open_link(t, a, "archive-entry:0")
	expect_shown(t, a, path, "x\n")
	file := a.files.files[a.files.current]
	make_fifo(t, path)
	a.message = ""
	if err := a.resume_reading(); err != nil || !strings.Contains(a.message, "not a regular file") {
		t.Fatalf("followed a FIFO: %v %q", err, a.message)
	}
	// as if it was replaced after open_listed_file() checked it
	a.message = ""
	if err := a.edit_file(""); err != nil || !strings.Contains(a.message, "neither a file nor a folder") {
		t.Fatalf("opened a FIFO from a listing: %v %q", err, a.message)
	}
	if a.document == folder || file.doc != a.document {
		t.Fatal("the file shown before is not kept")
	}
	// one that is given is shown once it is written to
	file.parent = nil
	if err := a.edit_file(""); err != nil {
		t.Fatal(err)
	}
	if a.input_done.Load() {
		t.Fatal("a FIFO was not waited for")
	}
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.WriteString("from the FIFO\n"); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	expect_shown(t, a, path, "from the FIFO\n")
}

// A click that is dispatched after another document is shown opens nothing in it
func TestClickInOldListing(t *testing.T) {
	a, path := archive_app(t, "a.zip", test_zip(t, test_file{"a.zip", test_zip(t, test_file{"inner", "x"})}, test_file{"b", "b"}))
	ev := &loop.MouseEvent{}
	ev.Cell.Y = 0
	a.remember_released_link(ev)
	if len(a.released_links) != 1 || a.released_links[0].link.url == "" {
		t.Fatalf("no link was released: %+v", a.released_links)
	}
	open_link(t, a, "archive-entry:0")
	expect_shown(t, a, path+"::a.zip", "inner\n")
	if l := a.clicked_link(ev); l.url != "" {
		t.Fatalf("clicked: %q", l.url)
	}
	if l := a.clicked_link(ev); l.url == "" {
		t.Fatal("links in the new listing cannot be clicked")
	}
}

func TestFolderLimits(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("a", filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	list := func(ctx context.Context, folder string, follow bool) (string, error) {
		t.Helper()
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var b strings.Builder
		err = new_file_listing(nil, folder).write_folder(ctx, &b, f, follow)
		return b.String(), err
	}
	links := func(text string) int { return strings.Count(text, archive_entry_scheme) }
	if text, err := list(t.Context(), dir, true); err != nil || links(text) != 4 {
		t.Fatalf("listed: %q %v", text, err)
	}
	// in secure mode, whether the target of a link exists is not told
	if text, err := list(t.Context(), dir, false); err != nil || links(text) != 3 || !strings.Contains(text, "d -> a") {
		t.Fatalf("listed: %q %v", text, err)
	}
	if text, err := list(t.Context(), "", true); err != nil || links(text) != 0 {
		t.Fatalf("there are links in a folder without a path: %q %v", text, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if text, err := list(ctx, dir, true); !errors.Is(err, context.Canceled) || text != "" {
		t.Fatalf("not cancelled: %q %v", text, err)
	}
	defer func(orig int) { max_folder_entries = orig }(max_folder_entries)
	max_folder_entries = 2
	if text, err := list(t.Context(), dir, true); err == nil || strings.Count(text, "\n") != 2 {
		t.Fatalf("not limited: %q %v", text, err)
	}
}

func TestPathOfFolder(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("needs /proc")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), os.Stdin.Name())
	defer f.Close()
	if got := path_of_folder(f); got != dir {
		t.Fatalf("the path of the folder on STDIN is %q", got)
	}
	if err = os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if got := path_of_folder(f); got != "" {
		t.Fatalf("the path of a removed folder is %q", got)
	}
}

// Sparse files can be huge, detecting what they are must not read all of them
func TestDetectingSparseFiles(t *testing.T) {
	var xz_data bytes.Buffer
	w, err := xz.NewWriter(&xz_data)
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	var image_data bytes.Buffer
	if err = tiff.Encode(&image_data, image.NewGray(image.Rect(0, 0, 4, 3)), nil); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"jpeg": "\xff\xd8", "xz": xz_data.String(), "zstd": "\x28\xb5\x2f\xfd", "tiff": "II*\x00\xf0\xff\xff\xff",
	} {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, 1<<40); err != nil {
			t.Skipf("cannot create a sparse file: %v", err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		kind, _ := kind_of_file(f, default_handling(t))
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("detecting %s took %s", name, elapsed)
		}
		if kind != kind_hex && name != "xz" {
			t.Fatalf("%s is shown as %v", name, kind)
		}
		f.Close()
	}
	// the header of a TIFF image can be after its data
	data := image_data.Bytes()
	path := filepath.Join(t.TempDir(), "image")
	offset := binary.LittleEndian.Uint32(data[4:])
	binary.LittleEndian.PutUint32(data[4:], 64<<20)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.Write(data); err == nil {
		_, err = f.WriteAt(data[offset:], 64<<20)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		t.Fatal(err)
	}
	if kind, _ := kind_of_file(f, default_handling(t)); kind != kind_picture {
		t.Fatalf("a TIFF image is shown as %v", kind)
	}
}
