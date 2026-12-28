// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"slices"
	"time"

	"github.com/kovidgoyal/kitty/tools/simdstring"
)

// A client that attaches to a daemon is sent only what changed in the frames of
// animations that are not drawn over another frame, see WriteState(). Comparing
// the frames needs their pixels to be decoded, which takes long enough that it
// is not to be done while the screen is locked. So, as with compression, see
// graphics_compress.go, the screen offers jobs that the application runs on
// another goroutine:
//
//	job, ok := screen.NextFrameChangesJob(time.Now().Add(-time.Second))
//	result := job.Compute() // does not use the screen
//	screen.StoreFrameChanges(result)
//
// Frames whose changes are not computed yet are sent whole.

// The rectangle of a frame that differs from an earlier one
type frame_change struct {
	// The versions of the data the change was computed from, it is only valid
	// while they are unchanged, see frame_change_versions()
	versions []uint64
	// The frame that the rectangle is drawn over
	base_id       uint32
	x, y          uint32
	width, height uint32
	// The pixels of the rectangle, nil if sending them is not worth it
	delta frame_transmission
	// The first pixel of the frame, delta.format / 8 bytes
	first_pixel [4]byte
}

// A frame and the data of its pixels
type frame_snapshot struct {
	frame graphics_frame
	data  cached_image_data
}

// A frame followed by those it is drawn over
type frame_chain []frame_snapshot

type frame_to_compare struct {
	key             image_and_frame
	versions        []uint64
	frame, previous frame_chain
}

// The frames of an image whose changes are to be computed
type FrameChangesJob struct {
	gm            *graphics_manager
	image_id      uint64
	width, height uint32
	first         frame_chain
	frames        []frame_to_compare
}

type computed_change struct {
	key    image_and_frame
	change *frame_change
}

// The result of FrameChangesJob.Compute()
type FrameChanges struct {
	gm       *graphics_manager
	image_id uint64
	changes  []computed_change
	errors   []error // the data of frames that could not be decoded
}

// Whether the frame f of img, that is not drawn over an earlier one, is sent
// with all the pixels of the image. One that is only a part of the image, over a
// background color, is not, so what changed in it is not sent, as that would
// make the client store all of it.
func (img *graphics_image) sent_whole(f *graphics_frame) bool {
	return f.base_frame_id != 0 || f.covers(img)
}

// The pixels of the first frame of the chain, with those it is drawn over
// applied. size has only the dimensions of the image.
func (chain frame_chain) pixels(size *graphics_image) (ans coalesced_frame_data, err error) {
	for i := len(chain) - 1; i >= 0; i-- {
		data, err := chain[i].data.decode()
		if err != nil {
			return coalesced_frame_data{}, err
		}
		if i == len(chain)-1 {
			ans = size.get_coalesced_frame_data_standalone(&chain[i].frame, data)
		} else {
			size.draw_over(&ans, &chain[i].frame, data)
		}
	}
	return ans, nil
}

// Compare the frames. This does not use the screen, so it can run while the screen is in use.
func (self FrameChangesJob) Compute() FrameChanges {
	ans := FrameChanges{gm: self.gm, image_id: self.image_id}
	size := &graphics_image{width: self.width, height: self.height}
	// the previous frame of one is often the frame that was compared before it
	var last coalesced_frame_data
	var last_id uint32
	pixels := func(chain frame_chain) coalesced_frame_data {
		data, err := chain.pixels(size)
		if err != nil {
			ans.errors = append(ans.errors, err)
		}
		return data
	}
	first := pixels(self.first)
	for _, f := range self.frames {
		cur := pixels(f.frame)
		previous := first
		if p := f.previous[0].frame.id; p == last_id {
			previous = last
		} else if p != self.first[0].frame.id {
			previous = pixels(f.previous)
		}
		last, last_id = cur, f.frame[0].frame.id
		if c := compare_frames(size, cur, []coalesced_frame_data{previous, first}, []uint32{f.previous[0].frame.id, self.first[0].frame.id}); c != nil {
			c.versions = f.versions
			// keeping a rectangle that is not smaller than the whole frame only uses memory
			if len(c.delta.data)+delta_overhead >= len(f.frame[0].data.data) {
				c.delta.data = nil
			}
			ans.changes = append(ans.changes, computed_change{f.key, c})
		}
	}
	return ans
}

