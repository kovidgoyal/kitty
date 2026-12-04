// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

//go:build goexperiment.simd && (amd64 || arm64)

package simdstring

import (
	"math/bits"
	"simd/archsimd"
	"unsafe"
)

// A port of the SIMD UTF-8 decoder in kitty/simd-string-impl.h, using 128
// bit vectors on both amd64 and arm64, except for storing code points on
// amd64. The operations that differ between them are in utf8_decode_amd64.go
// and utf8_decode_arm64.go. Loads and stores use unsafe pointers to avoid
// bounds checks, the output buffer has room for utf8_output_slack code points
// past the end of the output.
//
// It differs from the C decoder in two ways. Chunks are validated with
// utf8_errors(), used for blocks, instead of separate checks. After a chunk
// of invalid UTF-8, decoding continues with the scalar decoder instead of
// returning, as creating the constants needed by the vector decoders again is
// relatively expensive in Go.

func init() {
	if simd_vector_size() > 0 {
		utf8_decode_to_esc_impl = (*UTF8Decoder).decode_to_esc_simd
		copy_ascii16_simd = func(dest *[16]rune, lo, hi uint64) {
			store_u8_as_u32(unsafe.Pointer(dest), 0, archsimd.Uint64x2{}.SetElem(0, lo).SetElem(1, hi).ReshapeToUint8s())
		}
	}
}

func load16(p unsafe.Pointer, off int) archsimd.Uint8x16 {
	return archsimd.LoadUint8x16Array((*[16]byte)(unsafe.Add(p, off)))
}

// Store v as the code points at out + off
func store4(out unsafe.Pointer, off int, v archsimd.Uint32x4) {
	v.StoreArray((*[4]uint32)(unsafe.Add(out, 4*off)))
}

// The byte shifts of kitty/simd-string-impl.h, n must be a constant. Right
// is towards the end of the vector, the higher addresses.
func shift_right_by_bytes(v archsimd.Uint8x16, n uint64) archsimd.Uint8x16 {
	return v.ConcatShiftBytesRight(archsimd.Uint8x16{}, 16-n)
}

func shift_left_by_bytes(v archsimd.Uint8x16, n uint64) archsimd.Uint8x16 {
	return archsimd.Uint8x16{}.ConcatShiftBytesRight(v, n)
}

func (d *UTF8Decoder) decode_to_esc_simd(src []byte) (found_esc bool) {
	out := d.output_buffer(len(src))
	var consumed, produced int
	if d.state != UTF8_ACCEPT {
		// Finish the incomplete sequence from the previous call
		consumed, produced, found_esc = d.decode_scalar(out, src, 0)
	}
	if !found_esc {
		c, p := utf8_decode_valid_blocks(out[produced:], src[consumed:])
		consumed += c
		produced += p
		c, p, found_esc = d.decode_chunks(out[produced:], src[consumed:])
		consumed += c
		produced += p
	}
	d.Output, d.NumConsumed = out[:produced], consumed
	return
}

// Fast decoding of blocks of valid UTF-8 {{{
// Uses the approach of simdutf (https://github.com/simdutf/simdutf): blocks are
// validated with the lookup tables of Keiser and Lemire, "Validating UTF-8 In
// Less Than One Instruction Per Byte" and converted twelve bytes at a time with
// the shuffles from gen/utf8_decode_tables.py.

// Error flags for the validation lookup tables
const (
	utf8_too_short      = 1 << 0 // 11______ 0_______ or 11______ 11______
	utf8_too_long       = 1 << 1 // 0_______ 10______
	utf8_overlong_3     = 1 << 2 // 11100000 100_____
	utf8_too_large      = 1 << 3 // 11110100 1001____ etc.
	utf8_surrogate      = 1 << 4 // 11101101 101_____
	utf8_overlong_2     = 1 << 5 // 1100000_ 10______
	utf8_too_large_1000 = 1 << 6
	utf8_overlong_4     = 1 << 6 // 11110000 1000____
	utf8_two_conts      = 1 << 7 // 10______ 10______
	utf8_carry          = utf8_too_short | utf8_too_long | utf8_two_conts
)

