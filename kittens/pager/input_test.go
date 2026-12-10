// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

var _ = fmt.Print

// Wait until the rows of the store are expected
func wait_for_rows(t *testing.T, s *Store, expected ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Equal(plain_rows(s), expected) {
		if time.Now().After(deadline) {
			t.Fatalf("the rows are %#v not %#v", plain_rows(s), expected)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReadInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// without follow, reading stops at the end
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := new_store(t, 10, "")
	if err = read_input(f, s, false, func() {}); err != nil {
		t.Fatal(err)
	}
	wait_for_rows(t, s, "a", "b")

	// a followed file is read as it grows, and again from its start once truncated
	if f, err = os.Open(path); err != nil {
		t.Fatal(err)
	}
	s = new_store(t, 10, "")
	done := make(chan error, 1)
	go func() { done <- read_input(f, s, true, func() {}) }()
	wait_for_rows(t, s, "a", "b")
	w, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.WriteString("c\n"); err != nil {
		t.Fatal(err)
	}
	wait_for_rows(t, s, "a", "b", "c")
	if err = w.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if _, err = w.WriteString("x\n"); err != nil {
		t.Fatal(err)
	}
	wait_for_rows(t, s, "x")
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
	s = new_store(t, 10, "")
	go func() { done <- read_input(r, s, true, func() {}) }()
	if _, err = pw.WriteString("p\n"); err != nil {
		t.Fatal(err)
	}
	wait_for_rows(t, s, "p")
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