// The escape codes that are needed to send a change in addition to its pixels
// take less than this many bytes
const delta_overhead = 128

// The smallest change that turns one of the bases into cur, the first one is
// preferred when they are as good. nil if cur cannot be compared.
func compare_frames(size *graphics_image, cur coalesced_frame_data, bases []coalesced_frame_data, ids []uint32) *frame_change {
	bpp := int(px_size(cur.is_opaque))
	width, height := int(size.width), int(size.height)
	num := width * height * bpp
	if len(cur.buf) < num {
		return nil
	}
	ans := &frame_change{}
	found := false
	var x, y, w, h int
	for i, b := range bases {
		// a frame has the format of the one it is drawn over
		if b.is_opaque != cur.is_opaque || len(b.buf) < num {
			continue
		}
		bx, by, bw, bh := changed_rect(b.buf[:num], cur.buf[:num], width, height, bpp)
		if !found || bw*bh < w*h {
			found, ans.base_id, x, y, w, h = true, ids[i], bx, by, bw, bh
		}
	}
	// a change of the whole frame is recorded, so that it is not computed again
	if !found || w*h == width*height {
		return ans
	}
	pixels := make([]byte, 0, w*h*bpp)
	for row := y; row < y+h; row++ {
		start := (row*width + x) * bpp
		pixels = append(pixels, cur.buf[start:start+w*bpp]...)
	}
	ans.x, ans.y, ans.width, ans.height = uint32(x), uint32(y), uint32(w), uint32(h)
	ans.delta = frame_transmission{format: uint32(bpp) * 8, data: pixels, width: uint32(w)}.compressed()
	// a copy, as the buffer of the compressor can be much larger than the data
	ans.delta.data = bytes.Clone(ans.delta.data)
	copy(ans.first_pixel[:], cur.buf[:bpp])
	return ans
}

// The smallest rectangle outside which the pixels of a and b are the same, one
// pixel if they are all the same, as a frame cannot be empty
func changed_rect(a, b []byte, width, height, bpp int) (x, y, w, h int) {
	stride := width * bpp
	same_row := func(row int) bool { return bytes.Equal(a[row*stride:(row+1)*stride], b[row*stride:(row+1)*stride]) }
	top, bottom := 0, height-1
	for top < height && same_row(top) {
		top++
	}
	if top == height {
		return 0, 0, 1, 1
	}
	for same_row(bottom) {
		bottom--
	}
	// the range of the bytes of a row that differ
	left, right := stride, 0
	for row := top; row <= bottom; row++ {
		ra, rb := a[row*stride:(row+1)*stride], b[row*stride:(row+1)*stride]
		if i := simdstring.IndexDifference(ra[:left], rb[:left]); i > -1 {
			left = i
		}
		if i := simdstring.LastIndexDifference(ra[right:], rb[right:]); i > -1 {
			right += i + 1
		}
	}
	x = left / bpp
	return x, top, (right+bpp-1)/bpp - x, bottom - top + 1
}

// The frame with the id f and those it is drawn over, false if the data of one
// of them is missing
func (self *graphics_manager) frame_chain_of(img *graphics_image, f *graphics_frame) (ans frame_chain, ok bool) {
	for f != nil && len(ans) < max_frame_chain_length {
		d, found := self.cache[image_and_frame{img.internal_id, f.id}]
		if !found {
			break
		}
		ans = append(ans, frame_snapshot{*f, d})
		if f.base_frame_id == 0 {
			return ans, true
		}
		f = img.frame_for_id(f.base_frame_id)
	}
	return nil, false
}

// The number, starting at 1, of the frame that the frame at index i of the
// extra frames of img is drawn over, zero if it is not drawn over an earlier one
func base_frame_number(img *graphics_image, i int, base_id uint32) uint32 {
	if base_id == 0 {
		return 0
	}
	if img.root_frame.id == base_id {
		return 1
	}
	if j := slices.IndexFunc(img.extra_frames[:i], func(x graphics_frame) bool { return x.id == base_id }); j > -1 {
		return uint32(j) + 2
	}
	return 0
}

