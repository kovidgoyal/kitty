// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package simdstring

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

var _ = fmt.Print

// Decode all of src, split into chunks at cuts, with repeated calls to
// DecodeToEsc() like a real consumer, with -1 for every ESC found
func decode_with_cuts(src []byte, cuts []int) (ans []rune) {
	var d UTF8Decoder
	start := 0
	for _, end := range append(cuts, len(src)) {
		for chunk := src[start:end]; len(chunk) > 0; chunk = chunk[d.NumConsumed:] {
			found_esc := d.DecodeToEsc(chunk)
			if ans = append(ans, d.Output...); found_esc {
				ans = append(ans, -1)
			}
			if d.NumConsumed == 0 || d.NumConsumed > len(chunk) {
				panic(fmt.Sprintf("DecodeToEsc() consumed %d of %d bytes", d.NumConsumed, len(chunk)))
			}
		}
		start = end
	}
	return
}

// Check that the scalar and SIMD decoders give the same result as the scalar
// decoder without cuts
func check_decode(t *testing.T, src []byte, cuts ...int) {
	impl := utf8_decode_to_esc_impl
	defer func() { utf8_decode_to_esc_impl = impl }()
	utf8_decode_to_esc_impl = (*UTF8Decoder).decode_to_esc_scalar
	expected := decode_with_cuts(src, nil)
	for _, which := range []func(*UTF8Decoder, []byte) bool{utf8_decode_to_esc_impl, impl} {
		utf8_decode_to_esc_impl = which
		if actual := decode_with_cuts(src, cuts); !slices.Equal(actual, expected) {
			t.Helper()
			t.Fatalf("Decoding of %q with cuts: %v failed\nexpected: %q\nactual:   %q", src, cuts, expected, actual)
		}
	}
}

var utf8_test_valid = []string{
	"a", " ", "\n", "é", "ß", "Ω", "ж", "日", "本", "語", "€", "…", "😀", "𝄞", "\U0010ffff", "ࠀ", "￿", "\x7f", "\u0080", "߿",
}
var utf8_test_runs = []string{
	"日本語の文字列日本語の文字列日本語の文字列", "абвгдежзийабвгдежзий", "abcdefghijklmnopabcdefghijklmnop", "😀😛😇😈",
}
var utf8_test_invalid = []string{
	"\x80", "\xbf", "\xc0\x80", "\xc1\xbf", "\xc2", "\xe0\x80\x80", "\xe0\x9f\xbf", "\xed\xa0\x80", "\xed\xbf\xbf",
	"\xf0\x80\x80\x80", "\xf0\x8f\xbf\xbf", "\xf4\x90\x80\x80", "\xf5\x80\x80\x80", "\xff", "\xfe", "\xe2\x89",
	"\xf0\x9f\x98", "\xe1\x28\xa1", "\xc2\xc2", "\xe0\xa0\xc0",
}

