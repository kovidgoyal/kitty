// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"slices"
	"strings"
	"testing"
)

func TestMessageForAddedFileInNarrowWindow(t *testing.T) {
	use_defaults(t)
	path := write_file(t, t.TempDir(), "added", strings.Repeat("wrapped ", 6)+"\nlast\n")
	lines, err := all_lines(path, 30, 3, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	var message []string
	for _, l := range lines {
		for _, sl := range l.screen_lines {
			message = append(message, sl.left.marked_up_text)
		}
	}
	if !slices.Equal(message[:3], []string{"This file ", "was added", ""}) {
		t.Fatalf("incorrect message: %#v", message)
	}
}
