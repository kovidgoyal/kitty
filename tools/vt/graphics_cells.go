// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"sort"
)

var _ = fmt.Print

// The images placed by Unicode placeholders: cells with image_placeholder_char,
// whose foreground color is the image id, underline color the placement id and
// diacritics the row and column of the image in the cell and the most significant
// byte of the image id. Their images are made when the screen is rendered, as
// refs of the virtual placement of the image, one for each run of cells of a
// row. Matches the code of grman_put_cell_image() and of render_line_graphics()
// in screen.c.

// The number of a row/column diacritic, starting from 1, 0 if it is not one. Matches diacritic_to_num()
func diacritic_to_num(ch rune) uint32 {
	i := sort.Search(len(rowcolumn_diacritics), func(i int) bool { return rowcolumn_diacritics[i] >= ch })
	if i < len(rowcolumn_diacritics) && rowcolumn_diacritics[i] == ch {
		return uint32(i + 1)
	}
	return 0
}

// The row/column diacritic with the number num, starting from 1, 0 if there is none. Matches num_to_diacritic()
func num_to_diacritic(num uint32) rune {
	if num < 1 || int64(num) > int64(len(rowcolumn_diacritics)) {
		return 0
	}
	return rowcolumn_diacritics[num-1]
}

// The part of an image a cell with a Unicode placeholder shows. The row, column and most significant byte of the
// image id start from one, zero is unknown. Matches ImagePlaceholder
type image_placeholder struct {
	id_lower24, id_higher8, placement_id, row, col uint32
	present                                        bool
}

// Reads the placeholder in the cell at x of line, p must be that of the cell to the left of it and is replaced.
// Returns whether it continues the one to the left, whose values are used for those that it does not have. Matches
// next_image_placeholder()
func (p *image_placeholder) next(line Line, x uint) bool {
	if line.CharAt(x) != image_placeholder_char {
		*p = image_placeholder{}
		return false
	}
	// The lower 24 bits of the image id are in the foreground color, the placement id is (optionally) in the
	// underline color
	st := line.Style(x)
	cur := image_placeholder{id_lower24: color_to_id(st.Fg), placement_id: color_to_id(st.Decoration_fg), present: true}
	// the diacritics are the row, column and the most significant byte of the image id
	var buf [8]rune
	text := line.AppendTextAt(buf[:0], x)
	if len(text) > 1 && text[1] != 0 {
		cur.row = diacritic_to_num(text[1])
	}
	if len(text) > 2 && text[2] != 0 {
		cur.col = diacritic_to_num(text[2])
	}
	if len(text) > 3 && text[3] != 0 {
		cur.id_higher8 = diacritic_to_num(text[3])
	}
	// The placeholder to the left is continued if the lower 24 bits of the image id and the placement id are the same
	// as in it, and the rest is unknown or follows from it
	continues := p.present && cur.id_lower24 == p.id_lower24 && cur.placement_id == p.placement_id &&
		(cur.row == 0 || cur.row == p.row) && (cur.col == 0 || cur.col == p.col+1) &&
		(cur.id_higher8 == 0 || cur.id_higher8 == p.id_higher8)
	if continues {
		cur.row, cur.col, cur.id_higher8 = p.row, p.col+1, p.id_higher8
	} else {
		cur.row, cur.col, cur.id_higher8 = max(cur.row, 1), max(cur.col, 1), max(cur.id_higher8, 1)
	}
	*p = cur
	return continues
}

// The id encoded in a color, the 24 most significant bits, for both 24-bit and 8-bit colors. Matches color_to_id()
func color_to_id(c CellColor) uint32 { return (uint32(c) >> 8) & 0xffffff }

