package vt

import (
	"math"
)

// Frames, animation and composition, matches the sections Animation and composition a=c of graphics.c. Nothing
// is drawn or timed here, so the code that advances running animations is not ported, the host has to do that.

// The pixels of a frame with all the frames it is drawn over applied, matches CoalescedFrameData
type coalesced_frame_data struct {
	buf                                    []byte
	is_4byte_aligned, is_opaque, transient bool
}

// The arguments of compose() and compose_rectangles(), matches ComposeData
type compose_data struct {
	needs_blending                                                                                                           bool
	over_px_sz, under_px_sz                                                                                                  uint32
	over_width, over_height, under_width, under_height, over_offset_x, over_offset_y, under_offset_x, under_offset_y, stride uint32
}

// x / 255 rounded to nearest, for x <= 255*255, matches div255_round() in simd-string.h
func div255_round(x uint32) uint32 {
	y := x + 128
	return (y + y>>8) >> 8
}

// Draw the pixel src over the pixel dst, with straight alpha. Matches blend_pixel_over_straight()
func blend_pixel_over_straight(dst, src []byte) {
	alpha, dst_alpha := uint32(src[3]), uint32(dst[3])
	inv_alpha := 255 - alpha
	denom := alpha*255 + dst_alpha*inv_alpha
	if denom == 0 {
		return // both fully transparent, leave dst unchanged
	}
	for c := range 3 {
		num := uint32(src[c])*alpha*255 + uint32(dst[c])*dst_alpha*inv_alpha
		// float division and round to nearest, as the SIMD implementations in C do
		dst[c] = uint8(math.RoundToEven(float64(float32(num) / float32(denom))))
	}
	dst[3] = uint8(div255_round(denom))
}

// Draw the pixel src over the opaque pixel dst of dst_bpp bytes. Matches blend_pixel_over_opaque()
func blend_pixel_over_opaque(dst, src []byte, dst_bpp uint32) {
	alpha := uint32(src[3])
	inv_alpha := 255 - alpha
	for c := range 3 {
		dst[c] = uint8(div255_round(uint32(src[c])*alpha + uint32(dst[c])*inv_alpha))
	}
	if dst_bpp == 4 {
		dst[3] = 255
	}
}

// Matches copy_or_blend_row()
func copy_or_blend_row(under_row, over_row []byte, num_px uint, under_px_sz, over_px_sz uint32, needs_blending bool) {
	if needs_blending && over_px_sz == 4 {
		for x := range num_px {
			if under_px_sz == 4 {
				blend_pixel_over_straight(under_row[4*x:], over_row[4*x:])
			} else {
				blend_pixel_over_opaque(under_row[3*x:], over_row[4*x:], 3)
			}
		}
		return
	}
	for x := range num_px {
		under_px := under_row[uint(under_px_sz)*x:]
		over_px := over_row[uint(over_px_sz)*x:]
		under_px[0], under_px[1], under_px[2] = over_px[0], over_px[1], over_px[2]
		if under_px_sz == 4 {
			under_px[3] = 255
			if over_px_sz == 4 {
				under_px[3] = over_px[3]
			}
		}
	}
}

// Compose two equal sized, non-overlapping rectangles at different offsets. Inconsistent geometry, offsets or
// sizes larger than the buffers, never reads or writes outside them. The arithmetic of the rows is in 32 bits
// where it is in C, so that the same cells are drawn. Matches compose_rectangles().
func compose_rectangles(d compose_data, under_data, over_data []byte) {
	can_copy_rows := !d.needs_blending && d.over_px_sz == d.under_px_sz
	min_width := min(d.under_width, d.over_width)
	for y := uint32(0); y < d.under_height && y < d.over_height; y++ {
		under_off := uint64(y+d.under_offset_y)*uint64(d.under_px_sz)*uint64(d.stride) + uint64(d.under_offset_x)*uint64(d.under_px_sz)
		over_off := uint64(y+d.over_offset_y)*uint64(d.over_px_sz)*uint64(d.stride) + uint64(d.over_offset_x)*uint64(d.over_px_sz)
		if under_off+uint64(d.under_px_sz)*uint64(min_width) > uint64(len(under_data)) || over_off+uint64(d.over_px_sz)*uint64(min_width) > uint64(len(over_data)) {
			break
		}
		under_row, over_row := under_data[under_off:], over_data[over_off:]
		if can_copy_rows {
			copy(under_row[:uint64(d.over_px_sz)*uint64(min_width)], over_row)
		} else {
			copy_or_blend_row(under_row, over_row, uint(min_width), d.under_px_sz, d.over_px_sz, d.needs_blending)
		}
	}
}

