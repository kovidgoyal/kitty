// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pixelzstd

// Split RGB pixels into planes, subtracting green from red and blue
func split_3_scalar(r, g, b, src []byte) {
	r, b, src = r[:len(g)], b[:len(g)], src[:3*len(g)]
	for i := range g {
		px := src[3*i : 3*i+3 : 3*i+3]
		r[i], g[i], b[i] = px[0]-px[1], px[1], px[2]-px[1]
	}
}

// Split RGBA pixels into planes, subtracting green from red and blue
func split_4_scalar(r, g, b, a, src []byte) {
	r, b, a, src = r[:len(g)], b[:len(g)], a[:len(g)], src[:4*len(g)]
	for i := range g {
		px := src[4*i : 4*i+4 : 4*i+4]
		r[i], g[i], b[i], a[i] = px[0]-px[1], px[1], px[2]-px[1], px[3]
	}
}

// The reverse of split_3()
func join_3_scalar(dst, r, g, b []byte) {
	r, b, dst = r[:len(g)], b[:len(g)], dst[:3*len(g)]
	for i, green := range g {
		px := dst[3*i : 3*i+3 : 3*i+3]
		px[0], px[1], px[2] = r[i]+green, green, b[i]+green
	}
}

// The reverse of split_4()
func join_4_scalar(dst, r, g, b, a []byte) {
	r, b, a, dst = r[:len(g)], b[:len(g)], a[:len(g)], dst[:4*len(g)]
	for i, green := range g {
		px := dst[4*i : 4*i+4 : 4*i+4]
		px[0], px[1], px[2], px[3] = r[i]+green, green, b[i]+green, a[i]
	}
}

// dst[i] -= src[i]
func subtract_bytes_scalar(dst, src []byte) {
	src = src[:len(dst)]
	for i, x := range src {
		dst[i] -= x
	}
}

// dst[i] += src[i]
func add_bytes_scalar(dst, src []byte) {
	src = src[:len(dst)]
	for i, x := range src {
		dst[i] += x
	}
}
