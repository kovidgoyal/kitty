// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package config

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// The event of a mouse button that triggers a mouse_map action
type MouseTrigger uint8

const (
	MOUSE_TRIGGER_PRESS MouseTrigger = iota
	MOUSE_TRIGGER_RELEASE
	MOUSE_TRIGGER_DOUBLEPRESS
	MOUSE_TRIGGER_TRIPLEPRESS
	MOUSE_TRIGGER_CLICK
	MOUSE_TRIGGER_DOUBLECLICK
)

var mouse_trigger_names = [...]string{"press", "release", "doublepress", "triplepress", "click", "doubleclick"}

func (t MouseTrigger) String() string {
	if int(t) < len(mouse_trigger_names) {
		return mouse_trigger_names[t]
	}
	return fmt.Sprintf("MouseTrigger(%d)", int(t))
}

// The names of mouse buttons in mouse_map, numbered as in kitty.conf, where
// b2 is the right button and b3 the middle one
var mouse_button_names = map[string]loop.MouseButtonFlag{
	"left": loop.LEFT_MOUSE_BUTTON, "middle": loop.MIDDLE_MOUSE_BUTTON, "right": loop.RIGHT_MOUSE_BUTTON,
	"b1": loop.LEFT_MOUSE_BUTTON, "b2": loop.RIGHT_MOUSE_BUTTON, "b3": loop.MIDDLE_MOUSE_BUTTON,
	"b4": loop.FOURTH_MOUSE_BUTTON, "b5": loop.FIFTH_MOUSE_BUTTON, "b6": loop.SIXTH_MOUSE_BUTTON,
	"b7": loop.SEVENTH_MOUSE_BUTTON, "b8": loop.EIGHTH_MOUSE_BUTTON,
	"wheel_up": loop.MOUSE_WHEEL_UP, "wheel_down": loop.MOUSE_WHEEL_DOWN,
	"wheel_left": loop.MOUSE_WHEEL_LEFT, "wheel_right": loop.MOUSE_WHEEL_RIGHT,
}

const wheel_buttons = loop.MOUSE_WHEEL_UP | loop.MOUSE_WHEEL_DOWN | loop.MOUSE_WHEEL_LEFT | loop.MOUSE_WHEEL_RIGHT

var mouse_mod_values = map[string]loop.KeyModifiers{
	"shift": loop.SHIFT, "alt": loop.ALT, "ctrl": loop.CTRL, "super": loop.SUPER, "hyper": loop.HYPER, "meta": loop.META,
}

// A mouse_map of a kitten: mouse_map [modifiers+]button event [action [args]].
// An empty Name unmaps the button.
type MouseAction struct {
	Button     loop.MouseButtonFlag
	Mods       loop.KeyModifiers
	Event      MouseTrigger
	Name, Args string
}

func (self *MouseAction) String() string {
	return fmt.Sprintf("mouse_map %s %s %s %#v %#v\n", self.Mods, self.Button, self.Event, self.Name, self.Args)
}

func parse_mouse_button(spec string) (button loop.MouseButtonFlag, mods loop.KeyModifiers, err error) {
	parts := strings.Split(strings.ToLower(spec), "+")
	button, found := mouse_button_names[parts[len(parts)-1]]
	if !found {
		return 0, 0, fmt.Errorf("Unknown mouse button: %#v", parts[len(parts)-1])
	}
	mmap := ModMap()
	for _, m := range parts[:len(parts)-1] {
		mod, found := mouse_mod_values[mmap[m]]
		if !found {
			return 0, 0, fmt.Errorf("Unknown modifier: %#v in mouse button: %#v", m, spec)
		}
		mods |= mod
	}
	return
}

// Splits off the first word of text, the words are separated by any whitespace
func cut_word(text string) (word, rest string) {
	text = strings.TrimSpace(text)
	if idx := strings.IndexFunc(text, unicode.IsSpace); idx > -1 {
		return text[:idx], strings.TrimSpace(text[idx:])
	}
	return text, ""
}

