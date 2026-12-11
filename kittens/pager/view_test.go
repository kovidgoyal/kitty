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
	rows, err := v.Rows()
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(expected, rows); diff != "" {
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
		at_end, err := v.AtEnd()
		if err != nil {
			t.Fatal(err)
		}
		if at_end != (top == last_top) {
			t.Fatalf("step %d: at end is %v at %d", i, at_end, top)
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
		before, err := v.Rows()
		if err != nil {
			t.Fatal(err)
		}
		s.Feed([]byte(data[half:]))
		if err = v.SourceChanged(true); err != nil {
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
	if rows, err := v.Rows(); err != nil || !cmp.Equal(plain(rows), []string{"x", "y"}) {
		t.Fatalf("rows after the input started again: %#v %v", rows, err)
	}
	// and empty input has no rows
	if rows, err := new_test_view(t, NewSource(), false, 15, 6).Rows(); err != nil || len(rows) != 0 {
		t.Fatalf("rows of empty input: %#v %v", rows, err)
	}
}
