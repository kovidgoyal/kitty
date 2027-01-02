package vt

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// The graphics manager, a port of kitty/graphics.c without the parts that
// draw images, they are not needed outside a window: the textures, the render
// data and the smooth scroll regions. Images are stored in memory, where the C
// code stores them in its disk cache, and the time of last use of an image is
// a counter, not a clock, only the order matters.

// These match the constants of the same names in graphics.c
const (
	max_image_dimension           = 10000
	default_storage_limit         = 320 * 1024 * 1024
	max_image_filename_size       = 2048
	max_graphics_data_size        = 4 * 100000000
	default_frame_gap             = 40
	parent_depth_limit            = 8
	graphics_usage_hint_transient = 1
)

// The values of the f key of a graphics command, they match FORMATS in graphics.c
const (
	graphics_format_indexed       = 8
	graphics_format_indexed_alpha = 16
	graphics_format_rgb           = 24
	graphics_format_rgba          = 32
	graphics_format_png           = 100
)

// The values of the animation state of an image, they match AnimationState in graphics.h
type animation_state uint8

const (
	animation_stopped animation_state = iota
	animation_loading
	animation_running
)

// A frame of an image, matches Frame in graphics.h
type graphics_frame struct {
	gap, id, width, height, x, y, base_frame_id, bgcolor uint32
	is_opaque, is_4byte_aligned, alpha_blend, transient  bool
}

// The key of data in the cache of a manager, matches ImageAndFrame in graphics.h
type image_and_frame struct {
	image_id uint64
	frame_id uint32
}

// A placement of an image, matches ImageRef in graphics.h without the members for rendering
type image_ref struct {
	src_width, src_height, src_x, src_y                                                      float32
	cell_x_offset, cell_y_offset, num_cols, num_rows, effective_num_rows, effective_num_cols uint32
	z_index                                                                                  int32
	start_row, start_column                                                                  int32
	// The number of columns the image was moved left by, to be in view after the screen became narrower, see
	// keep_images_in_view()
	moved_left_by int32
	// Set by resize() for keep_images_in_view()
	keep_in_view bool
	// The size of a cell when the image was placed and the offsets in a cell of that size. When the cell size
	// changes the image is scaled so that it is in the same cells, see rescale()
	placed struct {
		cell               cell_pixel_size
		x_offset, y_offset uint32
	}
	// The size to draw the image at relative to its size in pixels, when neither num_cols nor num_rows is set
	scale     float32
	client_id uint32
	src_rect  image_rect
	// The centers of the outermost pixels of the source rectangle the client asked for, see ImageRef in graphics.h
	sample_rect   image_rect
	sampling_mode uint8
	// The internal id of the virtual ref a cell image was created from, which is a cell image if this is not zero
	virtual_ref_id uint64
	// Virtual refs are not displayed but are prototypes for the refs placed using Unicode placeholders
	is_virtual_ref bool
	parent         struct {
		img, ref uint64
		offset   struct{ x, y int32 }
	}
	internal_id uint64
	// The id of the smooth scroll region the image moves with, zero if none
	smooth_scroll_region uint32
}

// The values of the k key, matches SamplingMode
const (
	sampling_linear uint32 = iota
	sampling_linear_clamped
	sampling_nearest
)

type image_rect struct {
	left, top, right, bottom float32
}

// An image, matches Image in graphics.h without the members for rendering
type graphics_image struct {
	client_id, client_number, width, height uint32
	internal_id                             uint64
	// Zero for normal images, otherwise the number of bytes per pixel of an
	// indexed color image. Such images cannot have more than one frame.
	indexed_px_sz                                             uint8
	root_frame_data_loaded                                    bool
	ref_id_counter                                            uint64
	root_frame                                                graphics_frame
	extra_frames                                              []graphics_frame
	current_frame_index, frame_id_counter, displayed_frame_id uint32
	animation_duration                                        uint64
	atime                                                     uint64
	used_storage                                              uint64
	is_drawn                                                  bool
	animation_state                                           animation_state
	max_loops, current_loop                                   uint32
	// The placements of the image, in the order they were made
	refs []*image_ref
	// The id with which the scrollback pager refers to an image the client
	// gave no id, see assign_pager_ids(), zero until it is given one
	pager_id uint32
	// With which private commands refer to the image, zero for none
	handle uint64
}

