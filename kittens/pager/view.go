// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
)

var _ = fmt.Print

// What of the store is shown in a window: height rows from the row top
type View struct {
	store  *Store
	height uint
	// The first row shown, a row of the layout of the store, see Store.Layout()
	top    int
	layout uint64
	// Whether the view stays at the end of the store when it grows, if it is there
	follow bool
}

// A view of the store, which stays at the end of it as it grows if follow is set and it is at the end
func NewView(store *Store, follow bool) *View {
	return &View{store: store, follow: follow, layout: store.Layout()}
}

// The first row shown that would show the last row at the bottom
func (self *View) last_top() int {
	n, _ := self.store.NumRows()
	return max(0, n-int(self.height))
}

// Whether the last row of the store is shown
func (self *View) at_end() bool { return self.top >= self.last_top() }

// Keep the view from being so far down that the last page is not full
func (self *View) clamp() { self.top = max(0, min(self.top, self.last_top())) }

// Change the number of rows shown
func (self *View) SetHeight(height uint) {
	self.height = height
	self.clamp()
}

// Called when the rows of the store were laid out again, top being the row that now has what the first row shown had
func (self *View) Relayout(top int, layout uint64) {
	self.top, self.layout = top, layout
	self.clamp()
}

// Scroll down by rows, up if negative, not past the start or past the last full page
func (self *View) ScrollBy(rows int) {
	self.top += rows
	self.clamp()
}

// Scroll by a number of pages, positive is down, a page overlaps the previous one by a row
func (self *View) ScrollPages(pages int) { self.ScrollBy(pages * max(1, int(self.height)-1)) }

// Scroll by a number of half pages, positive is down
func (self *View) ScrollHalfPages(halves int) { self.ScrollBy(halves * max(1, int(self.height)/2)) }

// Show the start of the store
func (self *View) ScrollToStart() { self.top = 0 }

// Show the end of the store
func (self *View) ScrollToEnd() { self.top = self.last_top() }

// Called when the store has grown or was cleared, scrolls to the end if the view was there and follows
func (self *View) StoreChanged(was_at_end bool) {
	if self.follow && was_at_end {
		self.ScrollToEnd()
	} else {
		self.clamp()
	}
}

// The rows to show, each is text with the escape codes for its formatting and
// hyperlinks. Returns false if the store is busy, or laid out again and the view
// does not know it yet, the rows are then not known.
func (self *View) Rows() ([]string, bool) {
	return self.store.TryRows(self.top, self.top+int(self.height), self.layout)
}

// A description of where the view is in the store, for the status line
func (self *View) Status() string {
	n, _ := self.store.NumRows()
	switch {
	case n == 0:
		return "(empty)"
	case self.at_end():
		return "(END)"
	}
	return fmt.Sprintf("%d%%", 100*min(n, self.top+int(self.height))/n)
}
