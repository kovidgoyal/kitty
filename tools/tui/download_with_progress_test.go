// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tui

import (
	"fmt"
	"testing"
	"time"
)

var _ = fmt.Print

func TestDownloadProgressWithoutTotal(t *testing.T) {
	spinner := NewSpinner("dots")
	rd := render_data{done: 1200000, spinner: spinner, started_at: time.Now().Add(-90 * time.Second)}
	actual := render_progress(&rd)
	expected := spinner.frames[spinner.current_frame] + " 1.2 MB downloaded so far. Started 1 minute ago"
	if actual != expected {
		t.Fatalf("Unexpected progress line: %#v != %#v", expected, actual)
	}
}
