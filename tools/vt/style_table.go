// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The formatting (CellStyle) of cells is interned per screen in a
// CellStyleTable and cells store only the index of their style. Index zero is
// always the default (all zero) style, so zeroed cells have the default style.
// This is a port of kitty/style-table.c, see there for details.
const (
	STYLE_IDX_BITS    = 18
	MAX_NUM_OF_STYLES = 1 << STYLE_IDX_BITS

	initial_style_capacity = 256
	recent_cache_bits      = 6
	fine_bits              = 4
	coarse_bits            = 2

	// The bits of the entries of CellStyleTable.set that are not the index
	set_tag_mask uint32 = ^uint32(MAX_NUM_OF_STYLES - 1)
)

type CellStyleTable struct {
	styles []CellStyle
	// Incremented whenever existing indices are invalidated, never zero
	generation uint32
	max_count  uint32
	// An open addressing hash set of indices into styles, hashing and
	// comparing the styles they refer to. Zero means an empty slot, which is
	// fine as the default style is never stored in it. The bits above the index
	// are bits of the hash of the style, so that probing does not have to load
	// styles that do not match, which are usually not in the CPU cache.
	set       []uint32
	set_count uint32
	// Indices of recently interned styles, indexed by a cheap hash of the
	// style, to avoid hashing and looking up styles that are used repeatedly.
	// Entries need no invalidation as they are checked against the style.
	recent [1 << recent_cache_bits]uint32
	// Used to find approximate matches for new styles when the table is full
	approx_fine, approx_coarse map[CellStyle]uint32
	approx_valid               bool
	misses_since_gc            uint32
	gc_count                   uint64
	last_gc_quantize_bits      uint
	degraded, lossy_reported   bool
}

func NewCellStyleTable() *CellStyleTable {
	ans := &CellStyleTable{generation: 1, max_count: MAX_NUM_OF_STYLES}
	ans.styles = append(make([]CellStyle, 0, initial_style_capacity), CellStyle{})
	return ans
}

func (self *CellStyleTable) Count() uint32      { return uint32(len(self.styles)) }
func (self *CellStyleTable) Generation() uint32 { return self.generation }
func (self *CellStyleTable) MaxCount() uint32   { return self.max_count }
func (self *CellStyleTable) GCCount() uint64    { return self.gc_count }
func (self *CellStyleTable) IsDegraded() bool   { return self.degraded }

// The number of bits of precision the colors of the styles were reduced to by
// the last garbage collection, zero if they were not reduced.
func (self *CellStyleTable) LastGCQuantizeBits() uint { return self.last_gc_quantize_bits }

// For testing
func (self *CellStyleTable) SetMaxCount(max_count uint32) {
	self.max_count = max(2, min(max_count, MAX_NUM_OF_STYLES))
}

// Get the style with the specified index, the default style if the index is invalid.
func (self *CellStyleTable) Get(idx uint32) *CellStyle {
	if idx >= uint32(len(self.styles)) {
		idx = 0
	}
	return &self.styles[idx]
}

func hash_style(s *CellStyle) uint32 {
	h := uint64(s.Fg)*0x9E3779B97F4A7C15 ^ uint64(s.Bg)*0xC2B2AE3D27D4EB4F ^ uint64(s.Decoration_fg)*0x165667B19E3779F9 ^ uint64(s.Attrs)*0x85EBCA77C2B2AE63
	h ^= h >> 29
	h *= 0xBF58476D1CE4E5B9
	return uint32(h >> 32)
}

func recent_slot(s *CellStyle) uint32 {
	h := uint32(s.Fg)*0x9E3779B1 ^ uint32(s.Bg)*0x85EBCA77 ^ uint32(s.Decoration_fg)*0xC2B2AE3D ^ uint32(s.Attrs)*0x27D4EB2F
	return h >> (32 - recent_cache_bits)
}

// Whether the set must grow before another style is inserted, to keep it at
// most half full, so that probing always finds an empty slot
func (self *CellStyleTable) set_must_grow() bool {
	return 2*(self.set_count+1) > uint32(len(self.set))
}

