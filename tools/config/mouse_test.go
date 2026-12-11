// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

func TestParseMouseMap(t *testing.T) {
	for spec, expected := range map[string]MouseAction{
		"left press select_word":              {Button: loop.LEFT_MOUSE_BUTTON, Event: MOUSE_TRIGGER_PRESS, Name: "select_word"},
		"Ctrl+Shift+b2  doubleclick  a  x y ": {Button: loop.RIGHT_MOUSE_BUTTON, Mods: loop.CTRL | loop.SHIFT, Event: MOUSE_TRIGGER_DOUBLECLICK, Name: "a", Args: "x y"},
		"cmd+opt+b3 triplepress a":            {Button: loop.MIDDLE_MOUSE_BUTTON, Mods: loop.SUPER | loop.ALT, Event: MOUSE_TRIGGER_TRIPLEPRESS, Name: "a"},
		"b8 release a":                        {Button: loop.EIGHTH_MOUSE_BUTTON, Event: MOUSE_TRIGGER_RELEASE, Name: "a"},
		"ctrl+wheel_up press a 1":             {Button: loop.MOUSE_WHEEL_UP, Mods: loop.CTRL, Event: MOUSE_TRIGGER_PRESS, Name: "a", Args: "1"},
		"left click":                          {Button: loop.LEFT_MOUSE_BUTTON, Event: MOUSE_TRIGGER_CLICK},
		"\tleft\tpress\ta\tb\t":               {Button: loop.LEFT_MOUSE_BUTTON, Event: MOUSE_TRIGGER_PRESS, Name: "a", Args: "b"},
	} {
		actual, err := ParseMouseMap(spec)
		if err != nil {
			t.Fatalf("Failed to parse %#v: %s", spec, err)
		}
		if diff := cmp.Diff(expected, *actual); diff != "" {
			t.Fatalf("Unexpected result for %#v:\n%s", spec, diff)
		}
	}
	for spec, msg := range map[string]string{
		"left":                     "No event type",
		"b9 press a":               "Unknown mouse button",
		"caps_lock+left press a":   "Unknown modifier",
		"left hold a":              "Unknown mouse event type",
		"wheel_down doublepress a": "must be press",
	} {
		if _, err := ParseMouseMap(spec); err == nil || !strings.Contains(err.Error(), msg) {
			t.Fatalf("Expected an error containing %#v for %#v, got: %v", msg, spec, err)
		}
	}
}

func TestResolveMouseShortcuts(t *testing.T) {
	var actions []*MouseAction
	for _, spec := range []string{"left press a", "right press b", "left press c", "ctrl+left press d", "right press", "shift+left press e", "shift+left press no_op"} {
		ac, err := ParseMouseMap(spec)
		if err != nil {
			t.Fatal(err)
		}
		actions = append(actions, ac)
	}
	names := []string{}
	for _, ac := range ResolveMouseShortcuts(actions) {
		names = append(names, ac.Name)
	}
	if diff := cmp.Diff([]string{"c", "d"}, names); diff != "" {
		t.Fatalf("Unexpected actions:\n%s", diff)
	}
}

type fake_timer struct {
	interval time.Duration
	callback loop.TimerCallback
}

type fake_timers struct {
	timers  map[loop.IdType]fake_timer
	next_id loop.IdType
}

func (self *fake_timers) AddTimer(interval time.Duration, repeats bool, callback loop.TimerCallback) (loop.IdType, error) {
	self.next_id++
	self.timers[self.next_id] = fake_timer{interval, callback}
	return self.next_id, nil
}

func (self *fake_timers) RemoveTimer(id loop.IdType) bool {
	_, found := self.timers[id]
	delete(self.timers, id)
	return found
}

// Fires all timers, in the order they were added
func (self *fake_timers) fire(t *testing.T) {
	ids := make([]loop.IdType, 0, len(self.timers))
	for id := range self.timers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		tm := self.timers[id]
		delete(self.timers, id)
		if err := tm.callback(id); err != nil {
			t.Fatal(err)
		}
	}
}

func parse_mouse_maps(t *testing.T, specs ...string) (ans []*MouseAction) {
	for _, spec := range specs {
		ac, err := ParseMouseMap(spec)
		if err != nil {
			t.Fatal(err)
		}
		ans = append(ans, ac)
	}
	return
}