func ParseMouseMap(val string) (*MouseAction, error) {
	spec, rest := cut_word(val)
	event, action := cut_word(rest)
	if event == "" {
		return nil, fmt.Errorf("No event type specified for mouse button: %#v", spec)
	}
	button, mods, err := parse_mouse_button(spec)
	if err != nil {
		return nil, err
	}
	ans := MouseAction{Button: button, Mods: mods, Event: MouseTrigger(len(mouse_trigger_names))}
	for i, name := range mouse_trigger_names {
		if strings.ToLower(event) == name {
			ans.Event = MouseTrigger(i)
		}
	}
	if int(ans.Event) == len(mouse_trigger_names) {
		return nil, fmt.Errorf("Unknown mouse event type: %#v, allowed values: %s", event, strings.Join(mouse_trigger_names[:], ", "))
	}
	if button&wheel_buttons != 0 && ans.Event != MOUSE_TRIGGER_PRESS {
		return nil, fmt.Errorf("The event type for the mouse wheel must be press, not: %#v", event)
	}
	ans.Name, ans.Args = cut_word(action)
	return &ans, nil
}

// Removes all but the last mapping of each button, modifiers and event type,
// and mappings to nothing or no_op, which unmap them
func ResolveMouseShortcuts(actions []*MouseAction) []*MouseAction {
	type key struct {
		button loop.MouseButtonFlag
		mods   loop.KeyModifiers
		event  MouseTrigger
	}
	seen := make(map[key]int, len(actions))
	ans := make([]*MouseAction, 0, len(actions))
	for _, ac := range actions {
		k := key{ac.Button, ac.Mods, ac.Event}
		if idx, found := seen[k]; found {
			ans[idx] = ac
		} else {
			seen[k] = len(ans)
			ans = append(ans, ac)
		}
	}
	return slices.DeleteFunc(ans, func(ac *MouseAction) bool { return ac.Name == "" || ac.Name == "no_op" || ac.Name == "no-op" })
}

// The timers needed for clicks, which are dispatched after a delay, to tell
// them apart from double presses. Satisfied by *loop.Loop.
type Timers interface {
	AddTimer(interval time.Duration, repeats bool, callback loop.TimerCallback) (loop.IdType, error)
	RemoveTimer(id loop.IdType) bool
}

// The default for MouseShortcutTracker.ClickInterval
const DefaultClickInterval = 500 * time.Millisecond

// The pixels of touchpad travel, and the units of high resolution wheels,
// that make one step of a mapped wheel, as in kitty
const (
	wheel_step_pixels = 100
	wheel_step_v120   = 120
)

// The longest gap between two scroll events of one gesture, as in kitty
const max_wheel_gesture_gap = 200 * time.Millisecond

// A press of a button, at a cell
type mouse_press struct {
	at   time.Time
	x, y int
}

// The recent presses of a button, as in the click queues of kitty
type button_presses struct {
	// The last presses, oldest first, emptied after a triple press
	queue []mouse_press
	// The click count of the last press, from 1 to 3
	count int
}

// Dispatches the mouse_map actions of mouse events, as kitty does: press,
// release, doublepress and triplepress at once, click and doubleclick after
// ClickInterval, unless the button is pressed again to make a double or
// triple press, and wheel_* once per step of the wheel. Click counts come
// from the terminal when it reports detailed mouse events, see
// loop.Loop.DetailedMouseEvents(). The MOUSE_CLICK events made by the loop
// are not used.
type MouseShortcutTracker struct {
	// The mappings, as returned by ResolveMouseShortcuts(). Otherwise, the
	// last of the mappings for a button, modifiers and event type is used.
	Actions []*MouseAction
	// Called for every action triggered, with the event that triggered it.
	// For clicks the event is the release, and dispatch happens later, from
	// a timer, with the action mapped when the button was released.
	Dispatch func(ac *MouseAction, ev *loop.MouseEvent) error
	Timers   Timers
	// The longest time between the presses of a double press, and between
	// the press and release of a click. The presses of a triple press must
	// be within twice this time. Zero means DefaultClickInterval.
	ClickInterval time.Duration

	now     func() time.Time
	presses map[loop.MouseButtonFlag]*button_presses
	// The timers of the clicks waiting to be dispatched, by button
	pending_clicks map[loop.MouseButtonFlag]loop.IdType
	// The parts of a wheel step scrolled, vertically and horizontally, with
	// the modifiers of the last scroll event consumed by mappings
	wheel_pending_x, wheel_pending_y float64
	wheel_mods                       loop.KeyModifiers
	// Whether the current scroll gesture is consumed by mappings, so its
	// momentum, and scrolling along unmapped axes, is consumed too
	in_mapped_gesture bool
	gesture_last_at   time.Time
}

