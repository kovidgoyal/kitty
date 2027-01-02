// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/archive"
	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// A pager showing the path
func path_app(t *testing.T, path string) *app {
	t.Helper()
	a := selection_app(t, "", 60, 20)
	a.file_opts.input.handling = default_handling(t)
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
	l.set_complete()
	rest, err := io.ReadAll(r)
	if err != nil || string(without_entry_links(rest)) != "d/b\n" {
		t.Fatalf("read: %q %v", rest, err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("listing the folder did not end")
	}
}
