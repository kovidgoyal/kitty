// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// Saving the input read to a file. When the pager shows the scrollback, kitty
// copies the images of the window to the window of the pager, and the input
// has only their placements, see images.go. kitty gives the pager a token with
// which it reads the data of those images, see "Reading image data" in the
// docs of the graphics protocol. So the pager reads them, and writes them at
// the start of the file, so that the file shows them when it is written to a
// terminal, as the input does when the images are transmitted in it.

// How long a save waits for the terminal to send more of the data of an
// image, before saving without it
const image_read_timeout = 5 * time.Second

// A save that waits for the data of the images the terminal has. The images
// are read one at a time, as the data of all of them at once may not fit in
// the buffer of the data the terminal writes to the pager.
type pending_save struct {
	path string
	// The ids of the images to read after the one being read
	queue []uint32
	// The image being read, if any, its data, nil until the first chunk of
	// it comes, and the timer that gives up on it
	reading uint32
	data    *image_data
	timer   loop.IdType
	// The escape codes that transmit the images whose data came
	images strings.Builder
	// The number of images whose data could not be read
	failed int
	// Whether to quit when all is saved, as :wq does
	quit bool
}

// The data of an image read from the terminal, and the command of the first
// chunk of it, which has its format and size
type image_data struct {
	first *graphics.GraphicsCommand
	data  []byte
}

// Save the input read to the file at path, which must not exist, with the
// data of the images the terminal has, if it gave the pager a token to read them
func (self *app) save(path string) error { return self.save_then(path, false) }

// Save, see save(), then quit, if quit is set and all is saved
func (self *app) save_then(path string, quit bool) error {
	if self.is_disabled(feature_logfile) {
		return nil
	}
	if self.saving != nil {
		self.message = "Already saving to " + self.saving.path
		return nil
	}
	s := &pending_save{path: utils.Expanduser(path), quit: quit}
	if self.image_read_token != nil {
		s.queue = self.src.TerminalImages()
	} else {
		// the input places them, but their data cannot be read
		s.failed = len(self.src.TerminalImages())
	}
	self.saving = s
	return self.read_next_image()
}

// Ask the terminal for the data of the next image the save waits for, or
// write the file if it waits for none
func (self *app) read_next_image() error {
	s := self.saving
	if s.timer != 0 {
		self.timers.RemoveTimer(s.timer)
		s.timer = 0
	}
	s.reading, s.data = 0, nil
	if len(s.queue) == 0 {
		return self.finish_save()
	}
	s.reading, s.queue = s.queue[0], s.queue[1:]
	gc := graphics.GraphicsCommand{}
	gc.SetAction(graphics.GRT_action_read).SetImageId(s.reading)
	self.term.write(gc.AsAPC(self.image_read_token))
	if err := self.wait_for_image_data(); err != nil {
		return err
	}
	if m := "Saving to " + s.path; self.message != m {
		// drawn once, not for every image
		self.message = m
		return self.draw()
	}
	return nil
}

// Wait for more of the data of the image being read, until image_read_timeout
func (self *app) wait_for_image_data() (err error) {
	s := self.saving
	if s.timer != 0 {
		self.timers.RemoveTimer(s.timer)
	}
	id := s.reading
	s.timer, err = self.timers.AddTimer(image_read_timeout, false, func(loop.IdType) error {
		return self.image_read_timed_out(s, id)
	})
	return err
}

// The terminal sent no more of the data of the image for too long, so the save goes on without it
func (self *app) image_read_timed_out(s *pending_save, id uint32) error {
	if self.saving != s || s.reading != id {
		return nil
	}
	s.timer = 0
	s.failed++
	return self.read_next_image()
}

// The terminal replied to a graphics command, with the token to read the
// data of images with, or with the data of the image a save is reading, or
// with the error that stopped it reading it
func (self *app) on_graphics_reply(gc *graphics.GraphicsCommand) error {
	if !self.graphics_replied && gc.ImageId() == graphics_query_id {
		self.graphics_supported = gc.ResponseMessage() == "OK"
		return nil
	}
	if self.images.media.HandleResponse(gc) || self.images.on_frame_reply(gc, self.term) {
		return nil
	}
	if self.zstd.HandleResponse(gc) {
		// images sent before this were compressed with zlib
		self.images.use_zstd = self.zstd.Supported()
		self.scrollbar.use_zstd = self.zstd.Supported()
		return nil
	}
	if gc.Action() == graphics.GRT_action_read {
		token, err := base64.StdEncoding.DecodeString(gc.ResponseMessage())
		if err == nil && len(token) > 0 {
			self.image_read_token = token
		}
		return nil
	}
	s := self.saving
	if s == nil || s.reading == 0 || gc.ImageId() != s.reading {
		return nil
	}
	msg := gc.ResponseMessage()
	// errors are CODE:message, base64 encoded data has no colons
	data, err := base64.StdEncoding.DecodeString(msg)
	if err != nil || strings.Contains(msg, ":") {
		s.failed++
		return self.read_next_image()
	}
	if s.data == nil && (gc.DataWidth() == 0 || gc.DataHeight() == 0) {
		// not the first chunk, but one of a read of the image that timed out
		return nil
	}
	if s.data == nil {
		// the first chunk, which has the format and size of the image
		s.data = &image_data{first: gc}
	}
	s.data.data = append(s.data.data, data...)
	if gc.More() != graphics.GRT_more_nomore {
		return self.wait_for_image_data()
	}
	d := s.data
	t := graphics.GraphicsCommand{}
	t.SetQuiet(graphics.GRT_quiet_silent).SetImageId(s.reading).SetFormat(d.first.Format()).SetDataWidth(d.first.DataWidth()).SetDataHeight(d.first.DataHeight())
	s.images.WriteString(t.AsAPC(d.data))
	return self.read_next_image()
}

// Write the file of the save, once it waits for the data of no image
func (self *app) finish_save() error {
	s := self.saving
	self.saving = nil
	switch err := self.write_saved(s); {
	case errors.Is(err, os.ErrExist):
		self.message = "Not saved, the file exists: " + s.path
	case err != nil:
		self.message = "Failed to save: " + err.Error()
	case s.failed > 0:
		self.message = fmt.Sprintf("Saved to %s, without the data of %d image(s) that could not be read", s.path, s.failed)
	case s.quit:
		return self.quit()
	default:
		self.message = "Saved to " + s.path
	}
	return self.draw()
}

// Write the images and the input read to the file
func (self *app) write_saved(s *pending_save) (err error) {
	f, err := os.OpenFile(s.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	if _, err = f.WriteString(s.images.String()); err != nil {
		return err
	}
	if p := self.src.Picture(); p != nil {
		// the file it was read from
		_, err = f.Write(p.file)
		return err
	}
	if self.src.PrivateLinks() {
		_, err = self.src.WriteTo(f)
		return err
	}
	generation, size, _ := self.src.State()
	for offset := int64(0); offset < size; {
		data := self.src.DataAt(generation, offset, chunk_size)
		if data == nil {
			// the input started again
			break
		}
		if _, err = f.Write(data); err != nil {
			return err
		}
		offset += int64(len(data))
	}
	return nil
}
