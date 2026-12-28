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