// The data being loaded by a command, perhaps in several chunks, matches LoadData in graphics.h
type graphics_load_data struct {
	// The data received so far, and the most that is accepted. That is the size of the data of
	// the image, with a little more for the header of compressed data.
	buf          []byte
	buf_capacity uint64
	// The last buffer allocated for directly transmitted data. Only these are used again, see image_buffers, as they are
	// known to have no other users, unlike the data that comes from ImageFilePolicy.ReadData.
	own_buf []byte
	// The data of the image once it has been processed, which is the start of buf
	data []byte
	// What data was decoded from, when it was, see cached_image_data
	original                                                    []byte
	encoding                                                    image_encoding
	data_sz                                                     uint64
	is_4byte_aligned, is_opaque, loading_completed_successfully bool
	indexed_px_sz                                               uint8
	width, height                                               uint32
	start_command                                               GraphicsCommand
	loading_for                                                 image_and_frame
	// The id of a query, to reply to it when its last chunk arrives
	query_id uint32
}

// The images of a screen and their placements, matches GraphicsManager in graphics.h
type graphics_manager struct {
	// The most data of images to keep, the least recently used images are removed first
	storage_limit     uint64
	currently_loading graphics_load_data
	// That of private commands, so that they do not disturb the transmissions of programs
	private_loading graphics_load_data
	// The images whose data, or animation, commands have used, see TakeImageAccesses()
	accessed         []uint64
	image_id_counter uint64
	// The last id given to an image for the scrollback pager, see assign_pager_ids()
	pager_id_counter uint64
	used_storage     uint64
	images           []*graphics_image
	// Index of the images that have a client id, which no two of them share. Only set_client_id() and
	// delete_image_at() change it, and only new_image() and delete_image_at() change images.
	images_by_client_id map[uint32]*graphics_image
	// The data of the frames of the images, in place of the disk cache of kitty
	cache map[image_and_frame]cached_image_data
	// When the data of the frames that could be compressed was added, see graphics_compress.go
	uncompressed map[image_and_frame]time.Time
	// The changes of frames, and when the images whose frames are to be compared
	// last changed, see graphics_changes.go
	changes        map[image_and_frame]*frame_change
	changed_images map[uint64]time.Time
	// Counts the data stored in the cache, see cached_image_data.version
	version_counter uint64
	cache_size      uint64
	// The code and message of the error of the command being handled, empty if there is none
	command_response string
	// Counts the use of images
	clock uint64
	// Whether the command being handled changed something shown on the screen, matches the is_dirty argument in C
	is_dirty bool
	// The policy for reading files, owned by the Screen
	policy *ImageFilePolicy
	// Limits the failures to load with the unverified media, the two managers of a Screen share one
	unverified_limit *unverified_media_limit
	// The last command was refused because of ImageFilePolicy.RequireVerified, and read only a part of a file
	unverified_refused, partial_read bool
	// The token a=r commands must have to read the data of images, see set_read_token()
	read_token []byte
	// The escape codes of the reply to the last command, when it read image data, see handle_read_command()
	read_reply string
	// Called when a put command placed the image, see Images
	on_put func(img *graphics_image, ref *image_ref, g *GraphicsCommand)
}

// A graphics manager that asks policy which files it may read
func new_graphics_manager(policy *ImageFilePolicy) *graphics_manager {
	return &graphics_manager{storage_limit: default_storage_limit, cache: make(map[image_and_frame]cached_image_data), uncompressed: make(map[image_and_frame]time.Time), changes: make(map[image_and_frame]*frame_change), changed_images: make(map[uint64]time.Time), images_by_client_id: make(map[uint32]*graphics_image), policy: policy, unverified_limit: &unverified_media_limit{}}
}

// The images the manager has
func (self *graphics_manager) image_count() int { return len(self.images) }

// The number of bytes of data the manager has stored for its images, the value of grman.disk_cache.total_size in the shared tests
func (self *graphics_manager) stored_size() uint64 { return self.cache_size }

// The next value of the counter, which is never zero. Matches next_id()
func (self *graphics_manager) next_id(counter *uint64) uint64 {
	*counter++
	if *counter == 0 {
		*counter++
	}
	return *counter
}

// Advance and return the clock that orders the use of images, which C does with monotonic() and the atime of images
func (self *graphics_manager) tick() uint64 {
	self.clock++
	return self.clock
}

