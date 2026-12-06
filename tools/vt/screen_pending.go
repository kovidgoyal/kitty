// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// Pending updates, DCS = 1 s and CSI ? 2026 h. The Screen only tracks whether
// the update is pending, a host that renders must stop it after a timeout with
// pause_rendering(false), as the Screen has no clock.

// Returns false if rendering is already in the requested state
func (self *Screen) pause_rendering(pause bool) bool {
	if self.RenderingPaused == pause {
		return false
	}
	self.RenderingPaused = pause
	if !pause {
		// ensure everything is redrawn
		self.IsDirty = true
	}
	return true
}

// Stops a pending update, for a host whose timeout for it expired
func (self *Screen) StopPending() { self.pause_rendering(false) }

func (self *Screen) StartPendingMode() { self.pause_rendering(true) }
func (self *Screen) StopPendingMode()  { self.pause_rendering(false) }
