// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd

package vt

import (
	"simd/archsimd"
	"unsafe"
)

// NEON is always available. Tests turn this off to check that it makes no difference.
var draw_ascii_in_blocks = true

const (
	cells_per_block = 4
	// Four cells of three 32 bit words each are three vectors
	words_per_block = 3 * cells_per_block
)

// Fails to compile if the size of Cell changes
var _ [12]byte = [unsafe.Sizeof(Cell{})]byte{}

// The words of the three vectors that hold four cells, from a function giving the word of a cell
func make_cell_block(f func(cell, word int) uint32) (ans [3][4]uint32) {
	for i := range words_per_block {
		ans[i/4][i%4] = f(i/3, i%3)
	}
	return
}

var (
	// Table lookup indices that move the chars to the first words of the cells, giving zero for the other words, as
	// lookups with indices that are out of bounds do
	cell_block_char_indices = func() (ans [3][16]uint8) {
		for i := range words_per_block {
			for b := range 4 {
				idx := uint8(0xff)
				if i%3 == 0 {
					idx = uint8(4*(i/3) + b)
				}
				ans[i/4][4*(i%4)+b] = idx
			}
		}
		return
	}()
	// The is_multicell bit
	cell_block_multicell = make_cell_block(func(_, word int) uint32 {
		if word == 2 {
			var w CellWord2
			w.Set_is_multicell(1)
			return uint32(w)
		}
		return 0
	})
)

// Write the printable ASCII chars at the start of text to cells, which must be of the same length, with everything else
// from template, four at a time. Stops at the first four that are not all printable ASCII or when there are fewer than
// four left or there is a multicell char in the next four cells. Returns the number of chars written, the caller must
// continue from there one at a time, unless done is true, which it never is.
func draw_ascii_blocks(cells []Cell, text []rune, template *Cell) (n int, done bool) {
	return draw_ascii_blocks_neon(cells, text, template, false), false
}

// As draw_ascii_blocks(), for cells that are blank, so there is no need to look at them
func draw_ascii_blocks_on_blank(cells []Cell, text []rune, template *Cell) (n int, done bool) {
	return draw_ascii_blocks_neon(cells, text, template, true), false
}

func draw_ascii_blocks_neon(cells []Cell, text []rune, template *Cell, is_blank bool) (n int) {
	if len(cells) < len(text) {
		return 0
	}
	idx0, idx1, idx2 := archsimd.LoadUint8x16Array(&cell_block_char_indices[0]), archsimd.LoadUint8x16Array(&cell_block_char_indices[1]), archsimd.LoadUint8x16Array(&cell_block_char_indices[2])
	mc0, mc1, mc2 := archsimd.LoadUint32x4Array(&cell_block_multicell[0]), archsimd.LoadUint32x4Array(&cell_block_multicell[1]), archsimd.LoadUint32x4Array(&cell_block_multicell[2])
	words := make_cell_block_template(template)
	t0, t1, t2 := archsimd.LoadUint32x4Array(&words[0]), archsimd.LoadUint32x4Array(&words[1]), archsimd.LoadUint32x4Array(&words[2])
	space := archsimd.BroadcastUint32x4(' ')
	src, dest := unsafe.Pointer(unsafe.SliceData(text)), unsafe.Pointer(unsafe.SliceData(cells))
	for last := len(text) - cells_per_block; n <= last; n += cells_per_block {
		// in bounds as n + cells_per_block is at most the length of both slices
		chars := archsimd.LoadUint32x4Array((*[4]uint32)(unsafe.Add(src, 4*n)))
		if chars.Sub(space).ReduceMax() > 0x7e-' ' {
			break
		}
		block := (*[3][4]uint32)(unsafe.Add(dest, int(unsafe.Sizeof(Cell{}))*n))
		if !is_blank {
			old0, old1, old2 := archsimd.LoadUint32x4Array(&block[0]), archsimd.LoadUint32x4Array(&block[1]), archsimd.LoadUint32x4Array(&block[2])
			if old0.And(mc0).Or(old1.And(mc1)).Or(old2.And(mc2)).ReduceMax() != 0 {
				break
			}
		}
		c := chars.ReshapeToUint8s()
		c.LookupOrZero(idx0).ReshapeToUint32s().Or(t0).StoreArray(&block[0])
		c.LookupOrZero(idx1).ReshapeToUint32s().Or(t1).StoreArray(&block[1])
		c.LookupOrZero(idx2).ReshapeToUint32s().Or(t2).StoreArray(&block[2])
	}
	return
}

// The words of four cells that are the template, without the char
func make_cell_block_template(template *Cell) [3][4]uint32 {
	a, b := uint32(template.W1), uint32(template.W2)
	return [3][4]uint32{{0, a, b, 0}, {a, b, 0, a}, {b, 0, a, b}}
}