var utf8_byte_1_high_table = [16]uint8{
	utf8_too_long, utf8_too_long, utf8_too_long, utf8_too_long,
	utf8_too_long, utf8_too_long, utf8_too_long, utf8_too_long,
	utf8_two_conts, utf8_two_conts, utf8_two_conts, utf8_two_conts,
	utf8_too_short | utf8_overlong_2,
	utf8_too_short,
	utf8_too_short | utf8_overlong_3 | utf8_surrogate,
	utf8_too_short | utf8_too_large | utf8_too_large_1000 | utf8_overlong_4,
}

var utf8_byte_1_low_table = [16]uint8{
	utf8_carry | utf8_overlong_3 | utf8_overlong_2 | utf8_overlong_4,
	utf8_carry | utf8_overlong_2,
	utf8_carry,
	utf8_carry,
	utf8_carry | utf8_too_large,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
	utf8_carry | utf8_too_large | utf8_too_large_1000 | utf8_surrogate,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
	utf8_carry | utf8_too_large | utf8_too_large_1000,
}

var utf8_byte_2_high_table = [16]uint8{
	utf8_too_short, utf8_too_short, utf8_too_short, utf8_too_short,
	utf8_too_short, utf8_too_short, utf8_too_short, utf8_too_short,
	utf8_too_long | utf8_overlong_2 | utf8_two_conts | utf8_overlong_3 | utf8_too_large_1000 | utf8_overlong_4,
	utf8_too_long | utf8_overlong_2 | utf8_two_conts | utf8_overlong_3 | utf8_too_large,
	utf8_too_long | utf8_overlong_2 | utf8_two_conts | utf8_surrogate | utf8_too_large,
	utf8_too_long | utf8_overlong_2 | utf8_two_conts | utf8_surrogate | utf8_too_large,
	utf8_too_short, utf8_too_short, utf8_too_short, utf8_too_short,
}

// The lookup tables for utf8_errors()
type utf8_validation_tables struct {
	byte_1_high, byte_1_low, byte_2_high, low_nibble archsimd.Uint8x16
}

func load_utf8_validation_tables() utf8_validation_tables {
	return utf8_validation_tables{
		archsimd.LoadUint8x16Array(&utf8_byte_1_high_table),
		archsimd.LoadUint8x16Array(&utf8_byte_1_low_table),
		archsimd.LoadUint8x16Array(&utf8_byte_2_high_table),
		archsimd.BroadcastUint8x16(0x0f),
	}
}

// Vectors of constants used in loops are loaded from memory, as otherwise
// they are created again on every use, needing three instructions on amd64
// and two on arm64
func splat8(x uint8) (ans [16]uint8) {
	for i := range ans {
		ans[i] = x
	}
	return
}

func splat16(x uint16) (ans [8]uint16) {
	for i := range ans {
		ans[i] = x
	}
	return
}

func splat32(x uint32) (ans [4]uint32) {
	for i := range ans {
		ans[i] = x
	}
	return
}

var (
	utf8_third_byte_min, utf8_fourth_byte_min           = splat8(0xe0 - 0x80), splat8(0xf0 - 0x80)
	utf8_x80, utf8_xc0, utf8_xf0, utf8_xfc, utf8_eights = splat8(0x80), splat8(0xc0), splat8(0xf0), splat8(0xfc), splat8(8)

	utf8_x7f_16, utf8_x1f00_16 = splat16(0x7f), splat16(0x1f00)

	utf8_x7f_32, utf8_x3f00_32, utf8_x0f0000_32         = splat32(0x7f), splat32(0x3f00), splat32(0x0f0000)
	utf8_x3f0000_32, utf8_x400000_32, utf8_x07000000_32 = splat32(0x3f0000), splat32(0x400000), splat32(0x07000000)
)