// The image with the internal id, or nil. Matches img_by_internal_id()
func (self *graphics_manager) img_by_internal_id(id uint64) *graphics_image {
	for _, img := range self.images {
		if img.internal_id == id {
			return img
		}
	}
	return nil
}

// Matches img_by_client_id()
func (self *graphics_manager) img_by_client_id(id uint32) *graphics_image {
	return self.images_by_client_id[id]
}

// Give an image that has no client id one, which no other image may have. Matches set_client_id()
func (self *graphics_manager) set_client_id(img *graphics_image, id uint32) {
	img.client_id = id
	if id != 0 {
		self.images_by_client_id[id] = img
	}
}

// The newest image with the number. Matches img_by_client_number()
func (self *graphics_manager) img_by_client_number(number uint32) *graphics_image {
	var ans *graphics_image
	for _, img := range self.images {
		if img.client_number == number && (ans == nil || img.internal_id > ans.internal_id) {
			ans = img
		}
	}
	return ans
}

// The ref of the image with the internal id, or nil. Matches ref_by_internal_id()
func (img *graphics_image) ref_by_internal_id(id uint64) *image_ref {
	for _, r := range img.refs {
		if r.internal_id == id {
			return r
		}
	}
	return nil
}

// The ref of the image with the client id of the placement, or nil. Matches ref_by_client_id()
func (img *graphics_image) ref_by_client_id(id uint32) *image_ref {
	for _, r := range img.refs {
		if r.client_id == id {
			return r
		}
	}
	return nil
}

// The lowest id that no image has. Matches get_free_client_id()
func (self *graphics_manager) get_free_client_id() uint32 {
	ids := make([]uint32, 0, len(self.images))
	for _, img := range self.images {
		if img.client_id != 0 {
			ids = append(ids, img.client_id)
		}
	}
	slices.Sort(ids)
	var prev uint32
	ans := uint32(1)
	for _, id := range ids {
		if id == prev {
			continue
		}
		prev = id
		if id != ans {
			break
		}
		ans = id + 1
	}
	return ans
}

// Make a new image that has no data and add it to the manager. Matches find_or_create_image() for an image that does not exist
func (self *graphics_manager) new_image() *graphics_image {
	img := &graphics_image{internal_id: self.next_id(&self.image_id_counter)}
	self.images = append(self.images, img)
	return img
}

// Free the data of the frames of the image and its placements, matches free_image_resources()
func (self *graphics_manager) free_image_resources(img *graphics_image) {
	self.remove_from_cache(image_and_frame{img.internal_id, img.root_frame.id})
	for _, f := range img.extra_frames {
		self.remove_from_cache(image_and_frame{img.internal_id, f.id})
	}
	img.extra_frames = nil
	img.refs = nil
	if img.used_storage <= self.used_storage {
		self.used_storage -= img.used_storage
	} else {
		self.used_storage = 0
	}
}

// Matches remove_image()
func (self *graphics_manager) remove_image(img *graphics_image) {
	if i := slices.Index(self.images, img); i >= 0 {
		self.delete_image_at(i)
	}
}

// Free the image at index i of images and remove it. Matches remove_image_itr()
func (self *graphics_manager) delete_image_at(i int) {
	img := self.images[i]
	delete(self.images_by_client_id, img.client_id) // zero is never a key
	self.free_image_resources(img)
	delete(self.changed_images, img.internal_id) // there is nothing left to compare
	self.images = slices.Delete(self.images, i, i+1)
}

// Remove the images the predicate is true for, except the one with the internal id skip. Matches remove_images()
func (self *graphics_manager) remove_images(predicate func(*graphics_image) bool, skip_image_internal_id uint64) {
	for _, img := range slices.Clone(self.images) {
		if img.internal_id != skip_image_internal_id && predicate(img) {
			self.remove_image(img)
		}
	}
}

// Remove the ref from the image. Matches remove_ref()
func (img *graphics_image) remove_ref(ref *image_ref) {
	if i := slices.Index(img.refs, ref); i >= 0 {
		img.refs = slices.Delete(img.refs, i, i+1)
	}
}

// Matches trim_predicate()
func trim_predicate(img *graphics_image) bool {
	return !img.root_frame_data_loaded || len(img.refs) == 0
}