// Draw the over data, a rectangle at an offset, over the under data, which is the size of the image. Matches compose().
func compose(d compose_data, under_data, over_data []byte) {
	can_copy_rows := !d.needs_blending && d.over_px_sz == d.under_px_sz
	var min_row_sz uint32
	if d.over_offset_x < d.under_width {
		min_row_sz = d.under_width - d.over_offset_x
	}
	min_row_sz = min(min_row_sz, d.over_width)
	for y := uint32(0); y+d.over_offset_y < d.under_height && y < d.over_height; y++ {
		under_off := uint64(y+d.over_offset_y)*uint64(d.under_px_sz)*uint64(d.under_width) + uint64(d.under_px_sz)*uint64(d.over_offset_x)
		over_off := uint64(y) * uint64(d.over_px_sz) * uint64(d.over_width)
		if under_off+uint64(d.under_px_sz)*uint64(min_row_sz) > uint64(len(under_data)) || over_off+uint64(d.over_px_sz)*uint64(min_row_sz) > uint64(len(over_data)) {
			break
		}
		under_row, over_row := under_data[under_off:], over_data[over_off:]
		if can_copy_rows {
			copy(under_row[:uint64(d.over_px_sz)*uint64(min_row_sz)], over_row)
		} else {
			copy_or_blend_row(under_row, over_row, uint(min_row_sz), d.under_px_sz, d.over_px_sz, d.needs_blending)
		}
	}
}

// The number of bytes of a pixel of an image that is opaque or not
func px_size(is_opaque bool) uint32 {
	if is_opaque {
		return 3
	}
	return 4
}

// The frame being shown. Matches current_frame()
func (img *graphics_image) current_frame() *graphics_frame {
	if int(img.current_frame_index) > len(img.extra_frames) {
		return nil
	}
	if img.current_frame_index != 0 {
		return &img.extra_frames[img.current_frame_index-1]
	}
	return &img.root_frame
}

// Matches frame_for_id()
func (img *graphics_image) frame_for_id(frame_id uint32) *graphics_frame {
	if img.root_frame.id == frame_id {
		return &img.root_frame
	}
	for i := range img.extra_frames {
		if img.extra_frames[i].id == frame_id {
			return &img.extra_frames[i]
		}
	}
	return nil
}

// The frame with the number, 1 is the root frame. Matches frame_for_number()
func (img *graphics_image) frame_for_number(frame_number uint32) *graphics_frame {
	switch frame_number {
	case 1:
		return &img.root_frame
	case 0:
		return nil
	}
	if int(frame_number-2) < len(img.extra_frames) {
		return &img.extra_frames[frame_number-2]
	}
	return nil
}

// Matches change_gap()
func (img *graphics_image) change_gap(f *graphics_frame, gap int32) {
	prev_gap := f.gap
	f.gap = uint32(max(0, gap))
	if uint64(prev_gap) < img.animation_duration {
		img.animation_duration -= uint64(prev_gap)
	} else {
		img.animation_duration = 0
	}
	img.animation_duration += uint64(f.gap)
}

// The most frames that are followed from a frame to those it is drawn over
const max_frame_chain_length = 33

