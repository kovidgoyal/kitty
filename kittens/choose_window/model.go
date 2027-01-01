// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_window

import (
	"cmp"
	"slices"

	"github.com/kovidgoyal/kitty/tools/fzf"
	"github.com/kovidgoyal/kitty/tools/tui/tile_grid"
	"github.com/kovidgoyal/kitty/tools/utils"
)

// The JSON data kitty sends, see choose_window.py

// Pane is a visible window in a tab
type Pane struct {
	Id    uint64 `json:"id"`
	Title string `json:"title"`
	// The left, top, right and bottom edges, as fractions of the size of the tab
	Rect [4]float64 `json:"rect"`
}

// Item is a tab or window that can be chosen
type Item struct {
	Id       uint64   `json:"id"`
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle"`
	Details  []string `json:"details"`
	Search   []string `json:"search"`
	// The thumbnail, whose id is zero if there is none
	ImageId uint32 `json:"image_id"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	// topmost first
	Panes []Pane `json:"panes"`
}

// Section is a number of consecutive items in an OS window
type Section struct {
	Title string `json:"title"`
	Count int    `json:"count"`
}

type InputData struct {
	Kind      string    `json:"kind"`
	Items     []Item    `json:"items"`
	Sections  []Section `json:"sections"`
	Preselect int       `json:"preselect"`
}

// match is an item matching the current query
type match struct {
	*Item
	// the positions of the matching characters in the title
	positions []int
}

// find_matches returns the items matching the query, best matches first.
// Matches on the title rank above those on the other texts. Ties are broken by
// how recently the items were used.
func find_matches(items []Item, query string, matcher *fzf.FuzzyMatcher) ([]match, error) {
	ans := make([]match, 0, len(items))
	if query == "" {
		for i := range items {
			ans = append(ans, match{Item: &items[i]})
		}
		return ans, nil
	}
	titles := make([]string, len(items))
	// The other texts are matched separately so that a match is not made of letters scattered over unrelated texts
	var others []string
	var owner []int
	for i, it := range items {
		titles[i] = it.Title
		for _, x := range it.Search {
			others = append(others, x)
			owner = append(owner, i)
		}
	}
	title_scores, err := matcher.ScoreWithCache(titles, query)
	if err != nil {
		return nil, err
	}
	other_scores, err := matcher.ScoreWithCache(others, query)
	if err != nil {
		return nil, err
	}
	best_other := make([]uint, len(items))
	for j, s := range other_scores {
		best_other[owner[j]] = max(best_other[owner[j]], s.Score)
	}
	type scored struct {
		match
		in_title bool
		score    uint
	}
	matches := make([]scored, 0, len(items))
	for i := range items {
		if s := title_scores[i]; s.Score > 0 {
			matches = append(matches, scored{match{&items[i], slices.Sorted(slices.Values(s.Positions))}, true, s.Score})
		} else if best_other[i] > 0 {
			matches = append(matches, scored{match{Item: &items[i]}, false, best_other[i]})
		}
	}
	slices.SortStableFunc(matches, func(a, b scored) int {
		if a.in_title != b.in_title {
			return utils.IfElse(a.in_title, -1, 1)
		}
		return cmp.Compare(b.score, a.score)
	})
	for _, m := range matches {
		ans = append(ans, m.match)
	}
	return ans, nil
}

// tile_geometry is the size of a tile in cells. A tile has a one cell border,
// the thumbnail, the title and the subtitle.
type tile_geometry struct {
	ncols, thumb_width, thumb_rows int
}

const (
	lines_of_text = 2
	// Smaller thumbnails are not useful, the grid is scrolled instead
	min_thumb_width = 24
	// The width of thumbnails when they do not all fit without scrolling
	scrolled_thumb_width = 32
)

func (t tile_geometry) width() int  { return t.thumb_width + 2 }
func (t tile_geometry) height() int { return t.thumb_rows + lines_of_text + 2 }

func grid_sections(sections []Section) (ans []tile_grid.Section) {
	for _, s := range sections {
		// A single OS window needs no header
		ans = append(ans, tile_grid.Section{Header: utils.IfElse(len(sections) > 1, s.Title, ""), Count: s.Count})
	}
	return
}

// choose_tile_geometry returns the geometry with the largest thumbnails for
// which all tiles fit in the available cells. If they would be too small, one
// that needs scrolling. aspect is the width of the thumbnails divided by their
// height, when measured in cells.
func choose_tile_geometry(sections []tile_grid.Section, width, height int, aspect float64) (ans tile_geometry) {
	rows_for := func(thumb_width int) int { return max(1, int(float64(thumb_width)/aspect+0.5)) }
	num_items, headers := 0, 0
	for _, s := range sections {
		num_items += s.Count
		headers += utils.IfElse(s.Header != "" && s.Count > 0, 1, 0)
	}
	for ncols := 1; ncols <= max(1, num_items); ncols++ {
		thumb_width := width/ncols - 2
		if thumb_width < min_thumb_width {
			break
		}
		num_rows := len(tile_grid.Layout(ncols, 1, sections...)) - headers
		rows := min(rows_for(thumb_width), (height-headers)/max(1, num_rows)-lines_of_text-2)
		if rows < 1 {
			continue
		}
		// Limited by the height
		thumb_width = min(thumb_width, int(float64(rows)*aspect+0.5))
		if thumb_width >= min_thumb_width && thumb_width > ans.thumb_width {
			ans = tile_geometry{ncols: ncols, thumb_width: thumb_width, thumb_rows: rows}
		}
	}
	if ans.ncols > 0 {
		return
	}
	ncols := max(1, width/(scrolled_thumb_width+2))
	thumb_width := max(1, width/ncols-2)
	return tile_geometry{ncols: ncols, thumb_width: thumb_width, thumb_rows: max(1, min(rows_for(thumb_width), height-headers-lines_of_text-2))}
}

// pane_at returns the pane displayed at the specified cell of the box of the
// thumbnail, in which it is centered preserving its aspect ratio, or nil
func (it *Item) pane_at(x, y int, t tile_geometry, cell_width, cell_height int) *Pane {
	if it.ImageId == 0 || it.Width < 1 || it.Height < 1 || x < 0 || y < 0 || x >= t.thumb_width || y >= t.thumb_rows {
		return nil
	}
	cw, ch := float64(max(1, cell_width)), float64(max(1, cell_height))
	box_width, box_height := float64(t.thumb_width)*cw, float64(t.thumb_rows)*ch
	scale := min(box_width/float64(it.Width), box_height/float64(it.Height))
	width, height := float64(it.Width)*scale, float64(it.Height)*scale
	// Of the center of the cell
	fx := ((float64(x)+0.5)*cw - (box_width-width)/2) / width
	fy := ((float64(y)+0.5)*ch - (box_height-height)/2) / height
	for i := range it.Panes {
		if r := it.Panes[i].Rect; r[0] <= fx && fx < r[2] && r[1] <= fy && fy < r[3] {
			return &it.Panes[i]
		}
	}
	return nil
}
