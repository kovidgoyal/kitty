// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package unicode_input

import (
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils/style"
)

func TestUnicodeInputTableInSmallWindows(t *testing.T) {
	codepoints := make([]rune, 0, 64)
	for ch := rune(0x2190); ch < 0x2190+64; ch++ { // arrows
		codepoints = append(codepoints, ch)
	}
	for _, mode := range []Mode{HEX, NAME, EMOTICONS, FAVORITES} {
		var q table
		q.initialize("none", style.Context{AllowEscapeCodes: true})
		q.set_codepoints(codepoints, mode, -1)
		q.layout(20, 80)
		for _, cols := range []int{80, 10, 5, 1} {
			for _, rows := range []int{3, 1, 0, -2} {
				text := q.layout(rows, cols)
				if actual, limit := strings.Count(text, "\n")+1, max(1, rows); text == "" || actual > limit {
					t.Fatalf("Wrong number of rows in mode: %d for size: %dx%d: %d > %d", mode, cols, rows, actual, limit)
				}
				q.move_current(0, 1)
				q.move_current(1, 0)
			}
		}
	}
}

func TestUnicodeInputTableScrollsToSelectionOnResize(t *testing.T) {
	codepoints := make([]rune, 0, 64)
	for ch := rune(0x2190); ch < 0x2190+64; ch++ { // arrows
		codepoints = append(codepoints, ch)
	}
	var q table
	q.initialize("none", style.Context{AllowEscapeCodes: true})
	q.set_codepoints(codepoints, NAME, 5)
	// The current item is drawn in reverse video. All these sizes have the same number of items per page
	for _, sz := range []struct{ rows, cols int }{{4, 40}, {1, 160}, {2, 80}, {4, 40}} {
		if text := q.layout(sz.rows, sz.cols); !strings.Contains(text, "\x1b[7m") {
			t.Fatalf("Selected item not visible at size: %dx%d", sz.cols, sz.rows)
		}
	}
}
