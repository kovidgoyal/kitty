// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package edit_in_kitty

import (
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kovidgoyal/kitty/tools/cli"
)

var _ = fmt.Print

func TestEditInKittyLaunchArgs(t *testing.T) {
	cmd := EntryPoint(cli.NewRootCommand())
	for _, x := range [][2][]string{
		{{"f.txt"}, {"f.txt"}},
		{{"--max-file-size", "20", "f.txt"}, {"f.txt"}},
		{{"--max-file-size=20", "+3", "f.txt"}, {"+3", "f.txt"}},
		{{"--title", "x", "--max", "20", "--hold", "f.txt"}, {"--title", "x", "--hold", "f.txt"}},
		{{"--type=tab", "--max-file-size", "20", "--hold=yes", "f.txt"}, {"--type=tab", "--hold=yes", "f.txt"}},
		{{"--title", "--max-file-size", "f.txt"}, {"--title", "--max-file-size", "f.txt"}},
		{{"--", "--max-file-size"}, {"--", "--max-file-size"}},
		{{"--window_title", "a_b", "--s=padding=1", "--dont_take", "f.txt"}, {"--window-title", "a_b", "--spacing=padding=1", "--dont-take-focus", "f.txt"}},
	} {
		if diff := cmp.Diff(x[1], launch_args(cmd, x[0])); diff != "" {
			t.Fatalf("Wrong launch args for %#v:\n%s", x[0], diff)
		}
	}
}

func TestEditInKittyParseToken(t *testing.T) {
	data_type, payload := parse_reply([]byte("TOKEN;MTIz"))
	if token, ok := parse_token(payload); data_type != "TOKEN" || !ok || token != "123" {
		t.Fatalf("Failed to parse the token reply: %#v %#v %v", data_type, token, ok)
	}
	for _, bad := range []string{"", "!!!", "YWJj", "LTE="} {
		if token, ok := parse_token([]byte(bad)); ok {
			t.Fatalf("Accepted an invalid token: %#v from %#v", token, bad)
		}
	}
}
