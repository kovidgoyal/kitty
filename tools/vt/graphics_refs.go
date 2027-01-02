package vt

import (
	"cmp"
	"math"
	"slices"
)

// Placements of images, deleting them, scrolling them and handling commands. Matches the sections Displaying images,
// Image lifetime/scrolling and the code of grman_handle_command() of graphics.c. The layers used for drawing are in
// graphics_layers.go, the images of Unicode placeholders in graphics_cells.go and the images moving with smooth
// scroll regions in graphics_smooth_scroll.go.

// The size of a cell in pixels, matches CellPixelSize
type cell_pixel_size struct{ width, height uint32 }

// What Screen.cell_pixel_size() returns when the size of a cell is not known, placements made then take the first size
// that is known as the one they were placed with
var unknown_cell_pixel_size = cell_pixel_size{1, 1}

// The scrolling of the screen the images have to follow, matches ScrollData
type scroll_data struct {
	amt, limit                int32
	has_margins               bool
	margin_top, margin_bottom uint
	// The history scrolls with the screen: lines move into it (amt < 0) or are popped back from it (amt > 0)
	scroll_history bool
}

// Matches update_src_rect()
func (ref *image_ref) update_src_rect(img *graphics_image) {
	// The src rect in texture co-ords [0, 1] with origin at top-left corner of image
	ref.src_rect.left = ref.src_x / float32(img.width)
	ref.src_rect.right = (ref.src_x + ref.src_width) / float32(img.width)
	ref.src_rect.top = ref.src_y / float32(img.height)
	ref.src_rect.bottom = (ref.src_y + ref.src_height) / float32(img.height)
}

// Matches update_sample_rect()
func (ref *image_ref) update_sample_rect(img *graphics_image) {
	ref.sample_rect.left = (ref.src_x + 0.5) / float32(img.width)
	ref.sample_rect.right = (ref.src_x + ref.src_width - 0.5) / float32(img.width)
	ref.sample_rect.top = (ref.src_y + 0.5) / float32(img.height)
	ref.sample_rect.bottom = (ref.src_y + ref.src_height - 0.5) / float32(img.height)
}

// Matches update_dest_rect()
func (ref *image_ref) update_dest_rect(num_cols, num_rows uint32, cell cell_pixel_size) {
	auto_cols, auto_rows := num_cols == 0, num_rows == 0
	if auto_cols {
		if auto_rows {
			t := uint32(ref.src_width*ref.scale + float32(ref.cell_x_offset))
			num_cols = t / cell.width
			if t > num_cols*cell.width {
				num_cols++
			}
		} else {
			height_px := float64(cell.height*num_rows + ref.cell_y_offset)
			width_px := height_px * float64(ref.src_width) / float64(ref.src_height)
			num_cols = uint32(math.Ceil(width_px / float64(cell.width)))
		}
	}
	if auto_rows {
		if auto_cols {
			t := uint32(ref.src_height*ref.scale + float32(ref.cell_y_offset))
			num_rows = t / cell.height
			if t > num_rows*cell.height {
				num_rows++
			}
		} else {
			width_px := float64(cell.width*num_cols + ref.cell_x_offset)
			height_px := width_px * float64(ref.src_height) / float64(ref.src_width)
			num_rows = uint32(math.Ceil(height_px / float64(cell.height)))
		}
	}
	ref.effective_num_rows = num_rows
	ref.effective_num_cols = num_cols
}

// The size in cells of a virtual placement. If its number of columns or rows is not set, they are computed so that the
// image is as close as possible to its natural size, with the size of a cell when it was placed, as the program then
// wrote the placeholder cells for that size. Matches virtual_placement_size()
func (img *graphics_image) virtual_placement_size(ref *image_ref) (num_cols, num_rows uint32) {
	cell := ref.placed.cell
	if num_cols = ref.num_cols; num_cols == 0 {
		num_cols = (img.width + cell.width - 1) / cell.width
	}
	if num_rows = ref.num_rows; num_rows == 0 {
		num_rows = (img.height + cell.height - 1) / cell.height
	}
	return
}

// The size in cells to create a placement of the same size as ref with, with the current cell size. They are zero for
// images drawn at their size in pixels. When the cell size changed after such an image was placed, its size need not be
// a whole number of cells, so the larger dimension is rounded. Matches size_in_cells_to_place_at()
func (img *graphics_image) size_in_cells_to_place_at(ref *image_ref, cell cell_pixel_size) (num_cols, num_rows uint32) {
	num_cols, num_rows = ref.num_cols, ref.num_rows
	if ref.placed.cell == cell {
		return
	}
	if ref.is_virtual_ref {
		return img.virtual_placement_size(ref)
	}
	if num_cols == 0 && num_rows == 0 && ref.scale != 1 {
		w := (ref.src_width*ref.scale + float32(ref.cell_x_offset)) / float32(cell.width)
		h := (ref.src_height*ref.scale + float32(ref.cell_y_offset)) / float32(cell.height)
		if w >= h {
			num_cols = max(1, uint32(math.Round(float64(w))))
		} else {
			num_rows = max(1, uint32(math.Round(float64(h))))
		}
	}
	return
}

// Whether the ref is of an image drawn in a cell, as Unicode placeholders do
func (ref *image_ref) is_cell_image() bool { return ref.virtual_ref_id != 0 }

