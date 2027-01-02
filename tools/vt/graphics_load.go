package vt

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"errors"
	"io"
	"sync"
	"time"
	"unsafe"

	"github.com/kovidgoyal/kitty/tools/pixelzstd"
)

// Loading the data of images and frames, matches the code of graphics.c in the sections
// Decode formats and Loading image data. Files and shared memory are in graphics_file.go and PNG images in graphics_png.go.

// The error that all failures to read an image file are reported with, matches IMAGE_FILE_ERROR_CODE and IMAGE_FILE_ERROR_MSG
const (
	image_file_error_code = "EBADF"
	image_file_error_msg  = "Failed to read image file"
)

// Matches free_load_data()
func (self *graphics_manager) free_load_data() {
	ld := &self.currently_loading
	ld.buf, ld.own_buf = nil, nil
	ld.buf_capacity = 0
	ld.data = nil
	ld.original, ld.encoding = nil, image_raw
	ld.loading_for = image_and_frame{}
}

// Report the error and stop loading, matches ABRT in the loading code of graphics.c. Returns nil, so the callers can return it.
func (self *graphics_manager) abort_load(code, format string, args ...any) *graphics_image {
	self.fail(code, format, args...)
	self.currently_loading.loading_completed_successfully = false
	self.free_load_data()
	return nil
}

// Whether the transmission type reads the data from a file or shared memory, matches is_file_transmission()
func is_file_transmission(transmission_type byte) bool {
	switch transmission_type {
	case 'f', 'F', 't', 'T', 's', 'S':
		return true
	}
	return false
}

func is_shm_transmission(transmission_type byte) bool {
	return transmission_type == 's' || transmission_type == 'S'
}

func is_temp_file_transmission(transmission_type byte) bool {
	return transmission_type == 't' || transmission_type == 'T'
}

// Whether the file or object starts with a token that the program has to send, matches has_token() in graphics.c
func has_token(transmission_type byte) bool {
	return transmission_type == 'T' || transmission_type == 'S'
}

// Whether the transmission medium does not need proof that the program can access the data
func IsUnverifiedMedium(transmission_type byte) bool {
	return transmission_type == 'f' || transmission_type == 't' || transmission_type == 's'
}

// The transmission medium used by the program for this command, if it is one that does not need proof that the program
// can access the data, otherwise zero. Matches unverified_medium() in graphics.c
func unverified_medium(g *GraphicsCommand) byte {
	medium := g.Transmission_type
	if g.Handle_verb == 'f' {
		medium = g.Original_medium
	}
	if !IsUnverifiedMedium(medium) {
		return 0
	}
	return medium
}

// Whether loading with an unverified medium succeeds tells the program that a file exists and how large it is at least,
// for files it cannot read itself. Programs that display images rarely fail to load them, while one searching for files
// fails most of the time. So only unverified_failure_burst failures are allowed, of which one is forgotten every
// unverified_failure_interval. Once they are used up these media are blocked for both screens, see load_image_data(),
// until the user resets the terminal. Successes do not count, as a program can have as many as it likes with a file it
// knows of. Matches UnverifiedMediaLimit in graphics.h
type unverified_media_limit struct {
	used        uint
	refilled_at time.Time
	blocked     bool
}

const (
	unverified_failure_burst    = 10
	unverified_failure_interval = 30 * time.Second
)

// A variable so that tests can change it
var unverified_limit_now = time.Now

// Matches charge_unverified_medium()
func (l *unverified_media_limit) charge() {
	if l.blocked {
		return
	}
	now := unverified_limit_now()
	var forgotten int64
	if l.used > 0 {
		forgotten = int64(now.Sub(l.refilled_at) / unverified_failure_interval)
	}
	if forgotten >= int64(l.used) {
		l.used, l.refilled_at = 0, now
	} else if forgotten > 0 {
		l.used -= uint(forgotten)
		l.refilled_at = l.refilled_at.Add(time.Duration(forgotten) * unverified_failure_interval)
	}
	if l.used++; l.used >= unverified_failure_burst {
		l.blocked = true
	}
}

// Called after a command loaded data with an unverified medium, or failed to, before its response is finished. A
// transmission that is to be continued has not failed. Matches unverified_medium_used()
func (self *graphics_manager) unverified_medium_used(medium byte) {
	switch {
	case medium == 0:
	case self.command_response != "":
		// one that was refused because of RequireVerified says nothing about the file
		if !self.unverified_refused {
			self.unverified_limit.charge()
		}
	case medium == 'f' && self.partial_read:
		// The file is larger or smaller than what was asked for, which is how a program finds out the size of a file: every size up
		// to the actual one succeeds. Programs that display images read all of the file. Not for shared memory, whose
		// size can be rounded up, nor temporary files, which are removed.
		self.unverified_limit.charge()
	}
}

