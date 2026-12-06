// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"encoding/binary"
	"fmt"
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
type TextCache struct {
	// The codepoints of each entry, 4 bytes each, little endian
	items              []string
	index              map[string]uint32
	adds_since_last_gc uint32
	adds_between_gcs   uint32
	// The style table of the screen this cache belongs to
	Styles *CellStyleTable
}

const (
	text_cache_adds_between_gcs = 8192
	// Cells store the index in the 31 bits of Ch
	max_text_cache_entries = 1<<31 - 1
)

func NewTextCache() *TextCache {
	return &TextCache{items: make([]string, 0, 256), index: make(map[string]uint32), Styles: NewCellStyleTable()}
}

func encode_chars(buf []byte, chars []rune) []byte {
	buf = buf[:0]
	for _, ch := range chars {
		buf = binary.LittleEndian.AppendUint32(buf, uint32(ch))
	}
	return buf
}

func decode_rune(s string, i int) rune {
	return rune(uint32(s[i]) | uint32(s[i+1])<<8 | uint32(s[i+2])<<16 | uint32(s[i+3])<<24)
}

func (self *TextCache) NumEntries() uint32 { return uint32(len(self.items)) }

// The codepoints at idx appended to ans, nothing is appended for an invalid index.
func (self *TextCache) AppendCharsAtIndex(idx uint32, ans []rune) []rune {
	if idx < uint32(len(self.items)) {
		s := self.items[idx]
		for i := 0; i < len(s); i += 4 {
			ans = append(ans, decode_rune(s, i))
		}
	}
	return ans
}

func (self *TextCache) CharsAtIndex(idx uint32) []rune {
	return self.AppendCharsAtIndex(idx, nil)
}

func (self *TextCache) NumCodepoints(idx uint32) int {
	if idx < uint32(len(self.items)) {
		return len(self.items[idx]) / 4
	}
	return 0
}

// The first codepoint at idx, zero for an invalid index
func (self *TextCache) FirstCharAtIndex(idx uint32) rune {
	if idx < uint32(len(self.items)) {
		return decode_rune(self.items[idx], 0)
	}
	return 0
}

// The last codepoint at idx, zero for an invalid index
func (self *TextCache) LastCharAtIndex(idx uint32) rune {
	if idx < uint32(len(self.items)) {
		s := self.items[idx]
		return decode_rune(s, len(s)-4)
	}
	return 0
}

func (self *TextCache) get_or_insert(key []byte) (idx uint32, added bool) {
	if idx, found := self.index[string(key)]; found {
		return idx, false
	}
	if uint64(len(self.items)) > max_text_cache_entries {
		panic("Too many items in TextCache")
	}
	s := string(key)
	idx = uint32(len(self.items))
	self.items = append(self.items, s)
	self.index[s] = idx
	return idx, true
}

// Return the index of the specified, non empty, text, adding it if needed.
func (self *TextCache) GetOrInsertChars(chars []rune) uint32 {
	var buf [32]byte
	idx, added := self.get_or_insert(encode_chars(buf[:0], chars))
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
	old_items []string
	// old index -> new index + 1, 0 means not yet remapped
	remap []uint32
}

func (self *TextCache) GCBegin() *TextCacheGC {
	gc := &TextCacheGC{old_items: self.items, remap: make([]uint32, max(1, len(self.items)))}
	self.items = make([]string, 0, 256)
	self.index = make(map[string]uint32)
	return gc
}

// Called for every live cell with its old index, returns the new index and
// false if the old index is invalid.
func (self *TextCache) GCMapIndex(gc *TextCacheGC, old_idx uint32) (new_idx uint32, ok bool) {
	if old_idx >= uint32(len(gc.old_items)) {
		return 0, false
	}
	if gc.remap[old_idx] == 0 {
		idx, _ := self.get_or_insert([]byte(gc.old_items[old_idx]))
		gc.remap[old_idx] = idx + 1
	}
	return gc.remap[old_idx] - 1, true
}

func (self *TextCache) GCEnd(gc *TextCacheGC) {
	self.adds_since_last_gc = 0
	// scale with the live set so remapping cost stays amortized
	self.adds_between_gcs = uint32(len(self.items))
}
