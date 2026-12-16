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
	if expected := []string{exe, "pager", "--quit-if-one-screen", "--dump-on-exit"}; !slices.Equal(cmd, expected) {
		t.Fatalf("the help pager is %#v not %#v", cmd, expected)
	}
}
