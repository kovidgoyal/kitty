// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"strings"
	"time"
)

// The glyph protocol, APC 25a1. A port of the "Glyph protocol" section of screen.c. Glyphs registered for the
// codepoints of the registration block are bound to the cells they are printed into, so that changing the
// registration does not change text already printed. Rendering them is not ported.

// The payload formats supported, advertised in the reply to the s verb
const glyph_supported_formats = "vg"

func (self *Screen) glyph_registry() *glyph_registry { return &self.text_cache.glyphs.registry }

func (self *Screen) glyph_reply(payload string) {
	// C drops replies that do not fit in its buffer of 512 bytes, which none of these do
	self.write_escape_code("\x1b_" + glyph_protocol_prefix + payload + "\x1b\\")
}

// Matches glyph_handle_query()
func (self *Screen) glyph_handle_query(cmd *GlyphCommand) {
	if cmd.HasCP == cmd.HasGrapheme {
		self.glyph_reply("q;reason=malformed_query")
		return
	}
	if cmd.HasGrapheme {
		// grapheme queries are not supported
		if !cmd.GraphemeValid {
			self.glyph_reply("q;reason=malformed_query")
			return
		}
		hex := make([]string, len(cmd.Grapheme))
		for i, cp := range cmd.Grapheme {
			hex[i] = fmt.Sprintf("%x", cp)
		}
		self.glyph_reply("q;grapheme=" + strings.Join(hex, ",") + ";reason=unsupported")
		return
	}
	if !cmd.CPValid {
		self.glyph_reply("q;reason=malformed_query")
		return
	}
	if is_glyph_block_codepoint(cmd.CP) {
		// No font assigns glyphs to codepoints in the block, so whether the codepoint is covered is determined by the
		// registrations alone.
		status := ""
		if self.glyph_registry().get(cmd.CP) != nil {
			status = "glossary"
		}
		self.glyph_reply(fmt.Sprintf("q;cp=%x;status=%s", cmd.CP, status))
	} else {
		// Determining font coverage requires font fallback, which kitty never does while parsing
		self.glyph_reply(fmt.Sprintf("q;cp=%x;reason=unknown", cmd.CP))
	}
}

// Reply to r and c, reason is empty on success. Matches glyph_reply_status()
func (self *Screen) glyph_reply_status(cmd *GlyphCommand, reason string) {
	if cmd.Reply == GlyphReplyNone || (cmd.Reply == GlyphReplyFailures && reason == "") {
		return
	}
	cp := ""
	if cmd.HasCP && cmd.CPValid {
		cp = fmt.Sprintf("cp=%x;", cmd.CP)
	}
	if reason != "" {
		self.glyph_reply(fmt.Sprintf("%c;%sstatus=1;reason=%s", cmd.Verb, cp, reason))
	} else {
		self.glyph_reply(fmt.Sprintf("%c;%sstatus=0", cmd.Verb, cp))
	}
}

// Whether the glyphs kept alive by this screen are within the per screen limits. Matches glyph_window_within_limits()
func (self *Screen) glyph_window_within_limits(new_glyph *vg_glyph) bool {
	r := self.glyph_registry()
	within := func() bool {
		count, memory := self.text_cache.bound_glyph_usage()
		return count+uint64(r.num_registered)+1 <= vg_window_glyph_limit &&
			memory+r.memory+new_glyph.memory_size <= vg_window_memory_limit
	}
	if within() {
		return true
	}
	// Text that used glyphs may have been erased or scrolled out of the scrollback, garbage collect to release its
	// glyphs. At most once a second, as it is expensive with a large scrollback.
	now := time.Now()
	if self.text_cache.HasAddsSinceLastGC() && (self.last_glyph_limit_gc_at.IsZero() || now.Sub(self.last_glyph_limit_gc_at) > time.Second) {
		self.last_glyph_limit_gc_at = now
		self.GarbageCollectTextCache()
		return within()
	}
	return false
}

// Returns the reason the registration failed, empty on success. Matches glyph_register()
func (self *Screen) glyph_register(cmd *GlyphCommand, payload []byte) string {
	if !cmd.HasCP || !cmd.CPValid || !is_glyph_block_codepoint(cmd.CP) {
		return "out_of_namespace"
	}
	if cmd.Format != GlyphFormatVG {
		return "unsupported_format"
	}
	if !cmd.HasViewBox || !cmd.PlacementValid {
		return "malformed_payload"
	}
	if len(payload) > glyph_max_payload_size {
		return "payload_too_large"
	}
	g, err, _ := vg_parse(payload, &cmd.Placement)
	if g == nil {
		if err == vg_too_large {
			return "outline_too_large"
		}
		return "malformed_payload"
	}
	defer g.decref()
	// A new glyph that takes the memory used by all glyphs over the budget is rejected. Checked regardless of whether
	// the glyph already exists, so that the result does not reveal whether other screens use it.
	if vg_live_glyph_memory() > vg_memory_budget || !self.glyph_window_within_limits(g) {
		return "no_space"
	}
	self.glyph_registry().set(cmd.CP, g)
	return ""
}

// Matches glyph_clear()
func (self *Screen) glyph_clear(cmd *GlyphCommand) string {
	r := self.glyph_registry()
	if cmd.HasCP {
		if !cmd.CPValid || !is_glyph_block_codepoint(cmd.CP) {
			return "out_of_namespace"
		}
		r.clear(cmd.CP)
	} else {
		r.clear_all()
	}
	self.IsDirty = true
	return ""
}

// Matches screen_handle_glyph_command()
func (self *Screen) HandleGlyphCommand(cmd *GlyphCommand, payload []byte) {
	switch cmd.Verb {
	case GlyphSupport:
		self.glyph_reply("s;fmt=" + glyph_supported_formats)
	case GlyphQuery:
		self.glyph_handle_query(cmd)
	case GlyphRegister:
		self.glyph_reply_status(cmd, self.glyph_register(cmd, payload))
	case GlyphClear:
		self.glyph_reply_status(cmd, self.glyph_clear(cmd))
	}
}

// Print time binding: a cell with a codepoint from the registration block that has a registered glyph stores the
// glyph in its text cache entry, so that later changes to the registration do not affect it. Matches
// bind_registered_glyph()
func (self *Screen) bind_registered_glyph(c *Cell, first_char rune) {
	r := self.glyph_registry()
	g := r.get(first_char)
	if g == nil {
		return
	}
	slot := first_char - glyph_block_first
	if c.Ch.Is_idx() == 0 && r.bound_idx_plus_1[slot] != 0 {
		// The common case of a cell with just the codepoint
		c.Ch = 0
		c.Ch.Set_ch_or_idx(r.bound_idx_plus_1[slot] - 1)
		c.Ch.Set_is_idx(1)
		return
	}
	text := self.text_of_cell(c)
	idx := self.text_cache.GetOrInsertCharsWithGlyph(text, g)
	c.Ch = 0
	c.Ch.Set_ch_or_idx(idx)
	c.Ch.Set_is_idx(1)
	if len(text) == 1 {
		r.bound_idx_plus_1[slot] = idx + 1
	}
}

// The glyph bound to the cell when it was printed, nil if none. Matches cell_registered_glyph()
func (self *Screen) cell_registered_glyph(c *Cell) *vg_glyph {
	if c.Ch.Is_idx() == 0 {
		return nil
	}
	return self.text_cache.GlyphAtIndex(c.Ch.Ch_or_idx())
}