func (self *graphics_manager) requires_verified() bool {
	return self.policy != nil && self.policy.RequireVerified
}

// Whether errors that depend on the data must be reported with the generic image file error: it was read from a file,
// by the terminal or by the daemon of a domain, which sends it with the f private command. Matches hides_data_errors()
func hides_data_errors(g *GraphicsCommand) bool {
	return is_file_transmission(g.Transmission_type) || g.Handle_verb == 'f'
}

// The name of the error that zlib reports, matches zlib_strerror()
func zlib_strerror(err error) string {
	var corrupt flate.CorruptInputError
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "Z_BUF_ERROR"
	case errors.Is(err, zlib.ErrChecksum), errors.Is(err, zlib.ErrHeader), errors.Is(err, zlib.ErrDictionary), errors.As(err, &corrupt):
		return "Z_DATA_ERROR"
	}
	return "Unknown error: " + err.Error()
}

// Decompress the data that was loaded, which must be exactly data_sz bytes long. Matches inflate_zlib()
func (self *graphics_manager) inflate_zlib() bool {
	ld := &self.currently_loading
	out, n, err := inflate_data(ld.buf, ld.data_sz)
	if err != nil {
		self.fail("EINVAL", "Failed to inflate image data with error: %s", zlib_strerror(err))
		return false
	}
	if n < len(out) {
		self.fail("EINVAL", "Image data size post inflation does not match expected size")
		return false
	}
	self.free_load_data()
	ld.buf = out
	ld.buf_capacity = ld.data_sz
	return true
}

// Decompress the data of o=s and o=p, which must be exactly data_sz bytes long. Matches inflate_zstd()
func (self *graphics_manager) inflate_zstd(encoding byte) bool {
	ld := &self.currently_loading
	out, err := pixelzstd.Decompress(ld.buf, ld.data_sz, encoding, int(ld.width), int(px_size(ld.is_opaque)))
	if err != nil {
		self.fail("EINVAL", "Failed to decompress image data with error: %s", err)
		return false
	}
	if uint64(len(out)) != ld.data_sz {
		self.fail("EINVAL", "Image data size post decompression does not match expected size")
		return false
	}
	self.free_load_data()
	ld.buf = out
	ld.buf_capacity = ld.data_sz
	return true
}

// Replace the response about data that could not be decoded, as it tells the program things about the contents of a
// file that it may not be able to read itself. Matches mask_decode_error_for_file_transmission()
func (self *graphics_manager) mask_decode_error_for_file_transmission(g *GraphicsCommand) {
	if hides_data_errors(g) {
		self.policy.log_error("Failed to decode image file data with error: %s", self.command_response)
		self.fail(image_file_error_code, "%s", image_file_error_msg)
	}
}

// Prepare to load the data for the frame of the image img of the command g. Matches initialize_load_data()
func (self *graphics_manager) initialize_load_data(g *GraphicsCommand, img *graphics_image, transmission_type byte, data_fmt uint32, frame_id uint32) *graphics_image {
	self.free_load_data()
	self.currently_loading = graphics_load_data{}
	ld := &self.currently_loading
	ld.start_command = *g
	ld.width = g.Data_width
	ld.height = g.Data_height
	switch data_fmt {
	case graphics_format_png:
		if g.Data_sz > max_graphics_data_size {
			return self.abort_load("EINVAL", "PNG data size too large")
		}
		ld.is_4byte_aligned = true
		ld.is_opaque = false
		ld.data_sz = uint64(g.Data_sz)
		if ld.data_sz == 0 {
			ld.data_sz = 1024 * 100
		}
	case graphics_format_rgb, graphics_format_rgba:
		ld.data_sz = uint64(g.Data_width) * uint64(g.Data_height) * uint64(data_fmt/8)
		if ld.data_sz == 0 {
			return self.abort_load("EINVAL", "Zero width/height not allowed")
		}
		ld.is_4byte_aligned = data_fmt == graphics_format_rgba || ld.width%4 == 0
		ld.is_opaque = data_fmt == graphics_format_rgb
	case graphics_format_indexed, graphics_format_indexed_alpha:
		ld.indexed_px_sz = uint8(data_fmt / 8)
		ld.data_sz = uint64(g.Data_width) * uint64(g.Data_height) * uint64(ld.indexed_px_sz)
		if ld.data_sz == 0 {
			return self.abort_load("EINVAL", "Zero width/height not allowed")
		}
		ld.is_4byte_aligned = (uint64(ld.width)*uint64(ld.indexed_px_sz))%4 == 0
		ld.is_opaque = data_fmt == graphics_format_indexed
	default:
		return self.abort_load("EINVAL", "Unknown image format: %d", data_fmt)
	}
	ld.loading_for.image_id = img.internal_id
	ld.loading_for.frame_id = frame_id
	if transmission_type == 'd' {
		ld.buf_capacity = ld.data_sz + 10
		if g.Compressed != 0 {
			ld.buf_capacity = ld.data_sz + 1024 // compression header
		}
	}
	return img
}

