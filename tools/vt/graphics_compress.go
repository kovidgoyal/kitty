// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"time"
	"unsafe"

	"github.com/kovidgoyal/kitty/tools/pixelzstd"
)

// Compressing the pixels that programs sent uncompressed, so that they use less
// memory and are not compressed again every time the state of the screen is
// written, and compressing again with zstd those sent compressed with zlib, as
// that usually makes them much smaller, which speeds up attaching over a slow
// network. It takes long enough that it is not to be done while the screen is
// locked. As the screen can only be used by one goroutine, it offers jobs that
// the application can run on another one:
//
//	job, ok := screen.NextImageCompressionJob(time.Now().Add(-time.Second))
//	result := job.Compress() // does not use the screen
//	screen.StoreCompressedImage(result)

// Data smaller than this is not worth compressing
const min_size_to_compress_in_background = 16 * 1024

// The pixels of a frame of an image that are to be compressed
type ImageCompressionJob struct {
	gm  *graphics_manager
	key image_and_frame
	// Not changed by the screen while the job exists
	data            []byte
	encoding        image_encoding // image_raw or image_zlib
	size            uint64         // of the pixels
	width, channels int
}

// The result of ImageCompressionJob.Compress()
type CompressedImage struct {
	job      ImageCompressionJob
	data     []byte // nil if compression did not make the data smaller
	encoding image_encoding
	err      error // the data could not be decompressed
}

// Compress the pixels. This does not use the screen, so it can run while the screen is in use.
func (self ImageCompressionJob) Compress() CompressedImage {
	ans := CompressedImage{job: self}
	pixels := self.data
	if self.encoding == image_zlib {
		if pixels, ans.err = (cached_image_data{data: self.data, encoding: self.encoding, size: self.size}).decode(); ans.err != nil {
			return ans
		}
	}
	// zlib is sometimes better than zstd, in which case the data is kept as it is
	if data, o, ok := pixelzstd.Compress(pixels, self.width, self.channels, pixelzstd.Better); ok && len(data) < len(self.data) {
		// a copy, as the buffer of the compressor can be much larger than the data
		ans.data, ans.encoding = bytes.Clone(data), image_zstd
		if o == pixelzstd.Planar {
			ans.encoding = image_zstd_planar
		}
	}
	return ans
}

// Record that the data stored for x is to be compressed later, if it is worth compressing
func (self *graphics_manager) add_compression_candidate(x image_and_frame, data cached_image_data) {
	if (data.encoding == image_raw || data.encoding == image_zlib) && len(data.data) >= min_size_to_compress_in_background {
		self.uncompressed[x] = time.Now()
	}
}

// Leave the data of x as it is, for pixels that are used often
func (self *graphics_manager) do_not_compress(x image_and_frame) {
	delete(self.uncompressed, x)
	if d, found := self.cache[x]; found && d.is_being_compressed {
		d.is_being_compressed = false
		self.cache[x] = d
	}
}

func (self *graphics_manager) next_compression_job(added_before time.Time) (ans ImageCompressionJob, ok bool) {
	for x, added := range self.uncompressed {
		if !added.Before(added_before) {
			continue
		}
		// only offered once, so that data that does not compress is not tried again
		delete(self.uncompressed, x)
		img := self.img_by_internal_id(x.image_id)
		if img == nil {
			continue
		}
		f := img.frame_for_id(x.frame_id)
		// transient frames are replaced or deleted soon
		if f == nil || f.transient {
			continue
		}
		channels := int(img.indexed_px_sz)
		if channels == 0 {
			channels = int(px_size(f.is_opaque))
		}
		d := self.cache[x]
		// the job reads the data, so it must not be used for another image
		d.is_reusable, d.is_being_compressed = false, true
		self.cache[x] = d
		return ImageCompressionJob{gm: self, key: x, data: d.data, encoding: d.encoding, size: d.size, width: int(f.width), channels: channels}, true
	}
	return ans, false
}

// The number of bytes of memory used by the data of images
func (self *Screen) ImageDataMemory() (ans uint64) {
	for _, gm := range []*graphics_manager{self.main_grman, self.alt_grman} {
		for _, d := range gm.cache {
			ans += uint64(len(d.data))
		}
		for _, c := range gm.changes {
			ans += uint64(len(c.delta.data))
		}
	}
	return
}

// Whether there are images that NextImageCompressionJob() returns, now or later
func (self *Screen) HasImagesToCompress() bool {
	return len(self.main_grman.uncompressed) > 0 || len(self.alt_grman.uncompressed) > 0
}

// The next pixels to compress, of the images that were added before added_before, as
// those that are newer can be replaced soon, for example, when a program plays a video
func (self *Screen) NextImageCompressionJob(added_before time.Time) (ImageCompressionJob, bool) {
	if ans, ok := self.main_grman.next_compression_job(added_before); ok {
		return ans, true
	}
	return self.alt_grman.next_compression_job(added_before)
}

// Use the compressed pixels, unless the image has changed since the job was created
func (self *Screen) StoreCompressedImage(c CompressedImage) {
	gm := c.job.gm
	if gm != self.main_grman && gm != self.alt_grman {
		return
	}
	d, found := gm.cache[c.job.key]
	if !found || !d.is_being_compressed || d.encoding != c.job.encoding || unsafe.SliceData(d.data) != unsafe.SliceData(c.job.data) || len(d.data) != len(c.job.data) {
		return
	}
	d.is_being_compressed = false
	if c.err != nil {
		gm.policy.log_error("Failed to decode the data of an image with error: %s", c.err)
	}
	if c.data != nil {
		d.data, d.encoding = c.data, c.encoding
		if c.encoding == image_zstd_planar {
			d.width, d.channels = uint32(c.job.width), uint8(c.job.channels)
		}
	}
	// the size of the pixels, which limits count, is unchanged
	gm.cache[c.job.key] = d
}
