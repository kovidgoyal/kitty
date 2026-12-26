// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The images moving with smooth scroll regions, see screen_smooth_scroll.go. A port of the smooth scroll code of
// graphics.c.

// Whether an image that is not yet moving with a region moves with it: it must be within the rectangle across the
// direction of scrolling and intersect it along it. See docs/smooth-scrolling-protocol.rst. Matches
// image_in_smooth_scroll_region()
func image_in_smooth_scroll_region(start_row, start_column, num_rows, num_cols int32, horizontal bool, left, top, right, bottom int32) bool {
	if horizontal {
		return start_row >= top && start_row+num_rows <= bottom && start_column < right && start_column+num_cols > left
	}
	return start_column >= left && start_column+num_cols <= right && start_row < bottom && start_row+num_rows > top
}

// The movement of the images of a region by one row (column). Matches SmoothScrollImageData
type smooth_scroll_image_data struct {
	region_id uint32
	// -1 when the rows (columns) of the region move up (left), 1 when they move down (right)
	amt int32
	// Whether the columns rather than the rows of the region move
	horizontal bool
	// The rectangle of the region [left, right) x [top, bottom)
	left, right, top, bottom int32
	// Images that move entirely before (above or left of) before_limit or to after_limit or after it are removed.
	// When the scrollback is the overflow buffer above the region, images above before_limit are in the
	// scrollback, they are only removed when they move above history_limit.
	before_limit, after_limit, history_limit int32
	uses_history                             bool
}

// Matches smooth_scroll_filter_func()
func (d *smooth_scroll_image_data) filter(ref *image_ref, _ *graphics_image) bool {
	// Images are positioned relative to their parent, so move only images without one
	if ref.is_virtual_ref || ref.parent.img != 0 {
		return false
	}
	rows, cols := int32(ref.effective_num_rows), int32(ref.effective_num_cols)
	if ref.smooth_scroll_region != d.region_id {
		if ref.smooth_scroll_region != 0 {
			return false // moving with another region
		}
		if d.uses_history {
			// The scrollback is the overflow buffer above the full width rectangle and moves with its rows, as do
			// the images in it
			if ref.start_row >= d.bottom {
				return false
			}
		} else if !image_in_smooth_scroll_region(ref.start_row, ref.start_column, max(1, rows), max(1, cols), d.horizontal, d.left, d.top, d.right, d.bottom) {
			return false
		}
	}
	pos, length := &ref.start_row, rows
	if d.horizontal {
		pos, length = &ref.start_column, cols
	}
	*pos += d.amt
	limit := *pos + length
	if *pos >= d.after_limit {
		return true
	}
	if d.uses_history {
		if limit <= d.history_limit {
			return true
		}
		// Images in the scrollback that are not next to the rectangle are no longer drawn with it
		ref.smooth_scroll_region = 0
		if limit > d.before_limit {
			ref.smooth_scroll_region = d.region_id
		}
		return false
	}
	if limit <= d.before_limit {
		return true
	}
	ref.smooth_scroll_region = d.region_id
	return false
}

// Matches grman_smooth_scroll_images()
func (self *graphics_manager) smooth_scroll_images(d *smooth_scroll_image_data) {
	if len(self.images) > 0 {
		self.modify_refs(d.filter)
	}
}

// The horizontal scale factor mapping pixels in the destination rectangle on the screen to pixels in the source
// rectangle. Must match the dest rect calculation of update_layers(). Matches src_pixels_per_screen_pixel_x()
func (ref *image_ref) src_pixels_per_screen_pixel_x(cell cell_pixel_size) float32 {
	var dest_width_px float32
	if ref.num_cols != 0 {
		dest_width_px = float32(ref.num_cols*cell.width) - float32(ref.cell_x_offset)
	} else if ref.num_rows != 0 && ref.src_height > 0 {
		dest_height_px := float32(ref.num_rows*cell.height) - float32(ref.cell_y_offset)
		dest_width_px = dest_height_px * ref.src_width / ref.src_height
	} else {
		return 1 / ref.scale // rendered at native size
	}
	if dest_width_px > 0 {
		return ref.src_width / dest_width_px
	}
	return 1
}

