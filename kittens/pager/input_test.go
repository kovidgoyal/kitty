// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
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
