package icat

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty"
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
