// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package cli

import (
	"fmt"
	"os"
	"slices"
	"testing"
)

var _ = fmt.Print

func TestHelpPagerCmd(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := help_pager_cmd()
	if expected := []string{exe, "pager", "--quit-if-one-screen", "--dump-on-exit=full"}; !slices.Equal(cmd, expected) {
		t.Fatalf("the help pager is %#v not %#v", cmd, expected)
	}
}

func TestHelpPagerNotInTmux(t *testing.T) {
	t.Setenv("TMUX", "")
	if !help_pager_allowed() {
		t.Fatal("help not paged outside tmux")
	}
	t.Setenv("TMUX", "/tmp/tmux-1000/default,1,0")
	if help_pager_allowed() {
		t.Fatal("help paged inside tmux")
	}
}
