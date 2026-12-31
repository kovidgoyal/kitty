// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kovidgoyal/kitty/kittens/diff/xdiff"
)

var _ = fmt.Print

func builtin_algorithm() xdiff.Algorithm {
	switch conf.Diff_algorithm {
	case Diff_algorithm_minimal:
		return xdiff.Minimal
	case Diff_algorithm_histogram:
		return xdiff.Histogram
	default:
		return xdiff.Myers
	}
}

// title_finder_for returns the function name patterns for the language of the
// first of paths that has them, nil if none of them do.
func title_finder_for(paths ...string) xdiff.TitleFinder {
	for _, path := range paths {
		language := strings.TrimPrefix(filepath.Ext(path), ".")
		if alias, found := conf.Syntax_aliases[language]; found {
			language = alias
		}
		if ans := xdiff.TitleFinderFor(language); ans != nil {
			return ans
		}
	}
	return nil
}

// builtin_hunks diffs the text of the two files
func builtin_hunks(data1, data2 string, num_of_context_lines int, find_title xdiff.TitleFinder) []*Hunk {
	lines1, lines2 := xdiff.SplitLines(data1), xdiff.SplitLines(data2)
	changes := xdiff.Diff(lines1, lines2, builtin_algorithm())
	hunks := xdiff.MakeHunks(changes, lines1, lines2, num_of_context_lines, find_title)
	ans := make([]*Hunk, 0, len(hunks))
	for _, h := range hunks {
		title := strings.TrimSpace(sanitize(strings.ToValidUTF8(h.Title, "")))
		hunk := new_hunk(h.Start1, h.Count1, h.Start2, h.Count2, title)
		pos := hunk.right_start
		if h.Count2 == 0 {
			pos++
		}
		context_upto := func(end int) {
			for ; pos < end; pos++ {
				hunk.context_line()
			}
		}
		for _, c := range h.Changes {
			context_upto(c.Start2)
			for range c.Count1 {
				hunk.remove_line()
			}
			for range c.Count2 {
				hunk.add_line()
			}
			pos += c.Count2
		}
		end := h.Start2 + h.Count2
		if h.Count2 > 0 {
			end--
		}
		context_upto(end)
		ans = append(ans, hunk)
	}
	return ans
}
