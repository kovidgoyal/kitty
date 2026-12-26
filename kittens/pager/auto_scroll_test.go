// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

func TestPagerAutoScroll(t *testing.T) {
	for _, smooth := range []bool{true, false} {
		s := NewSource()
		for i := range 8 {
			s.Feed(fmt.Appendf(nil, "line %d\n", i))
		}
		a := new_test_app(t, s, false)
		term := new_sim_terminal(t, 40, 5)
		a.term = term
		timers := &manual_timers{callbacks: make(map[loop.IdType]loop.TimerCallback)}
		a.timers = timers
		now := time.Unix(0, 0)
		a.auto_scroller.Now = func() time.Time { return now }
		a.smooth.supported = smooth
		if err := a.resize(loop.ScreenSize{WidthCells: 40, HeightCells: 6, CellWidth: 10, CellHeight: 20}); err != nil {
			t.Fatal(err)
		}
		// scroll for the number of seconds, at one line per second
		run := func(seconds int) {
			t.Helper()
			for range seconds * 20 {
				now = now.Add(50 * time.Millisecond)
				timers.fire(t)
			}
		}
		check := func(first string, active bool) {
			t.Helper()
			if got := strings.TrimSpace(string(term.rows[0])); got != first {
				t.Fatalf("smooth=%v: the first row is %#v not %#v", smooth, got, first)
			}
			if a.auto_scroller.Active() != active {
				t.Fatalf("smooth=%v: active is %v", smooth, !active)
			}
		}

		press(t, a, "ctrl+j")
		run(2)
		check("line 2", true)
		press(t, a, " ")
		run(2)
		check("line 2", true)
		press(t, a, " ", "k")
		run(1)
		check("line 2", true)

		// at the end of input that is still read, it waits for more
		run(5)
		check("line 3", true)
		s.Feed([]byte("line 8\n"))
		a.input_changed.Store(true)
		// ticks before the app is woken up do not take it to be at the end
		a.input_done.Store(true)
		run(1)
		check("line 3", true)
		if err := a.on_wakeup(); err != nil {
			t.Fatal(err)
		}
		run(1)
		check("line 4", true)
		run(1)
		check("line 4", false)

		// it stops at the start
		press(t, a, "ctrl+k")
		run(8)
		check("line 0", false)

		// other actions stop it, as does esc, which does not quit
		press(t, a, "ctrl+j", "r")
		check("line 0", false)
		press(t, a, "ctrl+j", "esc")
		check("line 0", false)
	}
}
