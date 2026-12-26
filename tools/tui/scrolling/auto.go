// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package scrolling

import (
	"fmt"
	"math"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

const (
	// The limits of the speed of AutoScroller, in lines per second
	MinAutoScrollSpeed = 0.25
	MaxAutoScrollSpeed = 30.
	// The factor the speed changes by at every step
	auto_scroll_speed_step = 1.5
	// The shortest time between two steps of scrolling
	auto_scroll_frame = time.Second / 60
	// The most time a step makes up for, more than the delay of a slow redraw
	auto_scroll_max_delay = time.Second / 4
)

// Timers is the part of loop.Loop used by AutoScroller
type Timers interface {
	AddTimer(interval time.Duration, repeats bool, callback loop.TimerCallback) (loop.IdType, error)
	RemoveTimer(id loop.IdType) bool
}

// AutoScroller scrolls continuously, without input from the user, at a speed
// the user can change. It only decides when to scroll and by how much, the
// scrolling is done by the callback.
type AutoScroller struct {
	// Whether scrolling has to wait, for instance, while the user is typing,
	// nil for never
	Held func() bool
	// The current time, replaced in tests
	Now func() time.Time

	timers      Timers
	cell_height func() int
	scroll      func(pixels int) error
	// Lines per second
	speed float64
	// 1 towards the end of the content, -1 towards its start, 0 when off
	direction int
	paused    bool
	timer     loop.IdType
	last      time.Time
	// The part of a pixel not scrolled yet
	pending float64
}

// NewAutoScroller returns a scroller that is off, with the speed in lines per
// second. scroll is called with the number of pixels to scroll by, positive
// values being towards the end of the content.
func NewAutoScroller(timers Timers, speed float64, cell_height func() int, scroll func(pixels int) error) *AutoScroller {
	return &AutoScroller{
		timers: timers, cell_height: cell_height, scroll: scroll, Now: time.Now,
		speed: max(MinAutoScrollSpeed, min(speed, MaxAutoScrollSpeed)),
	}
}

// Active returns whether scrolling is on, even if paused
func (a *AutoScroller) Active() bool   { return a.direction != 0 }
func (a *AutoScroller) Paused() bool   { return a.paused }
func (a *AutoScroller) Speed() float64 { return a.speed }

// Direction is 1 when scrolling towards the end, -1 towards the start and 0 when off
func (a *AutoScroller) Direction() int { return a.direction }

// Press handles the key for the direction, 1 or -1. It starts or resumes
// scrolling in that direction. When already scrolling, the key of the current
// direction speeds up and the other one slows down, pausing at the slowest speed.
func (a *AutoScroller) Press(direction int) error {
	switch {
	case a.direction == 0 || a.paused:
		a.direction, a.paused, a.pending = direction, false, 0
	case direction == a.direction:
		a.speed = min(a.speed*auto_scroll_speed_step, MaxAutoScrollSpeed)
	case a.speed > MinAutoScrollSpeed:
		a.speed = max(a.speed/auto_scroll_speed_step, MinAutoScrollSpeed)
	default:
		a.paused = true
	}
	return a.restart()
}

// TogglePause pauses or resumes, does nothing when off
func (a *AutoScroller) TogglePause() error {
	if a.direction == 0 {
		return nil
	}
	a.paused = !a.paused
	return a.restart()
}

// Stop turns scrolling off, the speed is kept
func (a *AutoScroller) Stop() {
	a.direction, a.paused, a.pending = 0, false, 0
	a.remove_timer()
}

// Status describes the state, for a status line, empty when off
func (a *AutoScroller) Status() string {
	if a.direction == 0 {
		return ""
	}
	symbol := "▼"
	switch {
	case a.paused:
		symbol = "⏸"
	case a.direction < 0:
		symbol = "▲"
	}
	return fmt.Sprintf("%s %s lines/s", symbol, format_speed(a.speed))
}

func format_speed(s float64) string {
	if s >= 10 {
		return fmt.Sprintf("%.0f", s)
	}
	return fmt.Sprintf("%.2g", s)
}

// The time between steps, long enough for there to be a new pixel to show
func (a *AutoScroller) interval() time.Duration {
	pixels_per_second := a.speed * float64(max(1, a.cell_height()))
	return max(auto_scroll_frame, time.Duration(float64(time.Second)/pixels_per_second))
}

func (a *AutoScroller) remove_timer() {
	if a.timer != 0 {
		a.timers.RemoveTimer(a.timer)
		a.timer = 0
	}
}

func (a *AutoScroller) restart() error {
	a.remove_timer()
	if a.direction == 0 || a.paused {
		return nil
	}
	a.last = a.Now()
	return a.schedule()
}

// Timers do not repeat, as the interval changes with the speed and the height
// of a cell
func (a *AutoScroller) schedule() (err error) {
	a.timer, err = a.timers.AddTimer(a.interval(), false, a.tick)
	return
}

func (a *AutoScroller) tick(id loop.IdType) error {
	// a timer removed while the timers are dispatched can still fire
	if id != a.timer {
		return nil
	}
	a.timer = 0
	now := a.Now()
	// limited so that there is no jump after the program was suspended
	elapsed := min(now.Sub(a.last), max(auto_scroll_max_delay, 2*a.interval()))
	a.last = now
	if err := a.schedule(); err != nil {
		return err
	}
	if a.Held != nil && a.Held() {
		return nil
	}
	a.pending += float64(a.direction) * a.speed * float64(max(1, a.cell_height())) * elapsed.Seconds()
	// rounded, not truncated, so that the timer firing a little early does not
	// cause uneven steps
	pixels := math.Round(a.pending)
	if pixels == 0 {
		return nil
	}
	a.pending -= pixels
	return a.scroll(int(pixels))
}