func (self *MouseShortcutTracker) click_interval() time.Duration {
	if self.ClickInterval > 0 {
		return self.ClickInterval
	}
	return DefaultClickInterval
}

func (self *MouseShortcutTracker) time_now() time.Time {
	if self.now != nil {
		return self.now()
	}
	return time.Now()
}

func is_unmapping(ac *MouseAction) bool {
	return ac.Name == "" || ac.Name == "no_op" || ac.Name == "no-op"
}

func (self *MouseShortcutTracker) find(button loop.MouseButtonFlag, mods loop.KeyModifiers, event MouseTrigger) *MouseAction {
	mods = mods.WithoutLocks()
	for _, ac := range slices.Backward(self.Actions) {
		if ac.Button == button && ac.Mods == mods && ac.Event == event {
			if is_unmapping(ac) {
				return nil
			}
			return ac
		}
	}
	return nil
}

func (self *MouseShortcutTracker) dispatch(ac *MouseAction, ev *loop.MouseEvent) error {
	if self.Dispatch == nil {
		return fmt.Errorf("No dispatcher set for the mouse_map action: %s", ac.Name)
	}
	return self.Dispatch(ac, ev)
}

// Dispatches the actions mapped to the event, if any. handled is true if a
// press or release triggered the press or release action mapped to it, or a
// scroll event is part of a scroll gesture consumed by wheel mappings, in
// which case the kitten should not act on the event. Double and triple
// presses, and clicks, do not consume the events that trigger them.
func (self *MouseShortcutTracker) HandleEvent(ev *loop.MouseEvent) (handled bool, err error) {
	switch ev.Event_type {
	case loop.MOUSE_WHEEL:
		return self.on_wheel(ev)
	case loop.MOUSE_PRESS:
		if ev.Buttons&wheel_buttons != 0 {
			// A step of the wheel from a terminal that does not report detailed events
			if ac := self.find(ev.Buttons&wheel_buttons, ev.Mods, MOUSE_TRIGGER_PRESS); ac != nil {
				return true, self.dispatch(ac, ev)
			}
			return false, nil
		}
		return self.on_press(ev)
	case loop.MOUSE_RELEASE:
		return self.on_release(ev)
	}
	return false, nil
}

// Cancels the clicks waiting to be dispatched, for example, when the kitten
// changes what is shown
func (self *MouseShortcutTracker) CancelPendingClicks() {
	for button, id := range self.pending_clicks {
		delete(self.pending_clicks, button)
		if self.Timers != nil {
			self.Timers.RemoveTimer(id)
		}
	}
}

// Whether two positions are close enough for presses at them to be one
// multiple press, the same as for clicks of the loop
func are_close(x1, y1, x2, y2 int) bool {
	dx, dy := x1-x2, y1-y2
	return dx*dx+dy*dy <= 4
}

// The click count of the last press in the queue, as multi_click_count() of kitty
func (self *MouseShortcutTracker) multi_click_count(q []mouse_press) int {
	n := len(q)
	if n > 2 && q[n-1].at.Sub(q[n-3].at) <= 2*self.click_interval() && are_close(q[n-1].x, q[n-1].y, q[n-3].x, q[n-3].y) {
		return 3
	}
	if n > 1 && q[n-1].at.Sub(q[n-2].at) <= self.click_interval() && are_close(q[n-1].x, q[n-1].y, q[n-2].x, q[n-2].y) {
		return 2
	}
	return 1
}

