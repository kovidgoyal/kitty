// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pixelzstd

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

func random_bytes(n int) []byte {
	r := rand.New(rand.NewPCG(1, 2))
	ans := make([]byte, n)
	for i := range ans {
		ans[i] = byte(r.Uint32())
	}
	return ans
}

// The filter as described in the graphics protocol
func reference_filter(src []byte, width, channels int) []byte {
	sz := len(src) / channels
	ans := make([]byte, len(src))
	for i := range sz {
		px := src[i*channels : (i+1)*channels]
		for c, v := range px {
			if c == 0 || c == 2 {
				v -= px[1]
			}
			ans[c*sz+i] = v
		}
	}
	for c := range channels {
		p := ans[c*sz : (c+1)*sz]
		for i := sz - 1; i >= width; i-- {
			p[i] -= p[i-width]
		}
	}
	return ans
}

// Compares the vectorized kernels with the straightforward implementation, for
// widths that have all sizes of remainders
func TestFilter(t *testing.T) {
	data := random_bytes(70 * 3 * 4)
	for _, channels := range []int{3, 4} {
		for width := 1; width <= 70; width++ {
			src := data[:width*3*channels]
			got := make([]byte, len(src))
			Filter(got, src, width, channels)
			if !bytes.Equal(got, reference_filter(src, width, channels)) {
				t.Fatalf("Filtering failed for width=%d channels=%d", width, channels)
			}
			back := make([]byte, len(src))
			Unfilter(back, got, width, channels)
			if !bytes.Equal(back, src) {
				t.Fatalf("Unfiltering failed for width=%d channels=%d", width, channels)
			}
		}
	}
}

// Pixels that change smoothly, so that the filter helps
func gradient(width, height, channels int) []byte {
	ans := make([]byte, 0, width*height*channels)
	noise := random_bytes(width * height)
	for y := range height {
		for x := range width {
			v := byte(x+y) + noise[y*width+x]&1
			ans = append(ans, []byte{v, v + 1, v + 2, 0xff}[:channels]...)
		}
	}
	return ans
}

func TestCompress(t *testing.T) {
	// repeats of a few pixels, which compresses better without the filter
	pattern := bytes.Repeat(random_bytes(4*7), 100*100/7)
	for _, x := range []struct {
		name     string
		data     []byte
		width    int
		channels int
		encoding byte
		ok       bool
	}{
		{"small gradient", gradient(40, 40, 3), 40, 3, Planar, true},
		{"large gradient", gradient(300, 200, 4), 300, 4, Planar, true},
		{"pattern", pattern[:len(pattern)/400*400], 100, 4, Plain, true},
		{"indexed", gradient(40, 40, 3), 120, 1, Plain, true},
		{"partial rows", make([]byte, 1001), 100, 4, Plain, true},
		{"random", random_bytes(3000), 10, 3, 0, false},
		{"empty", nil, 10, 3, 0, false},
	} {
		c, encoding, ok := Compress(x.data, x.width, x.channels, Default)
		if ok != x.ok || encoding != x.encoding {
			t.Fatalf("%s: got encoding %q and ok=%v", x.name, encoding, ok)
		}
		if !ok {
			continue
		}
		got, err := Decompress(c, uint64(len(x.data)), encoding, x.width, x.channels)
		if err != nil || !bytes.Equal(got, x.data) {
			t.Fatalf("%s: failed to decompress: %v", x.name, err)
		}
	}
}

func TestDecompressIsBounded(t *testing.T) {
	bomb := compress(Default, make([]byte, 16*1024*1024))
	for _, encoding := range []byte{Plain, Planar} {
		if _, err := Decompress(bomb, 4096, encoding, 32, 4); err == nil {
			t.Fatalf("No error for too much data with encoding %q", encoding)
		}
		small := compress(Default, make([]byte, 64))
		if got, err := Decompress(small, 4096, encoding, 32, 4); err != nil || len(got) != 64 {
			t.Fatalf("Wrong result for too little data with encoding %q: %d %v", encoding, len(got), err)
		}
		if _, err := Decompress(small[:len(small)-2], 64, encoding, 4, 4); err == nil {
			t.Fatalf("No error for truncated data with encoding %q", encoding)
		}
	}
}