// The pixels of a frame that is not drawn over another. Matches get_coalesced_frame_data_standalone()
func (img *graphics_image) get_coalesced_frame_data_standalone(f *graphics_frame, frame_data []byte) coalesced_frame_data {
	ans := coalesced_frame_data{transient: f.transient}
	if f.width == img.width && f.height == img.height && f.x == 0 && f.y == 0 {
		ans.buf = frame_data
		ans.is_4byte_aligned = f.is_4byte_aligned
		ans.is_opaque = f.is_opaque
		return ans
	}
	bytes_per_pixel := px_size(f.is_opaque)
	base := make([]byte, uint64(img.width)*uint64(img.height)*uint64(bytes_per_pixel))
	if f.bgcolor != 0 {
		r, g, b, a := uint8(f.bgcolor>>24), uint8(f.bgcolor>>16), uint8(f.bgcolor>>8), uint8(f.bgcolor)
		for i := 0; i+int(bytes_per_pixel) <= len(base); i += int(bytes_per_pixel) {
			base[i], base[i+1], base[i+2] = r, g, b
			if bytes_per_pixel == 4 {
				base[i+3] = a
			}
		}
	}
	d := compose_data{
		over_px_sz: bytes_per_pixel, under_px_sz: bytes_per_pixel, over_width: f.width, over_height: f.height,
		over_offset_x: f.x, over_offset_y: f.y, under_width: img.width, under_height: img.height,
		needs_blending: f.alpha_blend && !f.is_opaque,
	}
	compose(d, base, frame_data)
	ans.buf = base
	ans.is_4byte_aligned = bytes_per_pixel == 4 || img.width%4 == 0
	ans.is_opaque = f.is_opaque
	return ans
}

// The pixels of a frame, with the frames it is drawn over applied. The buf is nil if there are none.
// Matches get_coalesced_frame_data_impl()
func (self *graphics_manager) get_coalesced_frame_data_impl(img *graphics_image, f *graphics_frame, count uint) coalesced_frame_data {
	if count >= max_frame_chain_length {
		return coalesced_frame_data{} // prevent infinite recursion
	}
	frame_data, found := self.read_from_cache(image_and_frame{img.internal_id, f.id})
	if !found {
		return coalesced_frame_data{}
	}
	if f.base_frame_id == 0 {
		return img.get_coalesced_frame_data_standalone(f, frame_data)
	}
	base := img.frame_for_id(f.base_frame_id)
	if base == nil {
		return coalesced_frame_data{}
	}
	base_data := self.get_coalesced_frame_data_impl(img, base, count+1)
	if base_data.buf == nil {
		return coalesced_frame_data{}
	}
	img.draw_over(&base_data, f, frame_data)
	return base_data
}

// Draw the data of the frame f over the pixels of the frame it is drawn over
func (img *graphics_image) draw_over(base *coalesced_frame_data, f *graphics_frame, frame_data []byte) {
	d := compose_data{
		over_px_sz: px_size(f.is_opaque), under_px_sz: px_size(base.is_opaque), over_width: f.width, over_height: f.height,
		over_offset_x: f.x, over_offset_y: f.y, under_width: img.width, under_height: img.height,
		needs_blending: f.alpha_blend && !f.is_opaque,
	}
	compose(d, base.buf, frame_data)
	base.transient = base.transient || f.transient
}

// The data of the frame f with the frames it is drawn over applied, with the cache of the image used. Matches get_coalesced_frame_data()
func (self *graphics_manager) get_coalesced_frame_data(img *graphics_image, f *graphics_frame) coalesced_frame_data {
	return self.get_coalesced_frame_data_impl(img, f, 0)
}

// Record that the current frame is the one shown, the data is only checked to exist as nothing is uploaded.
// Matches update_current_frame()
func (self *graphics_manager) update_current_frame(img *graphics_image, data *coalesced_frame_data) {
	if data == nil {
		f := img.current_frame()
		if f == nil {
			return
		}
		if !self.has_frame_data(img, f) {
			return
		}
	}
	img.displayed_frame_id = img.current_frame().id
}

// Whether drawing the frame needs more than a few frames. Matches reference_chain_too_large()
func (img *graphics_image) reference_chain_too_large(frame *graphics_frame) bool {
	limit := img.width * img.height * 2
	drawn_area := frame.width * frame.height
	num := 1
	for drawn_area < limit && num < 5 {
		if frame.base_frame_id == 0 {
			break
		}
		if frame = img.frame_for_id(frame.base_frame_id); frame == nil {
			break
		}
		drawn_area += frame.width * frame.height
		num++
	}
	return num >= 5 || drawn_area >= limit
}

// Whether the frame or one it is drawn over is transient. Matches frame_chain_is_transient()
func (img *graphics_image) frame_chain_is_transient(frame *graphics_frame) bool {
	// matches the recursion depth limit in get_coalesced_frame_data_impl()
	num := 0
	for frame != nil {
		if frame.transient {
			return true
		}
		if frame.base_frame_id == 0 {
			break
		}
		if num++; num >= max_frame_chain_length {
			break
		}
		frame = img.frame_for_id(frame.base_frame_id)
	}
	return false
}

