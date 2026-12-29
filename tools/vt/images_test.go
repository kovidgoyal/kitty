package vt

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestImages(t *testing.T) {
	s := NewImages()
	var placed []PlacedImage
	send := func(cmd string, payload []byte) {
		t.Helper()
		code := "\x1b_G" + cmd
		if payload != nil {
			code += ";" + base64.StdEncoding.EncodeToString(payload)
		}
		placed = nil
		h := &images_test_handler{images: s, placed: &placed}
		new_test_parser(h).Parse([]byte(code + "\x1b\\"))
	}
	check := func(image uint64, cmd string) {
		t.Helper()
		if len(placed) != 1 || placed[0].Image != image {
			t.Fatalf("placed: %#v not image %d", placed, image)
		}
		c := placed[0].Cmd
		if actual := fmt.Sprintf("i=%d,I=%d,x=%d,y=%d,w=%d,h=%d,c=%d", c.Id, c.Image_number, c.X_offset, c.Y_offset, c.Width, c.Height, c.Num_cells); actual != cmd {
			t.Fatalf("placed with %s not %s", actual, cmd)
		}
	}
	rgb := []byte{1, 2, 3, 4, 5, 6}
	// transmitted and placed, with the source rectangle filled in
	send("a=T,i=5,f=24,s=2,v=1,c=3", rgb)
	check(1, "i=5,I=0,x=0,y=0,w=2,h=1,c=3")
	if data, format, w, h, ok := s.Pixels(1); !ok || !bytes.Equal(data, rgb) || format != 24 || w != 2 || h != 1 {
		t.Fatalf("pixels of image 1: %v %d %dx%d %v", data, format, w, h, ok)
	}
	// placed by number, with the id the terminal gives it, clipped to the image
	send("a=t,I=9,f=24,s=2,v=1", rgb)
	if placed != nil {
		t.Fatalf("a transmission placed: %#v", placed)
	}
	send("a=p,I=9,x=1,w=5,c=2", nil)
	check(2, "i=1,I=0,x=1,y=0,w=1,h=1,c=2")
	// images without an id get ids counting down from the largest one that is not used
	send(fmt.Sprintf("a=t,i=%d,f=24,s=2,v=1", math.MaxUint32-1), rgb)
	send("a=T,f=24,s=2,v=1", rgb)
	check(3, fmt.Sprintf("i=%d,I=0,x=0,y=0,w=2,h=1,c=0", uint32(math.MaxUint32)))
	send("a=T,f=24,s=2,v=1", rgb)
	check(4, fmt.Sprintf("i=%d,I=0,x=0,y=0,w=2,h=1,c=0", uint32(math.MaxUint32-2)))
	// a chunked transmission places the image with the keys of the first chunk when it ends
	send("a=T,i=6,f=24,s=2,v=1,c=4,m=1", rgb[:3])
	if placed != nil {
		t.Fatalf("a chunk placed: %#v", placed)
	}
	send("m=0", rgb[3:])
	check(5, "i=6,I=0,x=0,y=0,w=2,h=1,c=4")
	// a placement of an image the terminal does not have
	send("a=p,i=77", nil)
	if placed != nil {
		t.Fatalf("an image that does not exist was placed: %#v", placed)
	}
	// the images deleted or replaced are gone, as they are from the terminal,
	// and an image transmitted again is another one
	send("a=d,d=I,i=5", nil)
	send("a=T,i=6,f=24,s=1,v=1", rgb[:3])
	check(6, "i=6,I=0,x=0,y=0,w=1,h=1,c=0")
	send("a=p,i=6", nil)
	check(6, "i=6,I=0,x=0,y=0,w=1,h=1,c=0")
	for image, exists := range map[uint64]bool{1: false, 2: true, 5: false, 6: true} {
		if _, _, _, _, ok := s.Pixels(image); ok != exists {
			t.Fatalf("image %d exists: %v", image, ok)
		}
	}
}

type images_test_handler struct {
	NoopHandler
	images *Images
	placed *[]PlacedImage
}

func (h *images_test_handler) HandleGraphicsCommand(cmd *GraphicsCommand, payload []byte) {
	if p, ok := h.images.Handle(cmd, payload); ok {
		*h.placed = append(*h.placed, p)
	}
}

// Files and shared memory objects are never read, nor deleted, as the output can be from anywhere
func TestImagesDoNotReadFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tty-graphics-protocol-image")
	if err := os.WriteFile(path, []byte{1, 2, 3, 4, 5, 6}, 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewImages()
	for _, tt := range "fts" {
		var placed []PlacedImage
		h := &images_test_handler{images: s, placed: &placed}
		new_test_parser(h).Parse([]byte(fmt.Sprintf("\x1b_Ga=T,i=5,f=24,s=2,v=1,t=%c;%s\x1b\\", tt, base64.StdEncoding.EncodeToString([]byte(path)))))
		if len(placed) != 0 {
			t.Fatalf("t=%c: placed %v", tt, placed)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the file was deleted: %v", err)
	}
}
