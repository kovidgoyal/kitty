// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"math/bits"
	"runtime"
	"slices"
)

var _ = fmt.Print

// Cells with more than one codepoint store an index into the TextCache of
// their screen instead of a character, see Ch. Entries are interned, so equal
// texts have equal indices. This is a port of kitty/text-cache.c.
//
// Entries can be bound to a glyph registered with the glyph protocol, see
// GetOrInsertCharsWithGlyph(). Those are rare, so they are kept out of the
// hash table, to not slow down the common case, and interned in a map keyed by
// their text and glyph.
//
// Entries cannot be evicted individually as cells refer to them by index.
// Instead the owner of all the cells (the Screen) collects garbage
// periodically: GCBegin(), GCMapIndex() for the index of every live cell, and
// GCEnd(). Entries that are no longer referenced are then freed.
type text_cache_meta struct{ start, hash uint32 }

type TextCache struct {
	// The codepoints of all the entries, one after the other
	chars []rune
	// The offset in chars of the start of each entry and its hash, in one slice so that adding an entry grows one
	// buffer. There is one more item than there are entries, whose start is the end of the last entry.
	meta []text_cache_meta
	// An open addressing hash table of the indices of the entries plus one, zero is an empty slot
	table              []uint32
	adds_since_last_gc uint32
	adds_between_gcs   uint32
	// The style table of the screen this cache belongs to
	Styles *CellStyleTable
	// The buffers that were in use before the last garbage collection, for the next one to use, so that a program that
	// outputs many different texts does not cause large allocations at every collection. The new entries are then also
	// written to memory that is likely in the CPU cache.
	spare text_cache_buffers
	// The glyphs registered with the glyph protocol by the screen and those bound to entries. Separate from the
	// cache so that they can be released when the cache is no longer used, see NewTextCache().
	glyphs *text_cache_glyphs
}

type text_cache_buffers struct {
	chars        []rune
	meta         []text_cache_meta
	table, remap []uint32
}

// Buffers for more entries than this are not kept for the next garbage collection, to not hold on to a lot of memory
const max_spare_text_cache_entries = 64 * 1024

type bound_chars struct {
	text  string
	glyph *vg_glyph
}

type text_cache_glyphs struct {
	registry glyph_registry
	// Parallel to the entries, the glyph bound to each, nil until the first entry is bound. Entries own a reference
	// to their glyph.
	items []*vg_glyph
	bound map[bound_chars]uint32
	// The number of entries bound to glyphs and the memory of those glyphs
	bound_count, bound_memory uint64
}

// Release the references to all glyphs
func (self *text_cache_glyphs) release_all() {
	self.registry.clear_all()
	release_glyphs(self.items)
	self.items, self.bound, self.bound_count, self.bound_memory = nil, nil, 0, 0
}

func release_glyphs(items []*vg_glyph) {
	for _, g := range items {
		if g != nil {
			g.decref()
		}
	}
}

func bound_text_key(chars []rune) string {
	b := make([]byte, 0, 4*len(chars))
	for _, ch := range chars {
		b = append(b, byte(ch), byte(ch>>8), byte(ch>>16), byte(ch>>24))
	}
	return string(b)
}

const (
	text_cache_adds_between_gcs = 8192
	// Cells store the index in the 31 bits of Ch
	max_text_cache_entries        = 1<<31 - 1
	initial_text_cache_table_size = 1024
)

func NewTextCache() *TextCache {
	ans := &TextCache{Styles: NewCellStyleTable(), glyphs: &text_cache_glyphs{}}
	ans.reset(256)
	// The glyphs count towards the memory budget of all screens until released. C releases them when the cache is
	// freed, here ReleaseGlyphs() does, and this is a fallback for caches that are dropped without calling it, as
	// cleanups run at some unspecified time after the cache is unreachable.
	runtime.AddCleanup(ans, func(g *text_cache_glyphs) { g.release_all() }, ans.glyphs)
	return ans
}

// Release the references to the glyphs registered with the glyph protocol and bound to entries, after which the
// entries are no longer bound. Calling it more than once is harmless.
func (self *TextCache) ReleaseGlyphs() { self.glyphs.release_all() }

// The glyph bound to the entry at idx, nil if none. Matches tc_glyph_at_index()
func (self *TextCache) GlyphAtIndex(idx uint32) *vg_glyph {
	if idx < uint32(len(self.glyphs.items)) {
		return self.glyphs.items[idx]
	}
	return nil
}

// Whether some entries can be bound to glyphs
func (self *TextCache) has_bound_entries() bool { return len(self.glyphs.items) > 0 }

// The number of entries bound to glyphs and the memory used by their glyphs. Matches tc_bound_glyph_usage()
func (self *TextCache) bound_glyph_usage() (count, memory uint64) {
	return self.glyphs.bound_count, self.glyphs.bound_memory
}

