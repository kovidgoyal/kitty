// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd

package simdstring

import (
	"math/bits"
	"simd"
	"simd/archsimd"
)

// Implementations using the arm64 specific simd/archsimd package. These are
// faster than the vector size agnostic code in simd.go because the portable
// API has no way to turn a mask into a bitmask, so it has to be stored to
// memory and scanned, on every loop iteration. Here, NEON instructions are
// used to turn the mask into a 64 bit integer with four bits per byte, the
// equivalent of the commonly used SHRN trick.

// SIMD implementations available at runtime, fastest first
func simd_impls() []*impl_set {
	if simd_vector_size() == 0 {
		// emulated, slower than scalar code
		return nil
	}
	return []*impl_set{{
		"neon",
		index_byte_neon, func(t string, b byte) int { return index_byte_neon(bytes_of_string(t), b) },
		index_byte2_neon, func(t string, a, b byte) int { return index_byte2_neon(bytes_of_string(t), a, b) },
		index_c0_neon, func(t string) int { return index_c0_neon(bytes_of_string(t)) },
		not_index_byte_neon, func(t string, b byte) int { return not_index_byte_neon(bytes_of_string(t), b) },
		not_index_byte2_neon, func(t string, a, b byte) int { return not_index_byte2_neon(bytes_of_string(t), a, b) },
		index_byte_pair_neon,
		index_difference_neon, last_index_difference_neon,
	}, portable_impl()}
}

// Return a 64 bit integer with four bits set for every true lane in m.
// Each 16 bit lane of the mask is shifted right by 4 and its low byte kept,
// so that the low byte has its low nibble from the even 8 bit lane and its
// high nibble from the odd 8 bit lane. shr4 must be all -4, it is passed
// in, as ShiftAllRight() is compiled to a shift by a vector (USHL) that is
// re-created on every call, even in loops.
func nibble_mask(m archsimd.Mask8x16, shr4 archsimd.Int16x8) uint64 {
	v := m.ToInt8x16().ToBits().ReshapeToUint16s().Shift(shr4).ReshapeToUint8s()
	return v.ConcatEven(v).ReshapeToUint64s().GetElem(0)
}

// Return a nibble mask with the nibbles for the first n bytes set
func valid_nibbles(n int) uint64 { return ^uint64(0) >> (64 - 4*uint(n)) }

// The equivalent of short_index16() for a nibble mask
func short_nibble_index(m uint64, k, l int) int {
	low := valid_nibbles(k)
	return found_at_nibble(0, m&low|(m>>uint(4*k)&low)<<uint(4*(l-k)))
}

// Return off + index of the lowest set nibble in m or -1 if m is zero
func found_at_nibble(off int, m uint64) int {
	if m == 0 {
		return -1
	}
	return off + bits.TrailingZeros64(m)>>2
}

// All the implementations below work the same way: the first vector is
// loaded from the start of data, then vectors are loaded from aligned
// addresses and finally the last vector is loaded from the end of data. These
// loads overlap, which is harmless, as the overlapping bytes are known to not
// match. Data shorter than a vector is loaded with a zero filled partial load
// and nibbles for the zero filled bytes are discarded with valid_nibbles.

func index_byte_neon(data []byte, b byte) int {
	n := archsimd.BroadcastUint8x16(b)
	shr4 := archsimd.BroadcastInt16x8(-4)
	if len(data) < 16 {
		v, l := archsimd.LoadUint8x16Part(data)
		return found_at_nibble(0, nibble_mask(v.Equal(n), shr4)&valid_nibbles(l))
	}
	v := archsimd.LoadUint8x16(data)
	if m := nibble_mask(v.Equal(n), shr4); m != 0 {
		return bits.TrailingZeros64(m) >> 2
	}
	last := len(data) - 16
	for i := aligned_start(data, 16); i < last; i += 16 {
		v := archsimd.LoadUint8x16(data[i:])
		if m := nibble_mask(v.Equal(n), shr4); m != 0 {
			return i + bits.TrailingZeros64(m)>>2
		}
	}
	v = archsimd.LoadUint8x16(data[last:])
	return found_at_nibble(last, nibble_mask(v.Equal(n), shr4))
}