// Matches create_ref()
func (img *graphics_image) create_ref() *image_ref {
	img.ref_id_counter++
	ref := &image_ref{internal_id: img.ref_id_counter}
	img.refs = append(img.refs, ref)
	return ref
}

// Whether following the parents of the ref ends, with an error set if not. Matches has_good_ancestry()
func (self *graphics_manager) has_good_ancestry(ref *image_ref) bool {
	r := ref
	depth := 0
	for r.parent.img != 0 {
		if r == ref && depth != 0 {
			self.fail("ECYCLE", "This parent reference creates a cycle")
			return false
		}
		if depth++; depth > parent_depth_limit {
			self.fail("ETOODEEP", "Too many levels of parent references")
			return false
		}
		parent := self.img_by_internal_id(r.parent.img)
		if parent == nil {
			self.fail("ENOENT", "One of the ancestors of this ref with image id: %d not found", r.parent.img)
			return false
		}
		parent_ref := parent.ref_by_internal_id(r.parent.ref)
		if parent_ref == nil {
			self.fail("ENOENT", "One of the ancestors of this ref with image id: %d and ref id: %d not found", r.parent.img, r.parent.ref)
			return false
		}
		r = parent_ref
	}
	return true
}

// Place an image on the screen, the p action and the T action once the data is loaded. Returns the id of the image
// for the response. Matches handle_put_command()
func (self *graphics_manager) handle_put_command(g *GraphicsCommand, c *Cursor, img *graphics_image, cell cell_pixel_size) uint32 {
	if g.Unicode_placement != 0 && g.Parent_id != 0 {
		self.fail("EINVAL", "Put command creating a virtual placement cannot refer to a parent")
		return g.Id
	}
	if img == nil {
		if g.Id != 0 {
			img = self.img_by_client_id(g.Id)
		} else if g.Image_number != 0 {
			img = self.img_by_client_number(g.Image_number)
		}
		if img == nil {
			self.fail("ENOENT", "Put command refers to non-existent image with id: %d and number: %d", g.Id, g.Image_number)
			return g.Id
		}
	}
	if !img.root_frame_data_loaded {
		self.fail("ENOENT", "Put command refers to image with id: %d that could not load its data", g.Id)
		return img.client_id
	}
	var parent_id, parent_placement_id uint64
	if g.Parent_id != 0 {
		parent := self.img_by_client_id(g.Parent_id)
		if parent == nil {
			self.fail("ENOPARENT", "Put command refers to a parent image with id: %d that does not exist", g.Parent_id)
			return g.Id
		}
		var parent_ref *image_ref
		if g.Parent_placement_id != 0 {
			if parent_ref = parent.ref_by_client_id(g.Parent_placement_id); parent_ref == nil {
				self.fail("ENOPARENT", "Put command refers to a parent image placement with id: %d and placement id: %d that does not exist", g.Parent_id, g.Parent_placement_id)
				return g.Id
			}
		} else {
			// The oldest placement, but not one made from Unicode placeholders, as those are transient
			idx := slices.IndexFunc(parent.refs, func(r *image_ref) bool { return !r.is_cell_image() })
			if idx < 0 {
				self.fail("ENOPARENT", "Put command refers to a parent image with id: %d that has no placements", g.Parent_id)
				return g.Id
			}
			parent_ref = parent.refs[idx]
		}
		parent_id = parent.internal_id
		parent_placement_id = parent_ref.internal_id
	}
	var ref *image_ref
	if g.Placement_id != 0 && img.client_id != 0 {
		for _, r := range img.refs {
			if r.client_id != g.Placement_id {
				continue
			}
			ref = r
			if parent_id != 0 && parent_id == img.internal_id && parent_placement_id != 0 && parent_placement_id == r.internal_id {
				self.fail("EINVAL", "Put command refers to itself as its own parent")
				return g.Id
			}
			if parent_id != 0 && parent_placement_id != 0 {
				rp, rpp := ref.parent.img, ref.parent.ref
				ref.parent.img, ref.parent.ref = parent_id, parent_placement_id
				ok := self.has_good_ancestry(ref)
				ref.parent.img, ref.parent.ref = rp, rpp
				if !ok {
					return g.Id
				}
			}
			break
		}
	}
	if ref == nil {
		ref = img.create_ref()
	}
	self.is_dirty = true
	img.atime = self.tick()
	ref.src_x = float32(g.X_offset)
	ref.src_y = float32(g.Y_offset)
	ref.src_width = float32(img.width)
	if g.Width != 0 {
		ref.src_width = float32(g.Width)
	}
	ref.src_height = float32(img.height)
	if g.Height != 0 {
		ref.src_height = float32(g.Height)
	}
	ref.src_width = min(ref.src_width, float32(img.width)-min(float32(img.width), ref.src_x)) // matches the C code for src_x > width
	ref.src_height = min(ref.src_height, float32(img.height)-min(float32(img.height), ref.src_y))
	ref.z_index = g.Z_index
	ref.start_row = int32(c.Y)
	ref.start_column = int32(c.X)
	ref.cell_x_offset = min(g.Cell_x_offset, cell.width-1)
	ref.cell_y_offset = min(g.Cell_y_offset, cell.height-1)
	ref.num_cols = g.Num_cells
	ref.num_rows = g.Num_lines
	ref.moved_left_by = 0
	ref.placed.cell = cell
	ref.placed.x_offset, ref.placed.y_offset = ref.cell_x_offset, ref.cell_y_offset
	ref.scale = 1
	if img.client_id != 0 {
		ref.client_id = g.Placement_id
	}
	ref.update_src_rect(img)
	ref.sampling_mode = uint8(sampling_linear)
	if g.Sampling_mode <= sampling_nearest {
		ref.sampling_mode = uint8(g.Sampling_mode)
	}
	ref.update_sample_rect(img)
	ref.update_dest_rect(g.Num_cells, g.Num_lines, cell)
	ref.parent.img = parent_id
	ref.parent.ref = parent_placement_id
	ref.parent.offset.x = g.Offset_from_parent_x
	ref.parent.offset.y = g.Offset_from_parent_y
	ref.is_virtual_ref = false
	if g.Unicode_placement != 0 {
		ref.is_virtual_ref = true
		ref.start_row, ref.start_column = 0, 0
	}
	if ref.parent.img != 0 {
		if !self.has_good_ancestry(ref) {
			img.remove_ref(ref)
			return g.Id
		}
	} else if g.Cursor_movement != 1 && g.Unicode_placement == 0 {
		// Move the cursor, the screen will take care of ensuring it is in bounds
		c.X += uint(ref.effective_num_cols)
		if ref.effective_num_rows != 0 {
			c.Y += uint(ref.effective_num_rows) - 1
		}
	}
	if self.on_put != nil {
		self.on_put(img, ref, g)
	}
	return img.client_id
}

