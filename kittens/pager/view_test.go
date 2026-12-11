// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

var _ = fmt.Print

// Lines of different lengths, some with scaled text, which takes up the rows
// below it, the empty lines after it, as programs that output it do
func view_test_data(r *rand.Rand, num_lines int) string {
	var b strings.Builder
	for i := range num_lines {
		fmt.Fprintf(&b, "\x1b[3%dm%d:%s", i%8, i, strings.Repeat("ab", r.IntN(20)))
		if i%9 == 4 {
			scale := 2 + r.IntN(3)
			fmt.Fprintf(&b, "\x1b]66;s=%d;S\x07%s", scale, strings.Repeat("\n", scale-1))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// A view of the source with checkpoints that are close together and laid
// out again often, so that the windows change often
func new_test_view(t *testing.T, s *Source, follow bool, columns, height uint) *View {
	t.Helper()
	v := NewView(s, follow)
	v.max_checkpoint_lag = 1
	if err := v.SetSize(columns, height); err != nil {
		t.Fatal(err)
	}
	return v
}

func check_rows(t *testing.T, v *View, expected []string, msg string, args ...any) {
	t.Helper()
	frame, err := v.Render()
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(expected, frame.Rows); diff != "" {
		t.Fatalf("rows after %s:\n%s", fmt.Sprintf(msg, args...), diff)
	}
}

func TestViewScrolling(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	s := new_source(r, 64, view_test_data(r, 400))
	const columns, height = 11, 9
	ref_window := full_layout(t, s, columns)
	last_top := ref_window.num_rows() - height
	v := new_test_view(t, s, false, columns, height)
	top := 0
	check_rows(t, v, ref_window.rows(0, height), "start")
	for i := range 400 {
		var err error
		var op string
		switch k := r.IntN(10); {
		case k < 6:
			n := r.IntN(61) - 30
			op = fmt.Sprintf("scrolling by %d", n)
			err = v.ScrollBy(n)
			top += n
		case k == 6:
			op = "page down"
			err = v.ScrollPages(1)
			top += height - 1
		case k == 7:
			op = "half page up"
			err = v.ScrollHalfPages(-1)
			top -= height / 2
		case k == 8:
			op = "end"
			err = v.ScrollToEnd()
			top = last_top
		default:
			op = "start"
			err = v.ScrollToStart()
			top = 0
		}
		if err != nil {
			t.Fatal(err)
		}
		top = max(0, min(top, last_top))
		check_rows(t, v, ref_window.rows(top, top+height), "step %d: %s to %d", i, op, top)
		frame, err := v.Render()
		if err != nil {
			t.Fatal(err)
		}
		if frame.AtEnd != (top == last_top) {
			t.Fatalf("step %d: at end is %v at %d", i, frame.AtEnd, top)
		}
		// only the part around the view is laid out
		if above := top - ref_window.line_start(v.win.first_line); above > 60 {
			t.Fatalf("step %d: the window starts at line %d, %d rows above row %d", i, v.win.first_line, above, top)
		}
	}
}

func TestViewResize(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	s := new_source(r, 64, view_test_data(r, 300))
	v := new_test_view(t, s, false, 20, 7)
	if err := v.ScrollBy(250); err != nil {
		t.Fatal(err)
	}
	for _, columns := range []uint{9, 33, 1, 20} {
		line, skip, old_columns := v.line, v.skip, v.columns
		if err := v.SetSize(columns, 7); err != nil {
			t.Fatal(err)
		}
		ref := full_layout(t, s, columns)
		// the line shown first stays so, starting at about the same cell
		if v.line != line || v.skip > (skip*int(old_columns))/int(columns) {
			t.Fatalf("at %d columns the first row is %d of line %d, it was %d of %d", columns, v.skip, v.line, skip, line)
		}
		top := ref.line_start(v.line) + v.skip
		check_rows(t, v, ref.rows(top, top+7), "resizing to %d columns", columns)
	}
	// a taller window does not leave rows empty at the end
	if err := v.ScrollToEnd(); err != nil {
		t.Fatal(err)
	}
	if err := v.SetSize(20, 30); err != nil {
		t.Fatal(err)
	}
	ref := full_layout(t, s, 20)
	check_rows(t, v, ref.rows(ref.num_rows()-30, math.MaxInt), "making the window taller at the end")
}

func TestViewGrowingInput(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 10))
	data := view_test_data(r, 200)
	half := strings.LastIndexByte(data[:len(data)/2], '\n') + 1
	for _, follow := range []bool{false, true} {
		s := new_source(r, 64, data[:half])
		v := new_test_view(t, s, follow, 15, 6)
		if err := v.ScrollToEnd(); err != nil {
			t.Fatal(err)
		}
		before := render(t, v).Rows
		s.Feed([]byte(data[half:]))
		if err := v.SourceChanged(true); err != nil {
			t.Fatal(err)
		}
		expected := before
		if follow {
			ref := full_layout(t, s, 15)
			expected = ref.rows(ref.num_rows()-6, math.MaxInt)
		}
		check_rows(t, v, expected, "the input grew with follow: %v", follow)
	}

	// input that starts again is shown from its start
	s := new_source(r, 64, data)
	v := new_test_view(t, s, true, 15, 6)
	if err := v.ScrollToEnd(); err != nil {
		t.Fatal(err)
	}
	s.Clear()
	s.Feed([]byte("x\ny\n"))
	if err := v.SourceChanged(false); err != nil {
		t.Fatal(err)
	}
	if rows := render(t, v).Rows; !cmp.Equal(plain(rows), []string{"x", "y"}) {
		t.Fatalf("rows after the input started again: %#v", rows)
	}
	// and empty input has no rows
	if f := render(t, new_test_view(t, NewSource(), false, 15, 6)); len(f.Rows) != 0 || f.Status != "(empty)" {
		t.Fatalf("empty input: %#v", f)
	}

	// a view that follows stays at the end when the window gets smaller
	s = new_source(r, 64, data)
	v = new_test_view(t, s, true, 20, 30)
	if err := v.ScrollToEnd(); err != nil {
		t.Fatal(err)
	}
	if err := v.SetSize(17, 20); err != nil {
		t.Fatal(err)
	}
	at_end := render(t, v).AtEnd
	if !at_end {
		t.Fatal("a view that follows is not at the end after the window got smaller")
	}
	s.Feed([]byte("new\n"))
	if err := v.SourceChanged(at_end); err != nil {
		t.Fatal(err)
	}
	if rows := render(t, v).Rows; plain(rows)[len(rows)-1] != "new" {
		t.Fatalf("the last row after the window got smaller and the input grew: %#v", rows[len(rows)-1])
	}
}

func render(t *testing.T, v *View) Frame {
	t.Helper()
	ans, err := v.Render()
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

func TestViewEdgeCases(t *testing.T) {
	// the last line is shown even if the cursor was moved back to its start
	for _, tc := range []struct {
		data      string
		expected  []string
		num_lines int
	}{
		{"a\nb\r", []string{"a", "b"}, 2},
		{"abc\r", []string{"abc"}, 1},
		{"a\nbc\b\b", []string{"a", "bc"}, 2},
		{"a\n\r", []string{"a"}, 1},
		{"a\n\t", []string{"a", "\t"}, 2},
	} {
		s := NewSource()
		s.Feed([]byte(tc.data))
		if _, _, n := s.State(); n != tc.num_lines {
			t.Fatalf("%#v has %d lines not %d", tc.data, n, tc.num_lines)
		}
		if rows := plain(render(t, new_test_view(t, s, false, 10, 5)).Rows); !cmp.Equal(rows, tc.expected) {
			t.Fatalf("rows of %#v: %#v", tc.data, rows)
		}
	}

	// a view with no height shows where it is
	s := NewSource()
	s.Feed([]byte("a\nb\nc\n"))
	if f := render(t, new_test_view(t, s, false, 10, 0)); len(f.Rows) != 0 || f.Status != "33%" {
		t.Fatalf("a view with no height: %#v", f)
	}

	// rows are complete when they are shown, even if the text in them is
	// parsed later, with scaled text at the end of what is parsed
	var b strings.Builder
	// the first line is short, as the view lays out all of its first line
	b.WriteString("a\n")
	b.WriteString(strings.Repeat("x", parse_step-14))
	b.WriteString("A\x1b]66;s=2;S\x07")
	if b.Len() != parse_step {
		t.Fatalf("the scaled text ends at %d not %d", b.Len(), parse_step)
	}
	b.WriteString("TAIL\n\n")
	b.WriteString(strings.Repeat("y\n", 20))
	s = NewSource()
	s.Feed([]byte(b.String()))
	// the row with the scaled text is the last one shown
	height := uint(1 + (parse_step-14)/20 + 1)
	v := new_test_view(t, s, false, 20, height)
	ref := full_layout(t, s, 20)
	check_rows(t, v, ref.rows(0, int(height)), "showing scaled text at the end of what is parsed")

	// many short lines have checkpoints often enough that the window is small
	s = NewSource()
	s.Feed([]byte(strings.Repeat("\n", 100000)))
	if n := len(s.checkpoints); n < 100000/default_checkpoint_lines {
		t.Fatalf("only %d checkpoints for 100000 lines", n)
	}
	v = new_test_view(t, s, false, 300, 30)
	v.max_checkpoint_lag = default_max_checkpoint_lag
	for _, n := range []int{50000, 3000, -20000} {
		if err := v.ScrollBy(n); err != nil {
			t.Fatal(err)
		}
		if rows := v.win.num_rows(); rows > (default_max_checkpoint_lag+2)*default_checkpoint_lines+100 {
			t.Fatalf("the window has %d rows", rows)
		}
	}
}
