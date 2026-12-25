// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd

package simdstring

import (
	"simd/archsimd"
	"unsafe"
)

// The arm64 specific operations used by utf8_decode_simd.go

// Bit shifts are compiled to shifts by a vector (USHL) that is re-created on
// every use, even in loops, so shift counts are vectors, created outside
// loops, with negative counts for right shifts.
type shift_count16 = archsimd.Int16x8
type shift_count32 = archsimd.Int32x4

func make_shift_count16(n int16) shift_count16 { return archsimd.BroadcastInt16x8(n) }
func make_shift_count32(n int32) shift_count32 { return archsimd.BroadcastInt32x4(n) }

func shift16(v archsimd.Uint16x8, n shift_count16) archsimd.Uint16x8 { return v.Shift(n) }
func shift32(v archsimd.Uint32x4, n shift_count32) archsimd.Uint32x4 { return v.Shift(n) }

func broadcast_uint8x16(x uint8) archsimd.Uint8x16 { return archsimd.BroadcastUint8x16(x) }

func broadcast_int8x16(x int8) archsimd.Int8x16 { return archsimd.BroadcastInt8x16(x) }

// NEON table lookups give zero for out of range indices
func lookup16(table, indices archsimd.Uint8x16) archsimd.Uint8x16 {
	return table.LookupOrZero(indices)
}

func high_nibbles(v, _ archsimd.Uint8x16) archsimd.Uint8x16 { return v.ShiftAllRight(4) }

func any_true(m archsimd.Mask8x16) bool { return m.ToInt8x16().ToBits().ReduceMax() != 0 }

func any_nonzero(v archsimd.Uint8x16) bool { return v.ReduceMax() != 0 }

func all_ascii(v archsimd.Uint8x16) bool { return v.ReduceMax() < 0x80 }

func widen_lo4(v archsimd.Uint8x16) archsimd.Uint32x4 {
	return v.ExtendLo8ToUint16().ExtendLo4ToUint32()
}

// Store the eight 16 bit values in v as the code points at out + off
func store_u16_as_u32(out unsafe.Pointer, off int, v archsimd.Uint16x8) {
	store4(out, off, v.ExtendLo4ToUint32())
	store4(out, off+4, shift_left_by_bytes(v.ReshapeToUint8s(), 8).ReshapeToUint16s().ExtendLo4ToUint32())
}

// Store the sixteen bytes in v as the code points at out + off, interleaving
// with zeros (ZIP1/ZIP2) needs fewer instructions than widening (UXTL)
func store_u8_as_u32(out unsafe.Pointer, off int, v archsimd.Uint8x16) {
	var z8 archsimd.Uint8x16
	var z16 archsimd.Uint16x8
	lo, hi := v.InterleaveLo(z8).ReshapeToUint16s(), v.InterleaveHi(z8).ReshapeToUint16s()
	store4(out, off, lo.InterleaveLo(z16).ReshapeToUint32s())
	store4(out, off+4, lo.InterleaveHi(z16).ReshapeToUint32s())
	store4(out, off+8, hi.InterleaveLo(z16).ReshapeToUint32s())
	store4(out, off+12, hi.InterleaveHi(z16).ReshapeToUint32s())
}

// There are only 128 bit vectors
func store_u16_as_u32_wide(out unsafe.Pointer, off int, v archsimd.Uint16x8) {
	store_u16_as_u32(out, off, v)
}
func store_u8_as_u32_wide(out unsafe.Pointer, off int, v archsimd.Uint8x16) {
	store_u8_as_u32(out, off, v)
}
func clear_upper_bits() {}

// See nibble_mask()
const utf8_bitmask_bits_per_byte = 4

func bitmask(m archsimd.Mask8x16, shr4 shift_count16) uint64 { return nibble_mask(m, shr4) }

var utf8_bit_weights = [16]uint8{1, 2, 4, 8, 16, 32, 64, 128, 1, 2, 4, 8, 16, 32, 64, 128}

// Returns a bitmask of the continuation bytes in the 64 bytes of v0-v3.
// NEON has no movemask, so the bytes of the comparison results are ANDed
// with the weight of their bit and the bytes of every group of eight are
// summed, with pairwise adds of 16 bit lanes, whose low and high bytes are
// then added. shr8 must be all -8.
func continuation_mask(v0, v1, v2, v3 archsimd.Uint8x16, shr8 shift_count16) uint64 {
	w := archsimd.LoadUint8x16Array(&utf8_bit_weights)
	// Continuation bytes are less than -64 as signed bytes
	max_continuation := archsimd.BroadcastInt8x16(-65 + 1)
	m := func(v archsimd.Uint8x16) archsimd.Uint16x8 {
		return v.BitsToInt8().Less(max_continuation).ToInt8x16().ToBits().And(w).ReshapeToUint16s()
	}
	s := m(v0).ConcatAddPairs(m(v1)).ConcatAddPairs(m(v2).ConcatAddPairs(m(v3)))
	return s.Add(s.Shift(shr8)).TruncToUint8().ReshapeToUint64s().GetElem(0)
}
