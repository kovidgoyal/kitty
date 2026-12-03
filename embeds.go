package kitty

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
)

var _ = fmt.Print

//go:embed logo/kitty.png
var KittyLogoAsPNGData []byte

//go:embed kitty_tests/GraphemeBreakTest.json
var grapheme_break_test_data []byte

type GraphemeBreakTest struct {
	Data    []string `json:"data"`
	Comment string   `json:"comment"`
}

func LoadGraphemeBreakTests() (ans []GraphemeBreakTest, err error) {
	if err := json.Unmarshal(grapheme_break_test_data, &ans); err != nil {
		return nil, fmt.Errorf("Failed to parse GraphemeBreakTest JSON with error: %s", err)
	}
	return
}

//go:embed kitty_tests/utf8_decode_tests.json
var utf8_decode_test_data []byte

// A byte string in the UTF-8 decoder test data, written as the contents of a
// Go string literal, with printable ASCII and valid UTF-8 as is and \xNN
// escapes for everything else
type UTF8TestBytes []byte

func (s *UTF8TestBytes) UnmarshalJSON(data []byte) error {
	var escaped string
	if err := json.Unmarshal(data, &escaped); err != nil {
		return err
	}
	q, err := strconv.Unquote(`"` + escaped + `"`)
	if err != nil {
		return fmt.Errorf("Invalid escaped byte string: %#v with error: %w", escaped, err)
	}
	*s = UTF8TestBytes(q)
	return nil
}

type UTF8ExpectedDecodeTest struct {
	Input UTF8TestBytes
	// The decoded text with U+001B where an ESC was found
	Output string
}

func (t *UTF8ExpectedDecodeTest) UnmarshalJSON(data []byte) error {
	var pair []json.RawMessage
	if err := json.Unmarshal(data, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return fmt.Errorf("Expected decode test is not an [input, output] pair: %s", data)
	}
	if err := json.Unmarshal(pair[0], &t.Input); err != nil {
		return err
	}
	return json.Unmarshal(pair[1], &t.Output)
}

// The test data shared by the UTF-8 decoders in kitty/simd-string.c and
// tools/simdstring, see kitty_tests/utf8_decode_tests.json for a description
type UTF8DecodeTests struct {
	Expected []struct {
		Comment string                   `json:"comment"`
		Cases   []UTF8ExpectedDecodeTest `json:"cases"`
	} `json:"expected"`
	Consistency []struct {
		Comment string `json:"comment"`
		Repeat  []int  `json:"repeat"`
		Cases   []struct {
			Parts  []UTF8TestBytes `json:"parts"`
			Repeat []int           `json:"repeat"`
		} `json:"cases"`
	} `json:"consistency"`
	Sliding []struct {
		Comment   string            `json:"comment"`
		Pad       UTF8TestBytes     `json:"pad"`
		Positions []int             `json:"positions"`
		Suffixes  []UTF8TestBytes   `json:"suffixes"`
		Seqs      [][]UTF8TestBytes `json:"seqs"`
	} `json:"sliding"`
	Alphabets map[string][]UTF8TestBytes `json:"alphabets"`
}

func LoadUTF8DecodeTests() (ans *UTF8DecodeTests, err error) {
	ans = &UTF8DecodeTests{}
	if err = json.Unmarshal(utf8_decode_test_data, ans); err != nil {
		return nil, fmt.Errorf("Failed to parse UTF-8 decode test JSON with error: %w", err)
	}
	return
}