// Returns a vector that is non-zero if input is not valid UTF-8, given that
// prev_input are the bytes before it. Validates every byte using its
// preceding three bytes.
func utf8_errors(input, prev_input archsimd.Uint8x16, t utf8_validation_tables) archsimd.Uint8x16 {
	// The bytes of input preceded by the last byte of prev_input
	prev1 := input.ConcatShiftBytesRight(prev_input, 15)
	byte_1_high := lookup16(t.byte_1_high, high_nibbles(prev1, t.low_nibble))
	byte_1_low := lookup16(t.byte_1_low, prev1.And(t.low_nibble))
	byte_2_high := lookup16(t.byte_2_high, high_nibbles(input, t.low_nibble))
	special_cases := byte_1_high.And(byte_1_low).And(byte_2_high)
	// The third and fourth bytes of three and four byte sequences must be
	// continuations, which special_cases flags as TWO_CONTS, so these cancel out
	is_third_byte := input.ConcatShiftBytesRight(prev_input, 14).SubSaturated(archsimd.LoadUint8x16Array(&utf8_third_byte_min))
	is_fourth_byte := input.ConcatShiftBytesRight(prev_input, 13).SubSaturated(archsimd.LoadUint8x16Array(&utf8_fourth_byte_min))
	must_be_continuation := is_third_byte.Or(is_fourth_byte).And(archsimd.LoadUint8x16Array(&utf8_x80))
	return must_be_continuation.Xor(special_cases)
}

// Shuffles for the fast paths of the conversion, 0xff gives zero
var utf8_eight_two_byte_shuffle = [16]uint8{1, 0, 3, 2, 5, 4, 7, 6, 9, 8, 11, 10, 13, 12, 15, 14}
var utf8_four_three_byte_shuffle = [16]uint8{2, 1, 0, 0xff, 5, 4, 3, 0xff, 8, 7, 6, 0xff, 11, 10, 9, 0xff}

// Combines the bytes of up to two byte sequences shuffled into 16 bit lanes
func compose_two_byte_lanes(perm archsimd.Uint16x8, shr2 shift_count16) archsimd.Uint16x8 {
	return perm.And(archsimd.LoadUint16x8Array(&utf8_x7f_16)).Or(shift16(perm.And(archsimd.LoadUint16x8Array(&utf8_x1f00_16)), shr2))
}

// Combines the bytes of up to three byte sequences shuffled into 32 bit lanes
func compose_three_byte_lanes(perm archsimd.Uint32x4, shr2, shr4 shift_count32) archsimd.Uint32x4 {
	return perm.And(archsimd.LoadUint32x4Array(&utf8_x7f_32)).
		Or(shift32(perm.And(archsimd.LoadUint32x4Array(&utf8_x3f00_32)), shr2)).
		Or(shift32(perm.And(archsimd.LoadUint32x4Array(&utf8_x0f0000_32)), shr4))
}