const (
	max_preallocated_image_size = 64 * 1024 * 1024
	min_reusable_image_buffer   = 64 * 1024
)

// The buffers of images that were removed, for the images that replace them, as when a program displays an animation by
// transmitting every frame. Memory that was just used is still in the caches of the CPU, so filling it is much faster than
// filling memory that is new, and there is less garbage to collect. The garbage collector empties it.
var image_buffers sync.Pool

// An empty buffer with at least the specified capacity
func new_image_buffer(capacity int) []byte {
	if capacity >= min_reusable_image_buffer {
		// one that is much too large would waste memory for as long as the image exists
		if b, ok := image_buffers.Get().(*[]byte); ok && capacity <= cap(*b) && cap(*b)/2 <= capacity {
			return (*b)[:0]
		}
	}
	return make([]byte, 0, capacity)
}

// Nothing must use b after this
func release_image_buffer(b []byte) {
	if cap(b) >= min_reusable_image_buffer {
		image_buffers.Put(&b)
	}
}

// Add the payload of the command to the data that is being loaded. Matches load_image_data()
func (self *graphics_manager) load_image_data(img *graphics_image, g *GraphicsCommand, transmission_type byte, data_fmt uint32, payload []byte) *graphics_image {
	ld := &self.currently_loading
	if medium := unverified_medium(g); medium != 0 && self.requires_verified() {
		// Refused without looking at the payload, so this tells the program nothing about the file and nothing is
		// opened or removed
		self.unverified_refused = true
		return self.abort_load("EPERM", "The transmission medium t=%c is disabled, use t=%c", medium, medium-'a'+'A')
	} else if medium != 0 && self.unverified_limit.blocked {
		// Also without using the payload or the data. The errors are those of a file that does not exist, so that the
		// responses say nothing.
		if is_file_transmission(transmission_type) && len(payload) > max_image_filename_size {
			return self.abort_load("EINVAL", "Filename too long")
		}
		return self.abort_load(image_file_error_code, "%s", image_file_error_msg)
	}
	switch transmission_type {
	case 'd': // direct
		if g.Handle_verb == 'b' {
			// blank, the buffer can have the data of an image that was removed
			ld.buf = new_image_buffer(int(ld.data_sz))[:ld.data_sz]
			ld.own_buf = ld.buf[:0]
			clear(ld.buf)
			ld.loading_completed_successfully = true
			ld.loading_for = image_and_frame{}
			break
		}
		if ld.buf_capacity-uint64(len(ld.buf)) < uint64(len(payload)) {
			// PNG data can be of any size up to the limit, but the other formats have a known size
			if uint64(len(ld.buf))+uint64(len(payload)) > max_graphics_data_size || data_fmt != graphics_format_png {
				if hides_data_errors(g) {
					self.policy.log_error("Too much image data")
					return self.abort_load(image_file_error_code, "%s", image_file_error_msg)
				}
				return self.abort_load("EFBIG", "Too much data")
			}
			ld.buf_capacity = max(min(2*ld.buf_capacity, max_graphics_data_size), uint64(len(ld.buf))+uint64(len(payload)))
		}
		if need := len(ld.buf) + len(payload); need > cap(ld.buf) {
			// The size is usually known up front, so allocate all of it, as C does, instead of copying the data every
			// time the buffer grows. Not for very large sizes, as they need not be followed by that much data.
			ld.buf = append(new_image_buffer(max(need, 2*cap(ld.buf), int(min(ld.buf_capacity, max_preallocated_image_size)))), ld.buf...)
			ld.own_buf = ld.buf[:0]
		}
		ld.buf = append(ld.buf, payload...)
		if g.More == 0 {
			ld.loading_completed_successfully = true
			ld.loading_for = image_and_frame{}
		}
	case 'f', 'F', 't', 'T', 's', 'S': // files and POSIX shared memory, the upper case ones are verified
		if len(payload) > max_image_filename_size {
			return self.abort_load("EINVAL", "Filename too long")
		}
		if !self.load_image_data_from_file_payload(g, transmission_type, data_fmt, payload) {
			// the error response has already been set
			self.free_load_data()
			return nil
		}
	default:
		return self.abort_load("EINVAL", "Unknown transmission type: %c", g.Transmission_type)
	}
	return img
}

