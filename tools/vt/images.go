package vt

import (
	"math"
)

// The images that graphics commands in some output transmit, kept for a
// program that shows the output on a terminal itself, such as the pager. It
// sends an image to the terminal when it first shows a placement of it, as
// the terminal would have it had the output been written to it. The program
// places the images, so the placements are only noted, see Handle().
type Images struct {
	gm *graphics_manager
	// The image the command being handled placed, see Handle()
	placed PlacedImage
	// The ids on the terminal of the images that have no id, see id_of()
	ids     map[uint64]uint32
	next_id uint32
	// The images placed, as transmitted, by their key, see PlacedImage
	loads    map[uint64]image_load
	keys     map[image_load]uint64
	last_key uint64
}

// An image as a transmission loaded it. Its root frame has a new id when
// another transmission replaces it, as the frames of an image have ids that
// are not used again.
type image_load struct {
	image      uint64
	root_frame uint32
}

// An image a command placed: the key of the image, as it was transmitted, so
// that it changes when another transmission replaces it, and the command that
// placed it, which has the keys of the placement, with the source rectangle in
// full, as the terminal clips it to the image, and the id of the image on the
// terminal, in place of any image number
type PlacedImage struct {
	Image uint64
	Cmd   GraphicsCommand
}

// No images. Only the data in the commands is read, never files or shared
// memory objects, see Handle()
func NewImages() *Images {
	ans := &Images{
		gm: new_graphics_manager(nil), ids: map[uint64]uint32{}, next_id: math.MaxUint32,
		loads: map[uint64]image_load{}, keys: map[image_load]uint64{}}
	ans.gm.on_put = func(img *graphics_image, ref *image_ref, g *GraphicsCommand) {
		c := *g
		c.Id, c.Image_number = ans.id_of(img), 0
		c.X_offset, c.Y_offset, c.Width, c.Height = uint32(ref.src_x), uint32(ref.src_y), uint32(ref.src_width), uint32(ref.src_height)
		l := image_load{img.internal_id, img.root_frame.id}
		key, ok := ans.keys[l]
		if !ok {
			ans.last_key++
			key = ans.last_key
			ans.keys[l], ans.loads[key] = key, l
		}
		ans.placed = PlacedImage{Image: key, Cmd: c}
	}
	return ans
}

// Handle the command, as the terminal would. Returns the image the command
// placed, if any, either by putting it or by transmitting it with a=T.
func (self *Images) Handle(cmd *GraphicsCommand, payload []byte) (ans PlacedImage, placed bool) {
	if cmd.Transmission_type != 0 && cmd.Transmission_type != 'd' {
		// the output can be from anywhere, so it must not read, or delete,
		// files and shared memory objects, see load_image_data_from_file()
		return
	}
	// where the images are placed does not matter
	var c Cursor
	self.placed = PlacedImage{}
	self.gm.handle_command(cmd, payload, &c, cell_pixel_size{width: 1, height: 1})
	return self.placed, self.placed.Image != 0
}

// The id of the image on the terminal. Images that have no id are given ids
// counting down from the largest one that no image has, as the ids of clients
// are usually small numbers, so that they rarely replace other images.
func (self *Images) id_of(img *graphics_image) uint32 {
	if img.client_id != 0 {
		return img.client_id
	}
	if id, ok := self.ids[img.internal_id]; ok {
		return id
	}
	id := self.next_id
	for ; id == 0 || self.gm.img_by_client_id(id) != nil; id-- {
	}
	self.ids[img.internal_id], self.next_id = id, id-1
	return id
}

// The pixels of the frame of the image that is shown, in the format of the
// graphics protocol they are in, and its size. ok is false if the image no
// longer exists, as a command deleted or replaced it, or the terminal would
// have removed it to keep within its storage limit.
func (self *Images) Pixels(image uint64) (data []byte, format, width, height uint32, ok bool) {
	l := self.loads[image]
	img := self.gm.img_by_internal_id(l.image)
	if img == nil || !img.root_frame_data_loaded || img.root_frame.id != l.root_frame {
		if img == nil {
			delete(self.ids, l.image)
		}
		delete(self.loads, image)
		delete(self.keys, l)
		return
	}
	f := img.frame_for_number(img.current_frame_index + 1)
	if f == nil {
		return
	}
	if data, format = self.gm.frame_pixels(img, f); data == nil {
		return
	}
	return data, format, img.width, img.height, true
}
