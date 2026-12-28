// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Images that programs send uncompressed are compressed in the daemon
//
//kitty:race
func TestDomainCompressesImages(t *testing.T) {
	d := run_daemon(t)
	d.daemon.compressor.delay = 10 * time.Millisecond
	c := d.connect()
	image := filepath.Join(t.TempDir(), "image")
	pixels := strings.Repeat("abcd", 128*128)
	if err := os.WriteFile(image, []byte(image_command("a=T,f=32,s=128,v=128,q=2", pixels)), 0o600); err != nil {
		t.Fatal(err)
	}
	uid, conn := c.run(`cat "$IMAGE"; echo done; read x`, func(a *NewWindowArgs) { a.Env = append(a.Env, "IMAGE="+image) })
	read_until(t, conn, "done")
	d.daemon.mu.Lock()
	w, err := d.daemon.find_window(uid)
	d.daemon.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the image to be compressed", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		size := w.screen.ImageDataMemory()
		return size > 0 && size < uint64(len(pixels))/10
	})
}

// The images of windows that have been removed are not compressed
//
//kitty:race
func TestDomainDoesNotCompressImagesOfRemovedWindows(t *testing.T) {
	d := run_daemon(t)
	// so that the daemon does not compress the image first
	d.daemon.compressor.delay = time.Hour
	c := d.connect()
	image := filepath.Join(t.TempDir(), "image")
	if err := os.WriteFile(image, []byte(image_command("a=T,f=32,s=128,v=128,q=2", strings.Repeat("abcd", 128*128))), 0o600); err != nil {
		t.Fatal(err)
	}
	uid, conn := c.run(`cat "$IMAGE"; echo done; read x`, func(a *NewWindowArgs) { a.Env = append(a.Env, "IMAGE="+image) })
	read_until(t, conn, "done")
	find := func() (*window, error) {
		d.daemon.mu.Lock()
		defer d.daemon.mu.Unlock()
		return d.daemon.find_window(uid)
	}
	w, err := find()
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the image to be received", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.screen.HasImagesToCompress()
	})
	if err := c.Request("kill", WindowArgs{uid}, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the window to be removed", func() bool {
		_, err := find()
		return err != nil
	})
	if _, ok, has_more := w.next_image_compression_job(time.Now().Add(time.Hour)); ok || has_more {
		t.Fatal("An image of a removed window was offered for compression")
	}
}
