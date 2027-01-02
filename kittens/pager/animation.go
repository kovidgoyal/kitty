// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"iter"
	"math"
	"time"

	"github.com/kovidgoyal/imaging"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
)

var _ = fmt.Print

// Pictures that are animations, see picture.go. The first frame is shown as
// any picture is, then the others are added to the image on the terminal, which
// plays them, starting while they are still being sent. A goroutine makes the
// frames, each only the part that changed since the one before, at the size
// the picture is transmitted at. They are sent as the terminal replies that
// it loaded those before, so that long animations do not use up shared memory,
// or keep the connection to the terminal busy. A terminal that does not support
// animation does not do that for the first one sent, so it gets no others.

// The most pixels all the frames of an animation can have together. Terminals
// do not store more, kitty stores 1.6GB of them.
const max_animation_pixels = 4 * max_picture_pixels

// The number of frames sent that the terminal has not replied to yet
const max_frames_in_flight = 4

// A frame of an animation as it is sent: the pixels of the part of it that
// changed from the one before, and how long it is shown for, in milliseconds
type animation_frame struct {
	// Counting from one, as in the graphics protocol
	number int
	rect   image.Rectangle
	data   []byte
	gap    int64
}

// The animation of a picture on the terminal
type animation struct {
	picture *picture
	// The id of its image on the terminal, which depends on its size
	id uint32
	// The frames from the goroutine making them, closed after the last, and
	// what stops it when closed
	frames chan animation_frame
	quit   chan struct{}
	// The number of frames sent, and that the terminal loaded, in addition to the first
	sent, loaded int
	// How long the first frame is shown for, in milliseconds
	first_gap int64
	// Whether there is nothing more to send, and whether quit was closed
	finished, stopped bool
}

// Stop making frames
func (self *animation) stop() {
	if !self.stopped {
		self.stopped = true
		close(self.quit)
	}
}

// Every frame that is shown, in full, and for how long. Frames that are not,
// which others are drawn over, are only used to make those.
func composed_frames(anim *imaging.Image, width, height int) iter.Seq2[*image.NRGBA, time.Duration] {
	return func(yield func(*image.NRGBA, time.Duration) bool) {
		// the frames others are drawn over, until the last that is
		last_use, canvases := map[uint]int{}, map[uint]*image.NRGBA{}
		for i, f := range anim.Frames {
			last_use[f.ComposeOnto] = i
		}
		for i, f := range anim.Frames {
			canvas := image.NewNRGBA(image.Rect(0, 0, width, height))
			if base := canvases[f.ComposeOnto]; base != nil {
				copy(canvas.Pix, base.Pix)
			}
			b := f.Image.Bounds()
			op := draw.Over
			if f.Replace {
				op = draw.Src
			}
			draw.Draw(canvas, b.Sub(b.Min).Add(f.TopLeft), f.Image, b.Min, op)
			if last_use[f.ComposeOnto] <= i {
				delete(canvases, f.ComposeOnto)
			}
			if number := uint(i + 1); last_use[number] > i {
				canvases[number] = canvas
			}
			if f.Delay > 0 && !yield(canvas, f.Delay) {
				return
			}
		}
	}
}

// The smallest rectangle that has all the pixels that differ, in RGBA data
// of images of the width, empty if there are none
func changed_part(a, b []byte, width int) (ans image.Rectangle) {
	stride := 4 * width
	for y := 0; (y+1)*stride <= len(a); y++ {
		ra, rb := a[y*stride:(y+1)*stride], b[y*stride:(y+1)*stride]
		if bytes.Equal(ra, rb) {
			continue
		}
		left, right := 0, width
		for bytes.Equal(ra[4*left:4*left+4], rb[4*left:4*left+4]) {
			left++
		}
		for bytes.Equal(ra[4*right-4:4*right], rb[4*right-4:4*right]) {
			right--
		}
		ans = ans.Union(image.Rect(left, y, right, y+1))
	}
	return
}

// The pixels of the part of RGBA data of an image of the width
func cut_out(data []byte, width int, r image.Rectangle) []byte {
	ans := make([]byte, 0, 4*r.Dx()*r.Dy())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		ans = append(ans, data[4*(y*width+r.Min.X):4*(y*width+r.Max.X)]...)
	}
	return ans
}

// The frames to send for the animation, of the picture halved level times,
// which is shown as the RGBA pixels shown. What the first of them has is what
// changed from that. Frames that are the same as the one before are not sent, it is
// shown for longer instead.
func (self *picture) animation_frames(anim *imaging.Image, level int, shown []byte) iter.Seq[animation_frame] {
	return func(yield func(animation_frame) bool) {
		w, h := self.size_at_level(level)
		// until it is known for how long it is shown
		var pending animation_frame
		for canvas, delay := range composed_frames(anim, self.width, self.height) {
			pixels := canvas.Pix
			if level > 0 {
				pixels = imaging.AsRGBAData8(imaging.ResizeWithOpacity(canvas, w, h, imaging.Box, false))
			}
			gap := max(1, delay.Milliseconds())
			changed := changed_part(shown, pixels, w)
			if pending.number > 0 && changed.Empty() {
				pending.gap += gap
				continue
			}
			if pending.number > 0 && !yield(pending) {
				return
			}
			pending = animation_frame{number: pending.number + 1, rect: changed, data: cut_out(pixels, w, changed), gap: gap}
			shown = pixels
		}
		if pending.number > 0 {
			yield(pending)
		}
	}
}

