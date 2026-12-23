// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package at

import (
	"slices"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils"
)

func TestSetEnabledLayoutsArgs(t *testing.T) {
	// the layouts are parsed by kitty the same way as enabled_layouts in kitty.conf
	for _, args := range [][]string{
		{"tall:bias=70", "stack"},
		{"splits:split_axis=horizontal"},
		{"tall,stack", "grid"},
		{"Tall"},
		{"*"},
		{"all"},
	} {
		io_data := rc_io_data{rc: &utils.RemoteControlCmd{}}
		if err := create_payload_set_enabled_layouts(&io_data, nil, args); err != nil {
			t.Fatalf("Failed for %#v: %s", args, err)
		}
		if actual := io_data.rc.Payload.(set_enabled_layouts_json_type).Layouts; !slices.Equal(actual, escape_list_of_strings(args)) {
			t.Fatalf("Incorrect layouts sent for %#v: %#v", args, actual)
		}
	}
	io_data := rc_io_data{rc: &utils.RemoteControlCmd{}}
	if err := create_payload_set_enabled_layouts(&io_data, nil, nil); err == nil {
		t.Fatalf("No error with no layouts")
	}
}
