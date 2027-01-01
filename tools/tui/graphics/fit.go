// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics

// FitInBox sets the keys of a command to display an image so that the image
// is scaled to fit in a box of the specified size in cells, centered,
// preserving its aspect ratio. Returns the cell in the box in which the image
// must be placed. The first skip_rows rows of the box are not drawn, for boxes
// that start above the area in which they are displayed, as images cannot be
// placed above the screen.
func (gc *GraphicsCommand) FitInBox(image_width, image_height, width_cells, height_cells, skip_rows, cell_width, cell_height int) (x, y int) {
	cell_width, cell_height = max(1, cell_width), max(1, cell_height)
	box_w, box_h := width_cells*cell_width, height_cells*cell_height
	// The top of the part of the box that is drawn, in pixels
	visible_top := skip_rows * cell_height
	// The terminal scales the image to exactly fill the specified number of
	// rows or columns, preserving the aspect ratio when only one is
	// specified. When part of the image is not drawn, only the rest of it
	// is placed, using a source rectangle.
	if image_width*box_h <= image_height*box_w {
		// fills the height, center horizontally
		left := (box_w - image_width*box_h/image_height) / 2
		x = left / cell_width
		gc.SetXOffset(uint64(left % cell_width))
		if skip_rows > 0 {
			src_top := visible_top * image_height / box_h
			gc.SetTopEdge(uint64(src_top)).SetHeight(uint64(image_height - src_top))
			y = skip_rows
		}
		gc.SetRows(uint64(height_cells - skip_rows))
	} else {
		// fills the width, center vertically
		height := image_height * box_w / image_width
		top := (box_h - height) / 2
		if top >= visible_top {
			y = top / cell_height
			gc.SetYOffset(uint64(top % cell_height))
		} else {
			src_top := (visible_top - top) * image_height / max(1, height)
			gc.SetTopEdge(uint64(src_top)).SetHeight(uint64(max(1, image_height-src_top)))
			y = skip_rows
		}
		gc.SetColumns(uint64(width_cells))
	}
	return
}