// Load the data of a frame, adding it or editing it. g is a copy of the command, which is changed. Matches
// handle_animation_frame_load_command()
func (self *graphics_manager) handle_animation_frame_load_command(g *GraphicsCommand, img *graphics_image, payload []byte) *graphics_image {
	data_fmt := g.Format
	if data_fmt == 0 {
		data_fmt = graphics_format_rgba
	}
	tt := g.Transmission_type
	if tt == 0 {
		tt = 'd'
	}
	ld := &self.currently_loading
	is_chunked_continuation := tt == 'd' && g.Handle_verb != 'f' && ld.loading_for.image_id == img.internal_id
	if is_chunked_continuation {
		g, tt, data_fmt = self.init_chunked_load(g) // g is now the command that started the chunked load
	}
	if img.indexed_px_sz != 0 || data_fmt == graphics_format_indexed || data_fmt == graphics_format_indexed_alpha {
		return self.abort_load("EINVAL", "Animation is not supported for indexed color images")
	}
	frame_number := g.frame_number()
	if frame_number == 0 || int(frame_number) > len(img.extra_frames)+2 {
		frame_number = uint32(len(img.extra_frames) + 2)
	}
	is_new_frame := int(frame_number) == len(img.extra_frames)+2
	g.Num_lines = frame_number // the frame number
	if !is_chunked_continuation {
		ld.loading_for = image_and_frame{}
		if g.Data_width > max_image_dimension || g.Data_height > max_image_dimension {
			return self.abort_load("EINVAL", "Image too large, width or height greater than %d", max_image_dimension)
		}
		if self.initialize_load_data(g, img, tt, data_fmt, frame_number-1) == nil {
			return nil
		}
	}
	if img = self.load_image_data(img, g, tt, data_fmt, payload); img == nil || !ld.loading_completed_successfully {
		return nil
	}
	ld.loading_for = image_and_frame{}
	img = self.process_image_data(img, g, data_fmt)
	if img == nil || !ld.loading_completed_successfully {
		return img
	}
	bytes_per_pixel := uint64(px_size(ld.is_opaque))
	if ld.data_sz < bytes_per_pixel*uint64(ld.width)*uint64(ld.height) {
		return self.abort_load("ENODATA", "Insufficient image data %d < %d", ld.data_sz, bytes_per_pixel*uint64(g.Data_width)*uint64(g.Data_height))
	}
	// the size of a PNG image comes from its data, which must not be told to the client when it was read from a file
	if data_fmt == graphics_format_png && hides_data_errors(g) && (ld.width > img.width || ld.height > img.height) {
		self.policy.log_error("PNG frame of size %dx%d is larger than the image: %dx%d", ld.width, ld.height, img.width, img.height)
		return self.abort_load(image_file_error_code, "%s", image_file_error_msg)
	}
	if ld.width > img.width {
		return self.abort_load("EINVAL", "Frame width %d larger than image width: %d", ld.width, img.width)
	}
	if ld.height > img.height {
		return self.abort_load("EINVAL", "Frame height %d larger than image height: %d", ld.height, img.height)
	}
	if is_new_frame && self.cache_size+ld.data_sz > self.storage_limit*5 {
		self.remove_images(trim_predicate, img.internal_id)
		if self.cache_size+ld.data_sz > self.storage_limit*5 {
			return self.abort_load("ENOSPC", "Cache size exceeded cannot add new frames")
		}
	}
	transmitted_frame := graphics_frame{
		width: ld.width, height: ld.height, x: g.X_offset, y: g.Y_offset, is_4byte_aligned: ld.is_4byte_aligned, is_opaque: ld.is_opaque,
		alpha_blend: g.blend_mode() != 1 && !ld.is_opaque, bgcolor: g.bgcolor(),
		transient: g.Usage_hints&graphics_usage_hint_transient != 0,
	}
	switch gap := g.gap(); {
	case gap > 0:
		transmitted_frame.gap = uint32(gap)
	case gap < 0:
		transmitted_frame.gap = 0
	default:
		transmitted_frame.gap = default_frame_gap
	}
	if is_new_frame {
		img.frame_id_counter++
		transmitted_frame.id = img.frame_id_counter
		key := image_and_frame{img.internal_id, transmitted_frame.id}
		if other_number := g.other_frame_number(); other_number != 0 {
			other_frame := img.frame_for_number(other_number)
			if other_frame == nil {
				return self.abort_load("EINVAL", "No frame with number: %d found", other_number)
			}
			if other_frame.base_frame_id != 0 && img.reference_chain_too_large(other_frame) {
				// since there is a long reference chain to render this frame, make
				// it a fully coalesced key frame, for performance
				// more frames can be added over the same ones
				self.keep_decoded(img, other_frame)
				cfd := self.get_coalesced_frame_data(img, other_frame)
				if cfd.buf == nil {
					return self.abort_load("EINVAL", "Failed to get data from frame referenced by frame: %d", frame_number)
				}
				d := compose_data{
					over_px_sz: px_size(transmitted_frame.is_opaque), under_px_sz: px_size(cfd.is_opaque), over_width: transmitted_frame.width,
					over_height: transmitted_frame.height, over_offset_x: transmitted_frame.x, over_offset_y: transmitted_frame.y,
					under_width: img.width, under_height: img.height, needs_blending: transmitted_frame.alpha_blend && !transmitted_frame.is_opaque,
				}
				compose(d, cfd.buf, ld.data)
				self.free_load_data()
				// The coalesced frame is the data that is loaded now
				ld.data_sz = uint64(img.width) * uint64(img.height) * uint64(d.under_px_sz)
				ld.buf = cfd.buf
				ld.data = cfd.buf
				ld.buf_capacity = ld.data_sz
				transmitted_frame.width, transmitted_frame.height, transmitted_frame.x, transmitted_frame.y = img.width, img.height, 0, 0
				transmitted_frame.is_4byte_aligned = cfd.is_4byte_aligned
				transmitted_frame.is_opaque = cfd.is_opaque
				transmitted_frame.transient = transmitted_frame.transient || cfd.transient
			} else {
				transmitted_frame.base_frame_id = other_frame.id
				transmitted_frame.transient = transmitted_frame.transient || img.frame_chain_is_transient(other_frame)
			}
		}
		img.extra_frames = append(img.extra_frames, transmitted_frame)
		self.add_load_data_to_cache(key)
		img.animation_duration += uint64(transmitted_frame.gap)
	} else {
		frame := img.frame_for_number(frame_number)
		if frame == nil {
			return self.abort_load("EINVAL", "No frame with number: %d found", frame_number)
		}
		if g.gap() != 0 {
			img.change_gap(frame, int32(transmitted_frame.gap))
		}
		cfd := self.get_coalesced_frame_data(img, frame)
		if cfd.buf == nil {
			return self.abort_load("EINVAL", "No data associated with frame number: %d", frame_number)
		}
		frame.transient = cfd.transient || transmitted_frame.transient
		frame.alpha_blend = false
		frame.base_frame_id = 0
		frame.bgcolor = 0
		frame.is_opaque = cfd.is_opaque
		frame.is_4byte_aligned = cfd.is_4byte_aligned
		frame.x, frame.y = 0, 0
		frame.width, frame.height = img.width, img.height
		bytes_per_pixel := px_size(frame.is_opaque)
		d := compose_data{
			over_px_sz: px_size(transmitted_frame.is_opaque), under_px_sz: bytes_per_pixel, over_width: transmitted_frame.width,
			over_height: transmitted_frame.height, over_offset_x: transmitted_frame.x, over_offset_y: transmitted_frame.y,
			under_width: frame.width, under_height: frame.height, needs_blending: transmitted_frame.alpha_blend && !transmitted_frame.is_opaque,
		}
		compose(d, cfd.buf, ld.data[:ld.data_sz])
		if frame == img.current_frame() {
			self.update_current_frame(img, &cfd)
			self.is_dirty = true
		}
		self.add_to_cache(image_and_frame{img.internal_id, frame.id}, cached_image_data{data: cfd.buf[:uint64(bytes_per_pixel)*uint64(frame.width)*uint64(frame.height)]})
	}
	return img
}