func (self *MouseShortcutTracker) on_press(ev *loop.MouseEvent) (handled bool, err error) {
	if self.presses == nil {
		self.presses = make(map[loop.MouseButtonFlag]*button_presses)
	}
	bp := self.presses[ev.Buttons]
	if bp == nil {
		bp = &button_presses{}
		self.presses[ev.Buttons] = bp
	}
	if len(bp.queue) == 3 {
		bp.queue = slices.Delete(bp.queue, 0, 1)
	}
	bp.queue = append(bp.queue, mouse_press{self.time_now(), ev.Cell.X, ev.Cell.Y})
	if ev.Detailed && ev.ClickCount > 0 {
		// After a triple press, the next press starts again, as in kitty
		bp.count = (ev.ClickCount-1)%3 + 1
	} else {
		bp.count = self.multi_click_count(bp.queue)
	}
	if bp.count == 3 {
		bp.queue = bp.queue[:0]
	}
	if bp.count > 1 {
		// The press continues the clicks before it, which are not single clicks
		if id, found := self.pending_clicks[ev.Buttons]; found {
			delete(self.pending_clicks, ev.Buttons)
			if self.Timers != nil {
				self.Timers.RemoveTimer(id)
			}
		}
	}
	if ac := self.find(ev.Buttons, ev.Mods, MOUSE_TRIGGER_PRESS); ac != nil {
		handled = true
		if err = self.dispatch(ac, ev); err != nil {
			return
		}
	}
	event := MOUSE_TRIGGER_DOUBLEPRESS
	switch bp.count {
	case 1:
		return
	case 3:
		event = MOUSE_TRIGGER_TRIPLEPRESS
	}
	if ac := self.find(ev.Buttons, ev.Mods, event); ac != nil {
		err = self.dispatch(ac, ev)
	}
	return
}

func (self *MouseShortcutTracker) on_release(ev *loop.MouseEvent) (handled bool, err error) {
	if ac := self.find(ev.Buttons, ev.Mods, MOUSE_TRIGGER_RELEASE); ac != nil {
		handled = true
		if err = self.dispatch(ac, ev); err != nil {
			return
		}
	}
	// A release is a click if it is soon after the press, near it, and the
	// press is not a triple press, as release_is_click() in kitty
	bp := self.presses[ev.Buttons]
	if bp == nil || len(bp.queue) == 0 || bp.count > 2 {
		return
	}
	last := bp.queue[len(bp.queue)-1]
	if self.time_now().Sub(last.at) >= self.click_interval() || !are_close(last.x, last.y, ev.Cell.X, ev.Cell.Y) {
		return
	}
	event := MOUSE_TRIGGER_CLICK
	if bp.count == 2 {
		event = MOUSE_TRIGGER_DOUBLECLICK
	}
	ac := self.find(ev.Buttons, ev.Mods, event)
	if ac == nil {
		return
	}
	if self.Timers == nil {
		return handled, fmt.Errorf("No timers set to dispatch the mouse_map action: %s after a delay", ac.Name)
	}
	release := *ev
	button := ev.Buttons
	var id loop.IdType
	id, err = self.Timers.AddTimer(self.click_interval(), false, func(loop.IdType) error {
		if self.pending_clicks[button] == id {
			delete(self.pending_clicks, button)
		}
		return self.dispatch(ac, &release)
	})
	if err != nil {
		return handled, err
	}
	if self.pending_clicks == nil {
		self.pending_clicks = make(map[loop.MouseButtonFlag]loop.IdType)
	}
	self.pending_clicks[button] = id
	return
}