// Remove the placements the filter is true for and the images left without any that can be removed. Matches filter_refs()
func (self *graphics_manager) filter_refs(
	filter func(*image_ref, *graphics_image) bool, free_images, only_first_image, free_only_matched bool,
) {
	for _, img := range slices.Clone(self.images) {
		matched := false
		img.refs = slices.DeleteFunc(img.refs, func(ref *image_ref) bool {
			if filter(ref, img) {
				matched = true
				return true
			}
			return false
		})
		if (!free_only_matched || matched) && len(img.refs) == 0 && (free_images || img.client_id == 0) {
			self.remove_image(img)
		}
		if only_first_image && matched {
			break
		}
	}
}

// Matches modify_refs()
func (self *graphics_manager) modify_refs(filter func(*image_ref, *graphics_image) bool) {
	for _, img := range slices.Clone(self.images) {
		img.refs = slices.DeleteFunc(img.refs, func(ref *image_ref) bool { return filter(ref, img) })
		if len(img.refs) == 0 && img.client_id == 0 && img.client_number == 0 {
			// references have all scrolled off the history buffer and the image has no way to reference it
			// to create new references so remove it.
			self.remove_image(img)
		}
	}
}

// Matches scroll_filter_func()
func (d *scroll_data) scroll_filter(ref *image_ref, _ *graphics_image) bool {
	if ref.is_virtual_ref {
		return false
	}
	// A reverse scroll that does not pull lines back from the history leaves the history in place
	if d.amt > 0 && !d.scroll_history && ref.start_row+int32(ref.effective_num_rows) <= 0 {
		return false
	}
	ref.start_row += d.amt
	// A cell image is tied to the placeholders on its line, which are lost when
	// the line is scrolled off the bottom, so the ref must not come back on a
	// later forward scroll.
	if ref.is_cell_image() && ref.start_row > int32(d.margin_bottom) {
		return true
	}
	return ref.start_row+int32(ref.effective_num_rows) <= d.limit
}

// Matches ref_within_region()
func (ref *image_ref) within_region(margin_top, margin_bottom uint) bool {
	return ref.start_row >= int32(margin_top) && ref.start_row+int32(ref.effective_num_rows)-1 <= int32(margin_bottom)
}

// Matches ref_outside_region()
func (ref *image_ref) outside_region(margin_top, margin_bottom uint) bool {
	return ref.start_row+int32(ref.effective_num_rows) <= int32(margin_top) || ref.start_row > int32(margin_bottom)
}

// The vertical scale factor mapping pixels in the destination rectangle on the screen to pixels in the source
// rectangle. Matches src_pixels_per_screen_pixel()
func (ref *image_ref) src_pixels_per_screen_pixel(cell cell_pixel_size) float32 {
	var dest_height_px float32
	if ref.num_rows != 0 {
		dest_height_px = float32(ref.num_rows*cell.height) - float32(ref.cell_y_offset)
	} else if ref.num_cols != 0 && ref.src_width > 0 {
		dest_width_px := float32(ref.num_cols*cell.width) - float32(ref.cell_x_offset)
		dest_height_px = dest_width_px * ref.src_height / ref.src_width
	} else {
		return 1 / ref.scale // rendered at native size
	}
	if dest_height_px > 0 {
		return ref.src_height / dest_height_px
	}
	return 1
}

