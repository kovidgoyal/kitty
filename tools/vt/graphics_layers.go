// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"cmp"
	"math"
	"slices"
)

// The images to draw for the screen as it is shown. Matches grman_update_layers() and ImageRenderData of graphics.c,
// without the textures, and flagging images that start being drawn as needing animation, as animations are not timed
// here, see graphics_frames.go.

// A smooth scroll region of the screen, images moving with it are drawn shifted by its offset and clipped to its
// rectangle. Matches ImageLayerRegion
type image_layer_region struct {
	id uint32
	// The offset in rows, or in columns when horizontal
	offset     float32
	horizontal bool
	// The rectangle of the region [left, right) x [top, bottom), in cells
	left, top, right, bottom int32
}

// The placement at the root of the chain of parents of an image, which decides whether it moves with a smooth
// scroll region. Matches RootPlacement
type root_placement struct {
	start_row, start_column, num_rows, num_cols int32
	smooth_scroll_region                        uint32
}

func root_placement_of(ref *image_ref) root_placement {
	return root_placement{
		start_row: ref.start_row, start_column: ref.start_column, num_rows: max(1, int32(ref.effective_num_rows)),
		num_cols: max(1, int32(ref.effective_num_cols)), smooth_scroll_region: ref.smooth_scroll_region,
	}
}

// One plus the index of the region the image is drawn with, zero if none. Matches layer_region_for_image()
func layer_region_for_image(regions []image_layer_region, p *root_placement) uint8 {
	if p.smooth_scroll_region != 0 {
		for k := range regions {
			if regions[k].id == p.smooth_scroll_region {
				return uint8(k + 1)
			}
		}
		return 0
	}
	for k := range regions {
		r := &regions[k]
		if image_in_smooth_scroll_region(p.start_row, p.start_column, p.num_rows, p.num_cols, r.horizontal, r.left, r.top, r.right, r.bottom) {
			return uint8(k + 1)
		}
	}
	return 0
}

