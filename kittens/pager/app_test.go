// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

func new_test_app(t *testing.T, src *Source, follow bool) *app {
	t.Helper()
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	return new_app(lp, NewConfig(), src, "test", follow)
}

func TestAppScrollWhileFollowing(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 12))
	s := new_source(r, 64, view_test_data(r, 100))
	a := new_test_app(t, s, true)
	a.columns = 20
	if err := a.view.SetSize(20, 10); err != nil {
		t.Fatal(err)
	}
	a.input_changed.Store(true)
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if !a.was_at_end {
		t.Fatal("a view that follows is not at the end")
	}
	// the input grows and the user scrolls up before it is drawn, which
	// scrolls up from the new end, rather than being undone
	s.Feed([]byte("more\n"))
	a.input_changed.Store(true)
	if err := a.dispatch_action("scroll_by", "-3"); err != nil {
		t.Fatal(err)
	}
	if a.was_at_end {
		t.Fatal("scrolling up while the input grows was undone")
	}
	ref := full_layout(t, s, 20)
	top := ref.num_rows() - 10 - 3
	check_rows(t, a.view, ref.rows(top, top+10), "scrolling up while the input grows")
}

func TestAppWheel(t *testing.T) {
	a := new_test_app(t, NewSource(), false)
	a.conf.Wheel_scroll_multiplier = 3
	wheel := func(unit loop.WheelUnit, dx, dy int) *loop.MouseEvent {
		return &loop.MouseEvent{Event_type: loop.MOUSE_WHEEL, Wheel: loop.WheelEvent{Unit: unit, DX: dx, DY: dy}}
	}
	press := func(button loop.MouseButtonFlag) *loop.MouseEvent {
		return &loop.MouseEvent{Event_type: loop.MOUSE_PRESS, Buttons: button}
	}
	for i, tc := range []struct {
		ev       *loop.MouseEvent
		expected int
	}{
		// clicks of a wheel that are not reported in detail
		{press(loop.MOUSE_WHEEL_DOWN), 3},
		{press(loop.MOUSE_WHEEL_UP), -3},
		{&loop.MouseEvent{Event_type: loop.MOUSE_PRESS, Buttons: loop.LEFT_MOUSE_BUTTON}, 0},
		// parts of a click add up: 0.75 rows each
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 0},
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 1},
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 1},
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 1},
		// scrolling sideways does not change the part of a row pending
		{wheel(loop.WHEEL_UNIT_V120, 120, 0), 0},
		{wheel(loop.WHEEL_UNIT_V120, 0, 120), 3},
		// pixels, of a cell height of 20, add up too
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, 15), 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, 15), 1},
		// a change of direction starts again
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, -15), 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, -25), -2},
	} {
		if got := a.wheel_rows(tc.ev, 20); got != tc.expected {
			t.Fatalf("event %d scrolled by %d not %d", i, got, tc.expected)
		}
	}
}
