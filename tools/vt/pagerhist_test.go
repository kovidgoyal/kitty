// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"strings"
	"testing"
)

// The pager history turned on after a resize writes the hyperlinks of the lines pushed into it
func TestPagerHistoryHyperlinksAfterResize(t *testing.T) {
	s, err := NewScreen(5, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Resize(2, 6); err != nil {
		t.Fatal(err)
	}
	s.SetScrollbackPagerHistorySize(1024)
	NewParser(s).Parse([]byte("\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\\r\n1\r\n2\r\n3\r\n4\r\n5"))
	if got := string(s.ScrollbackPagerHistory(false)); !strings.Contains(got, "\x1b]8;;https://example.com\x1b\\link") {
		t.Fatalf("the hyperlink is missing from the pager history: %q", got)
	}
}