// Add an entry for the text bound to glyph, which is not in the cache
func (self *TextCache) insert_bound(key []rune, h uint32, glyph *vg_glyph) uint32 {
	idx := self.append_entry(key, h)
	g := self.glyphs
	if uint32(len(g.items)) <= idx {
		g.items = append(g.items, make([]*vg_glyph, int(idx)+1-len(g.items))...)
	}
	g.items[idx] = glyph.incref()
	g.bound_count++
	g.bound_memory += glyph.memory_size
	if g.bound == nil {
		g.bound = map[bound_chars]uint32{}
	}
	g.bound[bound_chars{bound_text_key(key), glyph}] = idx
	return idx
}

func (self *TextCache) get_or_insert_with_glyph(key []rune, glyph *vg_glyph) (idx uint32, added bool) {
	if glyph == nil {
		return self.get_or_insert(key)
	}
	if idx, found := self.glyphs.bound[bound_chars{bound_text_key(key), glyph}]; found {
		return idx, false
	}
	return self.insert_bound(key, hash_chars(key), glyph), true
}

// Return the index of the specified, non empty, text, bound to glyph, adding it if needed. Entries with the same text
// bound to different glyphs, or to none, are different. Matches tc_get_or_insert_chars_with_glyph()
func (self *TextCache) GetOrInsertCharsWithGlyph(chars []rune, glyph *vg_glyph) uint32 {
	idx, added := self.get_or_insert_with_glyph(chars, glyph)
	if added {
		self.adds_since_last_gc++
	}
	return idx
}

// Empty the cache, with room for the number of entries expected so that the buffers need no growing
func (self *TextCache) reset(expected_entries uint32) {
	b := self.spare
	self.spare = text_cache_buffers{}
	if uint32(cap(b.chars)) < 4*expected_entries {
		b.chars = make([]rune, 0, 4*expected_entries)
	}
	if uint32(cap(b.meta)) < expected_entries+1 {
		b.meta = make([]text_cache_meta, 0, expected_entries+1)
	}
	// a power of two
	if table_size := max(initial_text_cache_table_size, 2<<bits.Len32(expected_entries)); len(b.table) < table_size {
		b.table = make([]uint32, table_size)
	} else {
		b.table = b.table[:table_size]
		clear(b.table)
	}
	self.chars, self.meta, self.table = b.chars[:0], append(b.meta[:0], text_cache_meta{}), b.table
}

// append() for a few codepoints, without the overhead of calling memmove for them. As for append() the contents of dest
// between its length and capacity are undefined afterwards.
func append_runes(dest, src []rune) []rune {
	const n = 4
	if len(src) <= n && cap(src) >= n && cap(dest)-len(dest) >= n {
		*(*[n]rune)(dest[len(dest) : len(dest)+n]) = *(*[n]rune)(src[:n])
		return dest[:len(dest)+len(src)]
	}
	return append(dest, src...)
}

func hash_chars(chars []rune) uint32 {
	h := uint64(len(chars))
	for ; len(chars) > 1; chars = chars[2:] {
		h = (h ^ uint64(uint32(chars[0])) ^ uint64(chars[1])<<32) * 0x9e3779b97f4a7c15
		h ^= h >> 29
	}
	if len(chars) > 0 {
		h = (h ^ uint64(chars[0])) * 0x9e3779b97f4a7c15
		h ^= h >> 29
	}
	return uint32(h >> 32)
}

func (self *TextCache) NumEntries() uint32 { return uint32(len(self.meta) - 1) }

// The codepoints of the entry at idx, which must be valid
func (self *TextCache) entry(idx uint32) []rune {
	return self.chars[self.meta[idx].start:self.meta[idx+1].start]
}

// The codepoints at idx appended to ans, nothing is appended for an invalid index.
func (self *TextCache) AppendCharsAtIndex(idx uint32, ans []rune) []rune {
	if idx < self.NumEntries() {
		ans = append(ans, self.entry(idx)...)
	}
	return ans
}

func (self *TextCache) CharsAtIndex(idx uint32) []rune {
	return self.AppendCharsAtIndex(idx, nil)
}

func (self *TextCache) NumCodepoints(idx uint32) int {
	if idx < self.NumEntries() {
		return len(self.entry(idx))
	}
	return 0
}

// The first codepoint at idx, zero for an invalid index
func (self *TextCache) FirstCharAtIndex(idx uint32) rune {
	if idx < self.NumEntries() {
		return self.chars[self.meta[idx].start]
	}
	return 0
}

// The last codepoint at idx, zero for an invalid index
func (self *TextCache) LastCharAtIndex(idx uint32) rune {
	if idx < self.NumEntries() {
		return self.chars[self.meta[idx+1].start-1]
	}
	return 0
}

// Add an entry known not to be in the cache, whose hash is h
func (self *TextCache) insert_new(key []rune, h uint32) uint32 {
	mask := uint32(len(self.table) - 1)
	slot := h & mask
	for self.table[slot] != 0 {
		slot = (slot + 1) & mask
	}
	return self.add_at(slot, key, h)
}

