// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"slices"
	"sync"
	"time"

	"github.com/kovidgoyal/go-parallel"
	"github.com/kovidgoyal/kitty/tools/vt"
)

// Programs can send images uncompressed. They are compressed once they have
// been around for a while, which saves memory and means that attaching does not
// have to compress them, while the window is locked. Images that are soon
// replaced, as when playing a video, are not compressed. A single goroutine does
// this for all windows, so that it does not compete with processing output.

// How long an image must have been unchanged for, to be compressed
const image_compression_delay = time.Second

type image_compressor struct {
	start sync.Once
	// Has a value when there are images to compress
	wake  chan struct{}
	delay time.Duration
}

func new_image_compressor() image_compressor {
	return image_compressor{wake: make(chan struct{}, 1), delay: image_compression_delay}
}

// Compress the images of windows after a delay
func (d *daemon) compress_images_soon() {
	c := &d.compressor
	c.start.Do(func() { go d.compress_images() })
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (d *daemon) compress_images() {
	for {
		select {
		case <-d.compressor.wake:
		case <-d.idle:
			return
		}
		for has_more := true; has_more; {
			select {
			case <-time.After(d.compressor.delay):
			case <-d.idle:
				return
			}
			d.mu.Lock()
			windows := slices.Collect(d.all_windows)
			d.mu.Unlock()
			added_before := time.Now().Add(-d.compressor.delay)
			has_more = false
			for _, w := range windows {
				if w.compress_images(added_before) {
					has_more = true
				}
			}
		}
	}
}

// Compress the images that are old enough, locking the window only while the
// screen is used. Returns true if there are newer ones left.
func (w *window) compress_images(added_before time.Time) (has_more bool) {
	// an error here must not end the daemon
	defer func() {
		if r := recover(); r != nil {
			w.d.log("Panic while compressing an image of the window %s: %s", w.uid, parallel.Format_stacktrace_on_panic(r, 1))
			// the other images are still to be compressed, the one that failed is not offered again
			has_more = true
		}
	}()
	for {
		job, ok, has_more := w.next_image_compression_job(added_before)
		if !ok {
			return has_more
		}
		result := job.Compress()
		w.mu.Lock()
		if !w.broken {
			w.use_screen(func() { w.screen.StoreCompressedImage(result) })
		}
		w.mu.Unlock()
	}
}

func (w *window) next_image_compression_job(added_before time.Time) (job vt.ImageCompressionJob, ok, has_more bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.broken && !w.removed {
		w.use_screen(func() {
			job, ok = w.screen.NextImageCompressionJob(added_before)
			has_more = w.screen.HasImagesToCompress()
		})
	}
	return
}
