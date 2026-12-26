// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package scrolling

import (
	"fmt"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

type fake_timers struct {
	id       loop.IdType
	interval time.Duration
	callback loop.TimerCallback
}

func (f *fake_timers) AddTimer(interval time.Duration, _ bool, cb loop.TimerCallback) (loop.IdType, error) {
	f.id++
	f.interval, f.callback = interval, cb
	return f.id, nil
}

func (f *fake_timers) RemoveTimer(loop.IdType) bool {
	f.callback = nil
	return true
}

func TestAutoScroller(t *testing.T) {
	timers := &fake_timers{}
	now := time.Unix(0, 0)
	scrolled, held := 0, false
	a := NewAutoScroller(timers, 1, func() int { return 20 }, func(px int) error { scrolled += px; return nil })
	a.Now = func() time.Time { return now }
	a.Held = func() bool { return held }
	fire := func(after time.Duration) {
		t.Helper()
		now = now.Add(after)
		if err := timers.callback(timers.id); err != nil {
			t.Fatal(err)
		}
	}
	press := func(direction int, status string) {
		t.Helper()
		if err := a.Press(direction); err != nil {
			t.Fatal(err)
		}
		if s := a.Status(); s != status {
			t.Fatalf("status is %#v not %#v", s, status)
		}
	}

	press(1, "▼ 1 lines/s")
	if timers.interval != time.Second/20 {
		t.Fatalf("interval: %s", timers.interval)
	}
	// timers that fire a little early or late move one pixel each
	for i, after := range []time.Duration{49, 51, 48, 52} {
		fire(after * time.Millisecond)
		if scrolled != i+1 {
			t.Fatalf("scrolled %d pixels after %d steps", scrolled, i+1)
		}
	}
	// no jump after a long delay
	fire(time.Hour)
	if scrolled != 9 {
		t.Fatalf("scrolled %d pixels after a delay", scrolled)
	}
	held = true
	fire(50 * time.Millisecond)
	held = false
	if scrolled != 9 {
		t.Fatal("scrolled while held")
	}
	// a stale timer does nothing
	stale, id := timers.callback, timers.id
	press(1, "▼ 1.5 lines/s")
	now = now.Add(time.Second)
	if err := stale(id); err != nil || scrolled != 9 {
		t.Fatalf("a stale timer scrolled: %d %v", scrolled, err)
	}
	press(-1, "▼ 1 lines/s")
	for _, s := range []string{"▼ 0.67 lines/s", "▼ 0.44 lines/s", "▼ 0.3 lines/s", "▼ 0.25 lines/s", "⏸ 0.25 lines/s"} {
		press(-1, s)
	}
	if timers.callback != nil {
		t.Fatal("a timer is waiting while paused")
	}
	press(-1, "▲ 0.25 lines/s")
	scrolled = 0
	fire(200 * time.Millisecond)
	if scrolled != -1 {
		t.Fatalf("scrolled %d pixels upwards", scrolled)
	}
	if err := a.TogglePause(); err != nil || !a.Paused() {
		t.Fatal("not paused")
	}
	a.Stop()
	if a.Active() || a.Status() != "" || timers.callback != nil {
		t.Fatal("not stopped")
	}
	for range 20 {
		if err := a.Press(1); err != nil {
			t.Fatal(err)
		}
	}
	if a.Speed() != MaxAutoScrollSpeed || timers.interval != auto_scroll_frame {
		t.Fatalf("speed: %v interval: %s", a.Speed(), timers.interval)
	}
	// steps that are late, because redrawing is slow, do not reduce the speed
	scrolled = 0
	for range 20 {
		fire(50 * time.Millisecond)
	}
	if scrolled != MaxAutoScrollSpeed*20 {
		t.Fatalf("scrolled %d pixels in a second", scrolled)
	}
}
