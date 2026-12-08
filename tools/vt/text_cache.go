// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"math/bits"
	"slices"
)

var _ = fmt.Print

// Cells with more than one codepoint store an index into the TextCache of
// their screen instead of a character, see Ch. Entries are interned, so equal
// texts have equal indices. This is a port of kitty/text-cache.c, except that
// binding glyphs to entries is not yet implemented.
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
}

const (
	text_cache_adds_between_gcs = 8192
	// Cells store the index in the 31 bits of Ch
	max_text_cache_entries        = 1<<31 - 1
	initial_text_cache_table_size = 1024
)

func NewTextCache() *TextCache {
	ans := &TextCache{Styles: NewCellStyleTable()}
	ans.reset(256)
	return ans
}

// Empty the cache, with room for the number of entries expected so that the buffers need no growing
func (self *TextCache) reset(expected_entries uint32) {
	self.chars = make([]rune, 0, 4*expected_entries)
	self.meta = append(make([]text_cache_meta, 0, expected_entries+1), text_cache_meta{})
	self.table = make([]uint32, max(initial_text_cache_table_size, 2<<bits.Len32(expected_entries)))
}

func hash_chars(chars []rune) uint32 {
	h := uint64(len(chars))
	for _, ch := range chars {
		h = (h ^ uint64(ch)) * 0x9e3779b97f4a7c15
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

func (self *TextCache) add_at(slot uint32, key []rune, h uint32) (idx uint32) {
	if uint64(len(self.meta)) > max_text_cache_entries {
		panic("Too many items in TextCache")
	}
	idx = uint32(len(self.meta) - 1)
	self.chars = append(self.chars, key...)
	self.meta[idx].hash = h
	self.meta = append(self.meta, text_cache_meta{start: uint32(len(self.chars))})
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
	old_chars []rune
	old_meta  []text_cache_meta
	// old index -> new index + 1, 0 means not yet remapped
	remap []uint32
}

// The most entries to reserve room for when starting a collection, to bound the memory reserved
const max_reserved_text_cache_entries = 1 << 20

func (self *TextCache) GCBegin() *TextCacheGC {
	gc := &TextCacheGC{old_chars: self.chars, old_meta: self.meta, remap: make([]uint32, max(1, len(self.meta)))}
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
		idx := self.insert_new(gc.old_chars[gc.old_meta[old_idx].start:gc.old_meta[old_idx+1].start], gc.old_meta[old_idx].hash)
		gc.remap[old_idx] = idx + 1
	}
	return gc.remap[old_idx] - 1, true
}

func (self *TextCache) GCEnd(gc *TextCacheGC) {
	self.adds_since_last_gc = 0
	// scale with the live set so remapping cost stays amortized
	self.adds_between_gcs = self.NumEntries()
}