// Clip the image to the rows [top, bottom], only at the top or bottom as specified. Returns true if nothing of
// the image is left. Matches clip_ref_to_rows()
func (ref *image_ref) clip_to_rows(img *graphics_image, top, bottom int32, clip_top, clip_bottom bool, cell cell_pixel_size) bool {
	if (clip_top && ref.start_row+int32(ref.effective_num_rows) <= top) || (clip_bottom && ref.start_row > bottom) {
		return true
	}
	scale := ref.src_pixels_per_screen_pixel(cell)
	if clip_top && ref.start_row < top {
		// image moved up
		clipped_rows := uint32(top - ref.start_row)
		clip_amt := scale * float32(cell.height*clipped_rows-ref.cell_y_offset)
		if ref.src_height <= clip_amt {
			return true
		}
		ref.src_y += clip_amt
		ref.src_height -= clip_amt
		ref.effective_num_rows -= clipped_rows
		if ref.num_rows != 0 {
			ref.num_rows -= clipped_rows
		}
		ref.cell_y_offset, ref.placed.y_offset = 0, 0
		ref.update_src_rect(img)
		ref.start_row += int32(clipped_rows)
	}
	if clip_bottom && ref.start_row+int32(ref.effective_num_rows)-1 > bottom {
		// image moved down
		clipped_rows := uint32(ref.start_row + int32(ref.effective_num_rows) - 1 - bottom)
		// the last row may be only partially covered by the image,
		// so calculate the clip amount from the height that remains visible
		visible_height_px := float32(cell.height*(ref.effective_num_rows-clipped_rows)) - float32(ref.cell_y_offset)
		new_src_height := scale * visible_height_px
		if new_src_height <= 0 {
			return true
		}
		if clip_amt := ref.src_height - new_src_height; clip_amt > 0 {
			ref.src_height -= clip_amt
		}
		ref.effective_num_rows -= clipped_rows
		if ref.num_rows != 0 {
			ref.num_rows -= clipped_rows
		}
		ref.update_src_rect(img)
	}
	return false
}

// Matches scroll_filter_margins_func()
func (d *scroll_data) scroll_filter_margins(cell cell_pixel_size) func(*image_ref, *graphics_image) bool {
	return func(ref *image_ref, img *graphics_image) bool {
		if ref.is_virtual_ref {
			return false
		}
		// Lines scrolled out of a region at the top of the screen still enter the history and
		// lines popped from the history move it down, so a cell image whose line is in the
		// history moves with it.
		if d.scroll_history && ref.is_cell_image() && ref.start_row+int32(ref.effective_num_rows) <= 0 {
			ref.start_row += d.amt
			return ref.start_row+int32(ref.effective_num_rows) <= d.limit
		}
		if ref.within_region(d.margin_top, d.margin_bottom) {
			ref.start_row += d.amt
			if ref.outside_region(d.margin_top, d.margin_bottom) {
				return true
			}
			// Clip the image if scrolling has resulted in part of it being outside the page area
			if ref.clip_to_rows(img, int32(d.margin_top), int32(d.margin_bottom), true, true, cell) {
				return true
			}
			return ref.outside_region(d.margin_top, d.margin_bottom)
		}
		return false
	}
}

// Move the placements as the screen scrolls. Matches grman_scroll_images()
func (self *graphics_manager) scroll_images(d *scroll_data, cell cell_pixel_size) {
	if len(self.images) == 0 {
		return
	}
	if d.has_margins {
		self.modify_refs(d.scroll_filter_margins(cell))
	} else {
		self.modify_refs(d.scroll_filter)
	}
}

// Whether the manager has any images
func (self *graphics_manager) has_any_images() bool { return len(self.images) > 0 }

// Remove the placements that are on the screen, and the images that have no placements, if all also those that have
// an id and the ones in the history. Matches grman_clear()
func (self *graphics_manager) clear(all bool) {
	filter := func(ref *image_ref, _ *graphics_image) bool {
		if ref.is_virtual_ref {
			return false
		}
		return all || self.is_on_or_below_screen_top(ref)
	}
	self.filter_refs(filter, true, false, false)
}

// The positions of the placements, to be followed when the lines of the screen are rewrapped and passed to resize().
// Matches grman_positions_for_resize()
func (self *graphics_manager) positions_for_resize() (ans []tracked_position) {
	for _, img := range self.images {
		for _, ref := range img.refs {
			if !ref.is_virtual_ref && !ref.is_cell_image() {
				ans = append(ans, tracked_position{row: int64(ref.start_row), column: int64(ref.start_column) + int64(ref.moved_left_by), ref: ref})
			}
		}
	}
	slices.SortFunc(ans, func(a, b tracked_position) int {
		return cmp.Or(cmp.Compare(a.row, b.row), cmp.Compare(a.column, b.column))
	})
	return
}

// Move the placements to positions, which are those from positions_for_resize() after the lines were rewrapped.
// Matches grman_resize()
func (self *graphics_manager) resize(positions []tracked_position, old_columns, num_history_lines uint) {
	if len(positions) == 0 {
		return
	}
	for _, p := range positions {
		ref := p.ref
		ref.keep_in_view = ref.parent.img == 0 && (ref.moved_left_by != 0 || int64(ref.start_column)+int64(ref.effective_num_cols) <= int64(old_columns))
		ref.start_row = int32(max(math.MinInt32, min(p.row, math.MaxInt32)))
		ref.start_column = int32(max(math.MinInt32, min(p.column, math.MaxInt32)))
	}
	self.modify_refs(func(ref *image_ref, _ *graphics_image) bool {
		// Relative placements live as long as their parents
		if ref.is_virtual_ref || ref.parent.img != 0 {
			return false
		}
		return int64(ref.start_row)+int64(ref.effective_num_rows) <= -int64(num_history_lines)
	})
}