func TestUTF8DecodeToEsc(t *testing.T) {
	for _, x := range []struct {
		src      string
		expected []rune
	}{
		{"2:α\x1b3", []rune{'2', ':', 'α', -1, '3'}},
		{"\xe0\x80\x80a", []rune{0xfffd, 0xfffd, 0xfffd, 'a'}},
		{"\xe1\x28\xa1", []rune{0xfffd, '(', 0xfffd}},
		{"\xf0\x9f\x98\x1ba", []rune{0xfffd, -1, 'a'}},
		{"a\xf0\x9f\x98", []rune{'a'}},
	} {
		if actual := decode_with_cuts([]byte(x.src), nil); !slices.Equal(actual, x.expected) {
			t.Fatalf("Decoding of %q failed\nexpected: %q\nactual:   %q", x.src, x.expected, actual)
		}
	}
	for _, x := range append(utf8_test_runs, utf8_test_valid...) {
		x = strings.Repeat(x, 1+200/len(x))
		if actual := decode_with_cuts([]byte(x), nil); !slices.Equal(actual, []rune(x)) {
			t.Fatalf("Decoding of %q failed: %q", x, actual)
		}
	}
	var d UTF8Decoder
	d.DecodeToEsc([]byte("a\xe6\x97"))
	if d.Reset(); d.DecodeToEsc([]byte("b")) || string(d.Output) != "b" {
		t.Fatalf("Reset() did not discard the incomplete sequence: %q", d.Output)
	}
	// The cases from test_utf8_simd_decode in kitty_tests/parser.py
	for _, x := range []string{
		"2:α3", "2:α\x1b3", "2:α3:≤4:😸|", "abcd1234efgh5678", "abc\x1bd1234efgh5678", "abcd1234efgh5678ijklABCDmnopEFGH",
		"a\x1b", "\x1b", "\x1b\x1b", "日\x1b", "\xe6\x97\x1b",
	} {
		for _, n := range []int{1, 2, 4, 8} {
			check_decode(t, bytes.Repeat([]byte(x), n))
		}
	}
	check_decode(t, []byte("abcdef"+"ghijk"), 6)
	check_decode(t, []byte("2:α3"+":≤4:😸|"), 5)
	// incomplete sequences at the end of a chunk
	for _, prefix := range []string{"abcd", "😸"} {
		for _, suffix := range []string{"1234", "😸"} {
			for _, x := range []string{"\xf0\x9f\x98\xb8", "\xf0\x9f\x9b\xb8", "\xc3\xa4", "\xe2\x89\xa4"} {
				for cut := 1; cut < len(x); cut++ {
					check_decode(t, []byte(prefix+x+suffix), len(prefix)+cut)
				}
			}
		}
	}
	// short runs before an ESC, including with a pending incomplete sequence
	for n := range 40 {
		a := strings.Repeat("a", n)
		check_decode(t, []byte(a+"\x1b"))
		check_decode(t, []byte(a+"日\x1bb"))
		check_decode(t, []byte("\xe6\x97"+a+"\x1b"), 1)
	}
}

func TestUTF8DecodeLongInputs(t *testing.T) {
	// Long inputs exercise the decoding of blocks and chunks, put every
	// invalid sequence and an ESC at every position of an input of every
	// kind of valid text, split at every position.
	for _, run := range append(utf8_test_runs, "a", "é", "\U0001f600") {
		base := bytes.Repeat([]byte(run), 1+100/len(run))
		check_decode(t, base)
		for _, bad := range append(utf8_test_invalid, "\x1b") {
			for pos := range len(base) {
				src := slices.Concat(base[:pos], []byte(bad), base[pos:])
				check_decode(t, src)
				check_decode(t, src, pos+1)
			}
		}
		for cut := 1; cut < len(base); cut++ {
			check_decode(t, base, cut)
		}
	}
}

func random_utf8_test_data(rng *rand.Rand) []byte {
	var out []byte
	target := 70 + rng.IntN(630)
	bad_rate := []float64{0, 0, 0.01, 0.05}[rng.IntN(4)]
	esc_rate := []float64{0, 0, 0.01}[rng.IntN(3)]
	for len(out) < target {
		r := rng.Float64()
		switch {
		case r < bad_rate:
			out = append(out, utf8_test_invalid[rng.IntN(len(utf8_test_invalid))]...)
		case r < bad_rate+esc_rate:
			out = append(out, 0x1b)
		case r < 0.3:
			out = append(out, utf8_test_runs[rng.IntN(len(utf8_test_runs))]...)
		default:
			out = append(out, utf8_test_valid[rng.IntN(len(utf8_test_valid))]...)
		}
	}
	return out
}

func TestUTF8DecodeRandom(t *testing.T) {
	for seed := range uint64(2000) {
		rng := rand.New(rand.NewPCG(seed, 0))
		src := random_utf8_test_data(rng)
		cuts := make([]int, []int{0, 0, 1, 3, 10}[rng.IntN(5)])
		for i := range cuts {
			cuts[i] = 1 + rng.IntN(len(src)-1)
		}
		slices.Sort(cuts)
		check_decode(t, src, cuts...)
	}
}

func TestUTF8DecodeAlignment(t *testing.T) {
	// Every alignment of the input and output
	src := []byte(utf8_test_runs[0] + utf8_test_runs[1] + utf8_test_runs[3] + utf8_test_runs[2])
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
