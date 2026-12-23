// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !(goexperiment.simd && amd64)

package vt

// See the functions of the same name in draw_ascii_amd64.go. Here all the chars are left to the caller
func draw_ascii_blocks(cells []Cell, text []rune, template *Cell) (n int, done bool) { return 0, false }

func draw_ascii_blocks_on_blank(cells []Cell, text []rune, template *Cell) (n int, done bool) {
	return 0, false
}