// Adds delta to the part of a step pending, returning the whole steps, a
// change of direction starts again
func add_wheel_steps(pending *float64, delta, step float64) int {
	if *pending*delta < 0 {
		*pending = 0
	}
	*pending += delta
	ans := math.Trunc(*pending / step)
	*pending -= ans * step
	return int(ans)
}

func (self *MouseShortcutTracker) wheel_is_mapped(button loop.MouseButtonFlag, mods loop.KeyModifiers) bool {
	return self.find(button, mods, MOUSE_TRIGGER_PRESS) != nil
}

func (self *MouseShortcutTracker) on_wheel(ev *loop.MouseEvent) (handled bool, err error) {
	var dx, dy, step float64
	switch ev.Wheel.Unit {
	case loop.WHEEL_UNIT_PIXELS:
		dx, dy, _ = ev.Wheel.PixelDeltas()
		step = wheel_step_pixels
	case loop.WHEEL_UNIT_V120:
		dx, dy, step = float64(ev.Wheel.DX), float64(ev.Wheel.DY), wheel_step_v120
	default:
		// The deltas of unknown units cannot be measured in steps
		return false, nil
	}
	now := self.time_now()
	if ev.Wheel.Momentum {
		if !self.in_mapped_gesture {
			return false, nil
		}
		// The momentum of a mapped gesture neither fires the mappings nor
		// scrolls, once it is spent, the gesture is over
		self.wheel_pending_x, self.wheel_pending_y = 0, 0
		self.gesture_last_at = now
		if ev.Wheel.Phase == loop.WHEEL_PHASE_ENDED || ev.Wheel.Phase == loop.WHEEL_PHASE_CANCELLED {
			self.in_mapped_gesture = false
		}
		return true, nil
	}
	mods := ev.Mods.WithoutLocks()
	if mods != self.wheel_mods {
		// A part of a step does not carry over to other modifiers
		self.wheel_pending_x, self.wheel_pending_y = 0, 0
	}
	axis := func(delta float64, pending *float64, back, forward loop.MouseButtonFlag) (consumed bool, err error) {
		if delta == 0 {
			return false, nil
		}
		ac := self.find(forward, mods, MOUSE_TRIGGER_PRESS)
		if delta < 0 {
			ac = self.find(back, mods, MOUSE_TRIGGER_PRESS)
		}
		if ac == nil {
			*pending = 0
			return false, nil
		}
		steps := add_wheel_steps(pending, delta, step)
		for range max(steps, -steps) {
			if err = self.dispatch(ac, ev); err != nil {
				return true, err
			}
		}
		return true, nil
	}
	consumed_y, err := axis(dy, &self.wheel_pending_y, loop.MOUSE_WHEEL_UP, loop.MOUSE_WHEEL_DOWN)
	if err != nil {
		return true, err
	}
	consumed_x, err := axis(dx, &self.wheel_pending_x, loop.MOUSE_WHEEL_LEFT, loop.MOUSE_WHEEL_RIGHT)
	if err != nil {
		return true, err
	}
	if consumed_x || consumed_y {
		self.in_mapped_gesture, self.gesture_last_at, self.wheel_mods = true, now, mods
		return true, nil
	}
	if self.in_mapped_gesture {
		// An unmapped event continues the mapped gesture only if it is prompt,
		// with the same modifiers and only scrolls along axes with no mappings
		// at all, for example, the jitter of a touchpad, as in kitty
		self.in_mapped_gesture = mods == self.wheel_mods && now.Sub(self.gesture_last_at) <= max_wheel_gesture_gap &&
			(dy == 0 || !(self.wheel_is_mapped(loop.MOUSE_WHEEL_UP, mods) || self.wheel_is_mapped(loop.MOUSE_WHEEL_DOWN, mods))) &&
			(dx == 0 || !(self.wheel_is_mapped(loop.MOUSE_WHEEL_LEFT, mods) || self.wheel_is_mapped(loop.MOUSE_WHEEL_RIGHT, mods)))
		if self.in_mapped_gesture {
			self.gesture_last_at = now
		}
	}
	return self.in_mapped_gesture, nil
}
