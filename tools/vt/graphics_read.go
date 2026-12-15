package vt

import (
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"
)

// Reading the data of images with a=r commands, which have a token the program was given as their payload. Matches
// the reading of image data in graphics.c

const (
	// The most bytes of a token with which images are read, matches MAX_IMAGE_READ_TOKEN_SIZE
	max_image_read_token_size = 64
	// The raw data in each chunk of the reply to a read command, matches READ_CHUNK_SIZE
	read_chunk_size = 3072
	// The most data sent in the reply to a read command, matches MAX_READ_DATA_SIZE
	max_read_data_size = 64 * 1024 * 1024
)

// Allows a=r commands that have token as their payload to read the data of the images, refuses them all when token is
// empty. Matches grman_set_read_token()
func (self *graphics_manager) set_read_token(token []byte) {
	self.read_token = append(self.read_token[:0], token...)
}

// Matches is_read_token()
func (self *graphics_manager) is_read_token(payload []byte) bool {
	return len(self.read_token) > 0 && subtle.ConstantTimeCompare(self.read_token, payload) == 1
}

// The pixels of the frame of the image, as composed with the frames it is
// based on, in the format of the graphics protocol they are in, RGB if they
// are all opaque, nil if they could not be read
func (self *graphics_manager) frame_pixels(img *graphics_image, f *graphics_frame) (data []byte, format uint32) {
	cfd := self.get_coalesced_frame_data(img, f)
	if cfd.buf == nil {
		return nil, 0
	}
	format = graphics_format_rgba
	switch {
	case img.indexed_px_sz != 0:
		format = uint32(img.indexed_px_sz) * 8
	case cfd.is_opaque:
		format = graphics_format_rgb
	}
	return cfd.buf[:int(img.width)*int(img.height)*int(format/8)], format
}

// The reply to an a=r command is the data of a frame of the image, in the same chunked escape codes clients transmit
// data with, which all have the id of the image. It is kept in read_reply for the caller to write. Returns the
// response for errors. Matches handle_read_command()
func (self *graphics_manager) handle_read_command(g *GraphicsCommand, payload []byte) string {
	if g.Id == 0 && g.Image_number == 0 {
		self.report_error("Read graphics command without image id or number")
		return ""
	}
	if !self.is_read_token(payload) {
		self.fail("EPERM", "Reading image data needs the read token")
		return self.finish_command_response(g, false)
	}
	var img *graphics_image
	if g.Id != 0 {
		img = self.img_by_client_id(g.Id)
	} else {
		img = self.img_by_client_number(g.Image_number)
	}
	if img == nil {
		self.fail("ENOENT", "Read command refers to non-existent image with id: %d and number: %d", g.Id, g.Image_number)
		return self.finish_command_response(g, false)
	}
	frame_number := g.frame_number()
	if frame_number == 0 {
		frame_number = img.current_frame_index + 1
	}
	var f *graphics_frame
	if img.root_frame_data_loaded {
		f = img.frame_for_number(frame_number)
	}
	if f == nil {
		self.fail("ENOENT", "No frame with number: %d found", frame_number)
		return self.finish_command_response(g, false)
	}
	data, format := self.frame_pixels(img, f)
	if data == nil {
		self.fail("ENODATA", "Failed to read the data of frame: %d", frame_number)
		return self.finish_command_response(g, false)
	}
	if len(data) > max_read_data_size {
		self.fail("EFBIG", "The data of the frame is too large to send: %d bytes", len(data))
		return self.finish_command_response(g, false)
	}
	ids := fmt.Sprintf("i=%d", img.client_id)
	if g.Image_number != 0 {
		ids += fmt.Sprintf(",I=%d", g.Image_number)
	}
	num_chunks := (len(data) + read_chunk_size - 1) / read_chunk_size
	var b strings.Builder
	b.Grow(num_chunks * (128 + base64.StdEncoding.EncodedLen(read_chunk_size)))
	for i := range num_chunks {
		chunk := data[i*read_chunk_size : min(len(data), (i+1)*read_chunk_size)]
		more := 0
		if i+1 < num_chunks {
			more = 1
		}
		if i == 0 {
			fmt.Fprintf(&b, "\x1b_G%s,r=%d,f=%d,s=%d,v=%d,m=%d;", ids, frame_number, format, img.width, img.height, more)
		} else {
			fmt.Fprintf(&b, "\x1b_G%s,m=%d;", ids, more)
		}
		b.WriteString(base64.StdEncoding.EncodeToString(chunk))
		b.WriteString("\x1b\\")
	}
	self.read_reply = b.String()
	return ""
}

// Allows the program to read the data of the images of the screen, with a=r commands that have token as their
// payload, and sends it the token. Matches grant_image_read_token() in screen.c
func (self *Screen) GrantImageReadToken(token []byte) error {
	if len(token) < 1 || len(token) > max_image_read_token_size {
		return fmt.Errorf("The image read token must have 1 to %d bytes", max_image_read_token_size)
	}
	self.main_grman.set_read_token(token)
	self.alt_grman.set_read_token(token)
	self.write_escape_code("\x1b_Ga=r;" + base64.StdEncoding.EncodeToString(token) + "\x1b\\")
	return nil
}
