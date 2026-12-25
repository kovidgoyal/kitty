// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd

package simdstring

import (
	"simd/archsimd"
	"unsafe"
)

// The amd64 specific operations used by utf8_decode_simd.go

// Shift counts are constants, compiled to shifts by an immediate, with
// negative counts for right shifts
type shift_count16 int16
type shift_count32 int32

func make_shift_count16(n int16) shift_count16 { return shift_count16(n) }
func make_shift_count32(n int32) shift_count32 { return shift_count32(n) }

func shift16(v archsimd.Uint16x8, n shift_count16) archsimd.Uint16x8 {
	if n < 0 {
		return v.ShiftAllRight(uint64(-n))
	}
	return v.ShiftAllLeft(uint64(n))
}

func shift32(v archsimd.Uint32x4, n shift_count32) archsimd.Uint32x4 {
	if n < 0 {
		return v.ShiftAllRight(uint64(-n))
	}
	return v.ShiftAllLeft(uint64(n))
}

// PSHUFB gives zero for indices with the high bit set and uses only the low
// four bits of the others
func lookup16(table, indices archsimd.Uint8x16) archsimd.Uint8x16 {
	return table.PermuteOrZero(indices.BitsToInt8())
}

// archsimd.BroadcastUint8x16() and BroadcastInt8x16() use VPBROADCASTB, which
// needs AVX2, while 16 byte vectors are also used on CPUs with only AVX
func broadcast_uint8x16(x uint8) archsimd.Uint8x16 {
	if archsimd.X86.AVX2() {
		return archsimd.BroadcastUint8x16(x)
	}
	return broadcast_uint8x16_avx(x)
}

// VPSHUFB with all indices zero
func broadcast_uint8x16_avx(x uint8) archsimd.Uint8x16 {
	return archsimd.Uint8x16{}.SetElem(0, x).PermuteOrZero(archsimd.Int8x16{})
}

func broadcast_int8x16(x int8) archsimd.Int8x16 {
	return broadcast_uint8x16(uint8(x)).BitsToInt8()
}

// There are no 8 bit shifts
func high_nibbles(v, low_nibble archsimd.Uint8x16) archsimd.Uint8x16 {
	return v.ReshapeToUint16s().ShiftAllRight(4).ReshapeToUint8s().And(low_nibble)
}

func any_true(m archsimd.Mask8x16) bool { return m.ToBits() != 0 }

func any_nonzero(v archsimd.Uint8x16) bool { return !v.IsZero() }

func all_ascii(v archsimd.Uint8x16) bool {
	return v.BitsToInt8().Less(archsimd.Int8x16{}).ToBits() == 0
}

func widen_lo4(v archsimd.Uint8x16) archsimd.Uint32x4 { return v.ExtendLo4ToUint32() }

// Store the eight 16 bit values in v as the code points at out + off
func store_u16_as_u32(out unsafe.Pointer, off int, v archsimd.Uint16x8) {
	store4(out, off, v.ExtendLo4ToUint32())
	store4(out, off+4, high_half(v.ReshapeToUint8s()).ReshapeToUint16s().ExtendLo4ToUint32())
}

// The high half of v moved to its low half
func high_half(v archsimd.Uint8x16) archsimd.Uint8x16 {
	q := v.ReshapeToUint64s()
	return q.InterleaveHi(q).ReshapeToUint8s()
}

// v shifted towards its start by four bytes, at least in its low half
func next4(v archsimd.Uint8x16) archsimd.Uint8x16 {
	return v.ReshapeToUint64s().ShiftAllRight(32).ReshapeToUint8s()
}

// Store the sixteen bytes in v as the code points at out + off
func store_u8_as_u32(out unsafe.Pointer, off int, v archsimd.Uint8x16) {
	h := high_half(v)
	store4(out, off, v.ExtendLo4ToUint32())
	store4(out, off+4, next4(v).ExtendLo4ToUint32())
	store4(out, off+8, h.ExtendLo4ToUint32())
	store4(out, off+12, next4(h).ExtendLo4ToUint32())
}

// Converting bytes to code points is limited by the shuffle unit, so the
// block decoder stores code points using the widest available vectors. They
// are slower for the short runs of text decoded in chunks.
var utf8_vector_size = simd_vector_size()

func store_u16_as_u32_wide(out unsafe.Pointer, off int, v archsimd.Uint16x8) {
	if utf8_vector_size >= 32 {
		v.ExtendToUint32().StoreArray((*[8]uint32)(unsafe.Add(out, 4*off)))
	} else {
		store_u16_as_u32(out, off, v)
	}
}

func store_u8_as_u32_wide(out unsafe.Pointer, off int, v archsimd.Uint8x16) {
	switch {
	case utf8_vector_size >= 64:
		v.ExtendToUint32().StoreArray((*[16]uint32)(unsafe.Add(out, 4*off)))
	case utf8_vector_size >= 32:
		v.ExtendLo8ToUint32().StoreArray((*[8]uint32)(unsafe.Add(out, 4*off)))
		high_half(v).ExtendLo8ToUint32().StoreArray((*[8]uint32)(unsafe.Add(out, 4*off+32)))
	default:
		store_u8_as_u32(out, off, v)
	}
}

// The compiler does not insert VZEROUPPER after using 256 and 512 bit
// vectors, https://github.com/golang/go/issues/83344, without it, the SSE
// instructions it uses for 128 bit vectors are slower
func clear_upper_bits() {
	if utf8_vector_size > 16 {
		archsimd.ClearAVXUpperBits()
	}
}

const utf8_bitmask_bits_per_byte = 1

func bitmask(m archsimd.Mask8x16, _ shift_count16) uint64 { return uint64(m.ToBits()) }

// Loaded rather than broadcast as this is used in the inner loop of the decoder
var utf8_max_continuation = [16]int8{-64, -64, -64, -64, -64, -64, -64, -64, -64, -64, -64, -64, -64, -64, -64, -64}

// Returns a bitmask of the continuation bytes in the 64 bytes of v0-v3
func continuation_mask(v0, v1, v2, v3 archsimd.Uint8x16, _ shift_count16) uint64 {
	// Continuation bytes are less than -64 as signed bytes
	max_continuation := archsimd.LoadInt8x16Array(&utf8_max_continuation)
	m := func(v archsimd.Uint8x16) uint64 {
		return uint64(v.BitsToInt8().Less(max_continuation).ToBits())
	}
	return m(v0) | m(v1)<<16 | m(v2)<<32 | m(v3)<<48
}