// Report that not enough data was received. Matches ABRT_INSUFFICIENT_DATA
func (self *graphics_manager) abort_insufficient_data(g *GraphicsCommand, buf_used, data_sz uint64) *graphics_image {
	if hides_data_errors(g) {
		// The size of a file must not be told to the client
		return self.abort_load(image_file_error_code, "%s", image_file_error_msg)
	}
	return self.abort_load("ENODATA", "Insufficient image data: %d < %d", buf_used, data_sz)
}

// Decompress the data if it is compressed and check there is enough. Matches process_image_data()
func (self *graphics_manager) process_image_data(img *graphics_image, g *GraphicsCommand, data_fmt uint32) *graphics_image {
	ld := &self.currently_loading
	if g.Compressed != 0 || data_fmt == graphics_format_png {
		var original []byte
		encoding := image_raw
		switch g.Compressed {
		case 'z':
			original, encoding = ld.buf, image_zlib
			if !self.inflate_zlib() {
				self.mask_decode_error_for_file_transmission(g)
				ld.loading_completed_successfully = false
				return nil
			}
		case pixelzstd.Plain, pixelzstd.Planar:
			// the pixels of PNG images are not known until they are decoded
			if data_fmt == graphics_format_png {
				return self.abort_load("EINVAL", "zstd compression cannot be used with PNG images")
			}
			original, encoding = ld.buf, image_zstd
			if g.Compressed == pixelzstd.Planar {
				if ld.indexed_px_sz != 0 {
					return self.abort_load("EINVAL", "The planar filter cannot be used with indexed color images")
				}
				encoding = image_zstd_planar
			}
			if !self.inflate_zstd(g.Compressed) {
				self.mask_decode_error_for_file_transmission(g)
				ld.loading_completed_successfully = false
				return nil
			}
		case 0:
		default:
			return self.abort_load("EINVAL", "Unknown image compression: %c", g.Compressed)
		}
		if data_fmt == graphics_format_png {
			// of a compressed PNG image, the PNG image is kept, which compresses better than zlib can
			original, encoding = ld.buf, image_png
			if !self.inflate_png() {
				self.mask_decode_error_for_file_transmission(g)
				ld.loading_completed_successfully = false
				return nil
			}
		}
		ld.data = ld.buf
		if uint64(len(ld.buf)) < ld.data_sz {
			return self.abort_insufficient_data(g, uint64(len(ld.buf)), ld.data_sz)
		}
		ld.original, ld.encoding = original, encoding
	} else {
		if uint64(len(ld.buf)) < ld.data_sz {
			return self.abort_insufficient_data(g, uint64(len(ld.buf)), ld.data_sz)
		}
		ld.data = ld.buf
		ld.loading_completed_successfully = true
	}
	return img
}

// Make the load for the continuation chunk of a command the one the load started with. Matches INIT_CHUNKED_LOAD
func (self *graphics_manager) init_chunked_load(g *GraphicsCommand) (*GraphicsCommand, byte, uint32) {
	ld := &self.currently_loading
	ld.start_command.More = g.More
	start := &ld.start_command
	tt := start.Transmission_type
	if tt == 0 {
		tt = 'd'
	}
	data_fmt := start.Format
	if data_fmt == 0 {
		data_fmt = graphics_format_rgba
	}
	return start, tt, data_fmt
}

