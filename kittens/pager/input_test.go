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

//kitty:race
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

//kitty:race
func TestHighlight(t *testing.T) {
	go_text := "package main\n\nfunc main() {}\n"
	highlighted := func(a *app, text string) bool {
		data := source_data(a.src)
		return data != text && strings.Contains(data, "\x1b[") && wcswidth.StripEscapeCodes(data) == text
	}
	message := func(a *app) string {
		t.Helper()
		if err := a.apply_input_changes(); err != nil {
			t.Fatal(err)
		}
		return a.message
	}
	// the text read is highlighted, once the colors of the terminal are
	// known, keeping its text, the language detected from the path
	a := selection_app(t, go_text, 40, 5)
	a.highlight_input(a.document, highlight_spec{path: "a.go"})
	if source_data(a.src) != go_text {
		t.Fatal("the text was highlighted before the colors of the terminal were known")
	}
	a.on_colors_known()
	wait_until(t, a, "the text is highlighted", func() bool { return highlighted(a, go_text) })
	// or given, whatever the path
	py_text := "def f():\n    return 1\n"
	a = selection_app(t, py_text, 40, 5)
	a.colors_known.Store(true)
	a.highlight_input(a.document, highlight_spec{path: "STDIN", syntax: "py"})
	if !highlighted(a, py_text) || message(a) != "" {
		t.Fatalf("the text is not highlighted: %q %q", source_data(a.src), a.message)
	}
	// text with escape codes of its own is not highlighted, the error is
	// shown only when the language is given
	esc_text := "package \x1b[31mmain\x1b[m\n"
	for _, syntax := range []string{"", "go"} {
		a = selection_app(t, esc_text, 40, 5)
		a.colors_known.Store(true)
		a.highlight_input(a.document, highlight_spec{path: "b.go", syntax: syntax})
		if source_data(a.src) != esc_text || a.highlighted.Load() != nil {
			t.Fatalf("text with escape codes was highlighted: %q", source_data(a.src))
		}
		if m := message(a); (syntax == "") != (m == "") || (m != "" && !strings.Contains(m, "escape codes")) {
			t.Fatalf("the message for the language %q is %q", syntax, m)
		}
	}
	// text that is not of a language that is detected is not highlighted
	a = selection_app(t, "just some words\n", 40, 5)
	a.colors_known.Store(true)
	a.highlight_input(a.document, highlight_spec{path: "c"})
	if source_data(a.src) != "just some words\n" || a.highlighted.Load() != nil || message(a) != "" {
		t.Fatalf("plain text was highlighted: %q %q", source_data(a.src), a.message)
	}
	// text read after the text highlighted, by following it, is not replaced
	a = selection_app(t, go_text, 40, 5)
	a.highlight_input(a.document, highlight_spec{path: "a.go"})
	a.src.Feed([]byte("// more\n"))
	a.on_colors_known()
	wait_until(t, a, "the text is not highlighted", func() bool { return a.highlighted.Load() == nil })
	if source_data(a.src) != go_text+"// more\n" {
		t.Fatalf("the text is %q", source_data(a.src))
	}
	// a pipe is shown as it is read, and highlighted at its end, only if its
	// language is given
	pipe := func(text, syntax string) *app {
		t.Helper()
		a := selection_app(t, "", 40, 5)
		a.colors_known.Store(true)
		a.input_done.Store(false)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		a.start_reading(r, input_options{highlight: &highlight_spec{path: "STDIN", syntax: syntax}})
		if _, err = w.WriteString(text); err != nil {
			t.Fatal(err)
		}
		wait_until(t, a, "the start of the pipe is shown", func() bool { return source_data(a.src) == text })
		if !a.input_done.Load() && a.highlighted.Load() != nil {
			t.Fatal("the pipe was highlighted before its end")
		}
		w.Close()
		return a
	}
	a = pipe(py_text, "python")
	wait_until(t, a, "the pipe is highlighted", func() bool { return highlighted(a, py_text) })
	if a = pipe(py_text, ""); a.input_opts.highlight != nil {
		t.Fatal("the language of a pipe is detected")
	}
	wait_until(t, a, "the pipe is read", func() bool { return a.input_done.Load() })
	if source_data(a.src) != py_text {
		t.Fatalf("the data of the pipe is %q", source_data(a.src))
	}
	if syntax, err := syntax_from_option("py"); err != nil || syntax != "py" {
		t.Fatalf("%q %v", syntax, err)
	}
	if _, err := syntax_from_option("no-such-language"); err == nil {
		t.Fatal("an unknown language was accepted")
	}
}