// Replace the data of the frame r, and where it is drawn, as if it had been
// added with these keys. Matches handle_replace_frame_command()
func (self *graphics_manager) handle_replace_frame_command(g *GraphicsCommand, img *graphics_image, payload []byte) {
	data_fmt := g.Format
	if data_fmt == 0 {
		data_fmt = graphics_format_rgba
	}
	tt := byte('d')
	ld := &self.currently_loading
	is_chunked_continuation := ld.loading_for.image_id == img.internal_id
	if is_chunked_continuation {
		g, tt, data_fmt = self.init_chunked_load(g)
	}
	if img.indexed_px_sz != 0 || data_fmt == graphics_format_indexed || data_fmt == graphics_format_indexed_alpha {
		return
	}
	if !is_chunked_continuation {
		ld.loading_for = image_and_frame{}
		if g.Data_width > max_image_dimension || g.Data_height > max_image_dimension || img.frame_for_number(g.frame_number()) == nil {
			return
		}
		if self.initialize_load_data(g, img, tt, data_fmt, g.frame_number()-1) == nil {
			return
		}
	}
	if img = self.load_image_data(img, g, tt, data_fmt, payload); img == nil || !ld.loading_completed_successfully {
		return
	}
	ld.loading_for = image_and_frame{}
	if img = self.process_image_data(img, g, data_fmt); img == nil || !ld.loading_completed_successfully {
		return
	}
	if ld.data_sz < uint64(px_size(ld.is_opaque))*uint64(ld.width)*uint64(ld.height) || ld.width > img.width || ld.height > img.height {
		return
	}
	frame := img.frame_for_number(g.frame_number())
	if frame == nil {
		return
	}
	var base_id uint32
	if number := g.other_frame_number(); number != 0 {
		base := img.frame_for_number(number)
		if base == nil || base == frame {
			return
		}
		base_id = base.id
	}
	// the first frame is the whole image
	if frame == &img.root_frame && (base_id != 0 || ld.width != img.width || ld.height != img.height) {
		return
	}
	frame.width, frame.height, frame.x, frame.y = ld.width, ld.height, g.X_offset, g.Y_offset
	frame.is_4byte_aligned, frame.is_opaque = ld.is_4byte_aligned, ld.is_opaque
	frame.alpha_blend = g.blend_mode() != 1 && !ld.is_opaque
	frame.bgcolor = g.bgcolor()
	frame.base_frame_id = base_id
	self.add_load_data_to_cache(image_and_frame{img.internal_id, frame.id})
	// show it, if the current frame is drawn with it
	for f, depth := img.current_frame(), 0; f != nil && depth < max_frame_chain_length; depth++ {
		if f.id == frame.id {
			self.update_current_frame(img, nil)
			self.is_dirty = true
			break
		}
		if f.base_frame_id == 0 {
			break
		}
		f = img.frame_for_id(f.base_frame_id)
	}
}