// Make the frames of the animation, called in a goroutine
func (self *animation) make_frames(level int, shown []byte, wakeup func()) {
	defer wakeup()
	defer close(self.frames)
	anim, err := self.picture.decode_animation()
	if err != nil {
		// the first frame, which could be decoded, stays shown
		return
	}
	for f := range self.picture.animation_frames(anim, level, shown) {
		select {
		case self.frames <- f:
			wakeup()
		case <-self.quit:
			return
		}
	}
}

// Start the animation of the picture shown, if it is one and the terminal
// has the picture, at the size shown, unless it was started already
func (self *app) start_animation() {
	p, l := self.src.Picture(), self.view.picture
	if p == nil || !p.animated || l == nil {
		return
	}
	im := &self.images
	id, image_key := l.placement.g.Id, l.placement.image
	if im.sent[id] != image_key {
		return
	}
	if old := im.animation; old != nil {
		if old.picture == p && old.id == id {
			return
		}
		// it is of another size of the picture, its frames take up a lot of the storage of the terminal
		old.stop()
		self.term.write(fmt.Sprintf("\x1b_Ga=d,d=I,q=2,i=%d\x1b\\", old.id))
		delete(im.sent, old.id)
	}
	shown, _, _, _, ok := self.src.ImagePixels(image_key)
	if !ok {
		return
	}
	a := &animation{picture: p, id: id, frames: make(chan animation_frame, 2), quit: make(chan struct{})}
	im.animation = a
	go a.make_frames(int(id)-first_picture_id, shown, func() { self.lp.WakeupMainThread() })
}

func (self *animation) control_command() *graphics.GraphicsCommand {
	gc := graphics.GraphicsCommand{}
	return gc.SetAction(graphics.GRT_action_animate).SetImageId(self.id).SetQuiet(graphics.GRT_quiet_silent)
}

// Send the frame to the terminal, which plays those it has once it has two
func (self *images_state) send_frame(f animation_frame, term terminal) {
	a := self.animation
	gap := int32(min(f.gap, math.MaxInt32))
	gc := graphics.GraphicsCommand{UseZstd: self.use_zstd}
	gc.SetAction(graphics.GRT_action_frame).SetImageId(a.id).SetFormat(graphics.GRT_format_rgba).SetTargetFrame(uint64(f.number)).SetBlendMode(
		graphics.Overwrite).SetLeftEdge(uint64(f.rect.Min.X)).SetTopEdge(uint64(f.rect.Min.Y)).SetDataWidth(uint64(f.rect.Dx())).SetDataHeight(uint64(f.rect.Dy()))
	if f.number == 1 {
		a.first_gap = int64(gap)
		if !f.rect.Empty() {
			// the image the terminal has is changed
			gc.SetQuiet(graphics.GRT_quiet_silent)
			term.write(self.media.Transmit(gc, f.data))
		}
		return
	}
	// drawn over the frame before it, the terminal replies once it is loaded
	gc.SetOverlaidFrame(uint64(f.number - 1)).SetGap(gap)
	term.write(self.media.Transmit(gc, f.data))
	a.sent++
	if a.sent == 1 {
		// forever, as icat does
		term.write(a.control_command().SetTargetFrame(1).SetGap(int32(a.first_gap)).SetNumberOfLoops(1).AsAPC(nil))
		// wait for more frames at the last one, until they all are sent
		term.write(a.control_command().SetAnimationControl(2).AsAPC(nil))
	}
}

// Send the frames that are ready, if the terminal loaded enough of those sent before
func (self *images_state) send_frames(term terminal) {
	a := self.animation
	if a == nil {
		return
	}
	for !a.finished {
		if in_flight := a.sent - a.loaded; in_flight >= max_frames_in_flight || (a.loaded == 0 && in_flight > 0) {
			return
		}
		select {
		case f, more := <-a.frames:
			if more {
				self.send_frame(f, term)
			} else {
				self.finish_animation(term)
			}
		default:
			return
		}
	}
}

// All the frames were sent, or the terminal cannot load more, play those it has in a loop
func (self *images_state) finish_animation(term terminal) {
	a := self.animation
	a.finished = true
	if a.sent > 0 {
		term.write(a.control_command().SetAnimationControl(3).AsAPC(nil))
	}
}

// Handle the reply of the terminal to a frame, returns false if it is not one
func (self *images_state) on_frame_reply(gc *graphics.GraphicsCommand, term terminal) bool {
	a := self.animation
	if a == nil || gc.ImageId() != a.id || a.loaded >= a.sent {
		return false
	}
	// those of frames of another animation, from before this one, are ignored
	if r := gc.TargetFrame(); r == 0 || r == uint64(a.loaded+2) {
		if gc.ResponseMessage() == "OK" {
			a.loaded++
			self.send_frames(term)
		} else if !a.finished {
			// such as when it has no more room for them
			a.stop()
			self.finish_animation(term)
		}
	}
	return true
}

// Forget the animation, as its image is no longer on the terminal
func (self *images_state) stop_animation() {
	if a := self.animation; a != nil {
		a.stop()
		self.animation = nil
	}
}