// Images that were not cut off at the right edge of the screen before a resize, but now are, such as those that are
// centered or right aligned, are moved left until they fit, if there is no text next to them. They move back when the
// screen is wide enough again. Those already moved are kept in view even if there is now text next to them. rows_are_blank returns whether num_rows rows of the screen starting at first_row, which
// is negative for the history, have no text. Matches grman_keep_images_in_view()
func (self *graphics_manager) keep_images_in_view(columns uint, rows_are_blank func(first_row int32, num_rows uint32) bool) {
	for _, img := range self.images {
		for _, ref := range img.refs {
			if !ref.keep_in_view {
				continue
			}
			ref.keep_in_view = false
			was_moved := ref.moved_left_by != 0
			ref.moved_left_by = 0
			excess := int64(ref.start_column) + int64(ref.effective_num_cols) - int64(columns)
			if excess <= 0 || ref.start_column <= 0 || (!was_moved && !rows_are_blank(ref.start_row, ref.effective_num_rows)) {
				continue
			}
			ref.moved_left_by = int32(min(excess, int64(ref.start_column)))
			ref.start_column -= ref.moved_left_by
		}
	}
}

// Matches grman_rescale()
func (self *graphics_manager) rescale(cell cell_pixel_size) {
	for _, img := range self.images {
		for _, ref := range img.refs {
			if ref.is_cell_image() {
				continue
			}
			if ref.placed.cell == unknown_cell_pixel_size {
				ref.placed.cell = cell
			}
			if ref.is_virtual_ref {
				continue
			}
			// Computed from the size of the cell the image was placed with, so that errors do not accumulate
			pc := ref.placed.cell
			ref.cell_x_offset = min(uint32(uint64(ref.placed.x_offset)*uint64(cell.width)/uint64(pc.width)), cell.width-1)
			ref.cell_y_offset = min(uint32(uint64(ref.placed.y_offset)*uint64(cell.height)/uint64(pc.height)), cell.height-1)
			ref.scale = min(float32(cell.width)/float32(pc.width), float32(cell.height)/float32(pc.height))
			ref.update_dest_rect(ref.num_cols, ref.num_rows, cell)
		}
	}
}

// The cell the placement starts in, following its parents. Returns false if one of them is gone, for example, because
// it was just deleted, the placement must then be deleted as well. Matches position_of_placement()
func (self *graphics_manager) position_of_placement(ref *image_ref) (start_row, start_column int32, ok bool) {
	if ref.parent.img != 0 {
		row, column, has_virtual_ancestor, _, found := self.resolve_parent_offset(ref)
		if found || !has_virtual_ancestor {
			return row, column, found
		}
		// it is not displayed as there are no placeholders for its ancestor
	}
	return ref.start_row, ref.start_column, true
}

// Whether the placement is not entirely in the history, or its parent is gone
func (self *graphics_manager) is_on_or_below_screen_top(ref *image_ref) bool {
	row, _, ok := self.position_of_placement(ref)
	return !ok || row+int32(ref.effective_num_rows) > 0
}

// The filters used to delete placements
type delete_filter = func(*image_ref, *graphics_image) bool

// A delete filter that applies f only to the refs that are neither virtual refs nor cell images
func noncell_filter(f func(*image_ref) bool) delete_filter {
	return func(ref *image_ref, _ *graphics_image) bool {
		if ref.is_virtual_ref || ref.is_cell_image() {
			return false
		}
		return f(ref)
	}
}

// Matches id_filter_func()
func id_filter(g *GraphicsCommand) delete_filter {
	return func(ref *image_ref, img *graphics_image) bool {
		if g.Id != 0 && img.client_id == g.Id {
			return g.Placement_id == 0 || ref.client_id == g.Placement_id
		}
		return false
	}
}

// Matches id_range_filter_func()
func id_range_filter(g *GraphicsCommand) func(*graphics_image) bool {
	return func(img *graphics_image) bool {
		return img.client_id != 0 && g.X_offset <= img.client_id && img.client_id <= g.Y_offset
	}
}

// Whether the cell, which is 1 based, is one of the num cells from start. Matches contains_cell()
func contains_cell(cell uint32, start int32, num uint32) bool {
	return start <= int32(cell)-1 && int32(cell)-1 < int32(uint32(start)+num)
}

// The placements that cover the column x, which is 1 based. Matches x_filter_func()
func (self *graphics_manager) x_filter(x uint32) delete_filter {
	return noncell_filter(func(ref *image_ref) bool {
		_, column, ok := self.position_of_placement(ref)
		return !ok || contains_cell(x, column, ref.effective_num_cols)
	})
}

// Matches y_filter_func()
func (self *graphics_manager) y_filter(y uint32) delete_filter {
	return noncell_filter(func(ref *image_ref) bool {
		row, _, ok := self.position_of_placement(ref)
		return !ok || contains_cell(y, row, ref.effective_num_rows)
	})
}

// Matches z_filter_func()
func z_filter(z int32) delete_filter {
	return noncell_filter(func(ref *image_ref) bool { return ref.z_index == z })
}

// Matches point_filter_func()
func (self *graphics_manager) point_filter(x, y uint32) delete_filter {
	return noncell_filter(func(ref *image_ref) bool {
		row, column, ok := self.position_of_placement(ref)
		return !ok || contains_cell(x, column, ref.effective_num_cols) && contains_cell(y, row, ref.effective_num_rows)
	})
}

