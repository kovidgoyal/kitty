// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

func TestDiffReadyBeforeTerminalReplies(t *testing.T) {
	test_loop, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{lp: test_loop, async_results: make(chan AsyncResult, 1)}
	if err = h.handle_async_result(AsyncResult{rtype: DIFF, diff_map: map[string]*Patch{}}); err != nil {
		t.Fatal(err)
	}
	if h.logical_lines != nil {
		t.Fatal("rendered without knowing the capabilities of the terminal")
	}
	select {
	case <-h.async_results:
		t.Fatal("the result was queued again instead of being kept until the terminal replies")
	case <-time.After(50 * time.Millisecond):
	}
	if h.diff_map == nil {
		t.Fatal("the result was lost")
	}
	// which is then rendered
	// some drawing uses the package level loop
	defer func(c *Config, l *loop.Loop) { conf, lp = c, l }(conf, lp)
	conf, lp = NewConfig(), h.lp
	h.collection = &Collection{}
	h.init_auto_scroll()
	h.screen_size.columns, h.screen_size.rows = 80, 24
	if err = h.on_capabilities_received(loop.TerminalCapabilities{}); err != nil {
		t.Fatal(err)
	}
	if h.logical_lines == nil {
		t.Fatal("the diff was not rendered when the terminal replied")
	}
}
