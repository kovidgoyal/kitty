// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd

package pixelzstd

import "simd/archsimd"

// The kernels of the filter using vectors, what does not fill a vector is left
// to the scalar implementations

var has_avx, has_avx2 = archsimd.X86.AVX(), archsimd.X86.AVX2()

// Gathers the bytes of each channel of four RGBA pixels, it is its own inverse
var transpose_bytes = [16]int8{0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15}

// The shuffles that split 16 RGB pixels in three vectors into one vector per
// channel, indexed by channel and then vector, and the ones that do the
// reverse, indexed by vector and then channel
var split_3_shuffles, join_3_shuffles = func() (split, join [3][3][16]int8) {
	for x := range 3 {
		for y := range 3 {
			for i := range 16 {
				split[x][y][i], join[x][y][i] = -1, -1
			}
		}
	}
	for i := range 48 {
		pixel, channel := i/3, i%3
		split[channel][i/16][pixel] = int8(i % 16)
		join[i/16][channel][i%16] = int8(pixel)
	}
	return
}()

// Transpose the 4x4 matrix of 32 bit words that the vectors are the rows of
func transpose_words(a, b, c, d archsimd.Uint32x4) (archsimd.Uint8x16, archsimd.Uint8x16, archsimd.Uint8x16, archsimd.Uint8x16) {
	ab_lo, ab_hi := a.InterleaveLo(b).ReshapeToUint64s(), a.InterleaveHi(b).ReshapeToUint64s()
	cd_lo, cd_hi := c.InterleaveLo(d).ReshapeToUint64s(), c.InterleaveHi(d).ReshapeToUint64s()
	return ab_lo.InterleaveLo(cd_lo).ReshapeToUint8s(), ab_lo.InterleaveHi(cd_lo).ReshapeToUint8s(),
		ab_hi.InterleaveLo(cd_hi).ReshapeToUint8s(), ab_hi.InterleaveHi(cd_hi).ReshapeToUint8s()
}

func split_4(r, g, b, a, src []byte) {
	i := 0
	if has_avx {
		t := archsimd.LoadInt8x16Array(&transpose_bytes)
		for ; i+16 <= len(g); i += 16 {
			s := src[4*i : 4*i+64]
			vr, vg, vb, va := transpose_words(
				archsimd.LoadUint8x16(s[0:16]).PermuteOrZero(t).ReshapeToUint32s(),
				archsimd.LoadUint8x16(s[16:32]).PermuteOrZero(t).ReshapeToUint32s(),
				archsimd.LoadUint8x16(s[32:48]).PermuteOrZero(t).ReshapeToUint32s(),
				archsimd.LoadUint8x16(s[48:64]).PermuteOrZero(t).ReshapeToUint32s(),
			)
			vr.Sub(vg).Store(r[i : i+16])
			vg.Store(g[i : i+16])
			vb.Sub(vg).Store(b[i : i+16])
			va.Store(a[i : i+16])
		}
	}
	split_4_scalar(r[i:], g[i:], b[i:], a[i:], src[4*i:])
}

func join_4(dst, r, g, b, a []byte) {
	i := 0
	if has_avx {
		t := archsimd.LoadInt8x16Array(&transpose_bytes)
		for ; i+16 <= len(g); i += 16 {
			vg := archsimd.LoadUint8x16(g[i : i+16])
			p0, p1, p2, p3 := transpose_words(
				archsimd.LoadUint8x16(r[i:i+16]).Add(vg).ReshapeToUint32s(),
				vg.ReshapeToUint32s(),
				archsimd.LoadUint8x16(b[i:i+16]).Add(vg).ReshapeToUint32s(),
				archsimd.LoadUint8x16(a[i:i+16]).ReshapeToUint32s(),
			)
			d := dst[4*i : 4*i+64]
			p0.PermuteOrZero(t).Store(d[0:16])
			p1.PermuteOrZero(t).Store(d[16:32])
			p2.PermuteOrZero(t).Store(d[32:48])
			p3.PermuteOrZero(t).Store(d[48:64])
		}
	}
	join_4_scalar(dst[4*i:], r[i:], g[i:], b[i:], a[i:])
}

func load_shuffles(s *[3][3][16]int8) (ans [3][3]archsimd.Int8x16) {
	for x := range 3 {
		for y := range 3 {
			ans[x][y] = archsimd.LoadInt8x16Array(&s[x][y])
		}
	}
	return
}

// The bytes selected from three vectors by the three shuffles
func gather(a, b, c archsimd.Uint8x16, s *[3]archsimd.Int8x16) archsimd.Uint8x16 {
	return a.PermuteOrZero(s[0]).Or(b.PermuteOrZero(s[1])).Or(c.PermuteOrZero(s[2]))
}

func split_3(r, g, b, src []byte) {
	i := 0
	if has_avx {
		s := load_shuffles(&split_3_shuffles)
		for ; i+16 <= len(g); i += 16 {
			x := src[3*i : 3*i+48]
			v0, v1, v2 := archsimd.LoadUint8x16(x[0:16]), archsimd.LoadUint8x16(x[16:32]), archsimd.LoadUint8x16(x[32:48])
			vg := gather(v0, v1, v2, &s[1])
			gather(v0, v1, v2, &s[0]).Sub(vg).Store(r[i : i+16])
			vg.Store(g[i : i+16])
			gather(v0, v1, v2, &s[2]).Sub(vg).Store(b[i : i+16])
		}
	}
	split_3_scalar(r[i:], g[i:], b[i:], src[3*i:])
}

func join_3(dst, r, g, b []byte) {
	i := 0
	if has_avx {
		s := load_shuffles(&join_3_shuffles)
		for ; i+16 <= len(g); i += 16 {
			vg := archsimd.LoadUint8x16(g[i : i+16])
			vr, vb := archsimd.LoadUint8x16(r[i:i+16]).Add(vg), archsimd.LoadUint8x16(b[i:i+16]).Add(vg)
			d := dst[3*i : 3*i+48]
			gather(vr, vg, vb, &s[0]).Store(d[0:16])
			gather(vr, vg, vb, &s[1]).Store(d[16:32])
			gather(vr, vg, vb, &s[2]).Store(d[32:48])
		}
	}
	join_3_scalar(dst[3*i:], r[i:], g[i:], b[i:])
}

func subtract_bytes(dst, src []byte) {
	src = src[:len(dst)]
	if has_avx2 {
		for ; len(dst) >= 32; dst, src = dst[32:], src[32:] {
			archsimd.LoadUint8x32(dst).Sub(archsimd.LoadUint8x32(src)).Store(dst)
		}
		archsimd.ClearAVXUpperBits()
	}
	subtract_bytes_scalar(dst, src)
}

func add_bytes(dst, src []byte) {
	src = src[:len(dst)]
	if has_avx2 {
		for ; len(dst) >= 32; dst, src = dst[32:], src[32:] {
			archsimd.LoadUint8x32(dst).Add(archsimd.LoadUint8x32(src)).Store(dst)
		}
		archsimd.ClearAVXUpperBits()
	}
	add_bytes_scalar(dst, src)
}
