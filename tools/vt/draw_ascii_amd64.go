// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd

package vt

import (
	"math/bits"
	"simd/archsimd"
	"unsafe"

	"github.com/kovidgoyal/kitty/tools/simdstring"
)

// Whether the CPU has the instructions used here. Tests turn this off to check that it makes no difference.
var draw_ascii_in_blocks = simdstring.Have256bit

const (
	cells_per_block = 8
	// Eight cells of three 32 bit words each are three vectors
	words_per_block = 3 * cells_per_block
)

type cell_block_words [words_per_block]uint32

// Fails to compile if the size of Cell changes
var _ [12]byte = [unsafe.Sizeof(Cell{})]byte{}

// Constants for draw_ascii_blocks()
var (
	// The index of the char for each word that is the first of a cell
	cell_block_char_indices = make_cell_block_words(func(cell, word int) uint32 { return uint32(cell) })
	// The words of the cells that are the char, W1 and W2
	cell_block_ch, cell_block_w1, cell_block_w2 = cell_block_mask(0), cell_block_mask(1), cell_block_mask(2)
	// The is_multicell bit
	cell_block_multicell = make_cell_block_words(func(cell, word int) uint32 {
		if word == 2 {
			var w CellWord2
			w.Set_is_multicell(1)
			return uint32(w)
		}
		return 0
	})
	// The words of the first n cells
	cell_block_first_n = func() (ans [cells_per_block]cell_block_words) {
		for n := range ans {
			ans[n] = make_cell_block_words(func(cell, word int) uint32 {
				if cell < n {
					return ^uint32(0)
				}
				return 0
			})
		}
		return
	}()
)

func make_cell_block_words(f func(cell, word int) uint32) (ans cell_block_words) {
	for i := range ans {
		ans[i] = f(i/3, i%3)
	}
	return
}

func cell_block_mask(which int) cell_block_words {
	return make_cell_block_words(func(cell, word int) uint32 {
		if word == which {
			return ^uint32(0)
		}
		return 0
	})
}

func (self *cell_block_words) load() (a, b, c archsimd.Uint32x8) {
	return archsimd.LoadUint32x8Array((*[8]uint32)(self[0:8])), archsimd.LoadUint32x8Array((*[8]uint32)(self[8:16])), archsimd.LoadUint32x8Array((*[8]uint32)(self[16:24]))
}

// Write the printable ASCII chars at the start of text to cells, which must be of the same length, with everything else
// from template, eight at a time. Stops at the first char that is not printable ASCII or when there are fewer than eight
// left or there is a multicell char in the next eight cells. Returns the number of chars written, the caller must continue
// from there one at a time, unless done is true.
func draw_ascii_blocks(cells []Cell, text []rune, template *Cell) (n int, done bool) {
	if len(text) < cells_per_block || len(cells) < len(text) {
		return 0, false
	}
	idx0, idx1, idx2 := cell_block_char_indices.load()
	ch0, ch1, ch2 := cell_block_ch.load()
	mc0, mc1, mc2 := cell_block_multicell.load()
	a0, a1, a2 := cell_block_w1.load()
	b0, b1, b2 := cell_block_w2.load()
	w1, w2 := archsimd.BroadcastUint32x8(uint32(template.W1)), archsimd.BroadcastUint32x8(uint32(template.W2))
	t0, t1, t2 := a0.And(w1).Or(b0.And(w2)), a1.And(w1).Or(b1.And(w2)), a2.And(w1).Or(b2.And(w2))
	space, limit := archsimd.BroadcastUint32x8(' '), archsimd.BroadcastUint32x8(0x7e-' ')
	src, dest := unsafe.Pointer(unsafe.SliceData(text)), unsafe.Pointer(unsafe.SliceData(cells))
	for last := len(text) - cells_per_block; n <= last; {
		// in bounds as n + cells_per_block is at most the length of both slices
		chars := archsimd.LoadUint32x8Array((*[8]uint32)(unsafe.Add(src, 4*n)))
		block := (*cell_block_words)(unsafe.Add(dest, int(unsafe.Sizeof(Cell{}))*n))
		p0, p1, p2 := (*[8]uint32)(block[0:8]), (*[8]uint32)(block[8:16]), (*[8]uint32)(block[16:24])
		old0, old1, old2 := archsimd.LoadUint32x8Array(p0), archsimd.LoadUint32x8Array(p1), archsimd.LoadUint32x8Array(p2)
		if !old0.And(mc0).Or(old1.And(mc1)).Or(old2.And(mc2)).IsZero() {
			break
		}
		new0, new1, new2 := chars.Permute(idx0).And(ch0).Or(t0), chars.Permute(idx1).And(ch1).Or(t1), chars.Permute(idx2).And(ch2).Or(t2)
		// there is no unsigned comparison: x <= limit is min(x, limit) == x
		offset := chars.Sub(space)
		if printable := offset.Min(limit).Equal(offset).ToBits(); printable != 0xff {
			// write only the cells before the first char that is not printable
			num := bits.TrailingZeros8(^printable)
			m0, m1, m2 := cell_block_first_n[num%cells_per_block].load()
			old0.Xor(old0.Xor(new0).And(m0)).StoreArray(p0)
			old1.Xor(old1.Xor(new1).And(m1)).StoreArray(p1)
			old2.Xor(old2.Xor(new2).And(m2)).StoreArray(p2)
			n += num
			done = true
			break
		}
		new0.StoreArray(p0)
		new1.StoreArray(p1)
		new2.StoreArray(p2)
		n += cells_per_block
	}
	// not done by the compiler, see clear_upper_bits() in simdstring
	archsimd.ClearAVXUpperBits()
	return
}

