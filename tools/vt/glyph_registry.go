// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

// The glyphs registered with the glyph protocol for the codepoints of the registration block by one screen. Matches
// GlyphRegistry, without the sprite slots and generation used for rendering.
type glyph_registry struct {
	glyphs []*vg_glyph
	// For every slot, one plus the index in the text cache of the entry for the codepoint alone bound to the
	// registered glyph, or zero. A cache for binding glyphs to cells when printing, must be cleared when text cache
	// indices change.
	bound_idx_plus_1 []uint32
	num_registered   uint32
	// The memory used by the registered glyphs
	memory uint64
}

// The glyph registered for cp, which must be in the registration block, nil if none. Matches glyph_registry_get()
func (self *glyph_registry) get(cp rune) *vg_glyph {
	if self.glyphs == nil {
		return nil
	}
	return self.glyphs[cp-glyph_block_first]
}

func (self *glyph_registry) release(idx uint32) {
	self.bound_idx_plus_1[idx] = 0
	if g := self.glyphs[idx]; g != nil {
		self.memory -= min(self.memory, g.memory_size)
		g.decref()
		self.glyphs[idx] = nil
		self.num_registered--
	}
}

// Register g for cp, which must be in the registration block, replacing any glyph registered for it. Matches
// glyph_registry_set()
func (self *glyph_registry) set(cp rune, g *vg_glyph) {
	if self.glyphs == nil {
		self.glyphs = make([]*vg_glyph, glyph_block_size)
		self.bound_idx_plus_1 = make([]uint32, glyph_block_size)
	}
	idx := uint32(cp - glyph_block_first)
	g.incref()
	self.release(idx)
	self.glyphs[idx] = g
	self.memory += g.memory_size
	self.num_registered++
}

// Matches glyph_registry_clear()
func (self *glyph_registry) clear(cp rune) {
	if is_glyph_block_codepoint(cp) && self.glyphs != nil {
		self.release(uint32(cp - glyph_block_first))
	}
}

// Matches glyph_registry_clear_all()
func (self *glyph_registry) clear_all() {
	self.forget_bound_indices()
	for i := uint32(0); i < glyph_block_size && self.num_registered > 0; i++ {
		self.release(i)
	}
}

// The text cache indices changed
func (self *glyph_registry) forget_bound_indices() {
	clear(self.bound_idx_plus_1)
}