// Make the frames that are drawn over the frame with the id base_id stand on their own. Matches promote_dependents_to_keyframes()
func (self *graphics_manager) promote_dependents_to_keyframes(img *graphics_image, base_id uint32) bool {
	for i := range img.extra_frames {
		f := &img.extra_frames[i]
		if f.base_frame_id != base_id {
			continue
		}
		// every dependent frame needs the pixels of the one it is drawn over
		self.decode_frame_chain(img, img.frame_for_id(base_id))
		cfd := self.get_coalesced_frame_data(img, f)
		if cfd.buf == nil {
			return false
		}
		transient := f.transient || cfd.transient
		self.add_to_cache(image_and_frame{img.internal_id, f.id}, cached_image_data{data: cfd.buf[:uint64(px_size(cfd.is_opaque))*uint64(img.width)*uint64(img.height)]})
		f.transient = transient
		f.alpha_blend = false
		f.base_frame_id = 0
		f.bgcolor = 0
		f.is_opaque = cfd.is_opaque
		f.is_4byte_aligned = cfd.is_4byte_aligned
		f.x, f.y = 0, 0
		f.width, f.height = img.width, img.height
	}
	return true
}

// Whether the frames that are drawn over the frame with the id base_id fit in the cache when they stand on their
// own, making room if needed. Matches dependents_fit_in_cache()
func (self *graphics_manager) dependents_fit_in_cache(img *graphics_image, base_id uint32, victim_sz uint64) bool {
	full := 4 * uint64(img.width) * uint64(img.height)
	var growth uint64
	for _, f := range img.extra_frames {
		if f.base_frame_id != base_id {
			continue
		}
		cur := uint64(px_size(f.is_opaque)) * uint64(f.width) * uint64(f.height)
		if full > cur {
			growth += full - cur
		}
	}
	if growth <= victim_sz {
		return true
	}
	growth -= victim_sz
	limit := self.storage_limit * 5
	if self.cache_size+growth <= limit {
		return true
	}
	self.remove_images(trim_predicate, img.internal_id)
	return self.cache_size+growth <= limit
}