// The index of the style, if it is in the set. If not, empty is the slot of
// the set it would be inserted in, if the set is not empty and does not have
// to grow first, see set_insert(), -1 otherwise, and tag the bits of the hash
// to store in it along with the index.
func (self *CellStyleTable) set_lookup(style *CellStyle) (idx uint32, found bool, empty int, tag uint32) {
	if len(self.set) == 0 {
		return 0, false, -1, 0
	}
	h := hash_style(style)
	mask, tag := uint32(len(self.set)-1), h&set_tag_mask
	for i := h & mask; ; i = (i + 1) & mask {
		entry := self.set[i]
		if entry == 0 {
			if self.set_must_grow() {
				return 0, false, -1, 0
			}
			return 0, false, int(i), tag
		}
		if entry&set_tag_mask == tag {
			if idx := entry &^ set_tag_mask; self.styles[idx] == *style {
				return idx, true, -1, 0
			}
		}
	}
}

// Add the entry in the set for the style with index idx, growing the set if needed
func (self *CellStyleTable) set_insert(idx uint32) {
	if self.set_must_grow() {
		old := self.set
		self.set = make([]uint32, max(2*len(old), 64))
		self.set_count = 0
		for _, i := range old {
			if i != 0 {
				self.set_insert(i &^ set_tag_mask)
			}
		}
	}
	mask := uint32(len(self.set) - 1)
	h := hash_style(&self.styles[idx])
	i := h & mask
	for self.set[i] != 0 {
		i = (i + 1) & mask
	}
	self.set[i] = idx | h&set_tag_mask
	self.set_count++
}

func (self *CellStyleTable) clear_set() {
	clear(self.set)
	self.set_count = 0
}

func (self *CellStyleTable) invalidate_approx() {
	self.approx_fine, self.approx_coarse = nil, nil
	self.approx_valid = false
}

func (self *CellStyleTable) bump_generation() {
	if self.generation++; self.generation == 0 {
		self.generation = 1
	}
}

// Remove all styles except the default style, invalidating all indices and
// freeing memory. Must only be called when no cells use a style other than the
// default style.
func (self *CellStyleTable) Reset() {
	self.styles = append(make([]CellStyle, 0, initial_style_capacity), CellStyle{})
	self.set, self.set_count = nil, 0
	self.invalidate_approx()
	self.bump_generation()
	self.misses_since_gc = 0
	self.last_gc_quantize_bits = 0
	self.degraded = false
}

// Whether the table has enough styles that emptying it frees a worthwhile
// amount of memory, a small fraction of the maximum number of styles
func (self *CellStyleTable) IsWorthResetting() bool {
	return self.Count() > max(1, self.max_count/64)
}

// Reduce the precision of RGB colors in style to bits per channel
func (s CellStyle) Quantize(bits uint) CellStyle {
	if bits == 0 || bits >= 8 {
		return s
	}
	s.Fg, s.Bg, s.Decoration_fg = quantize_color(s.Fg, bits), quantize_color(s.Bg, bits), quantize_color(s.Decoration_fg, bits)
	return s
}

// Reduce the precision of RGB colors to bits per channel, rounding to the
// middle of the range of values each reduced value represents
func quantize_color(c CellColor, bits uint) CellColor {
	if c.Kind() != COLOR_RGB {
		return c
	}
	mask := uint8(0xff<<(8-bits)) & 0xff
	half := uint8(1) << (7 - bits)
	r, g, b := c.RGB()
	return RGBColor(r&mask|half, g&mask|half, b&mask|half)
}

func (self *CellStyleTable) build_approx() {
	self.approx_fine, self.approx_coarse = make(map[CellStyle]uint32), make(map[CellStyle]uint32)
	for i, s := range self.styles {
		q := s.Quantize(fine_bits)
		if _, found := self.approx_fine[q]; !found {
			self.approx_fine[q] = uint32(i)
		}
		q = s.Quantize(coarse_bits)
		if _, found := self.approx_coarse[q]; !found {
			self.approx_coarse[q] = uint32(i)
		}
	}
	self.approx_valid = true
}

// The table is full, use an existing style with the same attributes and close colors
func (self *CellStyleTable) approximate_match(style *CellStyle) uint32 {
	if !self.approx_valid {
		self.build_approx()
	}
	if idx, found := self.approx_fine[style.Quantize(fine_bits)]; found {
		return idx
	}
	return self.approx_coarse[style.Quantize(coarse_bits)]
}

