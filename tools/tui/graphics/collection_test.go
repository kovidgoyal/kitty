// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics

import (
	"image"
	"image/color"
	"sync"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/images"
)

type hooked_image struct {
	image.Image
	on_read func()
}

func (self *hooked_image) At(x, y int) color.Color {
	self.on_read()
	return self.Image.At(x, y)
}

//kitty:race
func TestFinalizeWhileResizingImages(t *testing.T) {
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	started, finalized, done := make(chan bool), make(chan bool), make(chan any, 1)
	var once sync.Once
	src := &hooked_image{image.NewNRGBA(image.Rect(0, 0, 40, 40)), func() { once.Do(func() { close(started); <-finalized }) }}
	c := NewImageCollection("x")
	img := c.images["x"]
	img.src.data = &images.ImageData{Width: 40, Height: 40, Frames: []*images.ImageFrame{{Width: 40, Height: 40, Number: 1, Img: src}}}
	img.src.size, img.src.loaded = Size{40, 40}, true
	go func() {
		defer func() { done <- recover() }()
		c.ResizeForPageSize(20, 20)
	}()
	<-started
	go func() {
		c.Finalize(lp)
		close(finalized)
	}()
	select {
	case r := <-done:
		if r != nil {
			t.Fatal(r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Finalize() waits for images to be resized")
	}
}
