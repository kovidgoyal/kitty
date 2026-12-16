// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"
	"testing"
)

var _ = fmt.Print

func TestRowLocator(t *testing.T) {
	// the rows: "ab", "cd" continued by "ef", "", "gh" and the rows without
	// markers "" and "ij"
	data := "ab\r\ncd\ref\r\n\r\ngh\r\n\nij\n"
	for _, chunk := range []int{1, 2, len(data)} {
		r := new_row_locator(7, 3, 0, 2, 1, 4, 3, 5, 6)
		if _, ok := r.position(0); ok {
			t.Fatal("found a row before reading the input")
		}
		for i := 0; i < len(data); i += chunk {
			r.scan([]byte(data[i:min(len(data), i+chunk)]))
		}
		if _, ok := r.position(7); ok {
			t.Fatalf("found the row past the end before the end, reading %d bytes at a time", chunk)
		}
		r.finish()
		for row, expected := range []row_position{{0, 0}, {1, 0}, {1, 1}, {2, 0}, {3, 0}, {4, 0}, {5, 0}, {5, 0}} {
			if p, ok := r.position(row); !ok || p != expected {
				t.Fatalf("reading %d bytes at a time, row %d is at %#v, %v not %#v", chunk, row, p, ok, expected)
			}
		}
	}
}

func TestStartRowsWithWrapMarkers(t *testing.T) {
	// lines of two rows of a screen 10 columns wide
	var b strings.Builder
	for i := range 30 {
		fmt.Fprintf(&b, "line %02d --\rcontinued\r\n", i)
	}
	data := b.String()
	a := selection_app(t, "", 10, 3)
	a.input_done.Store(false)
	// the second row of line 20, with the cursor in the first row of line 21
	a.set_start(42, 2, 3)
	rows := a.set_start_rows()
	half := len(data) / 2
	feed := func(text string) {
		rows.scan([]byte(text))
		a.src.Feed([]byte(strings.ReplaceAll(text, "\r", "")))
		a.input_changed.Store(true)
		if err := a.draw(); err != nil {
			t.Fatal(err)
		}
	}
	feed(data[:half])
	if len(a.frame.Rows) != 0 {
		t.Fatalf("rows shown before the row: %#v", a.frame.Rows)
	}
	feed(data[half:])
	if a.start_line != -1 || a.frame.Info[0].Line != 20 || a.frame.Info[0].Row != 1 {
		t.Fatalf("not at the row: %#v", a.frame.Info)
	}
	if x, y, ok := a.cursor_cell(); !ok || x != 2 || y != 1 {
		t.Fatalf("the cursor is at %d, %d, %v", x, y, ok)
	}
}