// Delete a frame. Returns the image if it is to be removed, which is when the command is to delete the image
// and it has only the root frame. Matches handle_delete_frame_command()
func (self *graphics_manager) handle_delete_frame_command(g *GraphicsCommand) *graphics_image {
	if g.Id == 0 && g.Image_number == 0 {
		self.report_error("Delete frame data command without image id or number")
		return nil
	}
	var img *graphics_image
	if g.Id != 0 {
		img = self.img_by_client_id(g.Id)
	} else {
		img = self.img_by_client_number(g.Image_number)
	}
	if img == nil {
		self.report_error("Animation command refers to non-existent image with id: %d and number: %d", g.Id, g.Image_number)
		return nil
	}
	self.note_access(img)
	frame_number := min(uint32(len(img.extra_frames))+1, g.frame_number())
	if frame_number == 0 {
		frame_number = 1
	}
	if len(img.extra_frames) == 0 {
		if g.Delete_action == 'F' {
			return img
		}
		return nil
	}
	self.is_dirty = true
	remove_root := frame_number == 1
	var victim *graphics_frame
	if remove_root {
		victim = &img.root_frame
	} else {
		victim = &img.extra_frames[frame_number-2]
	}
	victim_id := victim.id
	victim_sz := uint64(px_size(victim.is_opaque)) * uint64(victim.width) * uint64(victim.height)
	if !self.dependents_fit_in_cache(img, victim_id, victim_sz) || !self.promote_dependents_to_keyframes(img, victim_id) {
		self.report_error("Failed to preserve frames that depend on deleted frame: %d", frame_number)
		return nil
	}
	var removed_gap uint32
	removed_idx := 0
	if remove_root {
		self.remove_from_cache(image_and_frame{img.internal_id, img.root_frame.id})
		removed_gap = img.root_frame.gap
		img.root_frame = img.extra_frames[0]
	} else {
		removed_idx = int(frame_number) - 2
		removed_gap = img.extra_frames[removed_idx].gap
		self.remove_from_cache(image_and_frame{img.internal_id, img.extra_frames[removed_idx].id})
	}
	if uint64(removed_gap) < img.animation_duration {
		img.animation_duration -= uint64(removed_gap)
	} else {
		img.animation_duration = 0
	}
	img.extra_frames = append(img.extra_frames[:removed_idx], img.extra_frames[removed_idx+1:]...)
	if int(img.current_frame_index) > len(img.extra_frames) {
		img.current_frame_index = uint32(len(img.extra_frames))
		self.update_current_frame(img, nil)
		return nil
	}
	removed_index := uint32(0)
	if !remove_root {
		removed_index = uint32(removed_idx) + 1
	}
	if img.current_frame_index > removed_index {
		img.current_frame_index--
	} else if img.current_frame_index == removed_index {
		self.update_current_frame(img, nil)
	}
	return nil
}

// Matches handle_animation_control_command()
func (self *graphics_manager) handle_animation_control_command(g *GraphicsCommand, img *graphics_image) {
	if n := g.frame_number(); n != 0 {
		frame_idx := n - 1
		if int(frame_idx) <= len(img.extra_frames) {
			f := &img.root_frame
			if frame_idx != 0 {
				f = &img.extra_frames[frame_idx-1]
			}
			if g.gap() != 0 {
				img.change_gap(f, g.gap())
			}
		}
	}
	if n := g.other_frame_number(); n != 0 {
		frame_idx := n - 1
		if frame_idx != img.current_frame_index && int(frame_idx) <= len(img.extra_frames) {
			img.current_frame_index = frame_idx
			self.is_dirty = true
			self.update_current_frame(img, nil)
		}
	}
	if state := g.animation_state(); state != 0 {
		old_state := img.animation_state
		switch state {
		case 1:
			img.animation_state = animation_stopped
		case 2:
			img.animation_state = animation_loading
		case 3:
			img.animation_state = animation_running
		}
		if img.animation_state != animation_stopped && old_state == animation_stopped {
			img.is_drawn = true
		}
		img.current_loop = 0
	}
	if n := g.loop_count(); n != 0 {
		img.max_loops = n - 1
	}
}

