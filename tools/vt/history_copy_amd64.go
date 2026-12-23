// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import "unsafe"

const cache_line_size = 64

// Copy num cache lines from src to dest, which must be aligned to a cache line, using non temporal stores, which are not
// available in simd/archsimd. They are made visible to other threads by finish_history_writes().
//
//go:noescape
func stream_cache_lines(dest, src unsafe.Pointer, num uintptr)

// Non temporal stores are not ordered with other stores, so this must be called after adding lines to the history, before
// any other goroutine can read them. Doing that for every line is much too slow. Matches historybuf_finish_writes()
//
//go:noescape
func finish_history_writes()

// Copy the first num cells of src to dest, along with some more of the cells after them, both must have the cells of a
// full line. Matches copy_cells_to_history() in kitty/history.c: the history is typically much larger than the CPU cache
// and lines added to it are not read again soon, normal stores to it stall acquiring ownership of the destination cache
// lines. Non temporal stores are only fast when they write whole cache lines, so the partial cache lines at either end of
// the line are written with normal stores.
func copy_cells_to_history(dest, src []Cell, num uint) {
	src = src[:len(dest)]
	d := unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(dest))), uintptr(len(dest))*unsafe.Sizeof(Cell{}))
	s := unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(src))), len(d))
	n := int(num) * int(unsafe.Sizeof(Cell{}))
	head := int(-uintptr(unsafe.Pointer(unsafe.SliceData(d))) % cache_line_size)
	if n < head+cache_line_size {
		copy(d[:n], s)
		return
	}
	copy(d[:head], s)
	// The last cache line is written in full if it is all in the line
	lines := min(n-head+cache_line_size-1, len(d)-head) / cache_line_size
	stream_cache_lines(unsafe.Pointer(&d[head]), unsafe.Pointer(&s[head]), uintptr(lines))
	if pos := head + lines*cache_line_size; pos < n {
		copy(d[pos:n], s[pos:])
	}
}
