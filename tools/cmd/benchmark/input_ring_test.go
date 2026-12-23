// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package benchmark

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"testing"
)

// All the data must be parsed, in order, whether the buffer is mostly full or mostly empty
//
//kitty:race
func TestBenchmarkInputRing(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	data := make([]byte, 20000)
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	failure := errors.New("failed")
	for _, size := range []int{1, 7, 64, 4096, 2 * len(data)} {
		for _, expected_err := range []error{nil, failure} {
			ring := new_input_ring(size)
			src, chunk := data, 0
			go ring.fill(func(buf []byte) (int, error) {
				if len(src) == 0 {
					return 0, expected_err
				}
				chunk = chunk%100 + 1
				n := copy(buf[:min(chunk, len(buf))], src)
				src = src[n:]
				return n, nil
			})
			var got []byte
			err := ring.drain(func(chunk []byte) { got = append(got, chunk...) })
			if err != expected_err {
				t.Fatalf("size %d: the error is %v instead of %v", size, err, expected_err)
			}
			if !bytes.Equal(got, data) {
				t.Fatalf("size %d: the data was changed", size)
			}
		}
	}
}