func index_byte2_neon(data []byte, a, b byte) int {
	na, nb := archsimd.BroadcastUint8x16(a), archsimd.BroadcastUint8x16(b)
	shr4 := archsimd.BroadcastInt16x8(-4)
	if len(data) < 16 {
		v, l := archsimd.LoadUint8x16Part(data)
		return found_at_nibble(0, nibble_mask(v.Equal(na).Or(v.Equal(nb)), shr4)&valid_nibbles(l))
	}
	v := archsimd.LoadUint8x16(data)
	if m := nibble_mask(v.Equal(na).Or(v.Equal(nb)), shr4); m != 0 {
		return bits.TrailingZeros64(m) >> 2
	}
	last := len(data) - 16
	for i := aligned_start(data, 16); i < last; i += 16 {
		v := archsimd.LoadUint8x16(data[i:])
		if m := nibble_mask(v.Equal(na).Or(v.Equal(nb)), shr4); m != 0 {
			return i + bits.TrailingZeros64(m)>>2
		}
	}
	v = archsimd.LoadUint8x16(data[last:])
	return found_at_nibble(last, nibble_mask(v.Equal(na).Or(v.Equal(nb)), shr4))
}

func index_c0_neon(data []byte) int {
	space, del := archsimd.BroadcastUint8x16(' '), archsimd.BroadcastUint8x16(0x7f)
	shr4 := archsimd.BroadcastInt16x8(-4)
	if len(data) < 16 {
		v, l := archsimd.LoadUint8x16Part(data)
		return found_at_nibble(0, nibble_mask(v.Less(space).Or(v.Equal(del)), shr4)&valid_nibbles(l))
	}
	v := archsimd.LoadUint8x16(data)
	if m := nibble_mask(v.Less(space).Or(v.Equal(del)), shr4); m != 0 {
		return bits.TrailingZeros64(m) >> 2
	}
	last := len(data) - 16
	for i := aligned_start(data, 16); i < last; i += 16 {
		v := archsimd.LoadUint8x16(data[i:])
		if m := nibble_mask(v.Less(space).Or(v.Equal(del)), shr4); m != 0 {
			return i + bits.TrailingZeros64(m)>>2
		}
	}
	v = archsimd.LoadUint8x16(data[last:])
	return found_at_nibble(last, nibble_mask(v.Less(space).Or(v.Equal(del)), shr4))
}

func not_index_byte_neon(data []byte, b byte) int {
	n := archsimd.BroadcastUint8x16(b)
	shr4 := archsimd.BroadcastInt16x8(-4)
	if len(data) < 16 {
		v, l := archsimd.LoadUint8x16Part(data)
		return found_at_nibble(0, ^nibble_mask(v.Equal(n), shr4)&valid_nibbles(l))
	}
	v := archsimd.LoadUint8x16(data)
	if m := ^nibble_mask(v.Equal(n), shr4); m != 0 {
		return bits.TrailingZeros64(m) >> 2
	}
	last := len(data) - 16
	for i := aligned_start(data, 16); i < last; i += 16 {
		v := archsimd.LoadUint8x16(data[i:])
		if m := ^nibble_mask(v.Equal(n), shr4); m != 0 {
			return i + bits.TrailingZeros64(m)>>2
		}
	}
	v = archsimd.LoadUint8x16(data[last:])
	return found_at_nibble(last, ^nibble_mask(v.Equal(n), shr4))
}

