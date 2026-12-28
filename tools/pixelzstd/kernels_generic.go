// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !goexperiment.simd || (!amd64 && !arm64)

package pixelzstd

func split_3(r, g, b, src []byte)    { split_3_scalar(r, g, b, src) }
func split_4(r, g, b, a, src []byte) { split_4_scalar(r, g, b, a, src) }
func join_3(dst, r, g, b []byte)     { join_3_scalar(dst, r, g, b) }
func join_4(dst, r, g, b, a []byte)  { join_4_scalar(dst, r, g, b, a) }
func subtract_bytes(dst, src []byte) { subtract_bytes_scalar(dst, src) }
func add_bytes(dst, src []byte)      { add_bytes_scalar(dst, src) }
