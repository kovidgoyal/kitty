// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"cmp"
	"math"
	"slices"
)

// The images to draw for the screen as it is shown. Matches grman_update_layers() and ImageRenderData of graphics.c,
// without the smooth scroll regions, which the Screen does not have yet, the textures, and flagging images that start
// being drawn as needing animation, as animations are not timed here, see graphics_frames.go.

// A placement to draw, matches ImageRenderData
type image_render_data struct {
	// The part of the image to draw, in texture co-ords [0, 1], with the origin at its top left corner
	src_rect image_rect
	// Where to draw it, in normalized device co-ords: x is from -1 (left) to 1, y from -1 (top) to 1
	dest_rect image_rect
	// The number of placements, starting with this one, drawn together, see grman_update_layers()
	group_count uint32
	z_index     int32
	// Zero for normal images, otherwise the number of bytes per pixel of an indexed color image
	indexed_px_sz uint8
	// Whether an indexed color image is drawn at its size, one pixel of the image per pixel of the screen
	is_unscaled      bool
	image_id, ref_id uint64
}

// Matches resolve_cell_ref()
func (img *graphics_image) resolve_cell_ref(virt_ref_id uint64) (start_row, start_column int32, found bool) {
	for _, ref := range img.refs {
		if ref.virtual_ref_id == virt_ref_id {
			if !found || ref.start_row < start_row {
				start_row = ref.start_row
			}
			if !found || ref.start_column < start_column {
				start_column = ref.start_column
			}
			found = true
		}
	}
	return
}

// Where the ref is, following its parents, ok is false if one of them is missing or the chain of parents is deeper
// than parent_depth_limit, which includes cycles. Matches resolve_parent_offset()
func (self *graphics_manager) resolve_parent_offset(ref *image_ref) (start_row, start_column int32, has_virtual_ancestor, ok bool) {
	var x, y int32
	depth := 0
	for ref.parent.img != 0 {
		if depth >= parent_depth_limit { // either a cycle or too many ancestors
			return
		}
		depth++
		img := self.img_by_internal_id(ref.parent.img)
		if img == nil {
			return
		}
		parent := img.ref_by_internal_id(ref.parent.ref)
		if parent == nil {
			return
		}
		if parent.is_virtual_ref {
			has_virtual_ancestor = true
			r, c, found := img.resolve_cell_ref(parent.internal_id)
			if !found {
				return
			}
			parent = &image_ref{start_row: r, start_column: c}
		}
		x += ref.parent.offset.x
		y += ref.parent.offset.y
		ref = parent
	}
	return ref.start_row + y, ref.start_column + x, has_virtual_ancestor, true
}

// The placements to draw, in the order they are drawn, for a screen of num_cols x num_rows cells of dx x dy in
// normalized device co-ords, with its top left corner at screen_left, screen_top, scrolled back by scrolled_by lines
// and scroll_offset_lines more. Placements with missing parents are removed, and images left with none. Matches
// grman_update_layers(), which only computes them again when something changed.
func (self *graphics_manager) update_layers(
	scrolled_by uint, scroll_offset_lines, screen_left, screen_top, dx, dy float32, num_cols, num_rows uint, cell cell_pixel_size,
) (ans []image_render_data) {
	screen_width, screen_height := dx*float32(num_cols), dy*float32(num_rows)
	// NDC y increases downwards
	screen_bottom := screen_top + screen_height
	screen_width_px, screen_height_px := float32(num_cols*uint(cell.width)), float32(num_rows*uint(cell.height))
	y0 := screen_top + dy*(float32(scrolled_by)+scroll_offset_lines)

	// Refs and images are removed in place, without copying the slices, so the index does not move past the next one
	for i := 0; i < len(self.images); {
		img := self.images[i]
		ref_removed := false
		img.is_drawn = false
		for j := 0; j < len(img.refs); {
			ref := img.refs[j]
			j++
			if ref.is_virtual_ref {
				continue
			}
			start_row, start_column := ref.start_row, ref.start_column
			if ref.parent.img != 0 {
				r, c, has_virtual_ancestor, ok := self.resolve_parent_offset(ref)
				if !ok {
					if !has_virtual_ancestor {
						j--
						img.refs = slices.Delete(img.refs, j, j+1)
						ref_removed = true
					}
					continue
				}
				start_row, start_column = r, c
			}
			var r image_rect
			r.top = y0 + float32(start_row)*dy + dy*float32(ref.cell_y_offset)/float32(cell.height)
			r.left = screen_left + float32(start_column)*dx + dx*float32(ref.cell_x_offset)/float32(cell.width)
			nr, nc := int32(ref.num_rows), int32(ref.num_cols)
			if nr != 0 {
				r.bottom = y0 + float32(start_row+nr)*dy
				if nc != 0 {
					r.right = screen_left + float32(start_column+nc)*dx
				} else {
					height_px := (float64(r.bottom) - float64(r.top)) / float64(screen_height) * float64(screen_height_px)
					width_px := height_px * float64(ref.src_width) / float64(ref.src_height)
					r.right = r.left + float32((width_px/float64(screen_width_px))*float64(screen_width))
				}
			} else {
				if nc != 0 {
					r.right = screen_left + float32(start_column+nc)*dx
				} else {
					r.right = r.left + screen_width*ref.src_width/screen_width_px
				}
				width_px := (float64(r.right) - float64(r.left)) / float64(screen_width) * float64(screen_width_px)
				height_px := width_px * float64(ref.src_height) / float64(ref.src_width)
				r.bottom = r.top + float32((height_px/float64(screen_height_px))*float64(screen_height))
			}
			if r.top >= screen_bottom || r.bottom <= screen_top { // not visible
				continue
			}
			rd := image_render_data{
				dest_rect: r, src_rect: ref.src_rect, z_index: ref.z_index, image_id: img.internal_id, ref_id: ref.internal_id,
				indexed_px_sz: img.indexed_px_sz,
			}
			if img.indexed_px_sz != 0 {
				// The rect is in normalized device co-ordinates, so allow for rounding errors
				width_px := (r.right - r.left) / screen_width * screen_width_px
				height_px := (r.bottom - r.top) / screen_height * screen_height_px
				rd.is_unscaled = math.Abs(float64(width_px-ref.src_width)) < 0.01 && math.Abs(float64(height_px-ref.src_height)) < 0.01
			}
			ans = append(ans, rd)
			img.is_drawn = true
		}
		if ref_removed && len(img.refs) == 0 {
			self.free_image_resources(img)
			self.images = slices.Delete(self.images, i, i+1)
			continue
		}
		i++
	}
	// Sort visible refs in draw order (z-index, img, ref)
	slices.SortFunc(ans, func(a, b image_render_data) int {
		return cmp.Or(cmp.Compare(a.z_index, b.z_index), cmp.Compare(a.image_id, b.image_id), cmp.Compare(a.ref_id, b.ref_id))
	})
	// Calculate the group counts. Refs drawn with different programs must not be in the same group as programs are
	// switched only between groups.
	for i := 0; i < len(ans); {
		start, num_identical := i, uint32(1)
		for i++; i < len(ans) && ans[i].image_id == ans[start].image_id && ans[i].is_unscaled == ans[start].is_unscaled; i++ {
			num_identical++
		}
		for ; num_identical > 0; num_identical-- {
			ans[start].group_count = num_identical
			start++
		}
	}
	return
}