func not_index_byte2_neon(data []byte, a, b byte) int {
	na, nb := archsimd.BroadcastUint8x16(a), archsimd.BroadcastUint8x16(b)
	shr4 := archsimd.BroadcastInt16x8(-4)
	if len(data) < 16 {
		v, l := archsimd.LoadUint8x16Part(data)
		return found_at_nibble(0, ^nibble_mask(v.Equal(na).Or(v.Equal(nb)), shr4)&valid_nibbles(l))
	}
	v := archsimd.LoadUint8x16(data)
	if m := ^nibble_mask(v.Equal(na).Or(v.Equal(nb)), shr4); m != 0 {
		return bits.TrailingZeros64(m) >> 2
	}
	last := len(data) - 16
	for i := aligned_start(data, 16); i < last; i += 16 {
		v := archsimd.LoadUint8x16(data[i:])
		if m := ^nibble_mask(v.Equal(na).Or(v.Equal(nb)), shr4); m != 0 {
			return i + bits.TrailingZeros64(m)>>2
		}
	}
	v = archsimd.LoadUint8x16(data[last:])
	return found_at_nibble(last, ^nibble_mask(v.Equal(na).Or(v.Equal(nb)), shr4))
}

// first_true and first_false are used only by the portable implementations
// in simd.go, which on arm64 are only used for emulation.
func first_true(m simd.Mask8s) int  { return first_true_portable(m) }
func first_false(m simd.Mask8s) int { return first_false_portable(m) }

// Find a immediately followed by b, comparing the vector at every position
// with a and the one at the next position with b
func index_byte_pair_neon(data []byte, a, b byte) int {
	// the number of positions at which the pair can start
	l := len(data) - 1
	if l < 1 {
		return -1
	}
	na, nb := archsimd.BroadcastUint8x16(a), archsimd.BroadcastUint8x16(b)
	shr4 := archsimd.BroadcastInt16x8(-4)
	if l < 16 {
		// not LoadUint8x16Part(), which is not inlined
		v, k := load_short16(data[:l])
		u, _ := load_short16(data[1:])
		return short_nibble_index(nibble_mask(v.Equal(na).And(u.Equal(nb)), shr4), k, l)
	}
	v, u := archsimd.LoadUint8x16(data), archsimd.LoadUint8x16(data[1:])
	if m := nibble_mask(v.Equal(na).And(u.Equal(nb)), shr4); m != 0 {
		return bits.TrailingZeros64(m) >> 2
	}
	last := l - 16
	for i := aligned_start(data, 16); i < last; i += 16 {
		v, u := archsimd.LoadUint8x16(data[i:]), archsimd.LoadUint8x16(data[i+1:])
		if m := nibble_mask(v.Equal(na).And(u.Equal(nb)), shr4); m != 0 {
			return i + bits.TrailingZeros64(m)>>2
		}
	}
	v, u = archsimd.LoadUint8x16(data[last:]), archsimd.LoadUint8x16(data[last+1:])
	return found_at_nibble(last, nibble_mask(v.Equal(na).And(u.Equal(nb)), shr4))
}

func index_difference_neon(a, b []byte) int {
	l := len(a)
	if l < 16 {
		return index_difference_scalar(a, b)
	}
	b = b[:l]
	shr4 := archsimd.BroadcastInt16x8(-4)
	last := l - 16
	for i := 0; i < last; i += 16 {
		if m := ^nibble_mask(archsimd.LoadUint8x16(a[i:]).Equal(archsimd.LoadUint8x16(b[i:])), shr4); m != 0 {
			return i + bits.TrailingZeros64(m)>>2
		}
	}
	return found_at_nibble(last, ^nibble_mask(archsimd.LoadUint8x16(a[last:]).Equal(archsimd.LoadUint8x16(b[last:])), shr4))
}

func last_index_difference_neon(a, b []byte) int {
	l := len(a)
	if l < 16 {
		return last_index_difference_scalar(a, b)
	}
	b = b[:l]
	shr4 := archsimd.BroadcastInt16x8(-4)
	for i := l - 16; i > 0; i -= 16 {
		if m := ^nibble_mask(archsimd.LoadUint8x16(a[i:]).Equal(archsimd.LoadUint8x16(b[i:])), shr4); m != 0 {
			return i + (bits.Len64(m)-1)>>2
		}
	}
	if m := ^nibble_mask(archsimd.LoadUint8x16(a).Equal(archsimd.LoadUint8x16(b)), shr4); m != 0 {
		return (bits.Len64(m) - 1) >> 2
	}
	return -1
}

func reinterpret_as_bytes(v archsimd.Uint64x2) archsimd.Uint8x16 { return v.ReshapeToUint8s() }
