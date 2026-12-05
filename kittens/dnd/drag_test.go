// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package dnd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

// Sent files must only be removed when the terminal reports that the drop
// target confirmed it performed a move, not merely because a move was
// negotiated during the drag.
func TestDragFinishOnlyRemovesConfirmedMoves(t *testing.T) {
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                 string
		y, operation         int
		negotiated_operation int
		removed              bool
	}{
		// An absent o key, meaning unconfirmed, parses the same as o=0, meaning no action
		{"unconfirmed move or no action", 0, 0, 2, false},
		{"target performed copy", 0, 1, 2, false},
		{"canceled", 1, 2, 2, false},
		{"confirmed move", 0, 2, 2, true},
		{"confirmed move without negotiation", 0, 2, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sent")
			if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
				t.Fatal(err)
			}
			st, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			d := &dnd{lp: lp, opts: &Options{}, in_test_mode: true, allow_drags: true, allow_drops: true}
			d.drag_sources = map[string]*drag_source{"text/uri-list": {
				mime_type: "text/uri-list", uri_list: []uri_list_item{{path: path, metadata: st, was_sent: true}}}}
			d.drag_status.dropped = true
			d.drag_status.accepted_operation = tc.negotiated_operation
			if err := d.on_drag_event(4, tc.y, tc.operation); err != nil {
				t.Fatal(err)
			}
			_, err = os.Lstat(path)
			if removed := os.IsNotExist(err); removed != tc.removed {
				t.Fatalf("file removed: %v, expected: %v (stat error: %v)", removed, tc.removed, err)
			}
		})
	}
}
