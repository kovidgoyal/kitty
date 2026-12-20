// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var _ = fmt.Print

func TestLiveInput(t *testing.T) {
	start, drop := live_marker_prefix+"start"+live_marker_suffix, live_marker_prefix+"drop"+live_marker_suffix
	not_a_marker := live_marker_prefix + strings.Repeat("x", max_live_marker_len)
	data := "a\nb" + start + "tail1\n" + drop + "c\n" + start + "tail2" + drop + "\x1b[m" + start + "tail3\n" + not_a_marker
	expected := "a\nbc\n\x1b[mtail3\n" + not_a_marker
	// split into two reads at every offset, and read byte by byte
	for split := range len(data) + 1 {
		s, live := NewSource(), new_live_input()
		add := func(d []byte) { s.Feed(d) }
		if split == len(data) {
			for i := range len(data) {
				live.feed([]byte(data[i:i+1]), s, add)
			}
		} else {
			live.feed([]byte(data[:split]), s, add)
			live.feed([]byte(data[split:]), s, add)
		}
		if got := source_data(s); got != expected {
			t.Fatalf("split at %d: %#v", split, got)
		}
		if !live.dropped || live.tail_start != int64(len("a\nbc\n\x1b[m")) {
			t.Fatalf("split at %d: dropped: %v tail: %d", split, live.dropped, live.tail_start)
		}
	}
	// input read with wrap markers, as kitty gives the scrollback
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("a\rb\r\n"+start+"c\rd\r\n"+drop+"e\r\n"+start+"f\rg"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSource()
	if err = read_input(f, s, input_options{wrap_markers: true, live: true}, func() {}); err != nil {
		t.Fatal(err)
	}
	if got := source_data(s); got != "ab\ne\nfg" {
		t.Fatalf("read: %#v", got)
	}
}
