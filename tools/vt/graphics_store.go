package vt

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/kovidgoyal/kitty/tools/pixelzstd"
)

// The data of the frames of the images. Nothing here draws them, so they are
// kept in the form they were received in, when that is smaller than their
// pixels, and decoded only when the pixels are needed. That saves memory and
// the data is sent as it is by WriteState().

type image_encoding uint8

const (
	// The pixels, in the format of the frame
	image_raw image_encoding = iota
	// The pixels compressed with zlib, as with o=z
	image_zlib
	// A PNG image, which decodes to RGBA pixels
	image_png
	// The pixels compressed with zstd, as with o=s
	image_zstd
	// The pixels filtered and compressed with zstd, as with o=p
	image_zstd_planar
)

type cached_image_data struct {
	data     []byte
	encoding image_encoding
	// The size of the pixels, which is what limits on the amount of data count, as C stores pixels
	size uint64
	// Unique to the pixels, it does not change when only their encoding does
	version uint64
	// The width of the rows of pixels and the number of bytes per pixel, only for image_zstd_planar, which cannot be
	// decoded without them
	width    uint32
	channels uint8
	// Whether nothing else has a reference to data, so that its memory can be used for another image when it is removed
	is_reusable bool
	// Set while an ImageCompressionJob has the data, see graphics_compress.go
	is_being_compressed bool
}

// The pixels that data with the encoding decodes to
func (d cached_image_data) decode() ([]byte, error) {
	switch d.encoding {
	case image_zlib:
		out, n, err := inflate_data(d.data, d.size)
		if err == nil && uint64(n) != d.size {
			err = io.ErrUnexpectedEOF
		}
		return out, err
	case image_zstd, image_zstd_planar:
		encoding := pixelzstd.Plain
		if d.encoding == image_zstd_planar {
			encoding = pixelzstd.Planar
		}
		out, err := pixelzstd.Decompress(d.data, d.size, encoding, int(d.width), int(d.channels))
		if err == nil && uint64(len(out)) != d.size {
			err = io.ErrUnexpectedEOF
		}
		return out, err
	case image_png:
		pixels, _, _, code, msg := decode_png(d.data)
		if code != "" {
			return nil, fmt.Errorf("%s: %s", code, msg)
		}
		if uint64(len(pixels)) != d.size {
			return nil, fmt.Errorf("The PNG image decoded to %d bytes instead of %d", len(pixels), d.size)
		}
		return pixels, nil
	}
	return slices.Clone(d.data), nil
}

// Decompress zlib data that is at most size bytes, returning a buffer of that
// size and the number of bytes written to it. Data that does not end where the
// buffer does is an io.ErrUnexpectedEOF.
func inflate_data(data []byte, size uint64) (out []byte, n int, err error) {
	r, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = r.Close() }() // only reading from memory, there is nothing to report
	out = make([]byte, size)
	for n < len(out) && err == nil {
		var m int
		m, err = r.Read(out[n:])
		n += m
	}
	if err == nil {
		// The output is full, the stream must end here
		var extra [1]byte
		if m, e := r.Read(extra[:]); m > 0 {
			err = io.ErrUnexpectedEOF // zlib reports that there is more data than space as Z_BUF_ERROR
		} else {
			err = e
		}
	}
	if err == io.EOF {
		err = nil
	}
	return out, n, err
}

// Take ownership of data and store it for the frame x, replacing what was stored. Matches add_to_cache()
func (self *graphics_manager) add_to_cache(x image_and_frame, data cached_image_data) {
	self.remove_from_cache(x)
	if data.encoding == image_raw {
		data.size = uint64(len(data.data))
	}
	self.version_counter++
	data.version = self.version_counter
	self.cache[x] = data
	self.cache_size += data.size
	self.add_compression_candidate(x, data)
	self.changed_images[x.image_id] = time.Now()
}

// Matches remove_from_cache()
func (self *graphics_manager) remove_from_cache(x image_and_frame) {
	if d, found := self.cache[x]; found {
		self.cache_size -= d.size
		delete(self.changes, x)
		self.changed_images[x.image_id] = time.Now()
		delete(self.cache, x)
		delete(self.uncompressed, x)
		if d.is_reusable {
			release_image_buffer(d.data)
		}
	}
}

// A copy of the pixels stored for the frame x, which the caller can change. Matches read_from_cache()
func (self *graphics_manager) read_from_cache(x image_and_frame) ([]byte, bool) {
	d, found := self.cache[x]
	if !found {
		return nil, false
	}
	ans, err := d.decode()
	if err != nil {
		self.policy.log_error("Failed to decode the data of an image with error: %s", err)
		return nil, false
	}
	return ans, true
}

// Decode the data of the frame f of img and of the frames it is drawn over, for
// frames whose pixels are about to be needed several times. The pixels can be
// compressed again later.
func (self *graphics_manager) decode_frame_chain(img *graphics_image, f *graphics_frame) {
	self.decode_frames(img, f, false)
}

// As decode_frame_chain() but the pixels are not compressed, for frames whose
// pixels are likely to be needed again and again
func (self *graphics_manager) keep_decoded(img *graphics_image, f *graphics_frame) {
	self.decode_frames(img, f, true)
}

func (self *graphics_manager) decode_frames(img *graphics_image, f *graphics_frame, keep bool) {
	for range max_frame_chain_length {
		if f == nil {
			return
		}
		x := image_and_frame{img.internal_id, f.id}
		if d, found := self.cache[x]; found && d.encoding != image_raw {
			if pixels, ok := self.read_from_cache(x); ok {
				self.store_decoded(x, pixels)
			}
		}
		if keep {
			self.do_not_compress(x)
		}
		if f.base_frame_id == 0 {
			return
		}
		f = img.frame_for_id(f.base_frame_id)
	}
}

// Store the pixels of the data of x in place of their encoded form
func (self *graphics_manager) store_decoded(x image_and_frame, pixels []byte) {
	d := self.cache[x]
	if d.is_reusable {
		release_image_buffer(d.data)
	}
	// the pixels are the same, so the version is kept
	d = cached_image_data{data: pixels, size: d.size, version: d.version}
	self.cache[x] = d
	self.add_compression_candidate(x, d)
}

// Whether there is data for the frame f of img and for the frames it is drawn
// over, so that its pixels can be had, without decoding them
func (self *graphics_manager) has_frame_data(img *graphics_image, f *graphics_frame) bool {
	for range max_frame_chain_length {
		if f == nil {
			return false
		}
		if _, found := self.cache[image_and_frame{img.internal_id, f.id}]; !found {
			return false
		}
		if f.base_frame_id == 0 {
			return true
		}
		f = img.frame_for_id(f.base_frame_id)
	}
	return false
}