// Returns the index of style, adding it to the table if needed. If the table
// is full returns the index of an existing style close to style. The owner of
// the table must then compact it when it is safe to do so, see NeedsGC().
func (self *CellStyleTable) Intern(style *CellStyle) uint32 {
	if *style == (CellStyle{}) {
		return 0
	}
	slot := recent_slot(style)
	if recent := self.recent[slot]; recent < uint32(len(self.styles)) && self.styles[recent] == *style {
		return recent
	}
	idx, found, empty, tag := self.set_lookup(style)
	if found {
		self.recent[slot] = idx
		return idx
	}
	if self.Count() >= self.max_count {
		self.misses_since_gc++
		return self.approximate_match(style)
	}
	idx = self.Count()
	self.styles = append(self.styles, *style)
	if empty < 0 {
		self.set_insert(idx)
	} else {
		// the slot that was found empty, without hashing and probing again
		self.set[empty] = idx | tag
		self.set_count++
	}
	self.recent[slot] = idx
	return idx
}

// Intern style, using *idx as a cache of the index of the last style interned
// with it, to avoid hash lookups when the style is unchanged. The cache needs
// no invalidation: if the style at *idx equals style, *idx is a valid index
// for style, even after the table is compacted.
func (self *CellStyleTable) InternCached(style *CellStyle, idx *uint32) uint32 {
	if *idx >= self.Count() || self.styles[*idx] != *style {
		*idx = self.Intern(style)
	}
	return *idx
}

// Garbage collection. When the table is full, Intern() returns the index of an
// existing style close to the requested one. The owner of the table must then,
// at a time when no style indices are held outside of cells, call GCBegin(),
// GCMap() with the style index of every live cell, replacing it with the
// returned index, and GCEnd(). With quantize_bits, cells for which quantize is
// true get styles with colors of reduced precision, to free up space. Map the
// cells for which quantize is false first, so that the table cannot overflow,
// see GCMap().
func (self *CellStyleTable) NeedsGC() bool {
	if self.Count() < self.max_count {
		return false
	}
	// When even the styles on screen do not fit, collecting cannot free much,
	// so wait until many new styles have been used before trying again
	if self.degraded {
		return self.misses_since_gc >= self.max_count/2
	}
	return true
}

type StyleTableGC struct {
	old_styles             []CellStyle
	remap, quantized_remap []uint32 // old index -> new index + 1, 0 means not yet remapped
	quantize_bits          uint
}

func (self *CellStyleTable) GCBegin(quantize_bits uint) *StyleTableGC {
	gc := &StyleTableGC{old_styles: append([]CellStyle(nil), self.styles...), quantize_bits: quantize_bits}
	gc.remap = make([]uint32, len(gc.old_styles))
	if quantize_bits > 0 {
		gc.quantized_remap = make([]uint32, len(gc.old_styles))
	}
	self.clear_set()
	self.styles = self.styles[:1]
	self.invalidate_approx()
	return gc
}

// Called for every live cell, returns its new style index. quantize is ignored
// unless the GC was started with quantize_bits. A cell to be quantized whose
// style was already re-interned exactly, for a cell that is not quantized, uses
// the exact style, which costs no space. So if all cells that are not quantized
// are mapped before those that are, every old style is re-interned at most once
// and the table cannot overflow.
func (self *CellStyleTable) GCMap(gc *StyleTableGC, old_idx uint32, quantize bool) uint32 {
	if old_idx == 0 || old_idx >= uint32(len(gc.old_styles)) {
		return 0
	}
	quantize = quantize && gc.quantized_remap != nil && gc.remap[old_idx] == 0
	m := gc.remap
	if quantize {
		m = gc.quantized_remap
	}
	if m[old_idx] == 0 {
		s := gc.old_styles[old_idx]
		if quantize {
			s = s.Quantize(gc.quantize_bits)
		}
		m[old_idx] = self.Intern(&s) + 1
	}
	return m[old_idx] - 1
}

// Returns true the first time a GC that reduced the color precision of styles
// finishes. The owner should tell the user about it, as C kitty does.
func (self *CellStyleTable) GCEnd(gc *StyleTableGC, degraded bool) bool {
	self.bump_generation()
	self.misses_since_gc = 0
	self.gc_count++
	self.degraded = degraded
	self.last_gc_quantize_bits = gc.quantize_bits
	first_lossy := gc.quantize_bits > 0 && !self.lossy_reported
	if first_lossy {
		self.lossy_reported = true
	}
	return first_lossy
}