// Copy a rectangle of a frame to another frame. Matches handle_compose_command()
func (self *graphics_manager) handle_compose_command(g *GraphicsCommand, img *graphics_image) {
	if img.indexed_px_sz != 0 {
		self.fail("EINVAL", "Composition is not supported for indexed color images")
		return
	}
	src_frame := img.frame_for_number(g.frame_number())
	if src_frame == nil {
		self.fail("ENOENT", "No source frame number %d exists in image id: %d", g.frame_number(), img.client_id)
		return
	}
	dest_frame := img.frame_for_number(g.other_frame_number())
	if dest_frame == nil {
		self.fail("ENOENT", "No destination frame number %d exists in image id: %d", g.other_frame_number(), img.client_id)
		return
	}
	// Use 64 bits to avoid overflow when testing for validity. All dimensions are 32bit numbers.
	width, height := uint64(g.Width), uint64(g.Height)
	if width == 0 {
		width = uint64(img.width)
	}
	if height == 0 {
		height = uint64(img.height)
	}
	dest_x, dest_y, src_x, src_y := uint64(g.X_offset), uint64(g.Y_offset), uint64(g.Cell_x_offset), uint64(g.Cell_y_offset)
	if dest_x+width > uint64(img.width) || dest_y+height > uint64(img.height) {
		self.fail("EINVAL", "The destination rectangle is out of bounds")
		return
	}
	if src_x+width > uint64(img.width) || src_y+height > uint64(img.height) {
		self.fail("EINVAL", "The source rectangle is out of bounds")
		return
	}
	if src_frame == dest_frame {
		x_overlaps := max(src_x, dest_x) < min(src_x, dest_x)+width
		y_overlaps := max(src_y, dest_y) < min(src_y, dest_y)+height
		if x_overlaps && y_overlaps {
			self.fail("EINVAL", "The source and destination rectangles overlap and the src and destination frames are the same")
			return
		}
	}
	// programs compose from the same frame many times
	self.keep_decoded(img, src_frame)
	src_data := self.get_coalesced_frame_data(img, src_frame)
	if src_data.buf == nil {
		self.fail("EINVAL", "Failed to get data for src frame: %d", g.frame_number()-1)
		return
	}
	dest_data := self.get_coalesced_frame_data(img, dest_frame)
	if dest_data.buf == nil {
		self.fail("EINVAL", "Failed to get data for destination frame: %d", g.other_frame_number()-1)
		return
	}
	d := compose_data{
		over_px_sz: px_size(src_data.is_opaque), under_px_sz: px_size(dest_data.is_opaque),
		needs_blending: g.compose_mode() == 0 && !src_data.is_opaque,
		over_offset_x:  uint32(src_x), over_offset_y: uint32(src_y), under_offset_x: uint32(dest_x), under_offset_y: uint32(dest_y),
		over_width: uint32(width), over_height: uint32(height), under_width: uint32(width), under_height: uint32(height), stride: img.width,
	}
	compose_rectangles(d, dest_data.buf, src_data.buf)
	transient := src_data.transient || dest_data.transient
	if g.other_frame_number()-1 == img.current_frame_index {
		self.update_current_frame(img, &dest_data)
	}
	dest_sz := uint64(px_size(dest_data.is_opaque)) * uint64(img.width) * uint64(img.height)
	self.add_to_cache(image_and_frame{img.internal_id, dest_frame.id}, cached_image_data{data: dest_data.buf[:dest_sz]})
	// The frame is now a fully coalesced frame
	dest_frame.x, dest_frame.y = 0, 0
	dest_frame.width, dest_frame.height = img.width, img.height
	dest_frame.base_frame_id = 0
	dest_frame.bgcolor = 0
	dest_frame.is_opaque = dest_data.is_opaque
	dest_frame.is_4byte_aligned = dest_data.is_4byte_aligned
	dest_frame.alpha_blend = false
	dest_frame.transient = transient
}
