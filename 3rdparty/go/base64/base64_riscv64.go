// Copyright 2026 Sun Yimin. All rights reserved.
// Use of this source code is governed by a BSD 3-Clause-style
// license that can be found in the LICENSE file.

//go:build riscv64 && !purego

package base64

import "golang.org/x/sys/cpu"

var supportRVV = cpu.RISCV64.HasV

func expandDecodeLUT(lut [128]byte) (out [256]byte) {
	for i := range out {
		out[i] = 255
	}
	copy(out[:128], lut[:])
	return out
}

var dencodeStdLut = expandDecodeLUT([128]byte{
	255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255,
	255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255,
	255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 62, 255, 255, 255, 63,
	52, 53, 54, 55, 56, 57, 58, 59, 60, 61, 255, 255, 255, 255, 255, 255,
	255, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14,
	15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 255, 255, 255, 255, 255,
	255, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40,
	41, 42, 43, 44, 45, 46, 47, 48, 49, 50, 51, 255, 255, 255, 255, 255,
})

var dencodeUrlLut = expandDecodeLUT([128]byte{
	255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255,
	255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255,
	255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 62, 255, 255,
	52, 53, 54, 55, 56, 57, 58, 59, 60, 61, 255, 255, 255, 255, 255, 255,
	255, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14,
	15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 255, 255, 255, 255, 63,
	255, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40,
	41, 42, 43, 44, 45, 46, 47, 48, 49, 50, 51, 255, 255, 255, 255, 255,
})

//go:noescape
func encodeAsm(dst, src []byte, lut *[64]byte) int

//go:noescape
func decodeAsm(dst, src []byte, lut *[256]byte) int

// encodeSimd does a vector LUT lookup into the raw 64-byte alphabet table,
// so custom alphabets are supported as well.
func encodeSimd(enc *Encoding, dst, src []byte) int {
	if !supportRVV {
		return 0
	}
	return encodeAsm(dst, src, &enc.encode)
}

func decodeSimd(enc *Encoding, dst, src []byte) int {
	if !supportRVV {
		return len(src)
	}
	switch enc.variant {
	case alphabetStd:
		return decodeAsm(dst, src, &dencodeStdLut)
	case alphabetURL:
		return decodeAsm(dst, src, &dencodeUrlLut)
	}
	return len(src)
}