// Matches point3d_filter_func()
func (self *graphics_manager) point3d_filter(x, y uint32, z int32) delete_filter {
	pf, zf := self.point_filter(x, y), z_filter(z)
	return func(ref *image_ref, img *graphics_image) bool {
		return zf(ref, img) && pf(ref, img)
	}
}

// The d action, sets is_dirty if anything on screen changed. Matches handle_delete_command()
func (self *graphics_manager) handle_delete_command(g *GraphicsCommand, c *Cursor) {
	if self.currently_loading.loading_for.image_id != 0 {
		self.free_load_data()
	}
	if g.Placement_id == 0 {
		// special case freeing of images with no refs by id or number as filter_refs doesnt handle this
		var img *graphics_image
		switch g.Delete_action {
		case 'I':
			img = self.img_by_client_id(g.Id)
		case 'N':
			img = self.img_by_client_number(g.Image_number)
		case 'R':
			in_range := id_range_filter(g)
			for _, i := range slices.Clone(self.images) {
				if in_range(i) && len(i.refs) == 0 {
					self.remove_image(i)
				}
			}
		}
		if img != nil && len(img.refs) == 0 {
			self.remove_image(img)
			return
		}
	}
	// A no filter is d=a
	action := g.Delete_action
	if action == 0 {
		action = 'a'
	}
	upper := action >= 'A' && action <= 'Z'
	delete_refs := func(filter delete_filter, free_images bool) {
		self.filter_refs(filter, free_images, false, true)
		self.is_dirty = true
	}
	switch action {
	case 'a', 'A':
		delete_refs(noncell_filter(self.is_on_or_below_screen_top), upper)
	case 'i', 'I':
		delete_refs(id_filter(g), upper)
	case 'r', 'R':
		in_range := id_range_filter(g)
		delete_refs(func(_ *image_ref, img *graphics_image) bool { return in_range(img) }, upper)
	case 'p', 'P':
		delete_refs(self.point_filter(g.X_offset, g.Y_offset), upper)
	case 'q', 'Q':
		delete_refs(self.point3d_filter(g.X_offset, g.Y_offset, g.Z_index), upper)
	case 'x', 'X':
		delete_refs(self.x_filter(g.X_offset), upper)
	case 'y', 'Y':
		delete_refs(self.y_filter(g.Y_offset), upper)
	case 'z', 'Z':
		delete_refs(z_filter(g.Z_index), upper)
	case 'c', 'C':
		delete_refs(self.point_filter(uint32(c.X)+1, uint32(c.Y)+1), action == 'C')
	case 'n', 'N':
		if img := self.img_by_client_number(g.Image_number); img != nil {
			img.refs = slices.DeleteFunc(img.refs, func(ref *image_ref) bool { return g.Placement_id == 0 || g.Placement_id == ref.client_id })
			if len(img.refs) == 0 && (action == 'N' || img.client_id == 0) {
				self.remove_image(img)
			}
		}
	case 'f', 'F':
		if img := self.handle_delete_frame_command(g); img != nil {
			self.remove_image(img)
			self.is_dirty = true
		}
	default:
		self.report_error("Unknown graphics command delete action: %c", g.Delete_action)
	}
}

// A query that arrives between the chunks of a transmission. It is loaded separately, so that it is not taken for
// the next chunk and does not disturb what has been loaded so far. Matches handle_query_during_load()
func (self *graphics_manager) handle_query_during_load(g *GraphicsCommand, payload []byte, q_iid uint32) string {
	response := GraphicsCommand{Id: q_iid, Quiet: g.Quiet}
	if g.More != 0 {
		// its chunks could not be told apart from those of the transmission
		self.fail("EINVAL", "Cannot send a chunked query during another chunked transmission")
		return self.finish_command_response(&response, false)
	}
	load := self.currently_loading
	self.currently_loading = graphics_load_data{}
	// the image being loaded has no data yet, it must not be removed
	loading_image := load.loading_for.image_id
	image := self.handle_add_command(g, payload, 0, true, loading_image)
	self.unverified_medium_used(unverified_medium(g))
	ret := self.finish_command_response(&response, image != nil)
	self.free_load_data()
	self.currently_loading = load
	self.remove_images(add_trim_predicate, loading_image)
	return ret
}

