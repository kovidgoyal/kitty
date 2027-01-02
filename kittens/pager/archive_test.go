// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var _ = fmt.Print

type test_file struct{ name, data string }

func test_zip(t *testing.T, files ...test_file) string {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, f := range files {
		o, err := w.Create(f.name)
		if err == nil {
			_, err = io.WriteString(o, f.data)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func test_gzip(t *testing.T, data string) string {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := io.WriteString(w, data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func test_tar(t *testing.T, files ...test_file) string {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, f := range files {
		err := w.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.data))})
		if err == nil {
			_, err = io.WriteString(w, f.data)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The text written for the document shown, such as when saving it
func written_text(t *testing.T, a *app) string {
	t.Helper()
	var b bytes.Buffer
	if _, err := a.src.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func wait_for_input(t *testing.T, a *app) {
	t.Helper()
	wait_until(t, a, "the input is read", func() bool { return a.input_done.Load() })
}

func expect_shown(t *testing.T, a *app, name, text string) {
	t.Helper()
	wait_for_input(t, a)
	if got := written_text(t, a); a.name != name || got != text {
		t.Fatalf("%q is shown with %q instead of %q with %q, message: %q", a.name, got, name, text, a.message)
	}
}

// A pager showing a file with the data
func archive_app(t *testing.T, name, data string) (*app, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	a := selection_app(t, "", 60, 5)
	a.file_opts.input.handling = default_handling(t)
	// it has no graphics
	a.on_graphics_known()
	a.set_files([]string{path})
	a.files.files[0].doc = nil
	if err := a.show_file(0); err != nil {
		t.Fatal(err)
	}
	wait_for_input(t, a)
	return a, path
}

func open_link(t *testing.T, a *app, url string) {
	t.Helper()
	if _, err := a.open_url(url, "", 1); err != nil {
		t.Fatal(err)
	}
	wait_for_input(t, a)
}

//kitty:race
func TestArchive(t *testing.T) {
	inner := test_zip(t, test_file{"deep.txt", "deep\n"})
	files := []test_file{{"a.txt", "text of a\n"}, {"x\x1b]8;;http://evil\x07y", "evil\n"}, {"in.zip", inner}, {"bin", "\x00\x01"}}
	for name, data := range map[string]string{"a.zip": test_zip(t, files...), "a.docx": test_zip(t, files...), "a.tgz": test_gzip(t, test_tar(t, files...))} {
		a, path := archive_app(t, name, data)
		expect_shown(t, a, path, "a.txt\nx␛]8;;http://evil␇y\nin.zip\nbin\n")
		// by clicking, the label of a link, and the keys of cursor mode
		press(t, a, "o", "a")
		expect_shown(t, a, path+"::a.txt", "text of a\n")
		press(t, a, "ctrl+t")
		expect_shown(t, a, path, "a.txt\nx␛]8;;http://evil␇y\nin.zip\nbin\n")
		press(t, a, "c", "j", "enter")
		expect_shown(t, a, path+"::x␛]8;;http://evil␇y", "evil\n")
		press(t, a, "ctrl+t")
		// only the lines that match, with links
		press(t, a, "&", "b", "i", "n", "enter")
		wait_for_input(t, a)
		if got := written_text(t, a); strings.Contains(got, archive_entry_scheme) || !strings.Contains(got, "bin") {
			t.Fatalf("the filtered listing is: %q", got)
		}
		press(t, a, "o", "a")
		wait_for_input(t, a)
		if !a.hex_dumped.Load() || a.name != path+"::bin" {
			t.Fatalf("%s is not shown as a hex dump", a.name)
		}
		press(t, a, "ctrl+t")
		// an archive in the archive
		open_link(t, a, "archive-entry:2")
		expect_shown(t, a, path+"::in.zip", "deep.txt\n")
		open_link(t, a, "archive-entry:0")
		expect_shown(t, a, path+"::in.zip::deep.txt", "deep\n")
		if err := a.man_back(2); err != nil || a.name != path {
			t.Fatalf("went back to: %s %v", a.name, err)
		}
		// a file is opened once
		open_link(t, a, "archive-entry:0")
		if n := len(a.files.files); n != 6 || a.files.current != 5 {
			t.Fatalf("the files are: %s", a.files_text())
		}
		// links in other text, and to files that are not there, open nothing
		for _, go_back := range []bool{false, true} {
			if go_back {
				press(t, a, "ctrl+t")
			}
			doc := a.document
			if _, err := a.open_url("archive-entry:77", "", 1); err == nil || a.document != doc {
				t.Fatalf("opened a file that is not there: %v", err)
			}
		}
	}
}

func TestSavingListing(t *testing.T) {
	a, _ := archive_app(t, "a.zip", test_zip(t, test_file{"a.txt", "x"}))
	path := filepath.Join(t.TempDir(), "saved")
	if err := a.save(path); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "a.txt\n" {
		t.Fatalf("saved: %q %v", data, err)
	}
}

//kitty:race
func TestCompressedFiles(t *testing.T) {
	a, path := archive_app(t, "a.log.gz", test_gzip(t, "some text\n"))
	expect_shown(t, a, path, "some text\n")
	a, path = archive_app(t, "a", test_gzip(t, test_gzip(t, test_zip(t, test_file{"a.txt", "x"}))))
	expect_shown(t, a, path, "a.txt\n")
	a, _ = archive_app(t, "a.gz", test_gzip(t, string(png_data(t, 4, 3))))
	if !a.hex_dumped.Load() {
		t.Fatal("a compressed image is not shown as its data")
	}
	// what there is of a file that is cut is shown, with the error
	text := strings.Repeat("some text that is long\n", 2000)
	data := test_gzip(t, text)
	a, _ = archive_app(t, "a.gz", data[:len(data)-4])
	if e := a.input_error.Load(); e == nil || !strings.Contains((*e).Error(), "Could not unpack") || written_text(t, a) != text {
		t.Fatalf("no error for a cut file: %v", e)
	}
	data = "x"
	for range max_compression_layers + 1 {
		data = test_gzip(t, data)
	}
	a, _ = archive_app(t, "a.gz", data)
	if !a.hex_dumped.Load() || !strings.Contains(a.message, "too many times") {
		t.Fatalf("no limit for the number of times a file is compressed: %q", a.message)
	}
}

func TestUnpackedSizeLimit(t *testing.T) {
	defer func(orig int64) { max_unpacked_size = orig }(max_unpacked_size)
	max_unpacked_size = 10
	a, _ := archive_app(t, "a.gz", test_gzip(t, strings.Repeat("x", 100)))
	if got := written_text(t, a); got != strings.Repeat("x", 10) || a.input_error.Load() == nil {
		t.Fatalf("the size is not limited: %q", got)
	}
}

// An archive that is piped to the pager can be gone back to
//
//kitty:race
func TestPipedArchive(t *testing.T) {
	for _, data := range []string{test_zip(t, test_file{"a.txt", "x\n"}), test_gzip(t, test_tar(t, test_file{"a.txt", "x\n"}))} {
		r, w := test_pipe(t)
		go func() {
			// in pieces, the first of which do not tell what it is
			for _, piece := range []string{data[:2], data[2:20], data[20:]} {
				_, _ = io.WriteString(w, piece)
			}
			_ = w.Close()
		}()
		a := selection_app(t, "", 60, 5)
		a.name = "STDIN"
		a.input_done.Store(false)
		opts := input_options{handling: default_handling(t)}
		a.file_opts.input = opts
		a.start_reading(r, opts)
		expect_shown(t, a, "STDIN", "a.txt\n")
		open_link(t, a, "archive-entry:0")
		expect_shown(t, a, "STDIN::a.txt", "x\n")
		press(t, a, "ctrl+t")
		expect_shown(t, a, "STDIN", "a.txt\n")
	}
}

func TestShowArchivesAs(t *testing.T) {
	h, err := parse_show_as("archive:hex compressed:hex")
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{test_zip(t, test_file{"a", "x"}), test_gzip(t, "x")} {
		if got, _ := kind_of_file(open_data(t, []byte(data)), h); got != kind_hex {
			t.Fatalf("shown as: %v", got)
		}
	}
	for _, bad := range []string{"archive:image", "compressed:list", "png:list"} {
		if _, err := parse_show_as(bad); err == nil {
			t.Fatalf("no error for: %s", bad)
		}
	}
}

// Going back from a file that is still unpacked stops that, and it is unpacked again when opened again
//
//kitty:race
func TestStoppingUnpacking(t *testing.T) {
	a, path := archive_app(t, "a.zip", test_zip(t, test_file{"a.txt", "x\n"}))
	f := &shown_file{path: "slow", parent: a.files.files[0]}
	a.files.files = append(a.files.files, f)
	ctx, cancel := context.WithCancel(t.Context())
	f.doc = a.new_document(NewSource(), "slow")
	f.doc.cancel = cancel
	a.files.current = 1
	if err := a.show_document(f.doc); err != nil {
		t.Fatal(err)
	}
	d := f.doc
	stopped := make(chan struct{})
	opts := input_options{ctx: ctx, kind: kind_text}
	unpacked, err := opts.produce(func(ctx context.Context, w io.Writer) error {
		defer close(stopped)
		for {
			if _, err := io.WriteString(w, "x\n"); err != nil {
				return err
			}
			time.Sleep(time.Millisecond)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	a.start_reading(unpacked, opts)
	press(t, a, "ctrl+t")
	expect_shown(t, a, path, "a.txt\n")
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("it is still unpacked")
	}
	wait_until(t, a, "reading it ends", d.input_done.Load)
	if f.doc != nil {
		t.Fatal("the document with only some of the file is kept")
	}
	// one that is complete is kept
	open_link(t, a, "archive-entry:0")
	expect_shown(t, a, path+"::a.txt", "x\n")
	d = a.document
	press(t, a, "ctrl+t")
	open_link(t, a, "archive-entry:0")
	if a.document != d {
		t.Fatal("a file that was read is read again")
	}
}

// What takes long to unpack is not waited for with --quit-if-one-screen
func TestSlowUnpackingAtStart(t *testing.T) {
	defer func(orig time.Duration) { max_unpack_wait = orig }(max_unpack_wait)
	max_unpack_wait = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	opts := input_options{ctx: ctx, kind: kind_text}
	f, err := opts.produce(func(ctx context.Context, w io.Writer) error { <-ctx.Done(); return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	defer cancel()
	if ended, err := read_start(f, NewSource(), opts, 10); ended || err != nil {
		t.Fatalf("waited for it to end: %v", err)
	}
}
