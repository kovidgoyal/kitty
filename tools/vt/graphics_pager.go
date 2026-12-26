// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
)

// A placement of an image written by the ANSI text of the scrollback for the
// scrollback pager, as the escape code that places it, at the cell where it
// starts, see pager_placements(). Matches PagerPlacement in data-types.h
type pager_placement struct {
	row    int32
	column uint32
	// placements that start in the same cell are written in the order they are drawn in
	z_index          int32
	image_id, ref_id uint64
	cmd              string
}

// Gives the images the client gave no id, which can only have been placed
// when they were transmitted, the ids with which the scrollback pager refers
// to them, see pager_client_id(). They are after the largest client id, in
// the order of their internal ids. An image keeps its id, so that a live
// pager, given more of the text later, refers to it with the same id, unless a
// client id given since is the same. Matches assign_pager_ids()
func (self *graphics_manager) assign_pager_ids() {
	var max_client_id uint32
	var client_ids []uint32
	var anonymous []*graphics_image
	for _, img := range self.images {
		if img.client_id != 0 {
			max_client_id = max(max_client_id, img.client_id)
			client_ids = append(client_ids, img.client_id)
		} else {
			anonymous = append(anonymous, img)
		}
	}
	if len(anonymous) == 0 {
		return
	}
	slices.Sort(client_ids)
	slices.SortFunc(anonymous, func(a, b *graphics_image) int { return cmp.Compare(a.internal_id, b.internal_id) })
	self.pager_id_counter = max(self.pager_id_counter, uint64(max_client_id))
	for _, img := range anonymous {
		if _, taken := slices.BinarySearch(client_ids, img.pager_id); img.pager_id != 0 && !taken {
			continue
		}
		img.pager_id = 0
		if self.pager_id_counter < math.MaxUint32 {
			self.pager_id_counter++
			img.pager_id = uint32(self.pager_id_counter)
		}
	}
}

// The client id with which the scrollback pager refers to an image, see
// grman_copy_images_for_pager(), after assign_pager_ids(). Zero if there is
// no such id. Matches pager_client_id()
func pager_client_id(img *graphics_image) uint32 {
	if img.client_id != 0 {
		return img.client_id
	}
	return img.pager_id
}

// The placements of the images as the escape codes with which the scrollback
// pager places them in the images copied by grman_copy_images_for_pager(),
// sorted by row and column, and then in the order they are drawn in. With
// virtual_placements, the virtual placements, which images shown with Unicode
// placeholders use, otherwise those that start in rows [first_row, limit_row)
// and in the columns of the screen, as those after them are not shown, and the
// placement of an image that starts after a full row could not be told apart
// from that of one that starts on the next row. The placements of images with
// parents are written where they are, without the parent, and the source
// rectangle is written in full, so that the pager knows the size of an image
// without its data. Cell images, which come from Unicode placeholders, are not
// written, the placeholders are. Matches grman_pager_placements()
func (self *graphics_manager) pager_placements(virtual_placements bool, first_row, limit_row int32, columns uint, cell cell_pixel_size) (ans []pager_placement) {
	self.assign_pager_ids()
	for _, img := range self.images {
		id := pager_client_id(img)
		if !img.root_frame_data_loaded || id == 0 {
			continue
		}
		for _, ref := range img.refs {
			if ref.is_cell_image() || ref.is_virtual_ref != virtual_placements {
				continue
			}
			var row, column int32
			if !virtual_placements {
				row, column = ref.start_row, ref.start_column
				if ref.parent.img != 0 {
					var ok bool
					if row, column, _, _, ok = self.resolve_parent_offset(ref); !ok {
						continue
					}
				}
				if row < first_row || row >= limit_row || column >= int32(columns) {
					continue
				}
				column = max(0, column)
			}
			u := ""
			if virtual_placements {
				u = "U=1,"
			}
			num_cols, num_rows := img.size_in_cells_to_place_at(ref, cell)
			ans = append(ans, pager_placement{row: row, column: uint32(column), z_index: ref.z_index, image_id: img.internal_id, ref_id: ref.internal_id, cmd: fmt.Sprintf(
				"\x1b_Ga=p,q=2,C=1,%si=%d,p=%d,x=%d,y=%d,w=%d,h=%d,c=%d,r=%d,X=%d,Y=%d,z=%d%s\x1b\\",
				u, id, ref.client_id, uint32(ref.src_x), uint32(ref.src_y), uint32(ref.src_width), uint32(ref.src_height),
				num_cols, num_rows, ref.cell_x_offset, ref.cell_y_offset, ref.z_index, ref.sampling_key())})
		}
	}
	slices.SortFunc(ans, func(a, b pager_placement) int {
		return cmp.Or(cmp.Compare(a.row, b.row), cmp.Compare(a.column, b.column), cmp.Compare(a.z_index, b.z_index),
			cmp.Compare(a.image_id, b.image_id), cmp.Compare(a.ref_id, b.ref_id))
	})
	return
}

// The escape codes that create the virtual placements of the images of the
// main screen in the window of the scrollback pager, which come before the
// text that places images, see AsTextOptions.Placements. Matches
// pager_virtual_placements() in screen.c
func (self *Screen) PagerVirtualPlacements() string {
	var sb strings.Builder
	for _, p := range self.main_grman.pager_placements(true, 0, 0, self.columns, self.cell_pixel_size()) {
		sb.WriteString(p.cmd)
	}
	return sb.String()
}
