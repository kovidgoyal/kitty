// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

func new_store(t *testing.T, columns uint, data string) *Store {
	t.Helper()
	s, err := NewStore(columns)
	if err != nil {
		t.Fatal(err)
	}
	s.Feed([]byte(data))
	return s
}

// The text of the rows, without formatting
func plain_rows(s *Store) []string {
	n, _ := s.NumRows()
	rows := s.Rows(0, n)
	for i, r := range rows {
		rows[i] = wcswidth.StripEscapeCodes(r)
	}
	return rows
}

func TestStoreRows(t *testing.T) {
	for _, tc := range []struct {
		data     string
		expected []string
	}{
		{"", nil},
		{"\n", []string{""}},
		{"a\nbb\n", []string{"a", "bb"}},
		{"a\nbb", []string{"a", "bb"}},
		{"abcdefg\nx", []string{"abcd", "efg", "x"}},
		// a line that fills its row exactly does not take up the next row
		{"abcd\nx\n", []string{"abcd", "x"}},
		{"a\r\nb\n", []string{"a", "b"}},
		// the cursor movement is ignored
		{"a\x1b[Hb\x1b[5Bc\n", []string{"abc"}},
	} {
		if diff := cmp.Diff(tc.expected, plain_rows(new_store(t, 4, tc.data))); diff != "" {
			t.Fatalf("rows of %#v:\n%s", tc.data, diff)
		}
	}
	// scaled text takes up the rows below the one it is drawn on, even at the end
	if rows := new_store(t, 4, "a\x1b]66;s=2;b\x07").Rows(0, 10); len(rows) != 2 || !strings.Contains(rows[0], "\x1b]66;") {
		t.Fatalf("rows of scaled text: %#v", rows)
	}
	// the formatting and hyperlinks continue across lines and rows, each row is written with them
	rows := new_store(t, 4, "\x1b[1mabcdef\nx\x1b]8;;http://x\x1b\\yz\nw").Rows(0, 10)
	if len(rows) != 4 || !strings.Contains(rows[1], "\x1b[") || !strings.Contains(rows[2], "http://x") || !strings.Contains(rows[3], "http://x") {
		t.Fatalf("rows: %#v", rows)
	}
	// rows past the end are not returned
	if rows := new_store(t, 4, "a\nb\n").Rows(1, 10); len(rows) != 1 {
		t.Fatalf("rows: %#v", rows)
	}
}

func TestStoreFeedInChunks(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var b strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&b, "\x1b[3%dmline %d %s\x1b[m 中文\n", i%8, i, strings.Repeat("x", r.IntN(40)))
	}
	data := b.String()
	whole := new_store(t, 17, data)
	expected := whole.Rows(0, 1<<30)
	chunked := new_store(t, 17, "")
	for pos := 0; pos < len(data); {
		n := min(len(data)-pos, 1+r.IntN(100))
		chunked.Feed([]byte(data[pos : pos+n]))
		pos += n
	}
	if diff := cmp.Diff(expected, chunked.Rows(0, 1<<30)); diff != "" {
		t.Fatalf("rows of the data fed in chunks differ:\n%s", diff)
	}
	if n, _ := chunked.NumRows(); n != len(expected) || n < 3000 {
		t.Fatalf("%d rows, expected %d", n, len(expected))
	}
}

// The text of the line that is in the row, and how much of it is in the rows above
func line_at_row(s *Store, row int) (string, int) {
	rows := plain_rows(s)
	start := row
	for start > 0 && s.is_continued(start) {
		start--
	}
	end := row + 1
	for end < len(rows) && s.is_continued(end) {
		end++
	}
	before := 0
	for _, r := range rows[start:row] {
		before += len(r)
	}
	return strings.Join(rows[start:end], ""), before
}

