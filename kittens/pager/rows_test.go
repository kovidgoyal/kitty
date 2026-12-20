// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

var _ = fmt.Print

// Lines with scaled text, as in view_test_data(), and some long lines
func rows_test_data(r *rand.Rand, num_lines int) string {
	var b strings.Builder
	for i, line := range strings.SplitAfter(view_test_data(r, num_lines), "\n") {
		if i%37 == 5 {
			b.WriteString(strings.Repeat("long ", 50+r.IntN(400)))
		}
		b.WriteString(line)
	}
	return b.String()
}

// Check the rows counted for the view against a layout of all of the input
func check_counted_rows(t *testing.T, v *View, s *Source, what string) {
	t.Helper()
	l := layout{wrap: true, columns: v.columns}
	if !v.wrap {
		// the rows do not depend on the band
		l = layout{columns: 200}
	}
	ref := full_layout_as(t, s, l)
	c, size, err := v.counted_rows()
	if c == nil || err != nil {
		t.Fatalf("%s: the rows are not counted: %v", what, err)
	}
	if c.total(size) != ref.num_rows() {
		t.Fatalf("%s: %d rows counted, not %d", what, c.total(size), ref.num_rows())
	}
	_, _, num_lines := s.State()
	for line := range num_lines {
		if row, ok, err := c.line_row(line, nil); !ok || err != nil || row != ref.line_start(line) {
			t.Fatalf("%s: line %d starts in row %d (%v), not %d", what, line, row, ok, ref.line_start(line))
		}
	}
	for row := 0; row < c.total(size); row += 3 {
		eline, eskip := ref.line_of_row(row)
		if line, skip, ok, err := c.find(row); !ok || err != nil || line != eline || skip != eskip {
			t.Fatalf("%s: row %d is in line %d at %d (%v), not %d at %d", what, row, line, skip, ok, eline, eskip)
		}
	}
}

func TestRowCounter(t *testing.T) {
	r := rand.New(rand.NewPCG(31, 32))
	data := rows_test_data(r, 200)
	for _, wrap := range []bool{true, false} {
		for _, columns := range []uint{7, 23} {
			what := fmt.Sprintf("wrap: %v columns: %d", wrap, columns)
			s := new_source(r, 64, data)
			v := new_test_view(t, s, false, columns, 5)
			if err := v.SetWrap(wrap); err != nil {
				t.Fatal(err)
			}
			check_counted_rows(t, v, s, what)
			if !wrap {
				continue
			}
			// the first row shown is the row scrolled to
			c, size, _ := v.counted_rows()
			total := c.total(size)
			for row := 0; row < total-5; row += 11 {
				if ok, err := v.ScrollToCountedRow(row); !ok || err != nil {
					t.Fatalf("%s: scrolling to row %d: %v", what, row, err)
				}
				if f := render(t, v); !f.RowsCounted || f.FirstRow != row || f.NumRows != total {
					t.Fatalf("%s: scrolled to row %d, shows %d of %d (%v)", what, row, f.FirstRow, f.NumRows, f.RowsCounted)
				}
			}
		}
	}
	// the rows of input that grows are counted as it does, and a layout
	// that changes counts them again
	half := len(data) / 2
	s := new_source(r, 64, data[:half])
	v := new_test_view(t, s, false, 13, 5)
	check_counted_rows(t, v, s, "half")
	old := v.rows
	s.Feed([]byte(data[half:]))
	check_counted_rows(t, v, s, "grown")
	if v.rows != old {
		t.Fatal("the rows were counted again when the input grew")
	}
	if err := v.SetSize(17, 5); err != nil {
		t.Fatal(err)
	}
	check_counted_rows(t, v, s, "resized")
	if v.rows == old || !old.stopped.Load() {
		t.Fatal("the rows were not counted again for another width")
	}
	// input truncated and appended to counts only the rows after the
	// truncation again
	_, _, num_lines := s.State()
	for _, line := range []int{num_lines - 3, num_lines / 2, 0} {
		old = v.rows
		s.TruncateToLine(line)
		s.Feed([]byte(data[half:]))
		if err := v.SourceChanged(false); err != nil {
			t.Fatal(err)
		}
		check_counted_rows(t, v, s, fmt.Sprintf("truncated to line %d", line))
		if v.rows == old {
			t.Fatalf("the rows were not counted after truncating to line %d", line)
		}
		if line > 100 && v.rows.first_row == 0 {
			t.Fatalf("the rows before line %d were counted again", line)
		}
	}
}

