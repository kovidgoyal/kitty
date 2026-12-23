// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"math/rand/v2"
	"strings"
	"testing"
)

const base64_alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

// The simplest possible implementation of what decode_base64_payload() does
func decode_base64_slowly(src []byte) (ans []byte) {
	var acc, num_bits uint32
	for _, ch := range src {
		v := strings.IndexByte(base64_alphabet, ch)
		if v < 0 {
			break
		}
		acc = acc<<6 | uint32(v)
		if num_bits += 6; num_bits >= 8 {
			num_bits -= 8
			ans = append(ans, byte(acc>>num_bits))
		}
	}
	return
}

func TestDecodeBase64Payload(t *testing.T) {
	p := &Parser{}
	check := func(src []byte) {
		if expected, actual := decode_base64_slowly(src), p.decode_base64_payload(src); !bytes.Equal(expected, actual) {
			t.Fatalf("Failed for %q: expected: %x != actual: %x", src, expected, actual)
		}
	}
	rng := rand.New(rand.NewPCG(1, 2))
	// long enough to use the vectorized code
	for size := range 200 {
		src := make([]byte, size)
		for i := range src {
			src[i] = base64_alphabet[rng.IntN(len(base64_alphabet))]
		}
		check(src)
		for _, invalid := range []byte{'=', '\r', '\n', ' ', 0, 0x80, 0xc1, 0xff, '-'} {
			if size > 0 {
				pos := rng.IntN(size)
				orig := src[pos]
				src[pos] = invalid
				check(src)
				src[pos] = orig
			}
			check(append(bytes.Clone(src), invalid, invalid))
		}
	}
	// all positions of up to two invalid chars in short data
	for size := range 14 {
		for first := range size {
			for second := range size {
				for _, invalid := range []string{"\n\n", "\r=", "=\n", "\n!"} {
					src := []byte(base64_alphabet[size : 2*size])
					src[first], src[second] = invalid[0], invalid[1]
					check(src)
				}
			}
		}
	}
}
