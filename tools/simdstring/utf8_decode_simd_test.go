// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd && (amd64 || arm64)

package simdstring

import (
	"bytes"
	"slices"
	"testing"
)

func TestUTF8DecodeBlocksAreUsed(t *testing.T) {
	if simd_vector_size() == 0 {
		t.Skip("CPU has no usable SIMD instructions")
	}
	// The block decoder must decode all but the tail of valid text, falling
	// back to decoding chunks would give correct results, only slower
	for _, run := range append(utf8_test_alphabet(t, "runs"), utf8_test_alphabet(t, "valid")...) {
		src := bytes.Repeat([]byte(run), 1+1000/len(run))
		out := make([]rune, len(src)+utf8_output_slack)
		consumed, produced := utf8_decode_valid_blocks(out, src)
		if len(src)-consumed >= 64+16 {
			t.Fatalf("Only %d of %d bytes of %q were decoded", consumed, len(src), run)
		}
		if expected := []rune(string(src[:consumed])); !slices.Equal(out[:produced], expected) {
			t.Fatalf("Decoding of %q failed\nexpected: %q\nactual:   %q", run, string(expected), string(out[:produced]))
		}
	}
}
