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
	new_test_parser(s).Parse([]byte("\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\\r\n1\r\n2\r\n3\r\n4\r\n5"))
	if got := string(s.ScrollbackPagerHistory(false)); !strings.Contains(got, "\x1b]8;;https://example.com\x1b\\link") {
		t.Fatalf("the hyperlink is missing from the pager history: %q", got)
	}
}

// Text is kept up to the size of the pager history, unless a char of it is larger
func TestPagerHistoryWriteText(t *testing.T) {
	for _, tc := range []struct {
		size        int
		text, kept  string
		all_written bool
	}{
		{3, "ab", "ab", true},
		{3, "abcd", "bcd", true},
		{3, "a€", "€", true},
		{3, "a😀", "", false},
		{4, "a😀", "😀", true},
	} {
		ph := &pager_history{maximum_size: tc.size}
		if ok := ph.write_text([]byte(tc.text)); ok != tc.all_written || string(ph.bytes()) != tc.kept {
			t.Fatalf("%q with a size of %d: written: %v, kept: %q", tc.text, tc.size, ok, ph.bytes())
		}
	}
}

// Removing the escape codes from the text of the pager history keeps the text
func TestPagerHistoryPlainText(t *testing.T) {
	s, err := NewScreen(2, 20, 2)
	if err != nil {
		t.Fatal(err)
	}
	s.SetScrollbackPagerHistorySize(1024)
	s.historybuf.PagerHistoryWrite("\x1b[31ma \x1b[Db\x1b]66;;c\a\x1b]66;s=2:w=1;dé\a\x1b]66;s=2:y=1;e\a\x1b]66;x=1;f\a \x1b]8;;http://x\x1b\\g\x1b]8;;\x1b\\\x1b[m")
	if got, want := s.pager_history_text(false, false), "abcdé g"; got != want {
		t.Fatalf("want %q got %q", want, got)
	}
}