func TestMouseShortcutTracker(t *testing.T) {
	timers := &fake_timers{timers: map[loop.IdType]fake_timer{}}
	var dispatched []string
	now := time.Unix(1000, 0)
	tr := MouseShortcutTracker{
		Actions: parse_mouse_maps(t,
			"left press press", "left release release", "left doublepress doublepress", "left triplepress triplepress",
			"left click click", "left doubleclick doubleclick", "ctrl+right click ctrl_click", "middle doublepress mdp", "b4 click c4",
			"wheel_up press up", "wheel_down press down", "ctrl+wheel_left press left",
		),
		Timers: timers, now: func() time.Time { return now },
		Dispatch: func(ac *MouseAction, ev *loop.MouseEvent) error {
			dispatched = append(dispatched, ac.Name)
			return nil
		},
	}
	send := func(ev loop.MouseEvent, expected_handled bool, expected ...string) {
		t.Helper()
		dispatched = nil
		handled, err := tr.HandleEvent(&ev)
		if err != nil {
			t.Fatal(err)
		}
		if handled != expected_handled {
			t.Fatalf("handled for %s is %v, expected %v", ev, handled, expected_handled)
		}
		if !slices.Equal(expected, dispatched) {
			t.Fatalf("Unexpected actions for %s: %v, expected %v", ev, dispatched, expected)
		}
	}
	fire := func(expected ...string) {
		t.Helper()
		dispatched = nil
		timers.fire(t)
		if !slices.Equal(expected, dispatched) {
			t.Fatalf("Unexpected actions from timers: %v, expected %v", dispatched, expected)
		}
	}
	button := func(b loop.MouseButtonFlag, etype loop.MouseEventType) loop.MouseEvent {
		return loop.MouseEvent{Event_type: etype, Buttons: b}
	}
	press, release := button(loop.LEFT_MOUSE_BUTTON, loop.MOUSE_PRESS), button(loop.LEFT_MOUSE_BUTTON, loop.MOUSE_RELEASE)

	// a click is dispatched after the click interval
	send(press, true, "press")
	send(release, true, "release")
	if len(timers.timers) != 1 || timers.timers[1].interval != DefaultClickInterval {
		t.Fatalf("Expected a pending click, got: %v", timers.timers)
	}
	fire("click")
	// the MOUSE_CLICK events of the loop are not used
	send(button(loop.LEFT_MOUSE_BUTTON, loop.MOUSE_CLICK), false)

	// a second press cancels the click, and makes a double click, a third
	// press a triple press, which is not a click, and a fourth starts again
	now = now.Add(time.Hour)
	send(press, true, "press")
	send(release, true, "release")
	send(press, true, "press", "doublepress")
	if len(timers.timers) != 0 {
		t.Fatalf("The click was not cancelled by a double press")
	}
	send(release, true, "release")
	fire("doubleclick")
	send(press, true, "press", "triplepress")
	send(release, true, "release")
	fire()
	send(press, true, "press")

	// too slow or too far presses are not double presses
	now = now.Add(DefaultClickInterval + time.Millisecond)
	send(press, true, "press")
	far := press
	far.Cell.X = 3
	send(far, true, "press")
	// a release long after the press is not a click
	now = now.Add(time.Second)
	send(release, true, "release")
	fire()

	// the presses of a triple press must be within twice the click
	// interval, as in kitty, not each within the click interval
	now = now.Add(time.Hour)
	send(press, true, "press")
	send(release, true, "release")
	fire("click")
	now = now.Add(600 * time.Millisecond)
	send(press, true, "press")
	now = now.Add(300 * time.Millisecond)
	send(press, true, "press", "triplepress")

	// the presses of other buttons do not interrupt clicks
	now = now.Add(time.Hour)
	send(press, true, "press")
	send(button(loop.RIGHT_MOUSE_BUTTON, loop.MOUSE_PRESS), false)
	send(release, true, "release")
	fire("click")
	send(button(loop.RIGHT_MOUSE_BUTTON, loop.MOUSE_RELEASE), false)
	send(press, true, "press", "doublepress")

	// click counts of detailed events come from the terminal, and repeat
	// every three presses, as in kitty
	now = now.Add(time.Hour)
	for count, expected := range map[int][]string{1: {"press"}, 2: {"press", "doublepress"}, 3: {"press", "triplepress"}, 4: {"press"}, 5: {"press", "doublepress"}} {
		ev := press
		ev.Detailed, ev.ClickCount = true, count
		send(ev, true, expected...)
	}

	// only press and release mappings consume the events, not the double
	// presses and clicks they trigger
	now = now.Add(time.Hour)
	send(button(loop.MIDDLE_MOUSE_BUTTON, loop.MOUSE_PRESS), false)
	send(button(loop.MIDDLE_MOUSE_BUTTON, loop.MOUSE_PRESS), false, "mdp")
	send(button(loop.MIDDLE_MOUSE_BUTTON, loop.MOUSE_RELEASE), false)
	send(button(loop.FOURTH_MOUSE_BUTTON, loop.MOUSE_PRESS), false)
	send(button(loop.FOURTH_MOUSE_BUTTON, loop.MOUSE_RELEASE), false)
	fire("c4")

	// modifiers must match exactly, but lock modifiers are ignored
	ctrl_right := loop.MouseEvent{Event_type: loop.MOUSE_PRESS, Buttons: loop.RIGHT_MOUSE_BUTTON, Mods: loop.CTRL | loop.NUM_LOCK}
	send(ctrl_right, false)
	ctrl_right.Event_type = loop.MOUSE_RELEASE
	send(ctrl_right, false)
	fire("ctrl_click")
	ctrl_right.Mods = loop.CTRL | loop.SHIFT
	send(ctrl_right, false)
	fire()

	// pending clicks can be cancelled
	send(press, true, "press")
	send(release, true, "release")
	tr.CancelPendingClicks()
	fire()

	// wheel presses of terminals without detailed events are one step each
	wheel := func(button loop.MouseButtonFlag, mods loop.KeyModifiers) loop.MouseEvent {
		return loop.MouseEvent{Event_type: loop.MOUSE_PRESS, Buttons: button, Mods: mods}
	}
	send(wheel(loop.MOUSE_WHEEL_UP, 0), true, "up")
	send(wheel(loop.MOUSE_WHEEL_LEFT, 0), false)
	send(wheel(loop.MOUSE_WHEEL_LEFT, loop.CTRL), true, "left")

	// detailed wheel events step every 120 units of high resolution wheels
	// and 100 pixels of touchpads, the parts of steps add up
	v120 := func(dx, dy int, mods loop.KeyModifiers) loop.MouseEvent {
		return loop.MouseEvent{Event_type: loop.MOUSE_WHEEL, Mods: mods, Detailed: true, Wheel: loop.WheelEvent{DX: dx, DY: dy, Unit: loop.WHEEL_UNIT_V120}}
	}
	send(v120(0, 240, 0), true, "down", "down")
	send(v120(0, 60, 0), true)
	send(v120(0, 70, 0), true, "down")
	// a change of direction starts again
	send(v120(0, -110, 0), true)
	send(v120(0, -10, 0), true, "up")
	// unmapped directions are not consumed, after a gap in the gesture
	now = now.Add(time.Second)
	send(v120(120, 0, 0), false)
	send(v120(-120, 0, loop.CTRL), true, "left")
	pixels := v120(0, 70, 0)
	pixels.Wheel.Unit = loop.WHEEL_UNIT_PIXELS
	send(pixels, true)
	send(pixels, true, "down")
	// the terminal's multiplier applies to pixels
	pixels.Wheel.Multiplier = 2
	send(pixels, true, "down")
	// a part of a step does not carry over to other modifiers
	send(v120(-100, 0, loop.CTRL), true)
	send(v120(0, 100, 0), true)
	send(v120(-100, 0, loop.CTRL), true)
	// events of unknown units are ignored
	unknown := v120(0, 1000, 0)
	unknown.Wheel.Unit = 0
	send(unknown, false)

	// scrolling along unmapped axes continues a mapped gesture if it is
	// prompt, with the same modifiers
	now = now.Add(time.Second)
	send(v120(0, 90, 0), true)
	now = now.Add(100 * time.Millisecond)
	send(v120(1, 0, 0), true)
	now = now.Add(150 * time.Millisecond)
	send(v120(1, 0, 0), true)
	send(v120(1, 0, loop.SHIFT), false)
	send(v120(1, 0, 0), false)
	// momentum is consumed after a mapped gesture, without stepping, and
	// what was left of a step is dropped
	send(v120(0, 90, 0), true)
	momentum := v120(0, 1000, 0)
	momentum.Wheel.Momentum = true
	send(momentum, true)
	send(v120(0, 90, 0), true)
	momentum.Wheel.Phase = loop.WHEEL_PHASE_ENDED
	send(momentum, true)
	momentum.Wheel.Phase = loop.WHEEL_PHASE_NONE
	send(momentum, false)
	now = now.Add(time.Second)
	send(v120(1, 0, 0), false)
	send(momentum, false)
}

