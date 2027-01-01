// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package loop

import "strings"

// SetScreenSizeForTesting sets the size of the screen of a loop that is not
// running.
func (self *Loop) SetScreenSizeForTesting(columns, lines uint) {
	self.screen_size = ScreenSize{WidthCells: columns, HeightCells: lines, updated: true}
}

// TakeOutputForTesting returns what has been written to a loop that is not
// running, since the last call.
func (self *Loop) TakeOutputForTesting() string {
	ans := strings.Builder{}
	for _, w := range self.pending_writes {
		ans.WriteString(w.str)
		ans.Write(w.bytes)
	}
	self.pending_writes = nil
	return ans.String()
}
