// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

const max_color_stack_size = 10

type DynamicColors struct {
	DefaultFG, DefaultBG, CursorColor, CursorTextColor, HighlightFG, HighlightBG, VisualBellColor DynamicColor
}

type TransparentDynamicColor struct {
	Color   uint32
	Opacity float32
	IsSet   bool
}

// The background and foreground colors of the marks, entry i is for mark i + 1
type MarkColors struct{ BG, FG [3]DynamicColor }

// The colors that can be changed by the program running in the terminal, and
// the stack of saved copies of them. The colors configured by the user are the
// concern of the host, which resolves them together with these.
type ColorProfile struct {
	Overridden DynamicColors
	// The palette, which the program can change, the entries that have been changed are in ColorTableMask
	ColorTable        [256]uint32
	ColorTableMask    [4]uint64
	OrigColorTable    [256]uint32
	TransparentColors [8]TransparentDynamicColor
	MarkColors        MarkColors
	// Set when the colors changed, for the host to clear
	Dirty bool

	stack     []color_stack_entry
	stack_idx uint
}

type color_stack_entry struct {
	dynamic_colors     DynamicColors
	transparent_colors [8]TransparentDynamicColor
	color_table        [256]uint32
	color_table_mask   [4]uint64
	mark_colors        MarkColors
}

func (self *ColorProfile) push_onto_stack_at(i uint) {
	self.stack[i] = color_stack_entry{self.Overridden, self.TransparentColors, self.ColorTable, self.ColorTableMask, self.MarkColors}
}

func (self *ColorProfile) copy_from_stack_at(i uint) {
	e := &self.stack[i]
	self.Overridden, self.TransparentColors, self.ColorTable, self.ColorTableMask, self.MarkColors = e.dynamic_colors, e.transparent_colors, e.color_table, e.color_table_mask, e.mark_colors
}

// Save the colors at idx, 1 is the bottom of the stack, 0 means the next
// position, dropping the oldest if the stack is full. Returns false if idx is invalid.
func (self *ColorProfile) PushColors(idx uint) bool {
	if idx > max_color_stack_size {
		return false
	}
	sz := idx
	if sz == 0 {
		sz = self.stack_idx + 1
	}
	sz = min(max_color_stack_size, sz)
	for uint(len(self.stack)) < sz {
		self.stack = append(self.stack, color_stack_entry{})
	}
	if idx == 0 {
		if self.stack_idx >= uint(len(self.stack)) {
			copy(self.stack, self.stack[1:])
			idx = uint(len(self.stack)) - 1
		} else {
			idx = self.stack_idx
			self.stack_idx++
		}
		self.push_onto_stack_at(idx)
		return true
	}
	if idx--; idx < uint(len(self.stack)) {
		self.push_onto_stack_at(idx)
		return true
	}
	return false
}

// Restore the colors saved at idx, 0 means the most recently pushed, which is then removed from the stack
func (self *ColorProfile) PopColors(idx uint) bool {
	if idx == 0 {
		if self.stack_idx == 0 {
			return false
		}
		self.stack_idx--
		self.copy_from_stack_at(self.stack_idx)
		self.stack[self.stack_idx] = color_stack_entry{}
		return true
	}
	if idx--; idx < uint(len(self.stack)) {
		self.copy_from_stack_at(idx)
		return true
	}
	return false
}

// The index of the top of the stack and the number of entries pushed
func (self *ColorProfile) ReportStack() (idx, count uint) {
	count = self.stack_idx
	if count > 0 {
		idx = count - 1
	}
	return
}

// Forget the changes made by the program
func (self *ColorProfile) Reset() {
	self.ColorTable = self.OrigColorTable
	self.ColorTableMask = [4]uint64{}
	self.Dirty = true
	self.stack_idx = 0
	self.Overridden = DynamicColors{}
	self.TransparentColors = [8]TransparentDynamicColor{}
	self.MarkColors = MarkColors{}
	clear(self.stack)
}

func (self *Screen) PushColors(idx uint) {
	if self.ColorProfile.PushColors(idx) {
		self.ColorProfile.Dirty = true
	}
}

func (self *Screen) PopColors(idx uint) {
	if self.ColorProfile.PopColors(idx) {
		self.ColorProfile.Dirty = true
	}
}

func (self *Screen) ReportColorStack() {
	idx, count := self.ColorProfile.ReportStack()
	self.write_csi(fmt.Sprintf("%d;%d#Q", idx, count))
}