// Handle a graphics command, returns the response to send to the client, if any, and whether anything on screen
// changed. The cursor is moved if the command places an image. Matches grman_handle_command()
func (self *graphics_manager) handle_command(g *GraphicsCommand, payload []byte, c *Cursor, cell cell_pixel_size) (ret string, is_dirty bool) {
	self.command_response = ""
	self.is_dirty = false
	self.unverified_refused, self.partial_read = false, false
	if g.Handle_verb == 'F' {
		// More of the data of a file, which must not become part of anything
		// else, for example, when the command that started it failed
		ld := &self.currently_loading
		if ld.loading_for.image_id == 0 || ld.start_command.Handle_verb != 'f' || ld.start_command.Image_handle != g.Image_handle {
			return "", false
		}
	}
	if g.Id != 0 && g.Image_number != 0 {
		self.fail("EINVAL", "Must not specify both image id and image number")
		return self.finish_command_response(g, false), false
	}
	action := g.Action
	if action == 0 && self.currently_loading.loading_for.image_id != 0 && self.currently_loading.start_command.Action == 'f' {
		// A continuation chunk carries no action key, so when the chunked
		// load was started by an a=f command, route it to the frame load
		// handler rather than the add handler
		action = 'f'
	}
	switch action {
	case 0, 't', 'T', 'q':
		iid := g.Id
		q_iid := iid
		quiet := g.Quiet
		// the later chunks of a query have neither its action nor its id
		is_query_chunk := g.Action == 0 && self.currently_loading.loading_for.image_id != 0 && self.currently_loading.start_command.Action == 'q'
		if is_query_chunk {
			q_iid = self.currently_loading.query_id
			if quiet == 0 {
				quiet = self.currently_loading.start_command.Quiet
			}
		}
		is_query := g.Action == 'q' || is_query_chunk
		if is_query {
			iid = 0
			if q_iid == 0 {
				self.report_error("Query graphics command without image id")
				return "", false
			}
		}
		if is_query && g.Report_supported != 0 {
			// A feature query transmits no image data, so it must not
			// interfere with any chunked load that is in progress
			return self.finish_command_response_with_keys(&GraphicsCommand{Id: q_iid, Quiet: g.Quiet}, true, supported_keys_for_query(g, self.requires_verified())), false
		}
		if is_query && self.currently_loading.loading_for.image_id != 0 && self.currently_loading.start_command.Action != 'q' {
			return self.handle_query_during_load(g, payload, q_iid), self.is_dirty
		}
		// only the first chunk of a transmission has the medium
		load_medium := unverified_medium(g)
		if (g.Transmission_type == 0 || g.Transmission_type == 'd') && g.Handle_verb != 'f' && self.currently_loading.loading_for.image_id != 0 {
			load_medium = unverified_medium(&self.currently_loading.start_command)
		}
		image := self.handle_add_command(g, payload, iid, is_query, 0)
		self.unverified_medium_used(load_medium)
		ld := &self.currently_loading
		// the image of a query is needed until all its chunks arrive
		is_loading := ld.loading_for.image_id != 0
		if !is_loading {
			self.free_load_data()
		} else if is_query {
			ld.query_id = q_iid
		} else {
			ld.query_id = 0
		}
		lg := &ld.start_command
		if g.Quiet != 0 {
			lg.Quiet = g.Quiet
		}
		if is_query {
			ret = self.finish_command_response(&GraphicsCommand{Id: q_iid, Quiet: quiet}, image != nil)
		} else {
			ret = self.finish_command_response(lg, image != nil)
		}
		if lg.Action == 'T' && image != nil && image.root_frame_data_loaded {
			lc := *lg
			self.handle_put_command(&lc, c, image, cell)
		}
		var added_image_id uint64
		if image != nil {
			added_image_id = image.internal_id
		}
		if is_query && !is_loading {
			self.remove_images(add_trim_predicate, 0)
		}
		if self.used_storage > self.storage_limit {
			self.apply_storage_quota(self.storage_limit, added_image_id)
		}
	case 'a', 'f':
		if g.Id == 0 && g.Image_number == 0 && self.currently_loading.loading_for.image_id == 0 {
			self.report_error("Add frame data command without image id or number")
			return "", false
		}
		var img *graphics_image
		switch {
		// only the chunks that continue a transmission need not name the image
		case g.Id == 0 && g.Image_number == 0:
			img = self.img_by_internal_id(self.currently_loading.loading_for.image_id)
		case g.Id != 0:
			img = self.img_by_client_id(g.Id)
		default:
			img = self.img_by_client_number(g.Image_number)
		}
		if img == nil {
			self.fail("ENOENT", "Animation command refers to non-existent image with id: %d and number: %d", g.Id, g.Image_number)
			return self.finish_command_response(g, false), false
		}
		self.note_access(img)
		ag := *g
		if action == 'f' {
			ag.Action = action
			if ag.Id == 0 && ag.Image_number == 0 {
				// continuation chunk, which carries either no action
				// key or a=f, the response must identify the image
				// from the start command
				ag.Id = self.currently_loading.start_command.Id
				ag.Image_number = self.currently_loading.start_command.Image_number
			}
			// only the first chunk of a transmission has the medium
			medium := unverified_medium(&ag)
			if (ag.Transmission_type == 0 || ag.Transmission_type == 'd') && ag.Handle_verb != 'f' && self.currently_loading.loading_for.image_id == img.internal_id {
				medium = unverified_medium(&self.currently_loading.start_command)
			}
			img = self.handle_animation_frame_load_command(&ag, img, payload)
			self.unverified_medium_used(medium)
			if self.currently_loading.loading_for.image_id == 0 {
				self.free_load_data()
			}
			if ag.Num_lines == 0 {
				ag.Num_lines = self.currently_loading.start_command.Num_lines
			}
			if g.Quiet != 0 {
				ag.Quiet = g.Quiet
			} else {
				ag.Quiet = self.currently_loading.start_command.Quiet
			}
			ret = self.finish_command_response(&ag, img != nil)
		} else if ag.Action == 'a' {
			self.handle_animation_control_command(&ag, img)
		}
	case 'p':
		if g.Id == 0 && g.Image_number == 0 {
			self.report_error("Put graphics command without image id or number")
			return "", false
		}
		image_id := self.handle_put_command(g, c, nil, cell)
		rg := *g
		rg.Id = image_id
		ret = self.finish_command_response(&rg, true)
	case 'd':
		self.handle_delete_command(g, c)
	case 'c':
		if g.Id == 0 && g.Image_number == 0 {
			self.report_error("Compose frame data command without image id or number")
			return "", false
		}
		var img *graphics_image
		if g.Id != 0 {
			img = self.img_by_client_id(g.Id)
		} else {
			img = self.img_by_client_number(g.Image_number)
		}
		if img == nil {
			self.fail("ENOENT", "Animation command refers to non-existent image with id: %d and number: %d", g.Id, g.Image_number)
			return self.finish_command_response(g, false), false
		}
		self.note_access(img)
		self.handle_compose_command(g, img)
		ret = self.finish_command_response(g, true)
	case 'r':
		ret = self.handle_read_command(g, payload)
	default:
		self.report_error("Unknown graphics command action: %c", action)
	}
	return ret, self.is_dirty
}

