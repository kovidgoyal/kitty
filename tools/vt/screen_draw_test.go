// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"testing"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

// init_draw_state() takes the segmentation state after a printable ASCII char, from the reset state, from a table
func TestAsciiSegmentationState(t *testing.T) {
	for ch := rune(' '); ch < 0x7f; ch++ {
		var from wcswidth.GraphemeSegmentationResult
		if got, want := ascii_segmentation_state[ch-' '], from.Step(wcswidth.CharPropsFor(ch)); got != want {
			t.Fatalf("segmentation state after %q: %v != %v", ch, got, want)
		}
	}
}
