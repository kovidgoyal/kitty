// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"os"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

//kitty:race
func TestPanicInGoRoutineIsRecovered(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	orig_stdout, orig_collection := tty.KittyStdout, image_collection
	defer func() { tty.KittyStdout, image_collection = orig_stdout, orig_collection }()
	tty.KittyStdout = func() *os.File { return w }
	image_collection = nil // causes a panic
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{lp: lp, logical_lines: &LogicalLines{columns: 80}, images_loaded: true}
	h.screen_size.cell_width = 10
	h.resize_all_images_if_needed()
	buf := make([]byte, 4096)
	n, err := r.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "nil pointer") {
		t.Fatalf("panic not reported: %#v %v", string(buf[:n]), err)
	}
}
