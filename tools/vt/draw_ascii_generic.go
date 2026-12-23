// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !(goexperiment.simd && (amd64 || arm64))

package vt

// Without SIMD all the chars are left to draw_ascii_run()
var draw_ascii_in_blocks = false

// See the functions of the same name in draw_ascii_amd64.go
func draw_ascii_blocks(cells []Cell, text []rune, template *Cell) (n int, done bool) { return 0, false }

func draw_ascii_blocks_on_blank(cells []Cell, text []rune, template *Cell) (n int, done bool) {
	return 0, false
}