func TestStoreResize(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var b strings.Builder
	for i := range 500 {
		fmt.Fprintf(&b, "%d:%s\n", i, strings.Repeat("abcdefghij", r.IntN(6)))
	}
	data := b.String()
	s := new_store(t, 20, data)
	widths := []uint{7, 33, 1, 20, 64}
	for _, columns := range widths {
		n, before := s.NumRows()
		top := r.IntN(n)
		line, cells_before := line_at_row(s, top)
		new_top, layout, err := s.Resize(columns, top)
		if err != nil {
			t.Fatal(err)
		}
		if layout == before {
			t.Fatalf("the layout did not change when resizing to %d columns", columns)
		}
		if s.Columns() != columns {
			t.Fatalf("%d columns after resizing to %d", s.Columns(), columns)
		}
		// the rows are those of the data laid out for the new width
		if diff := cmp.Diff(plain_rows(new_store(t, columns, data)), plain_rows(s)); diff != "" {
			t.Fatalf("rows after resizing to %d columns:\n%s", columns, diff)
		}
		// the new top row is in the same line, and has the cell that started the old top row
		new_line, new_before := line_at_row(s, new_top)
		if new_line != line {
			t.Fatalf("the top row %d was in %#v and is now %d in %#v at %d columns", top, line, new_top, new_line, columns)
		}
		if row_len := len(plain_rows(s)[new_top]); !(new_before <= cells_before && (cells_before < new_before+max(1, row_len) || new_top+1 == n || !s.is_continued(new_top+1))) {
			t.Fatalf("the top row %d started at cell %d of %#v, the new top row %d at %d columns starts at %d", top, cells_before, line, new_top, columns, new_before)
		}
	}
	// the same width does not lay the rows out again
	n, layout := s.NumRows()
	if top, l, err := s.Resize(s.Columns(), 3); err != nil || top != 3 || l != layout {
		t.Fatalf("resizing to the same width: %d %d %v", top, l, err)
	}
	if m, _ := s.NumRows(); m != n {
		t.Fatalf("%d rows after resizing to the same width, not %d", m, n)
	}
	// data fed after a resize continues the last line
	s = new_store(t, 4, "abcdef")
	if _, _, err := s.Resize(3, 0); err != nil {
		t.Fatal(err)
	}
	s.Feed([]byte("gh\nx"))
	if diff := cmp.Diff([]string{"abc", "def", "gh", "x"}, plain_rows(s)); diff != "" {
		t.Fatalf("rows after feeding a resized store:\n%s", diff)
	}
}

func TestStoreClear(t *testing.T) {
	s := new_store(t, 4, "abc\ndef\n")
	_, layout := s.NumRows()
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if n, l := s.NumRows(); n != 0 || l == layout || s.Columns() != 4 {
		t.Fatalf("after clearing: %d rows, layout %d, %d columns", n, l, s.Columns())
	}
	s.Feed([]byte("x\n"))
	if diff := cmp.Diff([]string{"x"}, plain_rows(s)); diff != "" {
		t.Fatalf("rows after clearing:\n%s", diff)
	}
}

func TestStoreTryRows(t *testing.T) {
	s := new_store(t, 4, "abc\ndef\n")
	_, layout := s.NumRows()
	if rows, ok := s.TryRows(0, 2, layout); !ok || len(rows) != 2 {
		t.Fatalf("rows: %#v %v", rows, ok)
	}
	// rows of an older layout are not returned
	if _, ok := s.TryRows(0, 2, layout-1); ok {
		t.Fatal("rows of an old layout were returned")
	}
	// nor while the store is busy
	s.lock.Lock()
	_, ok := s.TryRows(0, 2, layout)
	s.lock.Unlock()
	if ok {
		t.Fatal("rows were returned while the store was busy")
	}
}

func TestRunResizes(t *testing.T) {
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, "%d %s\n", i, strings.Repeat("x", 20))
	}
	s := new_store(t, 30, b.String())
	_, layout := s.NumRows()
	requests := make(chan resize_request, 2)
	results := make(chan *resize_result, 2)
	// the second request is made before the first result is seen, so its top is a row of the first layout
	requests <- resize_request{columns: 10, top: 50, layout: layout}
	requests <- resize_request{columns: 15, top: 50, layout: layout}
	close(requests)
	run_resizes(s, requests, func(r *resize_result) { results <- r })
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatal(first.err, second.err)
	}
	if line, _ := line_at_row(s, second.top); !strings.HasPrefix(line, "50 ") {
		t.Fatalf("the top row after two resizes is in %#v", line)
	}
	if second.layout != s.Layout() {
		t.Fatalf("the layout of the result is %d not %d", second.layout, s.Layout())
	}
}