func TestMouseShortcutTrackerErrors(t *testing.T) {
	// actions that are not resolved: the last mapping wins and no_op unmaps
	var dispatched []string
	tr := MouseShortcutTracker{
		Actions: parse_mouse_maps(t, "left press a", "left press b", "left release c", "left release no_op", "left click d"),
		Dispatch: func(ac *MouseAction, ev *loop.MouseEvent) error {
			dispatched = append(dispatched, ac.Name)
			return nil
		},
	}
	ev := loop.MouseEvent{Event_type: loop.MOUSE_PRESS, Buttons: loop.LEFT_MOUSE_BUTTON}
	if handled, err := tr.HandleEvent(&ev); !handled || err != nil || !slices.Equal(dispatched, []string{"b"}) {
		t.Fatalf("Unexpected result of press: %v %v %v", handled, err, dispatched)
	}
	// clicks need timers
	ev.Event_type = loop.MOUSE_RELEASE
	if handled, err := tr.HandleEvent(&ev); handled || err == nil || !strings.Contains(err.Error(), "No timers") {
		t.Fatalf("Unexpected result of release: %v %v", handled, err)
	}
	// and actions a dispatcher
	tr.Dispatch = nil
	ev.Event_type = loop.MOUSE_PRESS
	if _, err := tr.HandleEvent(&ev); err == nil || !strings.Contains(err.Error(), "No dispatcher") {
		t.Fatalf("Unexpected error: %v", err)
	}
	// errors of dispatchers are returned
	tr.Dispatch = func(*MouseAction, *loop.MouseEvent) error { return fmt.Errorf("failed") }
	if _, err := tr.HandleEvent(&ev); err == nil || err.Error() != "failed" {
		t.Fatalf("Unexpected error: %v", err)
	}
}