//kitty:race
func TestRowCounterGoroutine(t *testing.T) {
	// lines of two rows, more than are counted while rendering
	const num_lines = sync_count_limit/100 + 100
	s := NewSource()
	s.Feed([]byte(strings.Repeat(strings.Repeat("x", 99)+"\n", num_lines)))
	v := new_test_view(t, s, false, 80, 5)
	done := make(chan bool, 4)
	v.rows_counted = func() { done <- true }
	// the goroutine counts once the view is rendered, as otherwise it can
	// count the rows down to the view before it is
	c, err := v.row_counter()
	if err != nil {
		t.Fatal(err)
	}
	rendered := make(chan bool)
	c.before_counting = func() { <-rendered }
	f := render(t, v)
	close(rendered)
	if v.rows != c {
		t.Fatal("the rows are counted again for the render")
	}
	if f.RowsCounted || f.Status != "0%" {
		t.Fatalf("rows counted at once: %v %s", f.RowsCounted, f.Status)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the rows were not counted")
	}
	if f := render(t, v); !f.RowsCounted || f.NumRows != 2*num_lines || f.Status != "0%" {
		t.Fatalf("counted %d rows (%v) not %d", f.NumRows, f.RowsCounted, 2*num_lines)
	}
}

func TestRowsPosition(t *testing.T) {
	// a long line of 100 rows, between short ones, in a window of 5 rows
	s := NewSource()
	s.Feed([]byte("a\n" + strings.Repeat("0123456789", 100) + "\n" + strings.Repeat("b\n", 20)))
	v := new_test_view(t, s, false, 10, 5)
	check := func(first int, status string) {
		t.Helper()
		f := render(t, v)
		if !f.RowsCounted || f.FirstRow != first || f.NumRows != 121 || f.Status != status {
			t.Fatalf("first row: %d of %d (%v) status: %s, not %d %s", f.FirstRow, f.NumRows, f.RowsCounted, f.Status, first, status)
		}
		pos, ok := frame_position(&f)
		if !ok || !pos.rows || pos.first != first || pos.total != 121 || pos.shown != 5 {
			t.Fatalf("position of the scrollbar: %+v", pos)
		}
	}
	// the percentage is of the rows, not of the lines, which is 2 of 22
	check(0, "4%")
	if err := v.ScrollToPercent(50); err != nil {
		t.Fatal(err)
	}
	check(60, "53%")
	if err := v.ScrollBy(-59); err != nil {
		t.Fatal(err)
	}
	check(1, "4%")
	if err := v.ScrollToPercent(100); err != nil {
		t.Fatal(err)
	}
	if f := render(t, v); !f.AtEnd || f.Status != "(END)" {
		t.Fatalf("at 100%%: %+v", f.Status)
	}
}

func TestRowCounterLimits(t *testing.T) {
	// counting stops at the input it was asked to count, more of which can
	// be read meanwhile, and the rows of the rest are estimated
	s := NewSource()
	s.Feed([]byte(strings.Repeat(strings.Repeat("x", 19)+"\n", 1000)))
	_, size, _ := s.State()
	s.Feed([]byte(strings.Repeat(strings.Repeat("x", 19)+"\n", 1000)))
	v := new_test_view(t, s, false, 10, 5)
	c, err := v.row_counter()
	if err != nil {
		t.Fatal(err)
	}
	if !c.catch_up(size, nil) {
		t.Fatal("the input up to the size is not counted")
	}
	if rows, offset := c.counted(); offset < size || offset > size+parse_step || rows != 2*int(offset/20) {
		t.Fatalf("counted %d rows up to %d of %d", rows, offset, size)
	}
	if total := c.total(2 * size); total != 4000 {
		t.Fatalf("estimated %d rows", total)
	}
	// rows are found in the long last line, without laying it out again
	s = NewSource()
	s.Feed([]byte(strings.Repeat("a\n", 20) + strings.Repeat("y", 5000)))
	v = new_test_view(t, s, false, 10, 5)
	check_counted_rows(t, v, s, "long last line")
}
