package icat

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty"
	"golang.org/x/sys/unix"
)

func TestUnicodePlaceholderPlace(t *testing.T) {
	write := func(imgd *image_data) string {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		orig := os.Stdout
		os.Stdout = w
		write_unicode_placeholder(imgd)
		os.Stdout = orig
		w.Close()
		ans, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		return string(ans)
	}
	placeholder := string(kitty.ImagePlaceholderChar)
	for _, left := range []int{0, 1, 3} {
		imgd := &image_data{image_id: 7, width_cells: 2, height_cells: 3}
		// what --place 2x3@{left}x4 sets
		imgd.move_to.x, imgd.move_to.y = left+1, 5
		out := write(imgd)
		// every row must start at column left, CSI 0 C moves by one column
		move := ""
		if left > 0 {
			move = fmt.Sprintf("\x1b[%dC", left)
		}
		rows := strings.Split(out, "\n\r")
		if len(rows) != imgd.height_cells {
			t.Fatalf("left=%d: wrong number of rows: %q", left, out)
		}
		rows[0] = strings.TrimPrefix(rows[0], "\x1b[38:2:0:0:7m\x1b7\x1b[5;0H")
		for i, row := range rows {
			if !strings.HasPrefix(row, move+placeholder) {
				t.Fatalf("left=%d: row %d does not start at column %d: %q", left, i, left, row)
			}
		}
	}
}

// An image can be more cells wide than --place, as the pixel size of the box is
// not necessarily a whole number of cells. Alignment must not then move it to
// column zero or less, which means no --place.
func TestPlaceCursorWithOversizedImage(t *testing.T) {
	orig_opts, orig_place, orig_screen_size := opts, place, screen_size
	defer func() { opts, place, screen_size = orig_opts, orig_place, orig_screen_size }()
	screen_size = &unix.Winsize{Col: 80, Row: 24, Xpixel: 805, Ypixel: 480}
	for _, c := range []struct {
		align                              string
		left, place_width, width, expected int
	}{
		{"right", 0, 40, 41, 1},
		{"right", 0, 200, 202, 1},
		{"center", 0, 200, 202, 1},
		{"right", 3, 40, 41, 3},
		{"left", 0, 40, 41, 1},
	} {
		opts = &Options{Align: c.align}
		place = &Place{width: c.place_width, height: 2, left: c.left}
		imgd := &image_data{canvas_width: c.width * 10, canvas_height: 20}
		place_cursor(imgd)
		if imgd.move_to.x != c.expected {
			t.Fatalf("%#v: move_to.x is %d", c, imgd.move_to.x)
		}
	}
}

// Frames that replace pixels use the X key, C is only for composing frames
func TestFrameBlending(t *testing.T) {
	imgd := &image_data{image_id: 7}
	for replace, expected := range map[bool]string{true: ",X=1,", false: ""} {
		cmd := gc_for_image(imgd, 1, &image_frame{width: 1, height: 1, replace: replace}).AsAPC(nil)
		if strings.Contains(cmd, "C=") || strings.Contains(cmd, "X=") != replace || !strings.Contains(cmd, expected) {
			t.Fatalf("replace: %v: %q", replace, cmd)
		}
	}
}
