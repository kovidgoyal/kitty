// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !amd64

package vt

// See the functions of the same names in history_copy_amd64.go
func copy_cells_to_history(dest, src []Cell, num uint) { copy(dest[:num], src) }

func finish_history_writes() {}
