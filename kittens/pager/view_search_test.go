// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

var match_color, current_color = vt.RGBColor(1, 2, 3), vt.RGBColor(4, 5, 6)

// A view of the data searched for the query, with all of it searched
func searched_view(t *testing.T, data, query string, columns, height uint) *View {
	t.Helper()
	src := new_source(rand.New(rand.NewPCG(1, 2)), 256, data)
	v := new_test_view(t, src, false, columns, height)
	s, err := NewSearch(src, query, false)
	if err != nil {
		t.Fatal(err)
	}
	run_search(t, s)
	v.SetSearch(s, func(st *vt.CellStyle) { st.Bg = match_color }, func(st *vt.CellStyle) { st.Bg = current_color })
	return v
}

// The highlighted cells of the rows shown, as rows with m for the cells of
// matches, c for those of the current match and spaces for the others
func highlighted(t *testing.T, v *View) []string {
	t.Helper()
	frame, err := v.Render()
	if err != nil {
		t.Fatal(err)
	}
	s, err := vt.NewScreen(v.columns, uint(max(1, len(frame.Rows))), 0)
	if err != nil {
		t.Fatal(err)
	}
	p := vt.NewParser(s)
	for y, row := range frame.Rows {
		p.Parse(fmt.Appendf(nil, "\x1b[%dH%s", y+1, row))
	}
	ans := make([]string, len(frame.Rows))
	for y := range ans {
		var b strings.Builder
		l := s.Line(uint(y))
		for x := range v.columns {
			switch l.Style(x).Bg {
			case match_color:
				b.WriteByte('m')
			case current_color:
				b.WriteByte('c')
			default:
				b.WriteByte(' ')
			}
		}
		ans[y] = strings.TrimRight(b.String(), " ")
	}
	return ans
}

func check_highlighted(t *testing.T, v *View, expected []string, msg string) {
	t.Helper()
	if diff := cmp.Diff(expected, highlighted(t, v)); diff != "" {
		t.Fatalf("highlights %s:\n%s", msg, diff)
	}
}

func TestViewHighlightsMatches(t *testing.T) {
	// a match wrapped onto the next row, and matches in scaled text, all the
	// cells of which are highlighted, in the rows of the scaled chars too
	data := "abcdefxy\x1b[1mz\x1b[m\nxyz \x1b]66;s=2;xyz\x07\n\nend xyz"
	v := searched_view(t, data, "xyz", 8, 6)
	check_highlighted(t, v, []string{"      mm", "m", "mmm mmmm", "mm  mmmm", "mm", "    mmm"}, "at the start")
	// the formatting of the text is kept
	if frame, _ := v.Render(); frame.Rows[1] != "\x1b[22;1;48:2:1:2:3mz\x1b[m       " {
		t.Fatalf("the formatting of the match is not kept: %#v", frame.Rows[1])
	}
	if err := v.ShowMatch(Match{1, 4, 7}); err != nil {
		t.Fatal(err)
	}
	if err := v.ScrollToStart(); err != nil {
		t.Fatal(err)
	}
	check_highlighted(t, v, []string{"      mm", "m", "mmm cccc", "cc  cccc", "cc", "    mmm"}, "with a current match")
	v.SetSearch(nil, nil, nil)
	check_highlighted(t, v, []string{"", "", "", "", "", ""}, "with no search")

	// a line too long for the window to have its rows from its start, the
	// matches in its rows shown are found in their text
	v = searched_view(t, long_line, "xyz", 10, 3)
	if err := v.ScrollBy(1198); err != nil {
		t.Fatal(err)
	}
	if w, _, _ := v.locate(); w.start.line == 0 && w.start.is_line_start() && w.first_row() == 0 {
		t.Fatalf("the window has the start of the line")
	}
	check_highlighted(t, v, []string{"", "", "mmm"}, "in a long line")

	// lines that are not wrapped, scrolled sideways past the start of the
	// band of the window
	v = searched_view(t, strings.Repeat("ab", 300)+"xyz\nxyz", "xyz", 10, 2)
	if err := v.SetWrap(false); err != nil {
		t.Fatal(err)
	}
	check_highlighted(t, v, []string{"", "mmm"}, "lines that are not wrapped")
	if err := v.ScrollSideways(596); err != nil {
		t.Fatal(err)
	}
	// not further than to show the end of the longest line shown
	check_highlighted(t, v, []string{"       mmm"}, "lines that are not wrapped, scrolled sideways")
}