// Decodes 64 byte blocks of src while they are valid UTF-8 and contain no
// ESC, returning the number of bytes consumed, which always ends at a code
// point boundary, and code points written. src must start at a code point
// boundary. Blocks are validated with zero preceding bytes, which is correct
// at a code point boundary, and only the code points that end within the
// block before its last twelve bytes are converted, the rest are part of the
// next block. Converting reads up to 16 bytes from the start of the last
// conversion, so blocks are only used when they are followed by 16 more
// bytes.
func utf8_decode_valid_blocks(out []rune, src []byte) (consumed, produced int) {
	s, o := unsafe.Pointer(unsafe.SliceData(src)), unsafe.Pointer(unsafe.SliceData(out))
	esc, zero := archsimd.BroadcastUint8x16(0x1b), archsimd.Uint8x16{}
	if len(src) < 64+16 {
		return
	}
	last_block_start := len(src) - (64 + 16)
	tables := load_utf8_validation_tables()
	shr2_16, shr8_16 := make_shift_count16(-2), make_shift_count16(-8)
	shr1, shr2, shr4, shr6 := make_shift_count32(-1), make_shift_count32(-2), make_shift_count32(-4), make_shift_count32(-6)
	for consumed <= last_block_start {
		v0, v1, v2, v3 := load16(s, consumed), load16(s, consumed+16), load16(s, consumed+32), load16(s, consumed+48)
		if any_true(v0.Equal(esc).Or(v1.Equal(esc)).Or(v2.Equal(esc)).Or(v3.Equal(esc))) {
			break
		}
		if all_ascii(v0.Or(v1).Or(v2).Or(v3)) {
			store_u8_as_u32_wide(o, produced, v0)
			store_u8_as_u32_wide(o, produced+16, v1)
			store_u8_as_u32_wide(o, produced+32, v2)
			store_u8_as_u32_wide(o, produced+48, v3)
			consumed += 64
			produced += 64
			continue
		}
		errors := utf8_errors(v0, zero, tables).Or(utf8_errors(v1, v0, tables))
		errors = errors.Or(utf8_errors(v2, v1, tables)).Or(utf8_errors(v3, v2, tables))
		if any_nonzero(errors) {
			break
		}
		// A byte is the last byte of a code point if the next byte is not a
		// continuation byte
		end_of_code_point_mask := ^continuation_mask(v0, v1, v2, v3, shr8_16) >> 1
		// Convert the code points that end in the first twelve bytes (or
		// sixteen for some fast paths) at a time
		block_end := consumed + 64 - 12
		for consumed < block_end {
			in := load16(s, consumed)
			mask12 := end_of_code_point_mask & 0xfff
			var c uint // bytes consumed
			switch {
			case mask12 == 0xfff: // twelve ASCII bytes
				store_u8_as_u32_wide(o, produced, in)
				c, produced = 12, produced+12
			case end_of_code_point_mask&0xffff == 0xaaaa: // eight two byte sequences
				perm := lookup16(in, archsimd.LoadUint8x16Array(&utf8_eight_two_byte_shuffle)).ReshapeToUint16s()
				store_u16_as_u32_wide(o, produced, compose_two_byte_lanes(perm, shr2_16))
				c, produced = 16, produced+8
			case mask12 == 0x924: // four three byte sequences, such as CJK text
				perm := lookup16(in, archsimd.LoadUint8x16Array(&utf8_four_three_byte_shuffle)).ReshapeToUint32s()
				store4(o, produced, compose_three_byte_lanes(perm, shr2, shr4))
				c, produced = 12, produced+4
			default:
				idx := utf8_decode_index[mask12]
				perm := lookup16(in, archsimd.LoadUint8x16Array(&utf8_decode_shuffles[idx[0]]))
				switch {
				case idx[0] < utf8_decode_four_code_points_start: // six sequences of one or two bytes
					store_u16_as_u32_wide(o, produced, compose_two_byte_lanes(perm.ReshapeToUint16s(), shr2_16))
					produced += 6
				case idx[0] < utf8_decode_three_code_points_start: // four sequences of one to three bytes
					store4(o, produced, compose_three_byte_lanes(perm.ReshapeToUint32s(), shr2, shr4))
					produced += 4
				default: // three sequences of one to four bytes
					p := perm.ReshapeToUint32s()
					middle := shift32(p.And(archsimd.LoadUint32x4Array(&utf8_x3f00_32)), shr2)
					middle_high := p.And(archsimd.LoadUint32x4Array(&utf8_x3f0000_32))
					// remove the spurious high bit of the lead byte of three byte sequences
					middle_high = shift32(p.And(archsimd.LoadUint32x4Array(&utf8_x400000_32)), shr1).Xor(middle_high)
					high := shift32(p.And(archsimd.LoadUint32x4Array(&utf8_x07000000_32)), shr6)
					store4(o, produced, p.And(archsimd.LoadUint32x4Array(&utf8_x7f_32)).Or(middle).Or(high).Or(shift32(middle_high, shr4)))
					produced += 3
				}
				c = uint(idx[1])
			}
			consumed += int(c)
			end_of_code_point_mask >>= c
		}
	}
	clear_upper_bits()
	return
}

// }}}

