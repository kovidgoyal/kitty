// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

const max_color_stack_size = 10

const (
	// Marks the entries of the palette that were not configured, so are generated
	GENERATED_COLOR_MASK uint32 = 0xff000000
	// The value that sets a palette color to its generated value
	NULL_COLOR_VALUE uint32 = 0xffffffff
)

type DynamicColors struct {
	DefaultFG, DefaultBG, CursorColor, CursorTextColor, HighlightFG, HighlightBG, VisualBellColor DynamicColor
}

type dynamic_color_id uint8

const (
	dc_default_fg dynamic_color_id = iota
	dc_default_bg
	dc_cursor_color
	dc_cursor_text_color
	dc_highlight_fg
	dc_highlight_bg
	dc_visual_bell_color
)

func (self *DynamicColors) get(id dynamic_color_id) *DynamicColor {
	switch id {
	case dc_default_fg:
		return &self.DefaultFG
	case dc_default_bg:
		return &self.DefaultBG
	case dc_cursor_color:
		return &self.CursorColor
	case dc_cursor_text_color:
		return &self.CursorTextColor
	case dc_highlight_fg:
		return &self.HighlightFG
	case dc_highlight_bg:
		return &self.HighlightBG
	}
	return &self.VisualBellColor
}

// The default colors can not be null
func (id dynamic_color_id) is_nullable() bool { return id != dc_default_fg && id != dc_default_bg }

type TransparentDynamicColor struct {
	Color   uint32
	Opacity float32
	IsSet   bool
}

// The background and foreground colors of the marks, entry i is for mark i + 1
type MarkColors struct{ BG, FG [3]DynamicColor }