func (self *graphics_manager) img_by_handle(handle uint64) *graphics_image {
	if handle != 0 {
		for _, img := range self.images {
			if img.handle == handle {
				return img
			}
		}
	}
	return nil
}

// Handle a private command, see grman_handle_private_command() for the verbs.
// Returns whether anything on screen changed.
func (self *graphics_manager) handle_private_command(g *GraphicsCommand, payload []byte) bool {
	self.command_response = ""
	self.is_dirty = false
	if g.Handle_verb == 'n' || g.Handle_verb == 'u' {
		var img *graphics_image
		if g.Id != 0 {
			img = self.img_by_client_id(g.Id)
		}
		if img != nil {
			img.handle = g.Image_handle
			if g.Handle_verb == 'u' {
				self.remove_image_id(img)
			}
		}
		return self.is_dirty
	}
	if g.Handle_verb == 'b' {
		if (g.Action == 0 || g.Action == 't') && (g.Transmission_type == 0 || g.Transmission_type == 'd') &&
			(g.Format == graphics_format_rgb || g.Format == graphics_format_rgba) && g.Compressed == 0 && g.More == 0 && g.Data_width != 0 && g.Data_height != 0 {
			// apart from the transmissions of programs and of other private commands
			saved := self.currently_loading
			self.currently_loading = graphics_load_data{}
			var blank_id uint64
			if blank := self.handle_add_command(g, payload, g.Id, false, saved.loading_for.image_id); blank != nil {
				blank_id = blank.internal_id
			}
			self.free_load_data()
			self.currently_loading = saved
			if self.used_storage > self.storage_limit {
				self.apply_storage_quota(self.storage_limit, blank_id)
			}
		}
		return self.is_dirty
	}
	img := self.img_by_handle(g.Image_handle)
	switch {
	case img == nil:
	case g.Handle_verb == 'd':
		img.handle = 0
	case g.Handle_verb == 's':
		if g.Transmission_type == 0 || g.Transmission_type == 'd' {
			self.currently_loading, self.private_loading = self.private_loading, self.currently_loading
			self.handle_replace_frame_command(g, img, payload)
			if self.currently_loading.loading_for.image_id == 0 {
				self.free_load_data()
			}
			self.currently_loading, self.private_loading = self.private_loading, self.currently_loading
		}
	case g.Handle_verb != 'r' && g.Handle_verb != 'c':
	case g.Action == 'a':
		self.handle_animation_control_command(g, img)
	case g.Action == 'f' && (g.Transmission_type == 0 || g.Transmission_type == 'd'):
		is_private := g.Handle_verb == 'r'
		if is_private {
			self.currently_loading, self.private_loading = self.private_loading, self.currently_loading
		}
		ag := *g
		ag.Handle_verb, ag.Image_handle = 0, 0
		self.handle_animation_frame_load_command(&ag, img, payload)
		if self.currently_loading.loading_for.image_id == 0 {
			self.free_load_data()
		}
		if is_private {
			self.currently_loading, self.private_loading = self.private_loading, self.currently_loading
		}
	}
	return self.is_dirty
}

// The image becomes one that was transmitted without an id or number: no
// command can refer to it, and it is freed once it has no placements. Matches
// remove_image_id()
func (self *graphics_manager) remove_image_id(img *graphics_image) {
	// Unicode placeholders find their images by id
	if slices.ContainsFunc(img.refs, func(ref *image_ref) bool { return ref.is_virtual_ref }) {
		return
	}
	// the rest of an upload cannot refer to the image
	if self.currently_loading.loading_for.image_id == img.internal_id {
		self.free_load_data()
	}
	// those of virtual placements that are gone, which are no longer rendered
	num := len(img.refs)
	img.refs = slices.DeleteFunc(img.refs, (*image_ref).is_cell_image)
	self.is_dirty = self.is_dirty || len(img.refs) != num
	if len(img.refs) == 0 {
		self.remove_image(img)
		self.is_dirty = true
		return
	}
	for _, ref := range img.refs {
		ref.client_id = 0 // images without an id have no placement ids
	}
	delete(self.images_by_client_id, img.client_id)
	img.client_id, img.client_number = 0, 0
}

// Remove the placements made with Unicode placeholders. Matches grman_remove_all_cell_images()
func (self *graphics_manager) remove_all_cell_images() {
	self.filter_refs(func(ref *image_ref, _ *graphics_image) bool { return ref.is_cell_image() }, false, false, true)
}
