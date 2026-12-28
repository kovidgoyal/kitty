// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd

package pixelzstd

import "simd/archsimd"

// The kernels of the filter using vectors, what does not fill a vector is left
// to the scalar implementations. There are none for RGB pixels.

func split_3(r, g, b, src []byte) { split_3_scalar(r, g, b, src) }
func join_3(dst, r, g, b []byte)  { join_3_scalar(dst, r, g, b) }

func split_4(r, g, b, a, src []byte) {
	i := 0
	for ; i+16 <= len(g); i += 16 {
		s := src[4*i : 4*i+64]
		v0, v1 := archsimd.LoadUint8x16(s[0:16]), archsimd.LoadUint8x16(s[16:32])
		v2, v3 := archsimd.LoadUint8x16(s[32:48]), archsimd.LoadUint8x16(s[48:64])
		rb0, rb1 := v0.ConcatEven(v1), v2.ConcatEven(v3)
		ga0, ga1 := v0.ConcatOdd(v1), v2.ConcatOdd(v3)
		vg := ga0.ConcatEven(ga1)
		rb0.ConcatEven(rb1).Sub(vg).Store(r[i : i+16])
		vg.Store(g[i : i+16])
		rb0.ConcatOdd(rb1).Sub(vg).Store(b[i : i+16])
		ga0.ConcatOdd(ga1).Store(a[i : i+16])
	}
	split_4_scalar(r[i:], g[i:], b[i:], a[i:], src[4*i:])
}

func join_4(dst, r, g, b, a []byte) {
	i := 0
	for ; i+16 <= len(g); i += 16 {
		vg := archsimd.LoadUint8x16(g[i : i+16])
		vr, vb := archsimd.LoadUint8x16(r[i:i+16]).Add(vg), archsimd.LoadUint8x16(b[i:i+16]).Add(vg)
		va := archsimd.LoadUint8x16(a[i : i+16])
		rb_lo, rb_hi := vr.InterleaveLo(vb), vr.InterleaveHi(vb)
		ga_lo, ga_hi := vg.InterleaveLo(va), vg.InterleaveHi(va)
		d := dst[4*i : 4*i+64]
		rb_lo.InterleaveLo(ga_lo).Store(d[0:16])
		rb_lo.InterleaveHi(ga_lo).Store(d[16:32])
		rb_hi.InterleaveLo(ga_hi).Store(d[32:48])
		rb_hi.InterleaveHi(ga_hi).Store(d[48:64])
	}
	join_4_scalar(dst[4*i:], r[i:], g[i:], b[i:], a[i:])
}

func subtract_bytes(dst, src []byte) {
	src = src[:len(dst)]
	for ; len(dst) >= 16; dst, src = dst[16:], src[16:] {
		archsimd.LoadUint8x16(dst).Sub(archsimd.LoadUint8x16(src)).Store(dst)
	}
	subtract_bytes_scalar(dst, src)
}

func add_bytes(dst, src []byte) {
	src = src[:len(dst)]
	for ; len(dst) >= 16; dst, src = dst[16:], src[16:] {
		archsimd.LoadUint8x16(dst).Add(archsimd.LoadUint8x16(src)).Store(dst)
	}
	add_bytes_scalar(dst, src)
}