// As draw_ascii_blocks(), for cells that are blank, which is the usual case of text on a line that has been scrolled into
// view, so there is no need to look at them.
func draw_ascii_blocks_on_blank(cells []Cell, text []rune, template *Cell) (n int, done bool) {
	if len(text) < cells_per_block || len(cells) < len(text) {
		return 0, false
	}
	idx0, idx1, idx2 := cell_block_char_indices.load()
	ch0, ch1, ch2 := cell_block_ch.load()
	a0, a1, a2 := cell_block_w1.load()
	b0, b1, b2 := cell_block_w2.load()
	w1, w2 := archsimd.BroadcastUint32x8(uint32(template.W1)), archsimd.BroadcastUint32x8(uint32(template.W2))
	t0, t1, t2 := a0.And(w1).Or(b0.And(w2)), a1.And(w1).Or(b1.And(w2)), a2.And(w1).Or(b2.And(w2))
	space, limit := archsimd.BroadcastUint32x8(' '), archsimd.BroadcastUint32x8(0x7e-' ')
	src, dest := unsafe.Pointer(unsafe.SliceData(text)), unsafe.Pointer(unsafe.SliceData(cells))
	for last := len(text) - cells_per_block; n <= last; n += cells_per_block {
		// in bounds as n + cells_per_block is at most the length of both slices
		chars := archsimd.LoadUint32x8Array((*[8]uint32)(unsafe.Add(src, 4*n)))
		block := (*cell_block_words)(unsafe.Add(dest, int(unsafe.Sizeof(Cell{}))*n))
		new0, new1, new2 := chars.Permute(idx0).And(ch0).Or(t0), chars.Permute(idx1).And(ch1).Or(t1), chars.Permute(idx2).And(ch2).Or(t2)
		// there is no unsigned comparison: x <= limit is min(x, limit) == x
		offset := chars.Sub(space)
		if printable := offset.Min(limit).Equal(offset).ToBits(); printable != 0xff {
			// the cells from the first char that is not printable on stay blank
			num := bits.TrailingZeros8(^printable)
			m0, m1, m2 := cell_block_first_n[num%cells_per_block].load()
			new0, new1, new2 = new0.And(m0), new1.And(m1), new2.And(m2)
			n += num
			done = true
		}
		new0.StoreArray((*[8]uint32)(block[0:8]))
		new1.StoreArray((*[8]uint32)(block[8:16]))
		new2.StoreArray((*[8]uint32)(block[16:24]))
		if done {
			break
		}
	}
	// not done by the compiler, see clear_upper_bits() in simdstring
	archsimd.ClearAVXUpperBits()
	return
}
