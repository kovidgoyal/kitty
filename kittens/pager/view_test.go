// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// Lines of different lengths, some with scaled text, which takes up the rows
// below it, mostly the empty lines after it, as programs that output it do,
// and sometimes the rows of the lines after it
func view_test_data(r *rand.Rand, num_lines int) string {
	var b strings.Builder
	for i := range num_lines {
		fmt.Fprintf(&b, "\x1b[3%dm%d:%s", i%8, i, strings.Repeat("ab", r.IntN(20)))
		switch i % 9 {
		case 4:
			scale := 2 + r.IntN(6)
			fmt.Fprintf(&b, "\x1b]66;s=%d;S\x07%s", scale, strings.Repeat("\n", scale-1))
		case 7:
			fmt.Fprintf(&b, "\x1b]66;s=%d;T\x07", 2+r.IntN(6))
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
	v.max_lag = 64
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
			var scrolled int
			scrolled, err = v.ScrollRows(n)
			before := top
			top = max(0, min(top+n, last_top))
			if scrolled != top-before {
				t.Fatalf("step %d: scrolling by %d from %d scrolled by %d", i, n, before, scrolled)
			}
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
		if above := top - ref_window.line_start(v.win.start.line); above > 60 {
			t.Fatalf("step %d: the window starts at line %d, %d rows above row %d", i, v.win.start.line, above, top)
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
		line, col := v.line, v.col
		if err := v.SetSize(columns, 7); err != nil {
			t.Fatal(err)
		}
		ref := full_layout(t, s, columns)
		// the line shown first stays so, starting at about the same cell
		if v.line != line || v.col > col {
			t.Fatalf("at %d columns the first row has cell %d of line %d, it was %d of %d", columns, v.col, v.line, col, line)
		}
		top := ref.line_start(v.line) + v.skip()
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
		// tabs are written as the blank cells they move past
		{"a\n\t", []string{"a", ""}, 2},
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
	v.max_lag = default_max_lag
	for _, n := range []int{50000, 3000, -20000} {
		if err := v.ScrollBy(n); err != nil {
			t.Fatal(err)
		}
		if rows := v.win.num_rows() - v.win.line_start(v.win.start.line); rows > default_max_lag+3*default_checkpoint_lines {
			t.Fatalf("the window has %d rows", rows)
		}
	}
}

// Lines of up to max_len bytes, with wide chars, combining chars, tabs,
// formatting, hyperlinks and sometimes carriage returns and backspaces over
// the chars before them. If scaled is set, they have scaled text too,
// sometimes, and always just before every other multiple of
// row_checkpoint_interval, where checkpoints in long lines are tried, see
// window.parse_more().
func write_long_lines(b *strings.Builder, r *rand.Rand, num_lines, max_len int, scaled bool) {
	pieces := []string{"abc", "中文", "e\u0301", "\u2764\ufe0f", "\t", "\x1b[31m", "\x1b[m", "\x1b]8;;http://x\x1b\\", "\x1b]8;;\x1b\\", "\x1b[1;44m", " ", "xyz12", "😀"}
	next_scaled := (b.Len()/row_checkpoint_interval+1)*row_checkpoint_interval - 100
	for range num_lines {
		end := b.Len() + r.IntN(max_len)
		for b.Len() < end {
			if scaled && b.Len() >= next_scaled {
				if (next_scaled/row_checkpoint_interval)%2 == 0 {
					b.WriteString("\x1b]66;s=3;W\x07")
				}
				next_scaled += row_checkpoint_interval
			}
			switch k := r.IntN(1000); {
			case k < 2:
				b.WriteString("\r")
			case k < 10:
				b.WriteString("ab\b\b")
			case k < 11 && scaled:
				fmt.Fprintf(b, "\x1b]66;s=%d;W\x07", 2+r.IntN(2))
			default:
				b.WriteString(pieces[r.IntN(len(pieces))])
			}
		}
		b.WriteString("\n")
	}
}

func long_lines_data(r *rand.Rand, num_lines, max_len int) string {
	var b strings.Builder
	write_long_lines(&b, r, num_lines, max_len, false)
	return b.String()
}

// Scroll the view randomly, checking the rows shown against those of the layout of all of the input
func check_random_scrolling(t *testing.T, r *rand.Rand, v *View, ref *window, steps int, check func(step, top int)) {
	t.Helper()
	height := int(v.height)
	last_top := max(0, ref.num_rows()-height)
	top := ref.line_start(v.line) + v.skip()
	for i := range steps {
		var err error
		var op string
		switch k := r.IntN(10); {
		case k < 5:
			n := r.IntN(2001) - 1000
			op = fmt.Sprintf("scrolling by %d", n)
			err = v.ScrollBy(n)
			top += n
		case k < 7:
			n := r.IntN(21) - 10
			op = fmt.Sprintf("scrolling by %d", n)
			err = v.ScrollBy(n)
			top += n
		case k == 7:
			op = "end"
			err = v.ScrollToEnd()
			top = last_top
		case k == 8:
			op = "page up"
			err = v.ScrollPages(-1)
			top -= height - 1
		default:
			op = "start"
			err = v.ScrollToStart()
			top = 0
		}
		if err != nil {
			t.Fatal(err)
		}
		top = max(0, min(top, last_top))
		if v.wrap {
			check_rows(t, v, ref.rows(top, top+height), "step %d: %s to %d", i, op, top)
		} else {
			check_rows(t, v, ref.rect(top, top+height, uint(v.x), uint(v.x)+v.columns), "step %d: %s to %d", i, op, top)
		}
		if check != nil {
			check(i, top)
		}
	}
}

func TestViewLongLines(t *testing.T) {
	r := rand.New(rand.NewPCG(13, 14))
	var b strings.Builder
	// scaled text just above a long line moves the text in its first rows
	const scaled_line = "S\x1b]66;s=3;W\x07\n"
	for range 4 {
		b.WriteString(view_test_data(r, 30))
		b.WriteString(scaled_line)
		write_long_lines(&b, r, 2, 6*row_checkpoint_interval, true)
	}
	// long lines near the end are laid out from a checkpoint less than
	// unsafe_lines above them, when scrolling to the end, and the last line
	// is a long one
	b.WriteString(scaled_line)
	write_long_lines(&b, r, 1, 6*row_checkpoint_interval, false)
	b.WriteString("a\nb\n")
	end := b.Len() + 5*row_checkpoint_interval
	for b.Len() < end {
		write_long_lines(&b, r, 1, 6*row_checkpoint_interval, false)
	}
	data := b.String()[:end]
	s := new_source(r, 512, data)
	_, size, _ := s.State()
	for _, columns := range []uint{7, 80} {
		ref := full_layout(t, s, columns)
		v := new_test_view(t, s, false, columns, 10)
		check_random_scrolling(t, r, v, ref, 100, func(step, top int) {
			// only the part of the long lines around the view is laid out
			if start := ref.line_start(v.win.start.line) + v.win.start.row; top-start > 3*row_checkpoint_interval/int(columns)+200 {
				t.Fatalf("step %d: the window starts at row %d, %d rows above row %d", step, start, top-start, top)
			}
		})
		if len(v.cache().checkpoints) < 8 {
			t.Fatalf("only %d checkpoints were recorded in long lines", len(v.cache().checkpoints))
		}
		if err := v.ScrollToEnd(); err != nil {
			t.Fatal(err)
		}
		if n := size - v.win.start.offset; n > 2*row_checkpoint_interval {
			t.Fatalf("the window at the end starts %d bytes before it", n)
		}
		// windows keep a limited number of rows
		if n := v.win.h.screen.ScrollbackCount(); n > v.history_rows() {
			t.Fatalf("the window has %d rows", n)
		}
	}
}

func TestViewScrollsInLongLastLine(t *testing.T) {
	// scrolling a row at a time in a long line that has not ended, which is
	// done without laying out all of it, as the rows are known to be in it
	r := rand.New(rand.NewPCG(15, 16))
	var b strings.Builder
	b.WriteString("first\n")
	write_long_lines(&b, r, 1, 3*row_checkpoint_interval, true)
	data := strings.TrimSuffix(b.String(), "\n")
	s := new_source(r, 512, data)
	for _, columns := range []uint{7, 80} {
		ref := full_layout(t, s, columns)
		v := new_test_view(t, s, false, columns, 10)
		last_top := max(0, ref.num_rows()-10)
		for top := 0; top < last_top+3; {
			step := 1
			if top > 400 {
				step = 1 + r.IntN(30)
			}
			scrolled, err := v.ScrollRows(step)
			if err != nil {
				t.Fatal(err)
			}
			want := min(top+step, last_top)
			if scrolled != want-top {
				t.Fatalf("scrolled by %d not %d from %d", scrolled, want-top, top)
			}
			top = want
			check_rows(t, v, ref.rows(top, top+10), "scrolling by %d to %d at %d columns", step, top, columns)
			if top == last_top {
				break
			}
		}
	}
}

// A layout of all of the input with lines that are not wrapped, as long as
// they are narrower than the columns
func nowrap_reference(t *testing.T, s *Source, columns uint) *window {
	t.Helper()
	generation, _, _ := s.State()
	w, err := new_window(s, generation, checkpoint{}, layout{wrap: true, columns: columns}, vt.UnlimitedScrollback, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.h.screen.ResetMode(vt.DECAWM, false)
	w.parse_to_end()
	return w
}

// Lines of up to 4000 bytes, with scaled text in them if scaled is set
func nowrap_test_data(r *rand.Rand, scaled bool) string {
	var b strings.Builder
	for range 6 {
		b.WriteString(view_test_data(r, 10))
		write_long_lines(&b, r, 4, 4000, scaled)
	}
	return b.String()
}

// The text of the rows, without trailing spaces. Rows that end in blank
// cells are written with spaces for them, or not, depending on whether the
// row has text in the columns after them, which can be the case for rows with
// parts of scaled text.
func visible_text(rows []string) []string {
	ans := plain(rows)
	for i, r := range ans {
		ans[i] = strings.TrimRight(r, " ")
	}
	return ans
}

func TestBand(t *testing.T) {
	r := rand.New(rand.NewPCG(15, 16))
	for _, scaled := range []bool{false, true} {
		s := new_source(r, 512, nowrap_test_data(r, scaled))
		ref := nowrap_reference(t, s, 8192)
		for _, origin := range []int{0, 8, 504, 1000, 3000} {
			w := full_layout_as(t, s, layout{columns: 256, origin: origin})
			if w.num_rows() != ref.num_rows() {
				t.Fatalf("band at %d has %d rows not %d", origin, w.num_rows(), ref.num_rows())
			}
			x := uint(origin)
			if origin > 0 {
				x += band_edge
			}
			// the columns near the sides of the band are not shown, see View.has_layout()
			expected := ref.rect(0, math.MaxInt, x, uint(origin)+256-band_edge)
			actual := w.rect(0, math.MaxInt, x-uint(origin), 256-band_edge)
			if scaled {
				expected, actual = visible_text(expected), visible_text(actual)
			}
			if diff := cmp.Diff(expected, actual); diff != "" {
				t.Fatalf("band at %d with scaled text: %v:\n%s", origin, scaled, diff)
			}
		}
	}
	// text at the edges of bands and of the screen that measures it
	var b strings.Builder
	for _, origin := range []int{8, 504} {
		// combining chars at the start of the band, after the char they
		// combine with, which they can make wider
		for _, ch := range []string{"e\u0301", "\u2764\ufe0f"} {
			fmt.Fprintf(&b, "%s%s%s\n", strings.Repeat("x", origin-1), ch, strings.Repeat("abcdefghij", 30))
		}
	}
	// many wide chars, without escape codes between them
	fmt.Fprintf(&b, "%s\n", strings.Repeat("中", 2000))
	// a tab after backspacing to the left of the screen that measures text
	fmt.Fprintf(&b, "%s%s\tY\n", strings.Repeat("x", 1500), strings.Repeat("\b", 1400))
	s := NewSource()
	s.Feed([]byte(b.String()))
	ref := nowrap_reference(t, s, 8192)
	for _, origin := range []int{0, 8, 504, 1000} {
		w := full_layout_as(t, s, layout{columns: 256, origin: origin})
		x := uint(origin)
		if origin > 0 {
			x += band_edge
		}
		if diff := cmp.Diff(ref.rect(0, math.MaxInt, x, uint(origin)+256-band_edge), w.rect(0, math.MaxInt, x-uint(origin), 256-band_edge)); diff != "" {
			t.Fatalf("band at %d of text at edges:\n%s", origin, diff)
		}
	}

	// a backspace at the start of a row does not move to the row above, as
	// it has no end to move to
	s = NewSource()
	s.Feed([]byte("abc\n\bXY\r\bZ"))
	if rows := plain(full_layout_as(t, s, layout{columns: 16}).rows(0, 5)); !cmp.Equal(rows, []string{"abc", "ZY"}) {
		t.Fatalf("rows with backspaces at the start of a row: %#v", rows)
	}
}

func TestViewNoWrap(t *testing.T) {
	r := rand.New(rand.NewPCG(17, 18))
	s := new_source(r, 512, nowrap_test_data(r, false))
	ref := nowrap_reference(t, s, 8192)
	widths := full_layout_as(t, s, layout{columns: 8})
	const columns, height = 30, 8
	v := new_test_view(t, s, false, columns, height)
	// windows are laid out again often anyway, as they have only some of the columns
	v.max_lag = default_max_lag
	if err := v.SetWrap(false); err != nil {
		t.Fatal(err)
	}
	for range 25 {
		var err error
		switch k := r.IntN(4); k {
		case 0:
			err = v.ScrollSideways(r.IntN(4001) - 2000)
		case 1:
			err = v.ScrollToLineEnd()
			top := ref.line_start(v.line) + v.skip()
			first, _ := ref.line_of_row(top)
			last, _ := ref.line_of_row(top + height - 1)
			longest := 0
			for line := first; line <= last; line++ {
				longest = max(longest, widths.line_width(line))
			}
			if expected := max(0, longest-columns); err == nil && v.x != expected {
				t.Fatalf("at the end of the longest line shown x is %d not %d", v.x, expected)
			}
		case 2:
			err = v.ScrollToLineStart()
		case 3:
			n, before := r.IntN(41)-20, v.x
			var scrolled int
			if scrolled, err = v.ScrollColumns(n); err == nil && scrolled != v.x-before {
				t.Fatalf("scrolling sideways by %d from %d scrolled by %d to %d", n, before, scrolled, v.x)
			}
			// and the columns are those of the rows shown
			x := v.x
			if cols, cerr := v.RenderColumns(3, 9); cerr == nil {
				top := ref.line_start(v.line) + v.skip()
				if diff := cmp.Diff(ref.rect(top, top+height, uint(x+3), uint(x+9)), cols); diff != "" {
					t.Fatalf("columns 3 to 9 at %d:\n%s", x, diff)
				}
			} else {
				err = cerr
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		check_random_scrolling(t, r, v, ref, 3, nil)
	}

	// switching to wrapped lines shows the row with the first column shown
	if err := v.ScrollToStart(); err != nil {
		t.Fatal(err)
	}
	if err := v.ScrollBy(13); err != nil {
		t.Fatal(err)
	}
	line := v.line
	v.x = 70
	if err := v.SetWrap(true); err != nil {
		t.Fatal(err)
	}
	if v.line != line || v.skip() != 2 {
		t.Fatalf("after wrapping lines the view is at row %d of line %d, not row 2 of %d", v.skip(), v.line, line)
	}
	if err := v.SetWrap(false); err != nil {
		t.Fatal(err)
	}
	if v.line != line || v.skip() != 0 || v.x != 70 {
		t.Fatalf("after not wrapping lines the view is at row %d of line %d, column %d", v.skip(), v.line, v.x)
	}
}

func TestViewCheckpointsNearScaledText(t *testing.T) {
	// the text after a checkpoint in a long line moves back, with a carriage
	// return, to the row of the checkpoint, which has the lower part of
	// scaled text above it, so no checkpoint can be recorded there
	const columns = 80
	const scaled = "\x1b]66;s=3;W\x07"
	for shift := 100; shift < 400; shift += 10 {
		var b strings.Builder
		// the checkpoint is at the first place it can be, the second byte
		// of the last max_checkpoint_shift ones before the multiple of
		// row_checkpoint_interval, and the carriage return is a char after it
		b.WriteString(strings.Repeat("x", row_checkpoint_interval-max_checkpoint_shift+2-len(scaled)-shift))
		b.WriteString(scaled)
		b.WriteString(strings.Repeat("y", shift))
		b.WriteString("\r")
		b.WriteString(strings.Repeat("z", 2000))
		s := NewSource()
		s.Feed([]byte(b.String()))
		ref := full_layout(t, s, columns)
		v := new_test_view(t, s, false, columns, 10)
		if err := v.ScrollToEnd(); err != nil {
			t.Fatal(err)
		}
		check_rows(t, v, ref.rows(ref.num_rows()-10, math.MaxInt), "scaled text %d bytes before a checkpoint", shift)
	}
}

func TestWindowExactness(t *testing.T) {
	// the rows of the lines a window lays out exactly are those of laying out
	// all of the input, from the checkpoints at the start of lines, safe or not
	r := rand.New(rand.NewPCG(19, 20))
	s := new_source(r, 32, view_test_data(r, 150))
	const columns = 13
	ref := full_layout(t, s, columns)
	unsafe := 0
	for _, cp := range s.checkpoints {
		if !cp.safe {
			unsafe++
		}
		w, err := new_window(s, s.generation, cp, layout{wrap: true, columns: columns}, vt.UnlimitedScrollback, nil)
		if err != nil {
			t.Fatal(err)
		}
		w.parse_to_end()
		line := cp.line
		for line <= w.last_line() && !w.exact_for(line, 0) {
			line++
		}
		if line > w.last_line() {
			continue
		}
		if line > cp.line+unsafe_lines {
			t.Fatalf("the window from line %d lays out line %d exactly, but not the ones before it", cp.line, line)
		}
		expected := ref.rows(ref.line_start(line), math.MaxInt)
		if diff := cmp.Diff(expected, w.rows(w.line_start(line), math.MaxInt)); diff != "" {
			t.Fatalf("rows from line %d of the window from line %d:\n%s", line, cp.line, diff)
		}
	}
	if unsafe < 10 {
		t.Fatalf("only %d checkpoints are not safe", unsafe)
	}
}

// Long lines whose cursor moves back at different places in them, or not at all
func giant_lines_data(r *rand.Rand, scaled bool) string {
	var b strings.Builder
	pieces := []string{"abc", "中文", "e\u0301", "\t", "\x1b[31m", "\x1b[m", "\x1b]8;;http://x\x1b\\", "\x1b]8;;\x1b\\", " ", "xyz12"}
	multiline := "\r"
	if scaled {
		multiline = "\x1b]66;s=2;W\x07"
	}
	b.WriteString("short\n")
	for _, back := range []struct {
		at  int
		seq string
	}{{-1, ""}, {0, multiline}, {1000, strings.Repeat("\b", 900)}, {20000, "\r"}, {30000, "\r"}, {39950, multiline}} {
		start := b.Len()
		for n := 0; n < 40000; n = b.Len() - start {
			if back.at >= 0 && n >= back.at {
				b.WriteString(back.seq)
				back.at = -1
			}
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		b.WriteString("\n")
	}
	b.WriteString("short\n")
	return b.String()
}

func TestWindowSkipsOutsideBand(t *testing.T) {
	r := rand.New(rand.NewPCG(19, 20))
	pattern := strings.Repeat("0123456789", 5000)
	// images transmitted every thousand columns, each another one
	images := strings.Repeat(pattern[:1000]+"\x1b_Ga=T,f=24,s=1,v=1;AAAA\x1b\\", 60) + "\n"
	for _, tc := range []struct {
		name    string
		data    string
		origins []int
		// whether bands after the lines need all of them, or most bytes are
		// needed anyway
		multiline, few_skips bool
	}{
		{"long lines", giant_lines_data(r, false), []int{0, 8, 3000, 20000, 100000}, false, false},
		{"long lines with scaled text", giant_lines_data(r, true), []int{3000, 100000}, true, false},
		// the lower parts of the scaled char move the cursor in the line
		// below it, which ends with a move back, so it is laid out from its start
		{"scaled text above a long line", "\x1b]66;s=2;W\x07" + pattern[:20000] + "\n" + pattern + "\rZ\n", []int{17000, 30000}, true, true},
		{"images in long lines", strings.Repeat(images, 3), []int{0, 30000, 50000}, false, false},
	} {
		s := new_source(r, 512, tc.data)
		generation, _, _ := s.State()
		cache := new_layout_cache()
		layout_with := func(l layout, c *layout_cache) *window {
			w, err := new_window(s, generation, checkpoint{}, l, vt.UnlimitedScrollback, c)
			if err != nil {
				t.Fatal(err)
			}
			w.parse_to_end()
			return w
		}
		first := layout_with(layout{columns: 64}, cache)
		if len(cache.lines) == 0 {
			t.Fatalf("%s: nothing is recorded about the lines", tc.name)
		}
		for _, origin := range tc.origins {
			l := layout{columns: 256, origin: origin}
			expected, actual := layout_with(l, nil), layout_with(l, cache)
			if diff := cmp.Diff(expected.rect(0, math.MaxInt, 0, 256), actual.rect(0, math.MaxInt, 0, 256)); diff != "" {
				t.Fatalf("%s: band at %d:\n%s", tc.name, origin, diff)
			}
			if diff := cmp.Diff(expected.h.line_widths, actual.h.line_widths); diff != "" {
				t.Fatalf("%s: band at %d, line widths:\n%s", tc.name, origin, diff)
			}
			// the images placed in the band, which are those of the commands that placed them
			in_band := func(w *window) (ans []string) {
				for _, p := range w.h.placements {
					if p.col >= origin && p.col < origin+256 {
						ans = append(ans, fmt.Sprintf("%d %d %d", p.n, p.image, p.g.Id))
					}
				}
				return
			}
			if diff := cmp.Diff(in_band(expected), in_band(actual)); diff != "" {
				t.Fatalf("%s: band at %d, images:\n%s", tc.name, origin, diff)
			}
			// bands in the lines need the bytes before them that move the cursor
			// back, those after the lines do not, unless multiline chars are
			// drawn in them, whose lower parts move the cursor in the lines
			// below them
			limit := first.parsed - 5000
			if origin == 0 || origin > 40000 && !tc.multiline {
				limit = first.parsed / 2
			}
			if actual.parsed > limit && !tc.few_skips {
				t.Fatalf("%s: band at %d: %d bytes parsed of %d", tc.name, origin, actual.parsed, first.parsed)
			}
		}
	}
}

// The view of live input, the tail of which is replaced, stays where it is,
// or at the end when following
func TestViewOfTruncatedInput(t *testing.T) {
	lines := func(from, to int) string {
		var b strings.Builder
		for i := from; i < to; i++ {
			fmt.Fprintf(&b, "%d\n", i)
		}
		return b.String()
	}
	for _, follow := range []bool{false, true} {
		s := NewSource()
		s.Feed([]byte(lines(0, 30)))
		v := new_test_view(t, s, follow, 10, 5)
		if err := v.ScrollBy(10); err != nil {
			t.Fatal(err)
		}
		if follow {
			if err := v.ScrollToEnd(); err != nil {
				t.Fatal(err)
			}
		}
		s.TruncateToLine(25)
		s.Feed([]byte(lines(25, 40)))
		if err := v.SourceChanged(follow); err != nil {
			t.Fatal(err)
		}
		f := render(t, v)
		expected := "10"
		if follow {
			expected = "35"
		}
		if strings.TrimSpace(f.Rows[0]) != expected {
			t.Fatalf("follow: %v the first row is %q, not %q", follow, f.Rows[0], expected)
		}
	}
}
