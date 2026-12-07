// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"strings"

	"github.com/kovidgoyal/kitty/tools/simdstring"
)

var _ = fmt.Print

// Hyperlinks (OSC 8) are interned per screen and cells store the 16 bit id of
// their hyperlink, zero meaning none. A port of kitty/hyperlink.c. Ids are
// only reused by garbage collection, which the owner of all the cells (the
// Screen) takes part in: Collect is called when the pool wants to be collected
// and must call GCBegin(), GCMap() for the id of every live cell, replacing it
// with the returned id, and then GCEnd().
const (
	hyperlink_max_key_len      = 2048
	hyperlink_max_id_len       = 256
	hyperlink_max_number       = 1<<16 - 1
	hyperlink_adds_between_gcs = 8192
)

type HyperlinkPool struct {
	// items[0] is unused as the first id must be 1. Each item is the id of the
	// hyperlink and its url separated by a colon.
	items              []string
	index              map[string]uint16
	adds_since_last_gc uint32
	// Called to garbage collect, preserve_in_history is false when hyperlinks
	// in the scrollback should be discarded to make space.
	Collect func(preserve_in_history bool)
	// Called with problems the user should be told about
	LogError func(msg string)
}

func NewHyperlinkPool() *HyperlinkPool {
	return &HyperlinkPool{items: []string{""}, index: make(map[string]uint16)}
}

func (self *HyperlinkPool) Count() int { return len(self.items) - 1 }

func (self *HyperlinkPool) Clear() {
	self.items, self.index, self.adds_since_last_gc = []string{""}, make(map[string]uint16), 0
}

func graphical_char(ch rune) rune {
	switch {
	case 0 <= ch && ch <= 0x1f:
		return 0x2400 + ch
	case ch == 0x7f:
		return 0x2421
	case 0x80 <= ch && ch <= 0x9f:
		return 0xfffd // C1 controls have no control pictures
	}
	return ch
}

// Append src to dest replacing invalid UTF-8 with U+FFFD and control
// characters with their graphical alternatives, stopping before the first
// character that would not fit in dest_sz bytes, so that the result is always
// valid UTF-8 without control characters.
func append_as_valid_utf8(dest []byte, dest_sz int, src []byte) []byte {
	var state, prev, codep simdstring.UTF8State
	var encoded [4]byte
	start := len(dest)
	for p := 0; p < len(src); p++ {
		var ch rune
		switch simdstring.DecodeUtf8(&state, &codep, src[p]) {
		case simdstring.UTF8_ACCEPT:
			ch = graphical_char(rune(codep))
		case simdstring.UTF8_REJECT:
			ch = 0xfffd
			state = simdstring.UTF8_ACCEPT
			// re-process the byte that terminated an incomplete sequence
			if prev != simdstring.UTF8_ACCEPT {
				p--
			}
		default:
			prev = state
			continue
		}
		prev = state
		n := simdstring.EncodeUtf8(simdstring.UTF8State(ch), encoded[:])
		if len(dest)-start+n > dest_sz {
			return dest
		}
		dest = append(dest, encoded[:n]...)
	}
	if state != simdstring.UTF8_ACCEPT && len(dest)-start+3 <= dest_sz {
		n := simdstring.EncodeUtf8(0xfffd, encoded[:])
		dest = append(dest, encoded[:n]...)
	}
	return dest
}

func (self *HyperlinkPool) log_error(msg string) {
	if self.LogError != nil {
		self.LogError(msg)
	}
}

func (self *HyperlinkPool) collect(preserve_in_history bool) {
	if self.Collect != nil {
		self.Collect(preserve_in_history)
	}
}

// Return the id for the hyperlink with the specified url and (possibly empty)
// id, adding it if needed. Zero is returned if there is no url, or if there
// is no space for the hyperlink.
func (self *HyperlinkPool) GetID(id, url []byte) uint16 {
	if len(url) == 0 {
		return 0
	}
	// Keys are stored as valid UTF-8 without control characters as they are
	// written into ANSI escape codes. The key is at most hyperlink_max_key_len - 2 bytes.
	var buf [hyperlink_max_key_len]byte
	key := append_as_valid_utf8(buf[:0], hyperlink_max_id_len, id)
	id_len := len(key)
	key = append(key, ':')
	key = append_as_valid_utf8(key, hyperlink_max_key_len-3-id_len, url)
	if ans, found := self.index[string(key)]; found {
		return ans
	}
	// Collect before inserting the new hyperlink, which has no cell references yet.
	if self.adds_since_last_gc++; self.adds_since_last_gc > hyperlink_adds_between_gcs {
		self.collect(true)
	}
	if len(self.items) >= hyperlink_max_number-1 {
		self.collect(true)
		if len(self.items) >= hyperlink_max_number-128 {
			self.log_error("Too many hyperlinks, discarding hyperlinks in scrollback")
			self.collect(false)
			if len(self.items) >= hyperlink_max_number {
				self.log_error("Too many hyperlinks, discarding hyperlink: " + string(key))
				return 0
			}
		}
	}
	ans := uint16(len(self.items))
	s := string(key)
	self.items = append(self.items, s)
	self.index[s] = ans
	return ans
}

// The hyperlink with the specified id, as "id:url", or only the url. Empty if
// the id is not valid.
func (self *HyperlinkPool) Get(id uint16, only_url bool) string {
	if id == 0 || int(id) >= len(self.items) {
		return ""
	}
	ans := self.items[id]
	if only_url {
		_, ans, _ = strings.Cut(ans, ":")
	}
	return ans
}

// All the hyperlinks in the pool, as "id:url", with their ids
func (self *HyperlinkPool) All() map[string]uint16 {
	ans := make(map[string]uint16, len(self.index))
	for k, v := range self.index {
		ans[k] = v
	}
	return ans
}

type HyperlinkGC struct {
	old_items []string
	// old id -> new id, 0 means not yet remapped
	remap []uint16
}

func (self *HyperlinkPool) GCBegin() *HyperlinkGC {
	gc := &HyperlinkGC{old_items: self.items, remap: make([]uint16, len(self.items))}
	self.adds_since_last_gc = 0
	self.items, self.index = []string{""}, make(map[string]uint16)
	return gc
}

// Called for every live cell with its old id, returns the new id
func (self *HyperlinkPool) GCMap(gc *HyperlinkGC, old_id uint16) uint16 {
	if old_id == 0 || int(old_id) >= len(gc.old_items) {
		return 0
	}
	if gc.remap[old_id] == 0 {
		gc.remap[old_id] = uint16(len(self.items))
		s := gc.old_items[old_id]
		self.items = append(self.items, s)
		self.index[s] = gc.remap[old_id]
	}
	return gc.remap[old_id]
}

func (self *HyperlinkPool) GCEnd(gc *HyperlinkGC) {}

// The new id of the hyperlink with the old id, zero if no cell had it so it was dropped. Unlike GCMap() it does
// not keep the hyperlink, for ids held by something other than a cell after the cells have been mapped.
func (gc *HyperlinkGC) mapped(old_id uint16) uint16 {
	if int(old_id) >= len(gc.remap) {
		return 0
	}
	return gc.remap[old_id]
}
