// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// Wait until the data of the source is expected
func wait_for_source_data(t *testing.T, s *Source, expected string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for source_data(s) != expected {
		if time.Now().After(deadline) {
			t.Fatalf("the data is %#v not %#v", source_data(s), expected)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReadInput(t *testing.T) {
	defer func(before time.Duration) { poll_interval = before }(poll_interval)
	poll_interval = 5 * time.Millisecond
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// without follow, reading stops at the end
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSource()
	if err = read_input(f, s, input_options{}, func() {}); err != nil {
		t.Fatal(err)
	}
	wait_for_source_data(t, s, "a\nb\n")

	// the rows of wrap markers that are continued are joined
	if err := os.WriteFile(path, []byte("a\rb\r\nc\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err = os.Open(path); err != nil {
		t.Fatal(err)
	}
	s = NewSource()
	if err = read_input(f, s, input_options{wrap_markers: true}, func() {}); err != nil {
		t.Fatal(err)
	}
	wait_for_source_data(t, s, "ab\nc\n")
	if err := os.WriteFile(path, []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// a followed file is read as it grows, and again from its start once truncated
	if f, err = os.Open(path); err != nil {
		t.Fatal(err)
	}
	s = NewSource()
	done := make(chan error, 1)
	go func() { done <- read_input(f, s, input_options{follow: true}, func() {}) }()
	wait_for_source_data(t, s, "a\nb\n")
	w, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.WriteString("c\n"); err != nil {
		t.Fatal(err)
	}
	wait_for_source_data(t, s, "a\nb\nc\n")
	if err = w.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if _, err = w.WriteString("x\n"); err != nil {
		t.Fatal(err)
	}
	wait_for_source_data(t, s, "x\n")
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	// closing the file is the only way to stop reading it
	_ = f.Close()
	if err = <-done; !errors.Is(err, os.ErrClosed) {
		t.Fatalf("reading a closed file failed with: %v", err)
	}

	// a pipe has no more data after its end, even when followed
	r, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s = NewSource()
	go func() { done <- read_input(r, s, input_options{follow: true}, func() {}) }()
	if _, err = pw.WriteString("p\n"); err != nil {
		t.Fatal(err)
	}
	wait_for_source_data(t, s, "p\n")
	if err = pw.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reading a followed pipe did not stop at its end")
	}
}

func TestHighlight(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	read := func(path string) string {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		s := NewSource()
		opts := input_options{highlight: func(f *os.File) (string, error) {
			text, err := highlightable_text(f, path)
			if err != nil {
				return "", err
			}
			return highlighted_text(NewConfig(), path, text, false)
		}}
		if err = read_input(f, s, opts, func() {}); err != nil {
			t.Fatal(err)
		}
		return source_data(s)
	}
	// the highlighted text has the formatting of the highlighting, and the same text
	text := "package main\n\nfunc main() {}\n"
	data := read(write("a.go", text))
	if !strings.Contains(data, "\x1b[") {
		t.Fatalf("the text is not highlighted: %q", data)
	}
	if plain := wcswidth.StripEscapeCodes(data); plain != text {
		t.Fatalf("the text highlighted is %q", plain)
	}
	// text with escape codes of its own is not highlighted
	text = "package \x1b[31mmain\x1b[m\n"
	if data = read(write("b.go", text)); data != text {
		t.Fatalf("%q", data)
	}
	f, err := os.Open(filepath.Join(dir, "b.go"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := highlightable_text(f, "b.go"); err == nil {
		t.Fatal("text with escape codes was highlighted")
	}
	// a pipe is not highlighted, and its data is not lost by trying
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = w.WriteString(text)
		w.Close()
	}()
	s := NewSource()
	opts := input_options{highlight: func(f *os.File) (string, error) {
		t.Error("a pipe was highlighted")
		return "", fmt.Errorf("pipe")
	}}
	if err = read_input(r, s, opts, func() {}); err != nil {
		t.Fatal(err)
	}
	if data = source_data(s); data != text {
		t.Fatalf("the data of the pipe is %q", data)
	}
}
