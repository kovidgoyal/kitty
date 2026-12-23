// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd && (amd64 || arm64)

package simdstring

import (
	"encoding/binary"
	"simd/archsimd"
)

// Load 1 to 15 bytes into a vector without reading outside data. Returns
// the vector and k, the largest power of two <= len(data). The first k lanes
// are data[:k] and the next k lanes are data[len(data)-k:], overlapping.
func load_short16(data []byte) (archsimd.Uint8x16, int) {
	var lo, hi uint64
	l, k := len(data), 8
	switch {
	case l >= 8:
		lo, hi = binary.LittleEndian.Uint64(data), binary.LittleEndian.Uint64(data[l-8:])
	case l >= 4:
		lo, k = uint64(binary.LittleEndian.Uint32(data))|uint64(binary.LittleEndian.Uint32(data[l-4:]))<<32, 4
	case l >= 2:
		lo, k = uint64(binary.LittleEndian.Uint16(data))|uint64(binary.LittleEndian.Uint16(data[l-2:]))<<16, 2
	default:
		lo, k = uint64(data[0])*0x101, 1
	}
	return reinterpret_as_bytes(archsimd.Uint64x2{}.SetElem(0, lo).SetElem(1, hi)), k
}