// The colors configured by the user and the colors changed by the program
// running in the terminal, and the stack of saved copies of the latter. The
// host sets the configured colors, there are no layers of them as in kitty, the
// host resolves those.
type ColorProfile struct {
	Configured DynamicColors
	// The configured transparent background colors
	ConfiguredTransparentColors [8]TransparentDynamicColor
	// The opacity of transparent background colors that have no opacity of their own
	BackgroundOpacity float32
	// The colors changed by the program, they take precedence over the configured ones
	Overridden DynamicColors
	// The palette, which the program can change, the entries that have been changed are in ColorTableMask
	ColorTable     [256]uint32
	ColorTableMask [4]uint64
	// The configured palette, entries that are not configured have GENERATED_COLOR_MASK set
	OrigColorTable [256]uint32
	// The transparent background colors set by the program
	TransparentColors [8]TransparentDynamicColor
	MarkColors        MarkColors
	// How the entries of the palette that are not configured are generated, set by the host
	PaletteGeneration PaletteGeneration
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

// The default palette: the first 16 colors are the default configuration of
// kitty, the others, which are generated, as in xterm are the 6x6x6 color cube
// and the grayscale ramp
var default_color_table = func() (ans [256]uint32) {
	copy(ans[:16], []uint32{
		0x000000, 0xcc0403, 0x19cb00, 0xcecb00, 0x0d73cc, 0xcb1ed1, 0x0dcdcd, 0xdddddd,
		0x767676, 0xf2201f, 0x23fd00, 0xfffd00, 0x1a8fff, 0xfd28ff, 0x14ffff, 0xffffff,
	})
	levels := [6]uint32{0x00, 0x5f, 0x87, 0xaf, 0xd7, 0xff}
	for i := range uint32(216) {
		ans[16+i] = GENERATED_COLOR_MASK | levels[i/36]<<16 | levels[(i/6)%6]<<8 | levels[i%6]
	}
	for i := range uint32(24) {
		v := 8 + i*10
		ans[232+i] = GENERATED_COLOR_MASK | v<<16 | v<<8 | v
	}
	return
}()

// The profile with the default colors of kitty
func NewColorProfile() ColorProfile {
	rgb := func(c uint32) DynamicColor { return DynamicColor{Type: COLOR_IS_RGB, RGB: c} }
	return ColorProfile{
		Configured: DynamicColors{
			DefaultFG: rgb(0xdddddd), DefaultBG: rgb(0), CursorColor: rgb(0xcccccc), CursorTextColor: rgb(0x111111),
			HighlightFG: rgb(0), HighlightBG: rgb(0xfffacd), VisualBellColor: DynamicColor{Type: COLOR_IS_SPECIAL},
		},
		BackgroundOpacity: 1,
		ColorTable:        default_color_table,
		OrigColorTable:    default_color_table,
	}
}

// Make the colors that are not changed by the program the configured colors,
// to be called after changing the configured colors or PaletteGeneration. The
// entries of OrigColorTable that have GENERATED_COLOR_MASK set are generated
// from the configured foreground and background.
func (self *ColorProfile) Resolve() {
	self.resolve_configured()
	self.resolve_current()
}

// The RGB value of a color of the program or, if it has not set it, the configured color.
// A color that is an index is the color of the palette, as in C. The boolean is
// false for the special value of the colors that can be null, the special
// value of the others is black, as for the getters of the ColorProfile in C.
func (self *ColorProfile) resolve(id dynamic_color_id) (uint32, bool) {
	ans := *self.Overridden.get(id)
	if ans.Type == COLOR_NOT_SET {
		ans = *self.Configured.get(id)
	}
	switch ans.Type {
	case COLOR_IS_SPECIAL:
		return 0, !id.is_nullable()
	case COLOR_IS_INDEX:
		return self.PaletteColor(uint8(ans.RGB & 0xff)), true
	}
	return ans.RGB, true
}

func (self *ColorProfile) DefaultFG() uint32 { c, _ := self.resolve(dc_default_fg); return c }
func (self *ColorProfile) DefaultBG() uint32 { c, _ := self.resolve(dc_default_bg); return c }

// The colors below are not set if the boolean is false
func (self *ColorProfile) CursorColor() (uint32, bool)     { return self.resolve(dc_cursor_color) }
func (self *ColorProfile) CursorTextColor() (uint32, bool) { return self.resolve(dc_cursor_text_color) }
func (self *ColorProfile) HighlightFG() (uint32, bool)     { return self.resolve(dc_highlight_fg) }
func (self *ColorProfile) HighlightBG() (uint32, bool)     { return self.resolve(dc_highlight_bg) }
func (self *ColorProfile) VisualBellColor() (uint32, bool) { return self.resolve(dc_visual_bell_color) }

// The RGB value of the color i of the palette
func (self *ColorProfile) PaletteColor(i uint8) uint32 {
	return self.ColorTable[i] &^ GENERATED_COLOR_MASK
}

// Set a color of the program
func (self *ColorProfile) set_dynamic_color(id dynamic_color_id, rgb uint32) {
	*self.Overridden.get(id) = DynamicColor{Type: COLOR_IS_RGB, RGB: rgb & 0xffffff}
	self.Dirty = true
}

// Make a color that can be null have no color, whatever is configured
func (self *ColorProfile) set_dynamic_color_to_none(id dynamic_color_id) {
	*self.Overridden.get(id) = DynamicColor{Type: COLOR_IS_SPECIAL}
	self.Dirty = true
}

// Go back to the configured color
func (self *ColorProfile) reset_dynamic_color(id dynamic_color_id) {
	*self.Overridden.get(id) = DynamicColor{}
	self.Dirty = true
}

// Set the color i of the palette to val, which is NULL_COLOR_VALUE to go back to the generated color
func (self *ColorProfile) SetColor(i uint8, val uint32) {
	self.Dirty = true
	self.ColorTableMask[i>>6] |= 1 << (i & 63)
	if val == NULL_COLOR_VALUE && i >= 16 {
		self.ColorTable[i] = self.generated_color(i)
	} else {
		self.ColorTable[i] = val
	}
}

// Go back to the configured value for the color i of the palette
func (self *ColorProfile) ResetColor(i uint8) {
	self.ColorTable[i] = self.OrigColorTable[i]
	self.ColorTableMask[i>>6] &^= 1 << (i & 63)
	self.Dirty = true
}

// Go back to the configured palette
func (self *ColorProfile) ResetColorTable() {
	self.ColorTable = self.OrigColorTable
	self.ColorTableMask = [4]uint64{}
	self.Dirty = true
}

// The color, opacity and whether it is set, of the transparent background color i, the
// opacity being that of the background if the color has none.
func (self *ColorProfile) TransparentBackgroundColor(i uint) (rgb uint32, opacity float32, is_set bool) {
	if i >= uint(len(self.TransparentColors)) {
		return
	}
	c := &self.ConfiguredTransparentColors[i]
	if o := &self.TransparentColors[i]; o.IsSet {
		c = o
	}
	if !c.IsSet {
		return
	}
	opacity = c.Opacity
	if opacity < 0 {
		opacity = self.BackgroundOpacity
	}
	return c.Color, opacity, true
}

// Set the transparent background color i, or remove the one set by the program if rgb is nil.
// The opacity is limited to the range -1 to 1, negative means use the opacity of the background.
func (self *ColorProfile) SetTransparentBackgroundColor(i uint, rgb *uint32, opacity float32) {
	if i >= uint(len(self.TransparentColors)) {
		return
	}
	if rgb == nil {
		self.TransparentColors[i].IsSet = false
		return
	}
	// As the macros in C, so that NaN is treated as larger than 1
	if !(opacity < 1) {
		opacity = 1
	}
	if !(opacity > -1) {
		opacity = -1
	}
	self.TransparentColors[i] = TransparentDynamicColor{Color: *rgb, Opacity: opacity, IsSet: true}
}

func (self *ColorProfile) push_onto_stack_at(i uint) {
	self.stack[i] = color_stack_entry{self.Overridden, self.TransparentColors, self.ColorTable, self.ColorTableMask, self.MarkColors}
}

func (self *ColorProfile) copy_from_stack_at(i uint) {
	e := &self.stack[i]
	self.Overridden, self.TransparentColors, self.ColorTable, self.ColorTableMask, self.MarkColors = e.dynamic_colors, e.transparent_colors, e.color_table, e.color_table_mask, e.mark_colors
	// Only the colors set by the program are restored, the others are the current configured colors
	self.resolve_current()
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