// A placement to draw, matches ImageRenderData
type image_render_data struct {
	// The part of the image to draw, in texture co-ords [0, 1], with the origin at its top left corner
	src_rect image_rect
	// Where to draw it, in normalized device co-ords: x is from -1 (left) to 1, y from -1 (top) to 1
	dest_rect image_rect
	// The image is not sampled outside this rectangle, in texture co-ords
	sample_rect   image_rect
	sampling_mode uint8
	// The number of placements, starting with this one, drawn together, see grman_update_layers()
	group_count uint32
	z_index     int32
	// Zero for normal images, otherwise the number of bytes per pixel of an indexed color image
	indexed_px_sz uint8
	// Whether an indexed color image is drawn at its size, one pixel of the image per pixel of the screen
	is_unscaled bool
	// One plus the index of the smooth scroll region the placement is drawn shifted with and clipped to its
	// rectangle, zero if none
	smooth_scroll_region uint8
	image_id, ref_id     uint64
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
// than parent_depth_limit, which includes cycles. root is the placement at the root of the chain, images move with
// the smooth scroll region of their root ancestor. A root displayed using Unicode placeholders is the placeholder
// cell. Matches resolve_parent_offset()
func (self *graphics_manager) resolve_parent_offset(ref *image_ref) (start_row, start_column int32, has_virtual_ancestor bool, root root_placement, ok bool) {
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
	return ref.start_row + y, ref.start_column + x, has_virtual_ancestor, root_placement_of(ref), true
}

// The images of Unicode placeholders can extend past the right and bottom edges of the image, do not draw those
// parts. Matches clip_to_image()
func (rd *image_render_data) clip_to_image() {
	s, d := &rd.src_rect, &rd.dest_rect
	if s.right > 1 {
		d.right = d.left + (d.right-d.left)*(1-s.left)/(s.right-s.left)
		s.right = 1
	}
	if s.bottom > 1 {
		d.bottom = d.top + (d.bottom-d.top)*(1-s.top)/(s.bottom-s.top)
		s.bottom = 1
	}
}

// The placements to draw, in the order they are drawn, for a screen of num_cols x num_rows cells of dx x dy in
// normalized device co-ords, with its top left corner at screen_left, screen_top, scrolled back by scrolled_by lines
// and scroll_offset_lines more, with the smooth scroll regions. Placements with missing parents are removed, and
// images left with none. Matches grman_update_layers(), which only computes them again when something changed.
func (self *graphics_manager) update_layers(
	scrolled_by uint, scroll_offset_lines, screen_left, screen_top, dx, dy float32, num_cols, num_rows uint, cell cell_pixel_size,
	regions []image_layer_region,
) (ans []image_render_data) {
	regions = regions[:min(len(regions), max_smooth_scroll_regions)]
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
			root := root_placement_of(ref)
			if ref.parent.img != 0 {
				r, c, has_virtual_ancestor, rp, ok := self.resolve_parent_offset(ref)
				if !ok {
					if !has_virtual_ancestor {
						j--
						img.refs = slices.Delete(img.refs, j, j+1)
						ref_removed = true
					}
					continue
				}
				start_row, start_column, root = r, c, rp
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
					r.right = r.left + screen_width*ref.src_width*ref.scale/screen_width_px
				}
				width_px := (float64(r.right) - float64(r.left)) / float64(screen_width) * float64(screen_width_px)
				height_px := width_px * float64(ref.src_height) / float64(ref.src_width)
				r.bottom = r.top + float32((height_px/float64(screen_height_px))*float64(screen_height))
			}
			var region_idx uint8
			if len(regions) > 0 {
				region_idx = layer_region_for_image(regions, &root)
			}
			if region_idx != 0 {
				if lr := &regions[region_idx-1]; lr.horizontal {
					r.left += dx * lr.offset
					r.right += dx * lr.offset
				} else {
					r.top += dy * lr.offset
					r.bottom += dy * lr.offset
				}
			}
			if r.top >= screen_bottom || r.bottom <= screen_top { // not visible
				continue
			}
			// The source rectangle can be entirely outside the image
			if ref.src_width <= 0 || ref.src_height <= 0 || ref.src_rect.left >= 1 || ref.src_rect.top >= 1 {
				continue
			}
			rd := image_render_data{
				dest_rect: r, src_rect: ref.src_rect, z_index: ref.z_index, image_id: img.internal_id, ref_id: ref.internal_id,
				indexed_px_sz: img.indexed_px_sz, smooth_scroll_region: region_idx,
				sample_rect: image_rect{right: 1, bottom: 1},
			}
			if rd.sampling_mode = ref.sampling_mode; rd.sampling_mode != uint8(sampling_linear) {
				rd.sample_rect = ref.sample_rect
			}
			if img.indexed_px_sz != 0 {
				// The rect is in normalized device co-ordinates, so allow for rounding errors
				width_px := (r.right - r.left) / screen_width * screen_width_px
				height_px := (r.bottom - r.top) / screen_height * screen_height_px
				rd.is_unscaled = uint32(ref.sampling_mode) == sampling_nearest || math.Abs(float64(width_px-ref.src_width)) < 0.01 && math.Abs(float64(height_px-ref.src_height)) < 0.01
			}
			rd.clip_to_image()
			ans = append(ans, rd)
			img.is_drawn = true
		}
		if ref_removed && len(img.refs) == 0 {
			self.delete_image_at(i)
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
		// Refs clipped to different smooth scroll regions are drawn separately
		for i++; i < len(ans) && ans[i].image_id == ans[start].image_id && ans[i].is_unscaled == ans[start].is_unscaled &&
			ans[i].smooth_scroll_region == ans[start].smooth_scroll_region; i++ {
			num_identical++
		}
		for ; num_identical > 0; num_identical-- {
			ans[start].group_count = num_identical
			start++
		}
	}
	return
}
