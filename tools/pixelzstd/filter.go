// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pixelzstd

// The planar filter of o=p, matches planar_unfilter() in kitty/graphics.c. The
// green channel is subtracted from red and blue, the channels are split into
// planes, in the order red, green, blue, alpha, and in every plane the byte
// above is subtracted from every byte.

// Filter the pixels in src, which are rows of width pixels of channels bytes
// each, with channels being 3 or 4. dst and src must have the same length, which
// must be a whole number of rows, and must not overlap.
func Filter(dst, src []byte, width, channels int) {
	if len(src) == 0 {
		return
	}
	sz := len(src) / channels
	dst = dst[:sz*channels]
	if channels == 4 {
		split_4(dst[:sz], dst[sz:2*sz], dst[2*sz:3*sz], dst[3*sz:], src)
	} else {
		split_3(dst[:sz], dst[sz:2*sz], dst[2*sz:], src)
	}
	for c := range channels {
		plane := dst[c*sz : (c+1)*sz]
		// from the last row, so that the rows above are still the original ones
		for y := sz - width; y > 0; y -= width {
			subtract_bytes(plane[y:y+width], plane[y-width:y])
		}
	}
}

// Reverse Filter(), writing the pixels to dst. planes must have the same length
// as dst and is modified.
func Unfilter(dst, planes []byte, width, channels int) {
	if len(planes) == 0 {
		return
	}
	sz := len(planes) / channels
	for c := range channels {
		plane := planes[c*sz : (c+1)*sz]
		for y := width; y < sz; y += width {
			add_bytes(plane[y:y+width], plane[y-width:y])
		}
	}
	if channels == 4 {
		join_4(dst, planes[:sz], planes[sz:2*sz], planes[2*sz:3*sz], planes[3*sz:])
	} else {
		join_3(dst, planes[:sz], planes[sz:2*sz], planes[2*sz:])
	}
}