// What the change of the frame at index i of the extra frames of img is
// computed from: its data, that of the previous frame and that of the first one
func (self *graphics_manager) frame_change_versions(img *graphics_image, i int) (versions []uint64, frame, previous frame_chain, ok bool) {
	p := &img.root_frame
	if i > 0 {
		p = &img.extra_frames[i-1]
	}
	frame, ok1 := self.frame_chain_of(img, &img.extra_frames[i])
	previous, ok2 := self.frame_chain_of(img, p)
	first, ok3 := self.frame_chain_of(img, &img.root_frame)
	if !ok1 || !ok2 || !ok3 {
		return nil, nil, nil, false
	}
	for _, chain := range []frame_chain{frame, previous, first} {
		for _, s := range chain {
			versions = append(versions, s.data.version)
		}
	}
	return versions, frame, previous, true
}

// The change of the frame at index i of the extra frames of img, nil if it has
// not been computed for its current pixels
func (self *graphics_manager) frame_change_of(img *graphics_image, i int) *frame_change {
	c := self.changes[image_and_frame{img.internal_id, img.extra_frames[i].id}]
	if c == nil {
		return nil
	}
	if versions, _, _, ok := self.frame_change_versions(img, i); !ok || !slices.Equal(versions, c.versions) {
		return nil
	}
	return c
}

func (self *graphics_manager) next_frame_changes_job(added_before time.Time) (ans FrameChangesJob, ok bool) {
	for image_id, changed := range self.changed_images {
		if !changed.Before(added_before) {
			continue
		}
		delete(self.changed_images, image_id)
		img := self.img_by_internal_id(image_id)
		if img == nil || img.indexed_px_sz != 0 || len(img.extra_frames) == 0 {
			continue
		}
		ans = FrameChangesJob{gm: self, image_id: image_id, width: img.width, height: img.height}
		for i := range img.extra_frames {
			f := &img.extra_frames[i]
			// frames drawn over another are sent as they are stored, transient ones are replaced soon
			if f.transient || base_frame_number(img, i, f.base_frame_id) != 0 || !img.sent_whole(f) || self.frame_change_of(img, i) != nil {
				continue
			}
			versions, frame, previous, found := self.frame_change_versions(img, i)
			if !found {
				continue
			}
			ans.first, _ = self.frame_chain_of(img, &img.root_frame)
			// the job reads the data, so it must not be used for another image
			for _, chain := range []frame_chain{frame, previous, ans.first} {
				for _, s := range chain {
					x := image_and_frame{image_id, s.frame.id}
					d := self.cache[x]
					d.is_reusable = false
					self.cache[x] = d
				}
			}
			ans.frames = append(ans.frames, frame_to_compare{image_and_frame{image_id, f.id}, versions, frame, previous})
		}
		if len(ans.frames) > 0 {
			return ans, true
		}
	}
	return FrameChangesJob{}, false
}

// Whether there are images that NextFrameChangesJob() returns, now or later
func (self *Screen) HasFrameChangesToCompute() bool {
	return len(self.main_grman.changed_images) > 0 || len(self.alt_grman.changed_images) > 0
}

// The next frames to compare, of the images that have not changed since
// changed_before, as those that did can change again soon
func (self *Screen) NextFrameChangesJob(changed_before time.Time) (FrameChangesJob, bool) {
	if ans, ok := self.main_grman.next_frame_changes_job(changed_before); ok {
		return ans, true
	}
	return self.alt_grman.next_frame_changes_job(changed_before)
}

// Keep the changes of the frames that are unchanged since the job was created
func (self *Screen) StoreFrameChanges(c FrameChanges) {
	gm := c.gm
	if gm != self.main_grman && gm != self.alt_grman {
		return
	}
	for _, err := range c.errors {
		gm.policy.log_error("Failed to decode the data of an image with error: %s", err)
	}
	img := gm.img_by_internal_id(c.image_id)
	if img == nil {
		return
	}
	for _, x := range c.changes {
		i := slices.IndexFunc(img.extra_frames, func(f graphics_frame) bool { return f.id == x.key.frame_id })
		if i < 0 {
			continue
		}
		if versions, _, _, ok := gm.frame_change_versions(img, i); ok && slices.Equal(versions, x.change.versions) {
			gm.changes[x.key] = x.change
		}
	}
}
