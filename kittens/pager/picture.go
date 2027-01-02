// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"image"
	"image/gif"
	"io"
	"math"
	"os"
	"strings"
	"sync/atomic"

	"github.com/kovidgoyal/imaging"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/utils/images"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// Files that are raster images, such as PNG and JPEG, are shown as the image,
// rather than as the garbage their data is as text, if the terminal supports
// the graphics protocol. The source of such a document has the picture, and its
// text is only as many blank lines as the picture takes up rows, so that it is
// scrolled as text is, see View.layout_picture(). When lines are wrapped the
// picture is scaled down to fit in the window, otherwise it is shown at its full
// size. For those that are animations see animation.go, and for SVG images svg.go.

// The largest width and height of an image in the graphics protocol of kitty
const max_picture_dimension = 10000

// The most pixels an image can have to be shown, as a small file can have a
// huge number of them
const max_picture_pixels = max_picture_dimension * max_picture_dimension

// The id on the terminal of the picture at its full size, those of it at
// smaller sizes are after it, see picture.at_level()
const first_picture_id = 1

// The number of times a picture can be halved
const max_picture_levels = 15

// The image id of the query for support of the graphics protocol
const graphics_query_id = zstd_query_id + graphics.NumOfZstdQueries

// The first image id of the queries for support of shared memory and temporary files
const media_query_id = graphics_query_id + 1

// The key of the picture at the level, in place of those of vt.Images, which count up from one
func picture_key(level int) uint64 { return math.MaxUint64 - uint64(level) }

// The pixels of an image as they are transmitted to the terminal
type picture_pixels struct {
	data          []byte
	format        uint32
	width, height int
}

// An image shown instead of text
type picture struct {
	// The name of its format, such as PNG
	format        string
	width, height int
	// The data of its file, for saving it
	file   []byte
	img    image.Image
	opaque bool
	// Whether it can have more than one frame, and the frames, if they were
	// decoded with the first, until they are used, see decode_animation()
	animated bool
	frames   atomic.Pointer[imaging.Image]
	// The pixels at the levels used so far, see at_level()
	levels [max_picture_levels]*picture_pixels
}

// Only the first frame, so that it is shown without waiting for all the frames to be decoded
func decode_gif(data []byte, size image.Rectangle) (image.Image, error) {
	frame, err := gif.Decode(bytes.NewReader(data))
	if err != nil || frame.Bounds() == size {
		return frame, err
	}
	// the frame can be smaller than the image
	return imaging.Paste(imaging.New(size.Dx(), size.Dy(), image.Transparent), frame, frame.Bounds().Min), nil
}

// Decode all the frames in the data. A limit on the number of pixels also
// disables the use of ImageMagick.
func decode_all_frames(data []byte) (*imaging.Image, error) {
	ans, _, err := imaging.DecodeAll(bytes.NewReader(data), imaging.Backends(imaging.GO_IMAGE), imaging.MaxPixels(max_animation_pixels))
	if err == nil && (ans == nil || len(ans.Frames) == 0) {
		err = fmt.Errorf("it has no image data")
	}
	return ans, err
}

// The frames of an animation, which are not kept, as they can be a lot of data
func (self *picture) decode_animation() (*imaging.Image, error) {
	if ans := self.frames.Swap(nil); ans != nil {
		return ans, nil
	}
	return decode_all_frames(self.file)
}

// Decode the image in data. Only the decoders built into the pager are used,
// never other programs.
func decode_picture(data []byte) (*picture, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width < 1 || cfg.Height < 1 {
		return nil, fmt.Errorf("it is empty")
	}
	if cfg.Width > max_picture_pixels/cfg.Height {
		return nil, fmt.Errorf("it is too large: %dx%d", cfg.Width, cfg.Height)
	}
	ans := &picture{format: strings.ToUpper(format), file: data}
	if format == "gif" {
		ans.img, err = decode_gif(data, image.Rect(0, 0, cfg.Width, cfg.Height))
		ans.animated = true
	} else {
		var frames *imaging.Image
		if frames, err = decode_all_frames(data); err == nil {
			ans.img = frames.SingleFrame()
			if len(frames.Frames) > 1 {
				ans.animated = true
				ans.frames.Store(frames)
				// the still image of some animations is not one of their frames
				for canvas := range composed_frames(frames, frames.Bounds().Dx(), frames.Bounds().Dy()) {
					ans.img = canvas
					break
				}
			}
		}
	}
	if err != nil {
		return nil, err
	}
	// its orientation can swap its width and height
	ans.width, ans.height = ans.img.Bounds().Dx(), ans.img.Bounds().Dy()
	// the other frames of an animation can be transparent
	ans.opaque = !ans.animated && imaging.IsOpaque(ans.img)
	return ans, nil
}

