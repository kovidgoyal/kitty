// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package dnd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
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

func TestSymlinkTargetType(t *testing.T) {
	dnd := &dnd{}
	for _, tc := range []struct {
		payload  string
		expected bool
	}{
		{"", false},
		{"T=1", true},
		{"x=3:T=1:y=2", true},
		{"T=0", false},
		{"TT=1", false},
	} {
		dnd.terminal_accepts_symlink_target_type = false
		dnd.on_query_response([]byte(tc.payload))
		if dnd.terminal_accepts_symlink_target_type != tc.expected {
			t.Fatalf("query response %#v: expected %v", tc.payload, tc.expected)
		}
	}

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Relative targets resolve against the directory containing the link
	for name, target := range map[string]string{"to_dir": "d", "to_file": "f", "dangling": "missing", "chain": "to_dir"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for name, expected := range map[string]int{"to_dir": 2, "to_file": 1, "dangling": 0, "chain": 2} {
		path := filepath.Join(dir, name)
		if actual := symlink_target_type(path); actual != expected {
			t.Fatalf("symlink %s: expected target type %d got %d", name, expected, actual)
		}
		// The T key must only be sent to terminals that advertise support for it
		for _, accepts := range []bool{false, true} {
			dnd.terminal_accepts_symlink_target_type = accepts
			cmds := dnd.remote_symlink_cmds(path, "target", 2, 3, 4)
			if len(cmds) != 2 {
				t.Fatalf("symlink %s: expected 2 escape codes got %d", name, len(cmds))
			}
			for _, cmd := range cmds {
				if e := utils.IfElse(accepts, expected, 0); cmd.SymlinkTargetType != e {
					t.Fatalf("symlink %s, terminal accepts T: %v: expected T=%d got T=%d", name, accepts, e, cmd.SymlinkTargetType)
				}
				if cmd.Type != 'k' || cmd.Xp != 1 || cmd.X != 3 || cmd.Yp != 3 || cmd.Y != 5 {
					t.Fatalf("symlink %s: unexpected escape code: %#v", name, cmd)
				}
			}
			if string(cmds[1].Payload) != "" {
				t.Fatalf("symlink %s: end of data marker has payload: %#v", name, cmds[1].Payload)
			}
		}
	}
}