// Add an entry, without adding it to the hash table
func (self *TextCache) append_entry(key []rune, h uint32) (idx uint32) {
	if uint64(len(self.meta)) > max_text_cache_entries {
		panic("Too many items in TextCache")
	}
	idx = uint32(len(self.meta) - 1)
	self.chars = append_runes(self.chars, key)
	self.meta[idx].hash = h
	self.meta = append(self.meta, text_cache_meta{start: uint32(len(self.chars))})
	return
}

func (self *TextCache) add_at(slot uint32, key []rune, h uint32) (idx uint32) {
	idx = self.append_entry(key, h)
	self.table[slot] = idx + 1
	if 2*int(idx+1) > len(self.table) {
		self.grow_table()
	}
	return idx
}

func (self *TextCache) get_or_insert(key []rune) (idx uint32, added bool) {
	h := hash_chars(key)
	mask := uint32(len(self.table) - 1)
	slot := h & mask
	for {
		v := self.table[slot]
		if v == 0 {
			break
		}
		if i := v - 1; self.meta[i].hash == h && slices.Equal(self.entry(i), key) {
			return i, false
		}
		slot = (slot + 1) & mask
	}
	return self.add_at(slot, key, h), true
}

// Double the size of the hash table, keeping the load below one half
func (self *TextCache) grow_table() {
	table := make([]uint32, 2*len(self.table))
	mask := uint32(len(table) - 1)
	for i, m := range self.meta[:len(self.meta)-1] {
		if self.GlyphAtIndex(uint32(i)) != nil {
			// bound entries are not in the table
			continue
		}
		slot := m.hash & mask
		for table[slot] != 0 {
			slot = (slot + 1) & mask
		}
		table[slot] = uint32(i) + 1
	}
	self.table = table
}

// Return the index of the specified, non empty, text, adding it if needed.
func (self *TextCache) GetOrInsertChars(chars []rune) uint32 {
	idx, added := self.get_or_insert(chars)
	if added {
		self.adds_since_last_gc++
	}
	return idx
}

func (self *TextCache) HasAddsSinceLastGC() bool { return self.adds_since_last_gc > 0 }

func (self *TextCache) ShouldGC() bool {
	return self.adds_since_last_gc > max(text_cache_adds_between_gcs, self.adds_between_gcs)
}

type TextCacheGC struct {
	old_chars  []rune
	old_meta   []text_cache_meta
	old_glyphs []*vg_glyph
	old_table  []uint32
	// old index -> new index + 1, 0 means not yet remapped
	remap []uint32
}

// The most entries to reserve room for when starting a collection, to bound the memory reserved
const max_reserved_text_cache_entries = 1 << 20

func (self *TextCache) GCBegin() *TextCacheGC {
	gc := &TextCacheGC{old_chars: self.chars, old_meta: self.meta, old_glyphs: self.glyphs.items, old_table: self.table}
	if n := max(1, len(self.meta)); cap(self.spare.remap) >= n {
		gc.remap = self.spare.remap[:n]
		clear(gc.remap)
	} else {
		gc.remap = make([]uint32, n)
	}
	// Recomputed as the live entries are re-inserted
	g := self.glyphs
	g.items, g.bound, g.bound_count, g.bound_memory = nil, nil, 0, 0
	// The live entries are about as many as there were after the last collection, and the next collection is
	// after as many more are added, so the room for them is reserved now rather than by growing the buffers
	self.reset(min(2*self.adds_between_gcs+text_cache_adds_between_gcs, max_reserved_text_cache_entries))
	return gc
}

// Called for every live cell with its old index, returns the new index and
// false if the old index is invalid.
func (self *TextCache) GCMapIndex(gc *TextCacheGC, old_idx uint32) (new_idx uint32, ok bool) {
	if old_idx+1 >= uint32(len(gc.old_meta)) {
		return 0, false
	}
	if gc.remap[old_idx] == 0 {
		// The entries of the old cache are all different, so none of these is already in the cache
		key, h := gc.old_chars[gc.old_meta[old_idx].start:gc.old_meta[old_idx+1].start], gc.old_meta[old_idx].hash
		var idx uint32
		if old_idx < uint32(len(gc.old_glyphs)) && gc.old_glyphs[old_idx] != nil {
			idx = self.insert_bound(key, h, gc.old_glyphs[old_idx])
		} else {
			idx = self.insert_new(key, h)
		}
		gc.remap[old_idx] = idx + 1
	}
	return gc.remap[old_idx] - 1, true
}

func (self *TextCache) GCEnd(gc *TextCacheGC) {
	self.adds_since_last_gc = 0
	// scale with the live set so remapping cost stays amortized
	self.adds_between_gcs = self.NumEntries()
	// The entries that are still referenced hold their own reference to their glyph
	release_glyphs(gc.old_glyphs)
	gc.old_glyphs = nil
	if len(gc.old_meta) <= max_spare_text_cache_entries && len(gc.old_table) <= 4*max_spare_text_cache_entries {
		self.spare = text_cache_buffers{chars: gc.old_chars, meta: gc.old_meta, table: gc.old_table, remap: gc.remap}
	}
	gc.old_chars, gc.old_meta, gc.old_table, gc.remap = nil, nil, nil, nil
}
