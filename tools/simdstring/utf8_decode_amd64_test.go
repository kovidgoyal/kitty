// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd

package simdstring

import (
	"bytes"
	"simd/archsimd"
	"testing"
)

// The fallback is otherwise only run on CPUs without AVX2
func TestBroadcastWithoutAVX2(t *testing.T) {
	if !archsimd.X86.AVX() {
		t.Skip("CPU does not have AVX")
	}
	var actual [16]byte
	for x := range 256 {
		broadcast_uint8x16_avx(uint8(x)).StoreArray(&actual)
		if expected := bytes.Repeat([]byte{byte(x)}, len(actual)); !bytes.Equal(expected, actual[:]) {
			t.Fatalf("Broadcasting %d gave: %v", x, actual)
		}
	}
}
