// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// All the cells of the screen: the history, both line buffers and the overflow buffers of the smooth scroll regions. The slices
// are those of the buffers, not copies. Cells of the history are given before
// the cells of the screen, with in_history set.
func (self *Screen) for_each_cells(f func(cells []Cell, in_history bool)) {
	// The cells on screen first, so they keep their exact styles when the style
	// table is garbage collected with reduced precision, see CellStyleTable.GCMap()
	f(self.main_linebuf.cells, false)
	f(self.alt_linebuf.cells, false)
	for i := range self.smooth_scroll.regions {
		f(self.smooth_scroll.regions[i].overflow.cells, false)
	}
	// the callers change only cells that are not blank, and zero values map to zero, so blank cells stay blank and
	// the lines need not be marked as having all their cells used, and the blank cells after the used ones are skipped
	for y := self.historybuf.Count(); y > 0; y-- {
		f(self.historybuf.used_cells_at_untracked(self.historybuf.index_of(y-1)), true)
	}
}

// The TextCache interns unique cell texts forever. Remap every live cell
// index onto a fresh cache so entries that scrolled out of the history buffer
// are freed.
func (self *Screen) GarbageCollectTextCache() {
	gc := self.text_cache.GCBegin()
	self.for_each_cells(func(cells []Cell, _ bool) {
		for i := range cells {
			c := &cells[i]
			if c.Ch.Is_idx() == 0 {
				continue
			}
			if idx, ok := self.text_cache.GCMapIndex(gc, c.Ch.Ch_or_idx()); ok {
				c.Ch.Set_ch_or_idx(idx)
			} else {
				c.SetChar(0) // stale index, should not happen
			}
		}
	})
	self.text_cache.GCEnd(gc)
	// the GC remaps all cache indices so the memoized tab indices are stale
	self.tab_cache = [16]uint32{}
	self.glyph_registry().forget_bound_indices()
}

func (self *Screen) garbage_collect_style_table(quantize_bits uint, degraded_if_full bool) {
	t := self.text_cache.Styles
	gc := t.GCBegin(quantize_bits)
	self.for_each_cells(func(cells []Cell, in_history bool) {
		for i := range cells {
			c := &cells[i]
			c.W2.Set_style_idx(t.GCMap(gc, c.W2.Style_idx(), in_history))
		}
	})
	still_full := t.Count() > t.MaxCount()-t.MaxCount()/8
	t.GCEnd(gc, degraded_if_full && still_full)
}

// Called when the style table is full. Tries collecting without loss of
// precision first and if that does not free at least an eighth of the table,
// reduces the color precision of cells in the scrollback. Cells on screen
// always keep their exact styles.
func (self *Screen) GarbageCollectStyleTable() {
	t := self.text_cache.Styles
	threshold := t.MaxCount() - t.MaxCount()/8
	// If the last collection had to reduce precision, start there, as the
	// scrollback is likely still full of distinct styles
	ladder := [...]uint{0, 4, 3, 2}
	start := 0
	for i, bits := range ladder {
		if bits == t.LastGCQuantizeBits() {
			start = i
		}
	}
	for i := start; i < len(ladder); i++ {
		self.garbage_collect_style_table(ladder[i], i+1 == len(ladder))
		if t.Count() <= threshold {
			break
		}
	}
}

// Remap the hyperlink id of every live cell, and of the hyperlink the program
// has open, onto a fresh pool, so that hyperlinks that are no longer used are
// freed. The cells are visited in the order C does, the history, the buffer not
// in use, then the buffer in use, as the order gives the new ids.
func (self *Screen) garbage_collect_hyperlink_pool(preserve_hyperlinks_in_history bool) {
	if self.Hyperlinks.Count() == 0 {
		return
	}
	gc := self.Hyperlinks.GCBegin()
	remap := func(cells []Cell) {
		for i := range cells {
			c := &cells[i]
			if id := c.W1.Hyperlink_id(); id != 0 {
				c.W1.Set_hyperlink_id(self.Hyperlinks.GCMap(gc, id))
			}
		}
	}
	if preserve_hyperlinks_in_history {
		for y := self.historybuf.Count(); y > 0; y-- {
			// only cells that have a hyperlink are changed, so blank cells stay blank
			remap(self.historybuf.used_cells_at_untracked(self.historybuf.index_of(y - 1)))
		}
	}
	first, second := self.main_linebuf, self.alt_linebuf
	if self.linebuf == first {
		first, second = second, first
	}
	remap(first.cells)
	remap(second.cells)
	for i := range self.smooth_scroll.regions {
		remap(self.smooth_scroll.regions[i].overflow.cells)
	}
	if self.active_hyperlink_id != 0 {
		self.active_hyperlink_id = self.Hyperlinks.GCMap(gc, self.active_hyperlink_id)
	}
	self.historybuf.remap_pagerhist_hyperlink(gc)
	self.Hyperlinks.GCEnd(gc)
}

func (self *Screen) GarbageCollectHyperlinkPool() { self.garbage_collect_hyperlink_pool(true) }

func (self *Screen) SetActiveHyperlink(id, url []byte) {
	if len(url) == 0 {
		self.active_hyperlink_id = 0
		return
	}
	self.active_hyperlink_id = self.Hyperlinks.GetID(id, url)
}