// Clip the image to the columns [left, right], only on the left or right as specified. Returns true if nothing of
// the image is left. Matches clip_ref_to_columns()
func (ref *image_ref) clip_to_columns(img *graphics_image, left, right int32, clip_left, clip_right bool, cell cell_pixel_size) bool {
	if (clip_left && ref.start_column+int32(ref.effective_num_cols) <= left) || (clip_right && ref.start_column > right) {
		return true
	}
	scale := ref.src_pixels_per_screen_pixel_x(cell)
	if clip_left && ref.start_column < left {
		clipped_cols := uint32(left - ref.start_column)
		clip_amt := scale * float32(cell.width*clipped_cols-ref.cell_x_offset)
		if ref.src_width <= clip_amt {
			return true
		}
		ref.src_x += clip_amt
		ref.src_width -= clip_amt
		ref.effective_num_cols -= clipped_cols
		if ref.num_cols != 0 {
			ref.num_cols -= clipped_cols
		}
		ref.cell_x_offset, ref.placed.x_offset = 0, 0
		ref.update_src_rect(img)
		ref.start_column += int32(clipped_cols)
	}
	if clip_right && ref.start_column+int32(ref.effective_num_cols)-1 > right {
		clipped_cols := uint32(ref.start_column + int32(ref.effective_num_cols) - 1 - right)
		// the last column may be only partially covered by the image, so calculate the clip amount from the width
		// that remains visible
		visible_width_px := float32(cell.width*(ref.effective_num_cols-clipped_cols)) - float32(ref.cell_x_offset)
		new_src_width := scale * visible_width_px
		if new_src_width <= 0 {
			return true
		}
		if new_src_width < ref.src_width {
			ref.src_width = new_src_width
		}
		ref.effective_num_cols -= clipped_cols
		if ref.num_cols != 0 {
			ref.num_cols -= clipped_cols
		}
		ref.update_src_rect(img)
	}
	return false
}

// The images moving with the region are no longer moving with it, clip them to its rectangle as the overflow
// buffers they extend into are discarded. Matches grman_smooth_scroll_release_images()
func (self *graphics_manager) smooth_scroll_release_images(region_id uint32, left, top, right, bottom int32, horizontal, clip_before bool, cell cell_pixel_size) {
	if len(self.images) == 0 {
		return
	}
	self.modify_refs(func(ref *image_ref, img *graphics_image) bool {
		if ref.smooth_scroll_region != region_id {
			// Images that have not moved yet also move with the region when they are in its rectangle, see
			// layer_region_for_image()
			if ref.smooth_scroll_region != 0 || ref.is_virtual_ref || ref.parent.img != 0 {
				return false
			}
			if !image_in_smooth_scroll_region(ref.start_row, ref.start_column, max(1, int32(ref.effective_num_rows)), max(1, int32(ref.effective_num_cols)), horizontal, left, top, right, bottom) {
				return false
			}
		}
		ref.smooth_scroll_region = 0
		if horizontal {
			return ref.clip_to_columns(img, left, right-1, clip_before, true, cell)
		}
		return ref.clip_to_rows(img, top, bottom-1, clip_before, true, cell)
	})
}

// via_history is true when the scrollback moves with the rows of the rectangle. Matches ssr_move_images()
func (self *Screen) ssr_move_images(r *smooth_scroll_region, forward, via_history bool) {
	if !self.grman.has_any_images() {
		return
	}
	before_edge, after_edge := r.top, r.bottom
	if r.horizontal {
		before_edge, after_edge = r.left, r.right
	}
	d := smooth_scroll_image_data{
		region_id: r.id, amt: 1, horizontal: r.horizontal,
		left: int32(r.left), right: int32(r.right), top: int32(r.top), bottom: int32(r.bottom),
		before_limit:  int32(before_edge) - int32(r.capacity),
		after_limit:   int32(after_edge + r.capacity),
		history_limit: -int32(self.historybuf.Ynum()),
		uses_history:  via_history,
	}
	if forward {
		d.amt = -1
	}
	// When the scrollback is the overflow buffer images in its last line are drawn with the region
	if via_history {
		d.before_limit = int32(r.top) - 1
	}
	self.grman.smooth_scroll_images(&d)
}

// Matches ssr_release_images()
func (self *Screen) ssr_release_images(r *smooth_scroll_region, clip_before bool) {
	if self.grman.has_any_images() {
		self.grman.smooth_scroll_release_images(r.id, int32(r.left), int32(r.top), int32(r.right), int32(r.bottom), r.horizontal, clip_before, self.cell_pixel_size())
	}
}