// Matches add_trim_predicate()
func add_trim_predicate(img *graphics_image) bool {
	return !img.root_frame_data_loaded || (img.client_id == 0 && len(img.refs) == 0)
}

// Matches apply_storage_quota()
func (self *graphics_manager) apply_storage_quota(storage_limit, currently_added_image_internal_id uint64) {
	// First remove unreferenced images, even if they have an id
	self.remove_images(trim_predicate, currently_added_image_internal_id)
	if self.used_storage < storage_limit {
		return
	}
	sorted := slices.Clone(self.images)
	// Transient images first, then the least recently used
	slices.SortStableFunc(sorted, func(a, b *graphics_image) int {
		if a.root_frame.transient != b.root_frame.transient {
			if a.root_frame.transient {
				return -1
			}
			return 1
		}
		switch {
		case a.atime < b.atime:
			return -1
		case a.atime > b.atime:
			return 1
		}
		return 0
	})
	for _, img := range sorted {
		if self.used_storage <= storage_limit {
			break
		}
		self.remove_image(img)
	}
	if len(self.images) == 0 {
		self.used_storage = 0 // sanity check
	}
}

// Log an error in a command that is not reported to the program, matches REPORT_ERROR in graphics.c
func (self *graphics_manager) report_error(format string, args ...any) {
	self.policy.log_error(format, args...)
}

// Set the error to report for the command being handled, matches set_command_failed_response()
func (self *graphics_manager) fail(code, format string, args ...any) {
	self.command_response = code + ":" + fmt.Sprintf(format, args...)
}

// The response to the command g, with the id and number of its image. An empty string if there is none.
// Matches finish_command_response_with_keys()
func (self *graphics_manager) finish_command_response_with_keys(g *GraphicsCommand, data_loaded bool, extra_keys string) string {
	is_ok_response := self.command_response == ""
	if g.Quiet != 0 {
		if is_ok_response || g.Quiet > 1 {
			return ""
		}
	}
	if g.Id == 0 && g.Image_number == 0 {
		return ""
	}
	response := self.command_response
	if is_ok_response {
		if !data_loaded {
			return ""
		}
		response = "OK"
	}
	var b strings.Builder
	b.WriteString("G")
	if g.Id != 0 {
		fmt.Fprintf(&b, "i=%d", g.Id)
	}
	if g.Image_number != 0 {
		fmt.Fprintf(&b, ",I=%d", g.Image_number)
	}
	if g.Placement_id != 0 {
		fmt.Fprintf(&b, ",p=%d", g.Placement_id)
	}
	if g.Num_lines != 0 && (g.Action == 'f' || g.Action == 'a') {
		fmt.Fprintf(&b, ",r=%d", g.Num_lines)
	}
	if is_ok_response {
		b.WriteString(extra_keys)
	}
	b.WriteString(";" + response)
	return b.String()
}

// The response to the command g, see finish_command_response_with_keys(). Matches finish_command_response()
func (self *graphics_manager) finish_command_response(g *GraphicsCommand, data_loaded bool) string {
	return self.finish_command_response_with_keys(g, data_loaded, "")
}

// The keys of a response to a query that are written as ,key=value for the values that are set
type query_keys struct{ strings.Builder }

// Append the formatted text
func (b *query_keys) printf(format string, args ...any) { b.WriteString(fmt.Sprintf(format, args...)) }

// Append the key and the character value if it is not zero
func (b *query_keys) flag(key, v byte) {
	if v != 0 {
		b.printf(",%c=%c", key, v)
	}
}

// Append the key and the value if it is not zero
func (b *query_keys) uint(key byte, v uint32) {
	if v != 0 {
		b.printf(",%c=%d", key, v)
	}
}

// Append the key and the signed value if it is not zero
func (b *query_keys) int(key byte, v int32) {
	if v != 0 {
		b.printf(",%c=%d", key, v)
	}
}

// Only the value 1 is valid for these keys
func (b *query_keys) one(key byte, v uint32) {
	if v == 1 {
		b.printf(",%c=1", key)
	}
}

