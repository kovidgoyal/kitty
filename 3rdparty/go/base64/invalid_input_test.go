// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package base64

import (
	"bytes"
	stdbase64 "encoding/base64"
	"fmt"
	"testing"
)

var _ = fmt.Print

// Every byte at every position of the vectorized and scalar loops must be decoded, or rejected, as the standard library does
func TestDecodeAllBytesAtAllPositions(t *testing.T) { check_all_bytes_at_all_positions(t) }

func check_all_bytes_at_all_positions(t *testing.T) {
	t.Helper()
	const size = 64 + 32 // enough for one iteration of the largest loop and some of the smaller ones
	for _, tc := range []struct {
		name     string
		enc      *Encoding
		expected *stdbase64.Encoding
	}{
		{"std", RawStdEncoding, stdbase64.RawStdEncoding}, {"url", RawURLEncoding, stdbase64.RawURLEncoding},
	} {
		src := make([]byte, size)
		for i := range src {
			src[i] = tc.enc.encode[(i*7+3)%64]
		}
		actual, expected := make([]byte, size), make([]byte, size)
		for pos := range src {
			orig := src[pos]
			for b := range 256 {
				src[pos] = byte(b)
				n, err := tc.enc.Decode(actual, src)
				en, eerr := tc.expected.Decode(expected, src)
				if n != en || (err == nil) != (eerr == nil) || !bytes.Equal(actual[:n], expected[:en]) {
					t.Fatalf("%s: byte 0x%x at %d: decoded %d bytes with error: %v instead of %d bytes with error: %v", tc.name, b, pos, n, err, en, eerr)
				}
				if err != nil && err.Error() != eerr.Error() {
					t.Fatalf("%s: byte 0x%x at %d: %v != %v", tc.name, b, pos, err, eerr)
				}
			}
			src[pos] = orig
		}
	}
}