// Make a ref of the virtual placement of the image, placement_id or the first
// one if zero, showing the part of the image in the columns and rows of the
// box of cells it is fit in starting at img_col, img_row, at the cells
// starting at screen_row, screen_col, moving with the smooth scroll region, if not zero. Matches grman_put_cell_image()
func (self *graphics_manager) put_cell_image(screen_row int32, screen_col, image_id, placement_id, img_col, img_row, columns, rows, region uint32, cell cell_pixel_size) {
	img := self.img_by_client_id(image_id)
	if img == nil {
		return
	}
	var virt *image_ref
	for _, r := range img.refs {
		if r.is_virtual_ref && (placement_id == 0 || r.client_id == placement_id) {
			virt = r
			break
		}
	}
	if virt == nil {
		return
	}
	ref := image_ref{virtual_ref_id: virt.internal_id, smooth_scroll_region: region}
	img_columns, img_rows := img.virtual_placement_size(virt)
	ref.start_row, ref.start_column = screen_row, int32(screen_col)
	ref.num_cols, ref.num_rows = columns, rows
	// The image is fit to the box of (cell.width * img_columns) by (cell.height * img_rows) keeping its aspect
	// ratio: x_dst = x_src * x_scale + x_offset and the same for y
	var x_offset, y_offset, x_scale, y_scale float32
	if img.width*img_rows*cell.height > img.height*img_columns*cell.width {
		// fit to width and center vertically
		x_scale = float32(img_columns*cell.width) / float32(max(1, img.width))
		y_scale = x_scale
		y_offset = (float32(img_rows*cell.height) - float32(img.height)*y_scale) / 2
	} else {
		// fit to height and center horizontally
		y_scale = float32(img_rows*cell.height) / float32(max(1, img.height))
		x_scale = y_scale
		x_offset = (float32(img_columns*cell.width) - float32(img.width)*x_scale) / 2
	}
	// the rectangle to show in the box, and in the image
	x_dst, y_dst := img_col*cell.width, img_row*cell.height
	w_dst, h_dst := columns*cell.width, rows*cell.height
	ref.src_x = (float32(x_dst) - x_offset) / x_scale
	ref.src_y = (float32(y_dst) - y_offset) / y_scale
	ref.src_width = float32(w_dst) / x_scale
	ref.src_height = float32(h_dst) / y_scale
	// The top left corner outside the image moves the start of the ref, which is not made if none of it is in
	// the image. This only avoids refs that are not seen.
	if ref.src_x < 0 {
		ref.src_width += ref.src_x
		ref.cell_x_offset = uint32(-ref.src_x * x_scale)
		ref.src_x = 0
		col_offset := ref.cell_x_offset / cell.width
		ref.cell_x_offset %= cell.width
		ref.start_column += int32(col_offset)
		if ref.num_cols <= col_offset {
			return
		}
		ref.num_cols -= col_offset
	}
	if ref.src_y < 0 {
		ref.src_height += ref.src_y
		ref.cell_y_offset = uint32(-ref.src_y * y_scale)
		ref.src_y = 0
		row_offset := ref.cell_y_offset / cell.height
		ref.cell_y_offset %= cell.height
		ref.start_row += int32(row_offset)
		if ref.num_rows <= row_offset {
			return
		}
		ref.num_rows -= row_offset
	}
	// at the bottom right only the rows and columns that are completely outside the image are removed
	if ref.src_x+ref.src_width > float32(img.width) {
		redundant_w := ref.src_x + ref.src_width - float32(img.width)
		redundant_cols := uint32(redundant_w*x_scale) / cell.width
		if ref.num_cols <= redundant_cols {
			return
		}
		ref.src_width -= float32(redundant_cols*cell.width) / x_scale
		ref.num_cols -= redundant_cols
	}
	if ref.src_y+ref.src_height > float32(img.height) {
		redundant_h := ref.src_y + ref.src_height - float32(img.height)
		redundant_rows := uint32(redundant_h*y_scale) / cell.height
		if ref.num_rows <= redundant_rows {
			return
		}
		ref.src_height -= float32(redundant_rows*cell.height) / y_scale
		ref.num_rows -= redundant_rows
	}
	// the cursor is drawn on top of the image
	ref.z_index = -1
	real := img.create_ref()
	id := real.internal_id
	*real = ref
	real.internal_id = id
	img.atime = self.tick()
	real.update_src_rect(img)
	// The cells of an image are sampled as its virtual placement is. Each shows a part of the whole image, so the
	// whole image is what they can sample, clamping to their parts would leave seams between them.
	real.sampling_mode = virt.sampling_mode
	w, h := float32(img.width), float32(img.height)
	real.sample_rect = image_rect{left: 0.5 / w, top: 0.5 / h, right: 1 - 0.5/w, bottom: 1 - 0.5/h}
	real.update_dest_rect(ref.num_cols, ref.num_rows, cell)
}

// The rows [top, bottom) of a vertically scrolling smooth scroll region. Matches CellImageRegionRows
type cell_image_region_rows struct {
	id          uint32
	top, bottom int32
}

// Remove the cell images in the rows from top to bottom, inclusive, except the ones moving with the regions in kept
// that are outside the rows of their region. Cell images in the overflow buffers of a region are created from the
// cells of those buffers, not from the cells of the screen. Matches grman_remove_cell_images()
func (self *graphics_manager) remove_cell_images(top, bottom int32, kept []cell_image_region_rows) {
	self.filter_refs(func(ref *image_ref, _ *graphics_image) bool {
		if ref.is_virtual_ref || !ref.is_cell_image() || !(ref.start_row >= top && ref.start_row+int32(ref.effective_num_rows)-1 <= bottom) {
			return false
		}
		if ref.smooth_scroll_region != 0 {
			for _, r := range kept {
				if r.id == ref.smooth_scroll_region {
					return r.top <= ref.start_row && ref.start_row < r.bottom
				}
			}
		}
		return true
	}, false, false, true)
}

// Remove the cell images in the row that are moving with the smooth scroll region. Matches
// grman_remove_region_cell_images()
func (self *graphics_manager) remove_region_cell_images(row int32, region_id uint32) {
	self.filter_refs(func(ref *image_ref, _ *graphics_image) bool {
		return !ref.is_virtual_ref && ref.is_cell_image() && ref.smooth_scroll_region == region_id && ref.start_row == row
	}, false, false, true)
}

// Remove the cell images in the rows first_row + i for which rows[i] is true, as remove_cell_images() for each
// row, in one pass. Matches grman_remove_cell_images_in_rows()
func (self *graphics_manager) remove_cell_images_in_rows(first_row int32, rows []bool) {
	self.filter_refs(func(ref *image_ref, _ *graphics_image) bool {
		if ref.is_virtual_ref || !ref.is_cell_image() || ref.effective_num_rows > 1 || ref.start_row < first_row {
			return false
		}
		idx := int64(ref.start_row) - int64(first_row)
		return idx < int64(len(rows)) && rows[idx]
	}, false, false, true)
}