// The keys of a put command, which the p and T actions of supported_keys_for_query() in graphics.c share
func (b *query_keys) put(g *GraphicsCommand) {
	b.uint('p', g.Placement_id)
	b.uint('x', g.X_offset)
	b.uint('y', g.Y_offset)
	b.uint('w', g.Width)
	b.uint('h', g.Height)
	b.uint('X', g.Cell_x_offset)
	b.uint('Y', g.Cell_y_offset)
	b.uint('c', g.Num_cells)
	b.uint('r', g.Num_lines)
	b.one('C', g.Cursor_movement)
	b.one('U', g.Unicode_placement)
	if g.Sampling_mode <= sampling_nearest {
		b.uint('k', g.Sampling_mode)
	}
	b.int('z', g.Z_index)
	b.uint('P', g.Parent_id)
	b.uint('Q', g.Parent_placement_id)
	b.int('H', g.Offset_from_parent_x)
	b.int('V', g.Offset_from_parent_y)
}

// The keys of the command g, of a query with e=, that are supported for its action, to tell the client what is.
// Matches supported_keys_for_query()
func supported_keys_for_query(g *GraphicsCommand, requires_verified bool) string {
	action := g.Report_supported
	if action == 0 || !strings.ContainsRune("tTqpdfacr", rune(action)) {
		return ""
	}
	var b query_keys
	b.printf(",e=%c", action)
	switch action {
	case 't', 'T', 'q', 'f':
		if !requires_verified || unverified_medium(g) == 0 {
			b.flag('t', g.Transmission_type)
		}
		b.flag('o', g.Compressed)
		f := g.Format
		if f == graphics_format_rgb || f == graphics_format_rgba || f == graphics_format_png || (action != 'f' && (f == graphics_format_indexed || f == graphics_format_indexed_alpha)) {
			b.printf(",f=%d", f)
		}
		if g.Data_width <= max_image_dimension {
			b.uint('s', g.Data_width)
		}
		if g.Data_height <= max_image_dimension {
			b.uint('v', g.Data_height)
		}
		b.uint('S', g.Data_sz)
		b.uint('O', g.Data_offset)
		if g.Usage_hints != 0 && g.Usage_hints&^graphics_usage_hint_transient == 0 {
			b.printf(",N=%d", g.Usage_hints)
		}
		if action == 'f' {
			b.uint('x', g.X_offset)
			b.uint('y', g.Y_offset)
			b.uint('c', g.other_frame_number())
			b.uint('r', g.frame_number())
			b.int('z', g.gap())
			b.one('X', g.blend_mode())
			b.uint('Y', g.bgcolor())
		}
		if action == 'T' {
			b.put(g)
		}
	case 'p':
		b.put(g)
	case 'd':
		b.flag('d', g.Delete_action)
		b.uint('p', g.Placement_id)
		b.uint('x', g.X_offset)
		b.uint('y', g.Y_offset)
		b.int('z', g.Z_index)
	case 'a':
		if g.animation_state() <= 3 {
			b.uint('s', g.animation_state())
		}
		b.uint('v', g.loop_count())
		b.uint('r', g.frame_number())
		b.uint('c', g.other_frame_number())
		b.int('z', g.gap())
	case 'c':
		b.uint('r', g.frame_number())
		b.uint('c', g.other_frame_number())
		b.uint('x', g.X_offset)
		b.uint('y', g.Y_offset)
		b.uint('w', g.Width)
		b.uint('h', g.Height)
		b.uint('X', g.Cell_x_offset)
		b.uint('Y', g.Cell_y_offset)
		b.one('C', g.compose_mode())
	case 'r':
		b.uint('r', g.frame_number())
	}
	return b.String()
}

// The keys of the commands that have different meanings in different actions, in C they are unions of the members of the command

// The fields of the command under the names they have in the C union for the actions that reuse them
func (g *GraphicsCommand) compose_mode() uint32       { return g.Cursor_movement }
func (g *GraphicsCommand) blend_mode() uint32         { return g.Cell_x_offset }
func (g *GraphicsCommand) bgcolor() uint32            { return g.Cell_y_offset }
func (g *GraphicsCommand) animation_state() uint32    { return g.Data_width }
func (g *GraphicsCommand) loop_count() uint32         { return g.Data_height }
func (g *GraphicsCommand) frame_number() uint32       { return g.Num_lines }
func (g *GraphicsCommand) other_frame_number() uint32 { return g.Num_cells }
func (g *GraphicsCommand) gap() int32                 { return g.Z_index }
