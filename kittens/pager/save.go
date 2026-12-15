// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/kovidgoyal/kitty/tools/tui/graphics"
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

// A save that waits for the data of the images the terminal has
type pending_save struct {
	path string
	// The images whose data is waited for, by id, nil until the first chunk of it comes
	waiting map[uint32]*image_data
	// The escape codes that transmit the images whose data came
	images strings.Builder
	// The number of images whose data could not be read
	failed int
}

// The data of an image read from the terminal, and the command of the first
// chunk of it, which has its format and size
type image_data struct {
	first *graphics.GraphicsCommand
	data  []byte
}

// Save the input read to the file at path, which must not exist, with the
// data of the images the terminal has, if it gave the pager a token to read them
func (self *app) save(path string) error {
	if self.saving != nil {
		self.message = "Already saving to " + self.saving.path
		return nil
	}
	s := &pending_save{path: utils.Expanduser(path), waiting: map[uint32]*image_data{}}
	if self.image_read_token != nil {
		for _, id := range self.src.TerminalImages() {
			s.waiting[id] = nil
			gc := graphics.GraphicsCommand{}
			gc.SetAction(graphics.GRT_action_read).SetImageId(id)
			self.term.write(gc.AsAPC(self.image_read_token))
		}
	}
	self.saving = s
	return self.finish_save()
}

// The terminal replied to a graphics command, with the token to read the
// data of images with, or with the data of an image a save waits for, or
// with the error that stopped it reading it
func (self *app) on_graphics_reply(gc *graphics.GraphicsCommand) error {
	if gc.Action() == graphics.GRT_action_read {
		token, err := base64.StdEncoding.DecodeString(gc.ResponseMessage())
		if err == nil && len(token) > 0 {
			self.image_read_token = token
		}
		return nil
	}
	s := self.saving
	if s == nil {
		return nil
	}
	id := gc.ImageId()
	d, ok := s.waiting[id]
	if !ok {
		return nil
	}
	data, err := base64.StdEncoding.DecodeString(gc.ResponseMessage())
	if err != nil {
		// an error, such as ENOENT:message, in place of the data
		delete(s.waiting, id)
		s.failed++
		return self.finish_save()
	}
	if d == nil {
		// the first chunk, which has the format and size of the image
		d = &image_data{first: gc}
		s.waiting[id] = d
	}
	d.data = append(d.data, data...)
	if gc.More() == graphics.GRT_more_nomore {
		t := graphics.GraphicsCommand{}
		t.SetQuiet(graphics.GRT_quiet_silent).SetImageId(id).SetFormat(d.first.Format()).SetDataWidth(d.first.DataWidth()).SetDataHeight(d.first.DataHeight())
		s.images.WriteString(t.AsAPC(d.data))
		delete(s.waiting, id)
	}
	return self.finish_save()
}

// Write the file of the save, once it waits for the data of no image
func (self *app) finish_save() error {
	s := self.saving
	if len(s.waiting) > 0 {
		// drawn once, not for every chunk of data
		if m := "Saving to " + s.path; self.message != m {
			self.message = m
			return self.draw()
		}
		return nil
	}
	self.saving = nil
	switch err := self.write_saved(s); {
	case errors.Is(err, os.ErrExist):
		self.message = "Not saved, the file exists: " + s.path
	case err != nil:
		self.message = "Failed to save: " + err.Error()
	case s.failed > 0:
		self.message = fmt.Sprintf("Saved to %s, without the data of %d image(s) that could not be read", s.path, s.failed)
	default:
		self.message = "Saved to " + s.path
	}
	return self.draw()
}

// Write the images and the input read to the file
func (self *app) write_saved(s *pending_save) (err error) {
	f, err := os.OpenFile(s.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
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
