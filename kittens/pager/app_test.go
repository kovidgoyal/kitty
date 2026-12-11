// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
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
		sideways int
	}{
		// clicks of a wheel that are not reported in detail
		{press(loop.MOUSE_WHEEL_DOWN), 3, 0},
		{press(loop.MOUSE_WHEEL_UP), -3, 0},
		{press(loop.MOUSE_WHEEL_RIGHT), 0, 3},
		{&loop.MouseEvent{Event_type: loop.MOUSE_PRESS, Buttons: loop.LEFT_MOUSE_BUTTON}, 0, 0},
		// parts of a click add up: 0.75 rows each
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 0, 0},
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 1, 0},
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 1, 0},
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 1, 0},
		// scrolling sideways does not change the part of a row pending
		{wheel(loop.WHEEL_UNIT_V120, 120, 0), 0, 3},
		{wheel(loop.WHEEL_UNIT_V120, 0, 120), 3, 0},
		// pixels, of a cell height of 20 and width of 10, add up too
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, 15), 0, 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, 15), 1, 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, 15, 0), 0, 1},
		{wheel(loop.WHEEL_UNIT_PIXELS, 7, 0), 0, 1},
		// a change of direction starts again
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, -15), 0, 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, -25), -2, 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, -5, 0), 0, 0},
	} {
		if x, y := a.wheel_scroll(tc.ev, 10, 20); y != tc.expected || x != tc.sideways {
			t.Fatalf("event %d scrolled by %d, %d not %d, %d", i, x, y, tc.sideways, tc.expected)
		}
	}
}

func TestAppSideways(t *testing.T) {
	s := NewSource()
	s.Feed([]byte(strings.Repeat("0123456789", 20) + "\nshort\n"))
	a := new_test_app(t, s, false)
	a.columns = 50
	if err := a.view.SetSize(50, 5); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action, args string
		x            int
	}{
		// lines are wrapped
		{"scroll_sideways", "half-page-right", 0},
		{"toggle_wrap", "", 0},
		{"scroll_sideways", "half-page-right", 25},
		{"scroll_sideways", "7", 32},
		{"scroll_to", "line-end", 150},
		{"scroll_sideways", "half-page-right", 150},
		{"scroll_sideways", "half-page-left", 125},
		{"scroll_to", "line-start", 0},
		{"scroll_sideways", "-3", 0},
	} {
		if err := a.dispatch_action(tc.action, tc.args); err != nil {
			t.Fatal(err)
		}
		if x := a.view.X(); x != tc.x {
			t.Fatalf("after %s %s the first column is %d not %d", tc.action, tc.args, x, tc.x)
		}
	}
	rows := plain(render(t, a.view).Rows)
	if !cmp.Equal(rows, []string{strings.Repeat("0123456789", 5), "short"}) {
		t.Fatalf("rows: %#v", rows)
	}
	if err := a.dispatch_action("toggle_wrap", ""); err != nil {
		t.Fatal(err)
	}
	if rows := plain(render(t, a.view).Rows); len(rows) != 5 {
		t.Fatalf("rows with lines wrapped: %#v", rows)
	}
}
