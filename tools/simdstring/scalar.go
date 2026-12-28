// License: GPLv3 Copyright: 2024, Kovid Goyal, <kovid at kovidgoyal.net>

package simdstring

import (
	"encoding/binary"
	"math/bits"
)

func index_byte_scalar(data []byte, b byte) int {
	for i, ch := range data {
		if ch == b {
			return i
		}
	}
	return -1
}

func index_byte_string_scalar(data string, b byte) int {
	for i := 0; i < len(data); i++ {
		if data[i] == b {
			return i
		}
	}
	return -1
}

func index_byte2_scalar(data []byte, a, b byte) int {
	for i, ch := range data {
		switch ch {
		case a, b:
			return i
		}
	}
	return -1
}

func index_byte2_string_scalar(data string, a, b byte) int {
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case a, b:
			return i
		}
	}
	return -1
}

func index_c0_scalar(data []byte) int {
	for i := range data {
		if data[i] == 0x7f || data[i] < ' ' {
			return i
		}
	}
	return -1
}

func index_c0_string_scalar(data string) int {
	for i := 0; i < len(data); i++ {
		if data[i] == 0x7f || data[i] < ' ' {
			return i
		}
	}
	return -1
}

func not_index_byte_scalar(data []byte, b byte) int {
	for i, ch := range data {
		if ch != b {
			return i
		}
	}
	return -1
}

func not_index_byte_string_scalar(data string, b byte) int {
	for i := 0; i < len(data); i++ {
		if data[i] != b {
			return i
		}
	}
	return -1
}

func not_index_byte2_scalar(data []byte, a, b byte) int {
	for i, ch := range data {
		if ch != a && ch != b {
			return i
		}
	}
	return -1
}

func not_index_byte2_string_scalar(data string, a, b byte) int {
	for i := 0; i < len(data); i++ {
		if data[i] != a && data[i] != b {
			return i
		}
	}
	return -1
}

func index_byte_pair_scalar(data []byte, a, b byte) int {
	for i := 1; i < len(data); i++ {
		if data[i-1] == a && data[i] == b {
			return i - 1
		}
	}
	return -1
}

// These compare a word at a time, as they are also used for short data and where
// there is no SIMD implementation

func index_difference_scalar(a, b []byte) int {
	b = b[:len(a)]
	i := 0
	for ; i+8 <= len(a); i += 8 {
		if x := binary.LittleEndian.Uint64(a[i:]) ^ binary.LittleEndian.Uint64(b[i:]); x != 0 {
			return i + bits.TrailingZeros64(x)/8
		}
	}
	for ; i < len(a); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return -1
}

func last_index_difference_scalar(a, b []byte) int {
	b = b[:len(a)]
	i := len(a)
	for ; i >= 8; i -= 8 {
		if x := binary.LittleEndian.Uint64(a[i-8:]) ^ binary.LittleEndian.Uint64(b[i-8:]); x != 0 {
			return i - 8 + (bits.Len64(x)-1)/8
		}
	}
	for i--; i >= 0; i-- {
		if a[i] != b[i] {
			return i
		}
	}
	return -1
}