// A line that has far more rows at 10 columns than a window keeps, see
// View.history_rows(), with xyz at offset 12000, in row 1200
var long_line = strings.Repeat("ab", 6000) + "xyz" + strings.Repeat("ab", 6000)

func TestViewShowMatch(t *testing.T) {
	v := searched_view(t, "first\n"+long_line+"\n"+strings.Repeat("line\n", 20)+"xyz", "xyz", 10, 3)
	if diff := cmp.Diff([]Match{{1, 12000, 12003}, {22, 0, 3}}, v.search.matches); diff != "" {
		t.Fatalf("matches:\n%s", diff)
	}
	m := v.search.matches[0]
	if err := v.ShowMatch(m); err != nil {
		t.Fatal(err)
	}
	// the row of the match is at the top
	if v.line != 1 || v.skip() != 1200 {
		t.Fatalf("the view is at line %d row %d", v.line, v.skip())
	}
	check_highlighted(t, v, []string{"ccc", "", ""}, "at the match")
	// the last page is full, so the match is not at the top
	m = v.search.matches[1]
	if err := v.ShowMatch(m); err != nil {
		t.Fatal(err)
	}
	check_highlighted(t, v, []string{"", "", "ccc"}, "at the last match")

	// lines that are not wrapped are scrolled sideways to show the match
	if err := v.SetWrap(false); err != nil {
		t.Fatal(err)
	}
	m = v.search.matches[0]
	if err := v.ShowMatch(m); err != nil {
		t.Fatal(err)
	}
	if v.line != 1 || v.x != 11998 {
		t.Fatalf("the view is at line %d column %d", v.line, v.x)
	}
	// the window has only some of the text of the line, so the match is
	// found in it again, and is the current one as it is where that was shown
	check_highlighted(t, v, []string{"  ccc", "", ""}, "at the match, with lines not wrapped")
	// a match in the part of the line shown is not scrolled to
	v.x = 11995
	if err := v.ShowMatch(m); err != nil {
		t.Fatal(err)
	}
	if v.x != 11995 {
		t.Fatalf("the view was scrolled sideways to column %d", v.x)
	}
	// a match that is no longer in the input is not scrolled to
	if err := v.ShowMatch(Match{100, 0, 1}); err != nil || v.line != 1 {
		t.Fatalf("scrolled to a missing match: %v, line %d", err, v.line)
	}
}

func TestViewBlankLineMatches(t *testing.T) {
	src := new_source(rand.New(rand.NewPCG(1, 2)), 256, "a\n\nb\n\nc")
	v := new_test_view(t, src, false, 8, 5)
	s, err := NewSearch(src, "^$", true)
	if err != nil {
		t.Fatal(err)
	}
	run_search(t, s)
	v.SetSearch(s, func(st *vt.CellStyle) { st.Bg = match_color }, func(st *vt.CellStyle) { st.Bg = current_color })
	check_highlighted(t, v, []string{"", "m", "", "m", ""}, "of blank lines")
	if err := v.ShowMatch(Match{3, 0, 0}); err != nil {
		t.Fatal(err)
	}
	if err := v.ScrollToStart(); err != nil {
		t.Fatal(err)
	}
	check_highlighted(t, v, []string{"", "m", "", "c", ""}, "with a current blank line")

	// a line whose first row has no text, as the text does not fit beside the
	// scaled text of the line above, is shown at the row of its text
	src = new_source(rand.New(rand.NewPCG(1, 2)), 256, "\x1b]66;s=2:w=7;abc\x07\n\x1b]66;w=7;needle\x07\n")
	v = new_test_view(t, src, false, 20, 5)
	if row, column, ok := v.position_in_line(1, 0); !ok || row != 1 || column != 0 {
		t.Fatalf("the start of the line is at row %d, column %d, %v", row, column, ok)
	}
}
