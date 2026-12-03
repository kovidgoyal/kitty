// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package simdstring

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"

	"github.com/kovidgoyal/kitty"
)

var _ = fmt.Print

// The test data shared with the C UTF-8 decoder tests in kitty_tests/parser.py
var utf8_decode_tests = sync.OnceValues(kitty.LoadUTF8DecodeTests)

func load_utf8_decode_tests(t testing.TB) *kitty.UTF8DecodeTests {
	ans, err := utf8_decode_tests()
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

func utf8_test_alphabet(t testing.TB, name string) (ans [][]byte) {
	a, found := load_utf8_decode_tests(t).Alphabets[name]
	if !found {
		t.Fatalf("The UTF-8 decode test data has no alphabet named: %s", name)
	}
	return as_bytes(a)
}

func as_bytes(x []kitty.UTF8TestBytes) [][]byte {
	ans := make([][]byte, len(x))
	for i, b := range x {
		ans[i] = b
	}
	return ans
}

func first_non_empty(x ...[]int) []int {
	for _, q := range x {
		if len(q) > 0 {
			return q
		}
	}
	return nil
}

type utf8_decode_func = func(*UTF8Decoder, []byte) bool

// The decoders to test, the scalar decoder, the default decoder (the SIMD
// decoder, when available) and DecodeToEsc() which dispatches to them
func utf8_decoders() []utf8_decode_func {
	return []utf8_decode_func{(*UTF8Decoder).decode_to_esc_scalar, utf8_decode_to_esc_impl, (*UTF8Decoder).DecodeToEsc}
}

// Decode all of parts with successive calls to decode, like a real consumer,
// with ESC in the output for every ESC found
func decode_parts(decode utf8_decode_func, parts ...[]byte) string {
	var d UTF8Decoder
	var ans []rune
	for _, part := range parts {
		for ; len(part) > 0; part = part[d.NumConsumed:] {
			found_esc := decode(&d, part)
			if ans = append(ans, d.Output...); found_esc {
				ans = append(ans, 0x1b)
			}
			if d.NumConsumed == 0 || d.NumConsumed > len(part) {
				panic(fmt.Sprintf("Decoding consumed %d of %d bytes", d.NumConsumed, len(part)))
			}
		}
	}
	return string(ans)
}

// Check that all decoders give the same result as the scalar decoder without
// cuts
func check_decode(t *testing.T, parts ...[]byte) {
	expected := decode_parts((*UTF8Decoder).decode_to_esc_scalar, bytes.Join(parts, nil))
	for i, decode := range utf8_decoders() {
		if actual := decode_parts(decode, parts...); actual != expected {
			t.Helper()
			t.Fatalf("Decoding of %q with decoder %d failed\nexpected: %q\nactual:   %q", parts, i, expected, actual)
		}
	}
}

func TestUTF8DecodeExpected(t *testing.T) {
	for _, group := range load_utf8_decode_tests(t).Expected {
		for _, x := range group.Cases {
			// the filler prefix means the SIMD decoders have to deal with
			// sequences not at the start of a vector
			src, expected := append([]byte("filler"), x.Input...), "filler"+x.Output
			for i, decode := range utf8_decoders() {
				for cut := 6; cut < len(src); cut++ {
					if actual := decode_parts(decode, src[:cut], src[cut:]); actual != expected {
						t.Fatalf("%s: Decoding of %q with decoder %d cut at %d failed\nexpected: %q\nactual:   %q", group.Comment, src, i, cut, expected, actual)
					}
				}
			}
		}
	}
	for _, x := range append(utf8_test_alphabet(t, "runs"), utf8_test_alphabet(t, "valid")...) {
		x = bytes.Repeat(x, 1+200/len(x))
		for i, decode := range utf8_decoders() {
			if actual := decode_parts(decode, x); actual != string(x) {
				t.Fatalf("Decoding of %q with decoder %d failed: %q", x, i, actual)
			}
		}
	}
	var d UTF8Decoder
	d.DecodeToEsc([]byte("a\xe6\x97"))
	if d.Reset(); d.DecodeToEsc([]byte("b")) || string(d.Output) != "b" {
		t.Fatalf("Reset() did not discard the incomplete sequence: %q", d.Output)
	}
}

func TestUTF8DecodeConsistency(t *testing.T) {
	data := load_utf8_decode_tests(t)
	for _, group := range data.Consistency {
		for _, c := range group.Cases {
			parts := as_bytes(c.Parts)
			for _, n := range first_non_empty(c.Repeat, group.Repeat, []int{1}) {
				check_decode(t, slices.Repeat(parts, n)...)
			}
		}
	}
	for _, group := range data.Sliding {
		for _, pos := range group.Positions {
			for _, seq := range group.Seqs {
				for _, suffix := range group.Suffixes {
					parts := as_bytes(seq)
					parts[0] = slices.Concat(bytes.Repeat(group.Pad, pos), parts[0])
					parts[len(parts)-1] = slices.Concat(parts[len(parts)-1], suffix)
					check_decode(t, parts...)
				}
			}
		}
	}
}

func TestUTF8DecodeLongInputs(t *testing.T) {
	// Long inputs exercise the decoding of blocks and vectors, put every
	// invalid sequence and an ESC at every position of an input of every
	// kind of valid text, split at every position.
	for _, run := range append(utf8_test_alphabet(t, "runs"), utf8_test_alphabet(t, "long_input_bases")...) {
		base := bytes.Repeat(run, 1+100/len(run))
		check_decode(t, base)
		for _, bad := range append(utf8_test_alphabet(t, "invalid"), []byte{0x1b}) {
			for pos := range len(base) {
				src := slices.Concat(base[:pos], bad, base[pos:])
				check_decode(t, src)
				check_decode(t, src[:pos+1], src[pos+1:])
			}
		}
		for cut := 1; cut < len(base); cut++ {
			check_decode(t, base[:cut], base[cut:])
		}
	}
}

func TestUTF8DecodeRandom(t *testing.T) {
	// Seeded random inputs compared against the scalar decoder, split at
	// random positions to exercise the state carried between calls
	valid, runs, invalid := utf8_test_alphabet(t, "valid"), utf8_test_alphabet(t, "runs"), utf8_test_alphabet(t, "invalid")
	fuzz_chars, fuzz_bytes := utf8_test_alphabet(t, "fuzz_chars"), utf8_test_alphabet(t, "fuzz_bytes")
	choice := func(rng *rand.Rand, x [][]byte) []byte { return x[rng.IntN(len(x))] }
	text_with_errors := func(rng *rand.Rand) (out []byte) {
		target := 70 + rng.IntN(630)
		bad_rate := []float64{0, 0, 0.01, 0.05}[rng.IntN(4)]
		esc_rate := []float64{0, 0, 0.01}[rng.IntN(3)]
		for len(out) < target {
			switch r := rng.Float64(); {
			case r < bad_rate:
				out = append(out, choice(rng, invalid)...)
			case r < bad_rate+esc_rate:
				out = append(out, 0x1b)
			case r < 0.3:
				out = append(out, choice(rng, runs)...)
			default:
				out = append(out, choice(rng, valid)...)
			}
		}
		return
	}
	fuzz := func(rng *rand.Rand) (out []byte) {
		for range 1 + rng.IntN(80) {
			switch r := rng.Float64(); {
			case r < 0.5:
				out = append(out, choice(rng, fuzz_chars)...)
			case r < 0.8:
				out = append(out, choice(rng, fuzz_bytes)...)
			default:
				out = append(out, byte(rng.IntN(256)))
			}
		}
		return
	}
	for seed := range uint64(3000) {
		rng := rand.New(rand.NewPCG(seed, 0))
		var src []byte
		if seed%2 == 1 {
			src = text_with_errors(rng)
		} else {
			src = fuzz(rng)
		}
		if len(src) < 2 {
			check_decode(t, src)
			continue
		}
		cuts := make([]int, []int{0, 0, 1, 3, 10}[rng.IntN(5)])
		for i := range cuts {
			cuts[i] = 1 + rng.IntN(len(src)-1)
		}
		slices.Sort(cuts)
		parts := make([][]byte, 0, len(cuts)+1)
		start := 0
		for _, end := range append(cuts, len(src)) {
			parts = append(parts, src[start:end])
			start = end
		}
		check_decode(t, parts...)
	}
}

func TestUTF8DecodeAlignment(t *testing.T) {
	// Every alignment of the input and output
	runs := utf8_test_alphabet(t, "runs")
	src := slices.Concat(runs[0], runs[1], runs[3], runs[2])
	expected := []rune(string(src))
	var d UTF8Decoder
	for offset := range 64 {
		buf := make([]byte, offset+len(src))
		copy(buf[offset:], src)
		d.Output = make([]rune, offset, offset+len(src)+utf8_output_slack)[offset:]
		if d.DecodeToEsc(buf[offset:]) || d.NumConsumed != len(src) || !slices.Equal(d.Output, expected) {
			t.Fatalf("Decoding failed at offset: %d", offset)
		}
	}
}
