package wcswidth

import (
	"fmt"
	"iter"
	"unsafe"
)

var _ = fmt.Print

func ensure_char_in_range(value uint32) uint32 {
	// Branchless: if (value > MAX_UNICODE) value = 0
	diff := int64(value) - UNICODE_LIMIT
	// The right shift gives all ones for negative diff and all zeros for positive diff
	mask := uint32(diff >> 63)
	return value & mask
}

func CharPropsFor(ch rune) CharProps {
	q := ensure_char_in_range(uint32(ch))
	return charprops_for(q)
}

func IteratorOverGraphemes(text string) iter.Seq[string] {
	var s GraphemeSegmentationResult
	start_pos := 0
	return func(yield func(string) bool) {
		for pos, ch := range text {
			if s = s.Step(CharPropsFor(ch)); s.Add_to_current_cell() == 0 {
				if !yield(text[start_pos:pos]) {
					return
				}
				start_pos = pos
			}
		}
		if start_pos < len(text) {
			yield(text[start_pos:])
		}
	}
}

func SplitIntoGraphemes(text string) []string {
	ans := make([]string, 0, len(text))
	for t := range IteratorOverGraphemes(text) {
		ans = append(ans, t)
	}
	return ans
}

func (s *GraphemeSegmentationResult) Reset() {
	*s = 0
}

func (s GraphemeSegmentationResult) Step(ch CharProps) GraphemeSegmentationResult {
	key := grapheme_segmentation_key(s, ch)
	return graphemesegmentationresult_for(key)
}

// Step() for a char whose GraphemeSegmentationProperty() is property, which is the only thing about it that matters
func (s GraphemeSegmentationResult) StepForProperty(property uint8) GraphemeSegmentationResult {
	return graphemesegmentationresult_for(uint16(s.State())<<7 | uint16(property))
}

// The parts of CharProps needed to draw a char, cheaper to look up and use than CharProps itself. Matches CharDrawInfo in
// kitty/char-props.h
type CharDrawInfo struct {
	// The number of cells the char occupies, with East Asian ambiguous width chars being narrow, or zero for chars that
	// are invalid, zero width or wider than two cells.
	Cells                        uint8
	GraphemeSegmentationProperty uint8
}

type char_props_and_draw_info struct {
	props CharProps
	CharDrawInfo
}

// Indexed like charprops_t3, with room for all values of the index, so that it needs no bounds check
var char_draw_info_table = func() (ans [256]char_props_and_draw_info) {
	for i, p := range charprops_t3 {
		ans[i].props = p
		ans[i].GraphemeSegmentationProperty = p.GraphemeSegmentationProperty()
		width := p.Width()
		if width < 0 {
			width = 1 // East Asian ambiguous width
		}
		if p.Is_invalid() == 0 && width <= 2 {
			ans[i].Cells = uint8(width)
		}
	}
	return
}()

func char_props_and_draw_info_for(ch rune) *char_props_and_draw_info {
	q := ensure_char_in_range(uint32(ch))
	// q is less than UNICODE_LIMIT and the values in the first table are those of valid blocks of the second
	block := *(*uint8)(unsafe.Add(unsafe.Pointer(&charprops_t1), q>>charprops_shift))
	idx := uint32(block)<<charprops_shift | q&charprops_mask
	return &char_draw_info_table[*(*uint8)(unsafe.Add(unsafe.Pointer(&charprops_t2), idx))]
}

func CharDrawInfoFor(ch rune) CharDrawInfo { return char_props_and_draw_info_for(ch).CharDrawInfo }

// CharPropsFor() along with the GraphemeSegmentationProperty() of the char, for less than the price of calling both
func CharPropsAndSegmentationPropertyFor(ch rune) (CharProps, uint8) {
	p := char_props_and_draw_info_for(ch)
	return p.props, p.GraphemeSegmentationProperty
}

func Runewidth(code rune) int {
	return CharPropsFor(code).Width()
}

func IsEmojiPresentationBase(code rune) bool {
	return CharPropsFor(code).Is_emoji_presentation_base() == 1
}