// Load the data of an image, the t and T actions and queries. Matches handle_add_command()
func (self *graphics_manager) handle_add_command(g *GraphicsCommand, payload []byte, iid uint32, is_query bool, keep_image uint64) *graphics_image {
	ld := &self.currently_loading
	tt := g.Transmission_type
	if tt == 0 {
		tt = 'd'
	}
	data_fmt := g.Format
	if data_fmt == 0 {
		data_fmt = graphics_format_rgba
	}
	// the f private command starts a transmission, as that of a file does
	init_img := !(tt == 'd' && g.Handle_verb != 'f' && ld.loading_for.image_id != 0)
	var img *graphics_image
	if init_img {
		ld.loading_for = image_and_frame{}
		if g.Data_width > max_image_dimension || g.Data_height > max_image_dimension {
			return self.abort_load("EINVAL", "Image too large, width or height greater than %d", max_image_dimension)
		}
		self.remove_images(add_trim_predicate, keep_image)
		if iid != 0 {
			img = self.img_by_client_id(iid)
		}
		if img != nil {
			// data sent for the handle is for what is being replaced
			img.handle = 0
			self.free_image_resources(img)
			img.root_frame_data_loaded = false
			img.indexed_px_sz = 0
			img.is_drawn = false
			img.current_frame_index = 0
			img.animation_duration = 0
			img.animation_state = animation_stopped
			img.max_loops = 0
			img.current_loop = 0
			self.is_dirty = true
		} else {
			img = self.new_image()
			self.set_client_id(img, iid)
			img.client_number = g.Image_number
			if img.client_id == 0 && img.client_number != 0 {
				self.set_client_id(img, self.get_free_client_id())
				iid = img.client_id
			}
		}
		img.atime = self.tick()
		img.used_storage = 0
		if self.initialize_load_data(g, img, tt, data_fmt, 0) == nil {
			return nil
		}
		ld.start_command.Id = iid
	} else {
		g, tt, data_fmt = self.init_chunked_load(g)
		img = self.img_by_internal_id(ld.loading_for.image_id)
		if img == nil {
			ld.loading_for = image_and_frame{}
			return self.abort_load("EILSEQ", "More payload loading refers to non-existent image")
		}
	}
	img = self.load_image_data(img, g, tt, data_fmt, payload)
	if img == nil || !ld.loading_completed_successfully {
		return nil
	}
	ld.loading_for = image_and_frame{}
	img = self.process_image_data(img, g, data_fmt)
	if img == nil {
		return nil
	}
	px_sz := uint64(3)
	if ld.indexed_px_sz != 0 {
		px_sz = uint64(ld.indexed_px_sz)
	} else if !ld.is_opaque {
		px_sz = 4
	}
	required_sz := px_sz * uint64(ld.width) * uint64(ld.height)
	if ld.data_sz != required_sz {
		return self.abort_load("EINVAL", "Image dimensions: %dx%d do not match data size: %d, expected size: %d", ld.width, ld.height, ld.data_sz, required_sz)
	}
	if ld.loading_completed_successfully {
		img.width = ld.width
		img.height = ld.height
		img.indexed_px_sz = ld.indexed_px_sz
		if img.root_frame.id != 0 {
			self.remove_from_cache(image_and_frame{img.internal_id, img.root_frame.id})
		}
		img.frame_id_counter++
		img.root_frame = graphics_frame{
			id: img.frame_id_counter, is_opaque: ld.is_opaque, is_4byte_aligned: ld.is_4byte_aligned,
			width: img.width, height: img.height, transient: g.Usage_hints&graphics_usage_hint_transient != 0,
		}
		if !is_query {
			self.add_load_data_to_cache(image_and_frame{img.internal_id, img.root_frame.id})
			self.used_storage += required_sz
			img.used_storage = required_sz
		}
		img.root_frame_data_loaded = true
	}
	return img
}

// Move the loaded data into the cache, matches add_load_data_to_cache()
func (self *graphics_manager) add_load_data_to_cache(x image_and_frame) {
	ld := &self.currently_loading
	if ld.encoding != image_raw && uint64(len(ld.original)) < ld.data_sz {
		// a copy, as the buffer the data was received in can be much larger than it
		d := cached_image_data{data: bytes.Clone(ld.original), encoding: ld.encoding, size: ld.data_sz}
		if ld.encoding == image_zstd_planar {
			d.width, d.channels = ld.width, uint8(px_size(ld.is_opaque))
		}
		self.add_to_cache(x, d)
	} else {
		// processing the data, for example, decompressing it, can have replaced the buffer
		is_own := unsafe.SliceData(ld.data) == unsafe.SliceData(ld.own_buf)
		self.add_to_cache(x, cached_image_data{data: ld.data[:ld.data_sz], is_reusable: is_own})
	}
	ld.buf = nil
	ld.own_buf = nil
	ld.data = nil
	ld.original, ld.encoding = nil, image_raw
	ld.buf_capacity = 0
}
