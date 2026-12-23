// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build !purego

package base64

import "testing"

// The implementations for older CPUs, the best one is tested by TestDecodeAllBytesAtAllPositions
func TestDecodeAllBytesAtAllPositionsOnOlderCPUs(t *testing.T) {
	avx2, avx512 := useAVX2, useAVX512VBMI
	defer func() { useAVX2, useAVX512VBMI = avx2, avx512 }()
	useAVX512VBMI = false
	check_all_bytes_at_all_positions(t)
	useAVX2 = false
	check_all_bytes_at_all_positions(t)
}
