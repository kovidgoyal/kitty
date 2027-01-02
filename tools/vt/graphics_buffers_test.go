// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"testing"
)

var _ = fmt.Print

// The memory of removed images is used for new ones, which must not change the data of anything that still exists
func TestImageBufferReuse(t *testing.T) {
	const width, height = 200, 100
	const size = 4 * width * height
	s, err := NewScreen(20, 5, 10)
	if err != nil {
		t.Fatal(err)
	}
	s.CellWidth, s.CellHeight = 10, 20
	shared := bytes.Repeat([]byte{0xaa}, size)
	s.ImageFilePolicy.ReadData = func(byte, string, uint32, uint32, uint64) ([]byte, bool, bool, bool) {
		return shared, true, true, false
	}
	p := new_test_parser(s)
	gm := s.grman
	if size < min_reusable_image_buffer {
		t.Fatal("The images are too small to be reused")
	}
	send := func(id int, fill byte) {
		data := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, size))
		control := fmt.Sprintf("a=t,q=2,f=32,i=%d,s=%d,v=%d,", id, width, height)
		for len(data) > 0 {
			n, more := min(4096, len(data)), 0
			if n < len(data) {
				more = 1
			}
			p.Parse(fmt.Appendf(nil, "\x1b_G%sm=%d;%s\x1b\\", control, more, data[:n]))
			data, control = data[n:], ""
		}
	}
	check := func(id uint32, fill byte) {
		t.Helper()
		img := gm.img_by_client_id(id)
		if img == nil {
			t.Fatalf("No image: %d", id)
		}
		data, found := gm.read_from_cache(image_and_frame{img.internal_id, img.root_frame.id})
		if !found || !bytes.Equal(data, bytes.Repeat([]byte{fill}, size)) {
			t.Fatalf("The data of image %d was changed", id)
		}
	}
	send(1, 1)
	p.Parse(fmt.Appendf(nil, "\x1b_Ga=t,q=2,t=f,f=32,i=2,s=%d,v=%d;%s\x1b\\", width, height, base64.StdEncoding.EncodeToString([]byte("/x"))))
	check(2, 0xaa)
	for i := range byte(8) {
		send(3, 10+i) // replaces the data of the previous one
		send(4, 50+i)
		check(1, 1)
		check(3, 10+i)
		check(4, 50+i)
		p.Parse([]byte("\x1b_Ga=d,d=I,i=4,q=2\x1b\\\x1b_Ga=d,d=I,i=2,q=2\x1b\\"))
	}
	if !bytes.Equal(shared, bytes.Repeat([]byte{0xaa}, size)) {
		t.Fatal("Data that is not owned by the screen was changed")
	}
	if gm.stored_size() != 2*size {
		t.Fatalf("Unexpected size: %d", gm.stored_size())
	}
}
