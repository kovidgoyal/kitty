package wcswidth

import (
	"fmt"
	"strings"
	"testing"

	_ "embed"

	"github.com/google/go-cmp/cmp"

	"github.com/kovidgoyal/kitty"
)

var _ = fmt.Print

func TestSplitIntoGraphemes(t *testing.T) {
	var m = map[string][]string{
		" \u0308 ": {" \u0308", " "},
		"abc":      {"a", "b", "c"},
	}
	for text, expected := range m {
		if diff := cmp.Diff(expected, SplitIntoGraphemes(text)); diff != "" {
			t.Fatalf("Failed to split %#v into graphemes: %s", text, diff)
		}
	}
	tests, err := kitty.LoadGraphemeBreakTests()
	if err != nil {
		t.Fatal(err)
	}
	for i, x := range tests {
		text := strings.Join(x.Data, "")
		actual := SplitIntoGraphemes(text)
		if diff := cmp.Diff(x.Data, actual); diff != "" {
			t.Fatalf("Failed test #%d: split %#v into graphemes (%s): %s", i, text, x.Comment, diff)
		}
	}
}

func TestCharDrawInfo(t *testing.T) {
	check := func(ch rune) {
		expected := CharPropsFor(ch)
		props, property := CharPropsAndSegmentationPropertyFor(ch)
		if props != expected || property != expected.GraphemeSegmentationProperty() {
			t.Fatalf("Wrong properties for 0x%x: %v %d", ch, props, property)
		}
		width := expected.Width()
		if width < 0 {
			width = 1
		}
		if expected.Is_invalid() != 0 || width > 2 {
			width = 0
		}
		if info := CharDrawInfoFor(ch); int(info.Cells) != width || info.GraphemeSegmentationProperty != property {
			t.Fatalf("Wrong draw info for 0x%x: %+v", ch, info)
		}
	}
	for ch := rune(0); ch <= 0x110000; ch++ {
		check(ch)
	}
	check(-1)
	check(0x7fffffff)
	var a, b GraphemeSegmentationResult
	for _, ch := range "a\u0301🇮🇳🇮क\u094dष\u093f👨\u200d👩\r\n각x" {
		p := CharPropsFor(ch)
		if a, b = a.Step(p), b.StepForProperty(p.GraphemeSegmentationProperty()); a != b {
			t.Fatalf("Different segmentation at %q: %v != %v", ch, a, b)
		}
	}
}
