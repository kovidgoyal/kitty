// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_window

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kovidgoyal/kitty/tools/fzf"
	"github.com/kovidgoyal/kitty/tools/tui/tile_grid"
)

func TestChooseWindowMatching(t *testing.T) {
	items := []Item{
		{Id: 1, Title: "shell", Search: []string{"~/work/logs", "bash"}},
		{Id: 2, Title: "git log", Search: []string{"/tmp"}},
		{Id: 3, Title: "editor", Search: []string{"/usr", "vim notes.txt"}},
	}
	m := fzf.NewFuzzyMatcher(fzf.DEFAULT_SCHEME)
	for query, expected := range map[string][]uint64{
		"": {1, 2, 3}, "log": {2, 1}, "vim": {3}, "zzz": {},
		// letters scattered over unrelated texts
		"usrvim": {},
	} {
		matches, err := find_matches(items, query, m)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]uint64, 0, len(matches))
		for _, x := range matches {
			ids = append(ids, x.Id)
		}
		if diff := cmp.Diff(expected, ids); diff != "" {
			t.Errorf("Incorrect matches for %#v:\n%s", query, diff)
		}
		if query == "log" {
			if diff := cmp.Diff([]int{4, 5, 6}, matches[0].positions); diff != "" {
				t.Errorf("Incorrect match positions:\n%s", diff)
			}
			if matches[1].positions != nil {
				t.Errorf("Match not on the title has positions: %v", matches[1].positions)
			}
		}
	}
}

func TestChooseWindowTileGeometry(t *testing.T) {
	sections := func(counts ...int) (ans []tile_grid.Section) {
		for _, c := range counts {
			s := tile_grid.Section{Count: c}
			if len(counts) > 1 {
				s.Header = "x"
			}
			ans = append(ans, s)
		}
		return
	}
	// The aspect ratio of a 16:9 OS window with cells twice as high as they are wide
	const aspect = 2 * 16. / 9.
	for _, tc := range []struct {
		sections      []tile_grid.Section
		width, height int
		ncols         int
		fits          bool
	}{
		{sections(1), 150, 40, 1, true},
		{sections(2), 150, 40, 2, true},
		{sections(4), 150, 40, 2, true},
		{sections(6), 150, 40, 3, true},
		{sections(2, 2), 150, 40, 2, true},
		{sections(100), 150, 40, 4, false},
		// Too small for any reasonable thumbnail
		{sections(2), 10, 3, 1, false},
		{nil, 150, 40, 1, true},
	} {
		g := choose_tile_geometry(tc.sections, tc.width, tc.height, aspect)
		lines := 0
		for _, r := range tile_grid.Layout(g.ncols, g.height(), tc.sections...) {
			lines += r.Height()
		}
		if g.ncols != tc.ncols || (lines <= tc.height) != tc.fits {
			t.Errorf("Incorrect geometry for %v in %dx%d: %+v using %d lines", tc.sections, tc.width, tc.height, g, lines)
		}
		if g.thumb_rows < 1 || g.thumb_width < 1 || g.ncols*g.width() > max(tc.width, 3) {
			t.Errorf("Invalid geometry for %v in %dx%d: %+v", tc.sections, tc.width, tc.height, g)
		}
	}
}

func TestChooseWindowPanes(t *testing.T) {
	// A float over two windows side by side. The thumbnail is half as wide as
	// its 40x10 box of 10x20 cells, so it is in the columns from 10 to 30
	it := Item{ImageId: 1, Width: 100, Height: 100, Panes: []Pane{
		{Id: 3, Rect: [4]float64{0.4, 0.4, 0.6, 0.6}}, {Id: 1, Rect: [4]float64{0, 0, 0.5, 1}}, {Id: 2, Rect: [4]float64{0.5, 0, 1, 1}}}}
	tiles := tile_geometry{ncols: 1, thumb_width: 40, thumb_rows: 10}
	for _, tc := range []struct {
		x, y     int
		expected uint64
	}{{10, 0, 1}, {19, 0, 1}, {20, 0, 2}, {29, 9, 2}, {20, 5, 3}, {9, 0, 0}, {30, 0, 0}, {20, 10, 0}, {-1, 0, 0}, {20, -1, 0}} {
		actual := uint64(0)
		if p := it.pane_at(tc.x, tc.y, tiles, 10, 20); p != nil {
			actual = p.Id
		}
		if actual != tc.expected {
			t.Errorf("Incorrect window at (%d, %d): %d != %d", tc.x, tc.y, actual, tc.expected)
		}
	}
	it.ImageId = 0
	if p := it.pane_at(15, 5, tiles, 10, 20); p != nil {
		t.Errorf("Window found without a thumbnail")
	}
}