// Decode the image in data, or render it if it is an SVG image
func load_picture(data []byte, handling file_handling) (ans *picture, err error) {
	defer func() {
		if r := recover(); r != nil {
			// the decoders are given data that can be anything
			ans, err = nil, fmt.Errorf("it is corrupt: %v", r)
		}
	}()
	if is_svg(data) {
		return render_svg(data, handling.rsvg_convert)
	}
	return decode_picture(data)
}

// Read what is not read yet of f, which is a picture, see file_kind.go
func read_picture(f *os.File, handling file_handling) (*picture, error) {
	r := unread_part(f)
	if r == nil {
		return nil, fmt.Errorf("it is not a regular file")
	}
	if r.Size() > max_stream_picture_size {
		return nil, fmt.Errorf("it is larger than %d MiB", max_stream_picture_size>>20)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return load_picture(data, handling)
}

// The size of the picture halved level times
func (self *picture) size_at_level(level int) (width, height int) {
	return max(1, self.width>>level), max(1, self.height>>level)
}

// The level to draw the picture with at the width and height, in pixels: the
// smallest that is at least that large. The terminal scales images without
// filtering them, which looks bad when they are made smaller than half their
// size, and most of the pixels need not be sent to it.
func (self *picture) level_for(width, height float64) (level int) {
	fits := func(level int) bool {
		w, h := self.size_at_level(level)
		return w <= max_picture_dimension && h <= max_picture_dimension
	}
	for level+1 < max_picture_levels {
		if w, h := self.size_at_level(level + 1); fits(level) && (float64(w) < width || float64(h) < height) {
			break
		}
		level++
	}
	return
}

// The pixels of the picture halved level times
func (self *picture) at_level(level int) *picture_pixels {
	if ans := self.levels[level]; ans != nil {
		return ans
	}
	w, h := self.size_at_level(level)
	frame := images.ImageFrame{Img: self.img, Is_opaque: self.opaque}
	if level > 0 {
		frame.Img = imaging.ResizeWithOpacity(self.img, w, h, imaging.Box, self.opaque)
	}
	channels, _, _, data := frame.Data()
	ans := &picture_pixels{data: data, format: uint32(8 * channels), width: w, height: h}
	self.levels[level] = ans
	return ans
}

func (self *picture) String() string {
	return fmt.Sprintf("%s %dx%d", self.format, self.width, self.height)
}

// How the picture is shown in a view, see View.layout_picture()
type picture_layout struct {
	// What the layout is for
	columns, height         uint
	cell_width, cell_height int
	wrap                    bool
	// Where the picture is, at the first cell of the text, and the size of it in cells
	placement  placement
	rows, cols int
}

// The layout of the picture in a window of the size of l: scaled down to fit
// in it if l.wrap is set, otherwise at its full size
func (self *picture) layout(l picture_layout) picture_layout {
	box_width, box_height := int(l.columns)*l.cell_width, int(l.height)*l.cell_height
	w, h := float64(self.width), float64(self.height)
	g := vt.GraphicsCommand{Action: 'p'}
	if l.wrap && (self.width > box_width || self.height > box_height) {
		// the terminal keeps the aspect ratio when only one of these is set
		if scale := float64(box_width) / w; h*scale <= float64(box_height) {
			g.Num_cells = uint32(l.columns)
			w, h = float64(box_width), h*scale
		} else {
			g.Num_lines = uint32(l.height)
			w, h = w*float64(box_height)/h, float64(box_height)
		}
	}
	level := self.level_for(w, h)
	lw, lh := self.size_at_level(level)
	g.Id, g.Width, g.Height = uint32(first_picture_id+level), uint32(lw), uint32(lh)
	l.placement = placement{n: 1 + level, image: picture_key(level), g: g}
	l.rows, l.cols = l.placement.extent(l.cell_width, l.cell_height)
	return l
}

// Show the picture instead of text
func (self *Source) SetPicture(p *picture) {
	self.lock.Lock()
	defer self.lock.Unlock()
	self.picture = p
}

// The picture shown instead of text, nil if there is none
func (self *Source) Picture() *picture {
	self.lock.Lock()
	defer self.lock.Unlock()
	return self.picture
}

// Make the text of the source this many blank lines, for the picture to be over
func (self *Source) set_picture_rows(rows int) {
	self.lock.Lock()
	defer self.lock.Unlock()
	// unlike clearing it, this keeps the position of the view and the images on the terminal
	self.truncate(0)
	self.feed(bytes.Repeat([]byte{'\n'}, rows))
}

// Lay out the picture of the source, if it has one, for the size of the view
// and whether lines are wrapped, returning whether that changed the source
func (self *View) layout_picture() bool {
	p := self.src.Picture()
	if p == nil || self.cell_width <= 0 || self.cell_height <= 0 || self.height == 0 {
		return false
	}
	l := picture_layout{columns: self.columns, height: self.height, cell_width: self.cell_width, cell_height: self.cell_height, wrap: self.wrap}
	old := self.picture
	if old != nil {
		l.placement, l.rows, l.cols = old.placement, old.rows, old.cols
		if l == *old {
			return false
		}
	}
	l = p.layout(l)
	self.picture = &l
	self.x = max(0, min(self.x, l.cols-int(self.columns)))
	if old != nil && old.rows == l.rows {
		return false
	}
	self.src.set_picture_rows(l.rows)
	return true
}

// The picture as it is shown in the view
func (self *View) picture_shown() []shown_image {
	x := 0
	if !self.wrap {
		x = -self.x
	}
	// every line is a single row
	if s, ok := self.picture.placement.shown(x, -self.line, int(self.columns), int(self.height), self.cell_width, self.cell_height); ok {
		return []shown_image{s}
	}
	return nil
}

// Read the input of the document as a picture, called by the goroutine
// reading it, with f, which is not read if false is returned, as it is then to
// be shown as its fallback_kind
func (self *app) read_picture_input(f *os.File, d *document, opts input_options) bool {
	// the terminal tells whether it can show it
	<-self.graphics_known
	if !self.graphics_supported {
		return false
	}
	var p *picture
	var err error
	d.reading_picture.Store(true)
	if opts.ahead == nil {
		p, err = read_picture(f, opts.handling)
	} else {
		p, err = opts.ahead.read_picture(f, opts.handling)
	}
	d.reading_picture.Store(false)
	if err != nil {
		err = fmt.Errorf("Could not show the image: %w", err)
		d.background_error.Store(&err)
		return false
	}
	d.src.SetPicture(p)
	return true
}

// Called when the terminal replied to all the queries sent at the start
func (self *app) on_graphics_known() {
	if !self.graphics_replied {
		self.graphics_replied = true
		close(self.graphics_known)
	}
}

// Write the query for support of the graphics protocol
func write_graphics_query(w io.StringWriter) error {
	gc := graphics.GraphicsCommand{}
	gc.SetAction(graphics.GRT_action_query).SetImageId(graphics_query_id).SetFormat(graphics.GRT_format_rgb).SetDataWidth(1).SetDataHeight(1)
	return gc.WriteWithPayloadTo(w, []byte{0, 0, 0})
}

// Write the picture to w, a terminal, at the size it was last shown, see --dump-on-exit
func (self *app) dump_picture(p *picture, w io.Writer) error {
	l := self.view.picture
	if l == nil {
		// it was never shown
		return nil
	}
	px := p.at_level(int(l.placement.g.Id) - first_picture_id)
	gc := graphics.GraphicsCommand{UseZstd: self.images.use_zstd}
	gc.SetAction(graphics.GRT_action_transmit_and_display).SetQuiet(graphics.GRT_quiet_silent).SetFormat(pixel_formats[px.format]).SetDataWidth(
		uint64(px.width)).SetDataHeight(uint64(px.height)).SetColumns(uint64(l.placement.g.Num_cells)).SetRows(uint64(l.placement.g.Num_lines))
	_, err := io.WriteString(w, gc.AsAPC(px.data)+"\n")
	return err
}