// The number of bytes decoded by the scalar decoder after a chunk of invalid
// UTF-8
const utf8_invalid_run_length = 256

// The number of bytes in the sequence started by a byte, by its high nibble,
// zero for ASCII and continuation bytes
var utf8_sequence_lengths = [16]uint8{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2, 2, 3, 4}

// The bits of a byte of valid UTF-8 that are part of its code point, by its
// high nibble
var utf8_payload_masks = [16]uint8{0x7f, 0x7f, 0x7f, 0x7f, 0x7f, 0x7f, 0x7f, 0x7f, 0x3f, 0x3f, 0x3f, 0x3f, 0x1f, 0x1f, 0x0f, 0x07}

var utf8_numbered_bytes = [16]uint8{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}

// The number of bytes of an incomplete sequence at the end of chunk, if it is
// valid UTF-8
func incomplete_sequence_length(chunk []byte) int {
	switch n := len(chunk); {
	case chunk[n-1] >= 0xc0:
		return 1
	case n > 1 && chunk[n-2] >= 0xe0:
		return 2
	case n > 2 && chunk[n-3] >= 0xf0:
		return 3
	}
	return 0
}

// Decodes src in chunks of sixteen bytes, a port of the loop in
// utf8_decode_to_esc() in kitty/simd-string-impl.h, based on the algorithm
// described in: https://woboq.com/blog/utf-8-processing-using-simd.html
// Stops after the first ESC, which is consumed. src must start at a code
// point boundary. Returns the number of bytes consumed, code points written
// and whether an ESC was found.
func (d *UTF8Decoder) decode_chunks(out []rune, src []byte) (consumed, produced int, found_esc bool) {
	s, o := unsafe.Pointer(unsafe.SliceData(src)), unsafe.Pointer(unsafe.SliceData(out))
	esc, zero := archsimd.BroadcastUint8x16(0x1b), archsimd.Uint8x16{}
	shr4_16 := make_shift_count16(-4)
	// Runs of ASCII before an ESC are common and longer ones are not handled
	// by DecodeToEsc(), decode them before creating the many constants needed
	// for other text, which is relatively expensive in Go
	for ; len(src)-consumed >= 16; consumed, produced = consumed+16, produced+16 {
		vec := load16(s, consumed)
		non_ascii := bitmask(vec.BitsToInt8().Less(zero.BitsToInt8()), shr4_16)
		if m := bitmask(vec.Equal(esc), shr4_16); m != 0 {
			if n := bits.TrailingZeros64(m); non_ascii&(1<<n-1) == 0 {
				store_u8_as_u32(o, produced, vec)
				n /= utf8_bitmask_bits_per_byte
				return consumed + n + 1, produced + n, true
			}
			break
		}
		if non_ascii != 0 {
			break
		}
		store_u8_as_u32(o, produced, vec)
	}
	one, two, three, four := archsimd.BroadcastUint8x16(1), archsimd.BroadcastUint8x16(2), archsimd.BroadcastUint8x16(3), archsimd.BroadcastUint8x16(4)
	numbered := archsimd.LoadUint8x16Array(&utf8_numbered_bytes)
	tables := load_utf8_validation_tables()
	sequence_lengths := archsimd.LoadUint8x16Array(&utf8_sequence_lengths)
	payload_masks := archsimd.LoadUint8x16Array(&utf8_payload_masks)
	shl2, shl4, shl6 := make_shift_count16(2), make_shift_count16(4), make_shift_count16(6)
	shr2, shr4 := make_shift_count32(-2), make_shift_count32(-4)
	prev_chunk_was_all_ascii := false // avoid paying for the fast path attempt in runs of non-ASCII chunks
	for consumed < len(src) {
		if prev_chunk_was_all_ascii {
			// Fast path: process pairs of full chunks that contain only ASCII and no ESC
			for len(src)-consumed >= 32 {
				v1, v2 := load16(s, consumed), load16(s, consumed+16)
				if any_true(v1.Equal(esc).Or(v2.Equal(esc))) || !all_ascii(v1.Or(v2)) {
					break
				}
				store_u8_as_u32(o, produced, v1)
				store_u8_as_u32(o, produced+16, v2)
				consumed += 32
				produced += 32
			}
			if consumed >= len(src) {
				break
			}
		}
		start := consumed
		chunk_sz := min(len(src)-start, 16)
		var vec archsimd.Uint8x16
		if chunk_sz == 16 {
			vec = load16(s, start)
		} else {
			// Unlike in C, reading past the end of src is not possible. The
			// zero filled bytes past the end of the chunk do not need to be
			// zeroed before classification.
			var buf [16]byte
			copy(buf[:], src[start:])
			vec = archsimd.LoadUint8x16Array(&buf)
		}
		consumed += chunk_sz
		num_of_trailing_bytes := 0
		if m := bitmask(vec.Equal(esc), shr4_16); m != 0 {
			found_esc = true
			chunk_sz = bits.TrailingZeros64(m) / utf8_bitmask_bits_per_byte
			consumed = start + chunk_sz + 1 // esc is also consumed
			vec = vec.Masked(numbered.BitsToInt8().Less(archsimd.BroadcastInt8x16(int8(chunk_sz))))
		} else if num_of_trailing_bytes = incomplete_sequence_length(src[start:consumed]); num_of_trailing_bytes > 0 {
			// The incomplete sequence is decoded as part of the next chunk,
			// or at the end of src, kept in the decoder state
			chunk_sz -= num_of_trailing_bytes
			vec = vec.Masked(numbered.BitsToInt8().Less(archsimd.BroadcastInt8x16(int8(chunk_sz))))
		}
		prev_chunk_was_all_ascii = all_ascii(vec)
		if prev_chunk_was_all_ascii { // also when the chunk is empty
			store_u8_as_u32(o, produced, vec)
			produced += chunk_sz
		} else if any_nonzero(utf8_errors(vec, zero, tables)) {
			// Fall back to slow scalar decoding, which handles replacement of
			// invalid sequences with U+FFFD, and of an incomplete sequence
			// cut off by the ESC, which is always invalid. Invalid UTF-8
			// usually comes in runs, such as text in a legacy encoding or
			// binary data, so the scalar decoder continues past the chunk.
			// The ASCII bytes at the start of the chunk are output from vec.
			n := bits.TrailingZeros64(bitmask(vec.BitsToInt8().Less(zero.BitsToInt8()), shr4_16)) / utf8_bitmask_bits_per_byte
			store_u8_as_u32(o, produced, vec)
			c, p, esc := d.decode_scalar(out[produced+n:], src[start+n:], chunk_sz+num_of_trailing_bytes-n+utf8_invalid_run_length)
			consumed, produced, found_esc = start+n+c, produced+n+p, esc
			num_of_trailing_bytes = 0
		} else {
			// Classify the bytes by the length of the sequence they start
			// and calculate the number of bytes remaining in each sequence,
			// the last byte of a sequence is 1 and ASCII bytes are 0
			high_nibbles := high_nibbles(vec, tables.low_nibble)
			vec = vec.And(lookup16(payload_masks, high_nibbles)) // keep only the bits of the code point
			count := lookup16(sequence_lengths, high_nibbles)
			counts := count.Add(shift_right_by_bytes(count.SubSaturated(one), 1))
			counts = counts.Add(shift_right_by_bytes(counts.SubSaturated(two), 2))

			// The lowest byte is made up of 6 bits from locations with
			// counts == 1 and the lowest two bits from locations with
			// count == 2. In addition, the ASCII bytes are copied unchanged
			// from vec.
			vec_non_ascii := vec.AndNot(counts.Equal(zero).ToInt8x16().ToBits())
			output1 := shift16(shift_right_by_bytes(vec_non_ascii, 1).ReshapeToUint16s(), shl6).ReshapeToUint8s()
			output1 = vec.Or(output1.And(archsimd.LoadUint8x16Array(&utf8_xc0)).Masked(counts.Equal(one)))

			// The next byte is made up of 4 bits (5, 4, 3, 2) from locations
			// with count == 2 and the first 4 bits from locations with
			// count == 3
			count2_locations, count3_locations := counts.Equal(two), counts.Equal(three)
			output2 := shift32(vec.Masked(count2_locations).ReshapeToUint32s(), shr2).ReshapeToUint8s()
			from_count3 := shift16(shift_right_by_bytes(vec_non_ascii.Masked(count3_locations), 1).ReshapeToUint16s(), shl4).ReshapeToUint8s()
			output2 = output2.Or(from_count3.And(archsimd.LoadUint8x16Array(&utf8_xf0)))
			output2 = shift_right_by_bytes(output2.Masked(count2_locations), 1)

			// The last byte is made up of bits 5 and 6 from count == 3 and 3
			// bits from count == 4
			output3 := three.And(shift32(vec.ReshapeToUint32s(), shr4).ReshapeToUint8s())
			from_count4 := shift16(shift_right_by_bytes(vec_non_ascii.Masked(counts.Equal(four)), 1).ReshapeToUint16s(), shl2).ReshapeToUint8s()
			output3 = output3.Or(from_count4.And(archsimd.LoadUint8x16Array(&utf8_xfc)))
			output3 = shift_right_by_bytes(output3.Masked(count3_locations), 2)

			// Shuffle bytes to remove the bytes that are not ASCII and not
			// the last byte of a sequence. Every byte moves left by the
			// number of discarded bytes before it, computed via prefix sum.
			discarded_locations := counts.BitsToInt8().Greater(one.BitsToInt8())
			shifts := one.Masked(discarded_locations)
			shifts = shifts.Add(shift_right_by_bytes(shifts, 1))
			shifts = shifts.Add(shift_right_by_bytes(shifts, 2))
			shifts = shifts.Add(shift_right_by_bytes(shifts, 4))
			shifts = shifts.Add(shift_right_by_bytes(shifts, 8))
			num_codepoints := chunk_sz - int(shifts.GetElem(15))
			shifts = shifts.AndNot(discarded_locations.ToInt8x16().ToBits())
			// The numbers in shifts are monotonic from left to right and
			// change value only at the end of a sequence, so they can be
			// moved leftwards bit by bit, by the value of the bit, giving
			// for every byte the distance to its source byte.
			eight := archsimd.LoadUint8x16Array(&utf8_eights)
			moved := shift_left_by_bytes(shifts, 1)
			shifts = moved.IfElse(moved.And(one).Equal(one), shifts)
			moved = shift_left_by_bytes(shifts, 2)
			shifts = moved.IfElse(moved.And(two).Equal(two), shifts)
			moved = shift_left_by_bytes(shifts, 4)
			shifts = moved.IfElse(moved.And(four).Equal(four), shifts)
			moved = shift_left_by_bytes(shifts, 8)
			shifts = moved.IfElse(moved.And(eight).Equal(eight), shifts)
			shifts = shifts.Add(numbered)
			output1, output2, output3 = lookup16(output1, shifts), lookup16(output2, shifts), lookup16(output3, shifts)

			for i := 0; i < num_codepoints; i += 4 {
				b1 := shift_right_by_bytes(widen_lo4(output2).ReshapeToUint8s(), 1).ReshapeToUint32s()
				b2 := shift_right_by_bytes(widen_lo4(output3).ReshapeToUint8s(), 2).ReshapeToUint32s()
				store4(o, produced+i, widen_lo4(output1).Or(b1).Or(b2))
				output1, output2, output3 = shift_left_by_bytes(output1, 4), shift_left_by_bytes(output2, 4), shift_left_by_bytes(output3, 4)
			}
			produced += num_codepoints
		}
		if num_of_trailing_bytes > 0 {
			if consumed >= len(src) {
				_, p, _ := d.decode_scalar(out[produced:], src[start+chunk_sz:], num_of_trailing_bytes)
				produced += p
				break
			}
			consumed -= num_of_trailing_bytes
		}
		if found_esc {
			break
		}
	}
	return
}
