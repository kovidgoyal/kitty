// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd

package simdstring

import (
	"bytes"
	"os"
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

func TestAVX2IsUsed(t *testing.T) {
	for godebug, expected := range map[string]bool{
		"": false, "simd=": false, "simd=+": false, "xsimd=128": false, "cpu.avx512f=off": false,
		"simd=128": true, "simd=+128": true, "a=b,simd=0,c=d": true, "simd=128,simd=": false,
	} {
		if actual := vector_size_requested(godebug); actual != expected {
			t.Fatalf("vector_size_requested(%q) = %v", godebug, actual)
		}
	}
	if archsimd.X86.AVX2() && !vector_size_requested(os.Getenv("GODEBUG")) && !Have256bit {
		t.Fatalf("AVX2 is available but the vector size is: %d", VectorSize)
	}
}
