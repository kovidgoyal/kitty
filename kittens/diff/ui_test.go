// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
)

func TestDiffReadyBeforeTerminalReplies(t *testing.T) {
	test_loop, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{lp: test_loop, async_results: make(chan AsyncResult, 1)}
	if err = h.handle_async_result(AsyncResult{rtype: DIFF, diff_map: map[string]*Patch{}}); err != nil {
		t.Fatal(err)
	}
	if h.logical_lines != nil {
		t.Fatal("rendered without knowing the capabilities of the terminal")
	}
	select {
	case <-h.async_results:
		t.Fatal("the result was queued again instead of being kept until the terminal replies")
	case <-time.After(50 * time.Millisecond):
	}
	if h.diff_map == nil {
		t.Fatal("the result was lost")
	}
	// which is then rendered
	// some drawing uses the package level loop
	defer func(c *Config, l *loop.Loop) { conf, lp = c, l }(conf, lp)
	conf, lp = NewConfig(), h.lp
	h.collection = &Collection{paths_to_highlight: utils.NewSet[string]()}
	h.init_auto_scroll()
	h.screen_size.columns, h.screen_size.rows = 80, 24
	if err = h.on_capabilities_received(loop.TerminalCapabilities{}); err != nil {
		t.Fatal(err)
	}
	if h.logical_lines == nil {
		t.Fatal("the diff was not rendered when the terminal replied")
	}
}

func TestDiffColorSchemeChanges(t *testing.T) {
	use_defaults(t)
	conf.Color_scheme = Color_scheme_auto
	defer func(l *loop.Loop, light bool) {
		lp, use_light_colors = l, light
		light_highlight_started, dark_highlight_started = false, false
	}(lp, use_light_colors)
	lp, _ = loop.New()
	use_light_colors = false
	h := Handler{lp: lp, async_results: make(chan AsyncResult, 1), terminal_capabilities_received: true}
	h.screen_size = screen_size{rows: 25, columns: 120, num_lines: 24}
	// must not crash before the files are collected
	for _, x := range []loop.ColorPreference{loop.LIGHT_COLOR_PREFERENCE, loop.DARK_COLOR_PREFERENCE} {
		if err := h.on_color_scheme_change(x); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	write_file(t, dir, "right/a.py", "def f(): pass\n")
	var err error
	if h.collection, err = create_collection(write_file(t, dir, "left/a.py", ""), dir+"/right/a.py"); err != nil {
		t.Fatal(err)
	}
	h.init_auto_scroll()
	// both color schemes are already highlighted
	light_highlight_started, dark_highlight_started = true, true
	paths := h.collection.paths_to_highlight.AsSlice()
	highlight_all(paths, true)
	highlight_all(paths, false)
	if h.diff_map, err = diff([]diff_job{{dir + "/left/a.py", dir + "/right/a.py"}}, 3); err != nil {
		t.Fatal(err)
	}
	if err = h.rerender_diff(); err != nil {
		t.Fatal(err)
	}
	text := func() string {
		lines := h.logical_lines.lines
		return lines[len(lines)-1].screen_lines[0].right.marked_up_text
	}
	dark := text()
	for _, x := range []loop.ColorPreference{loop.LIGHT_COLOR_PREFERENCE, loop.DARK_COLOR_PREFERENCE} {
		if err = h.on_color_scheme_change(x); err != nil {
			t.Fatal(err)
		}
		if is_dark := text() == dark; is_dark != (x == loop.DARK_COLOR_PREFERENCE) {
			t.Fatalf("incorrect colors for: %v", x)
		}
	}
}

//kitty:race
func TestChangingContextWhileDiffing(t *testing.T) {
	use_defaults(t)
	defer func(l *loop.Loop) { lp, light_highlight_started, dark_highlight_started = l, false, false }(lp)
	lp, _ = loop.New()
	create_formatters()
	light_highlight_started, dark_highlight_started = true, true // no need for highlighting
	h := Handler{lp: lp, async_results: make(chan AsyncResult, 8), terminal_capabilities_received: true}
	h.screen_size = screen_size{rows: 25, columns: 120, num_lines: 24}
	h.init_auto_scroll()
	// must not crash before the files are collected
	h.change_context_count(1)
	dir, same := t.TempDir(), strings.Repeat("same\n", 20)
	c, err := create_collection(write_file(t, dir, "left", same+"old\n"+same), write_file(t, dir, "right", same+"new\n"+same))
	if err != nil {
		t.Fatal(err)
	}
	h.collection = c
	h.generate_diff()
	h.change_context_count(2)
	h.change_context_count(4)
	var results []AsyncResult
	for range 3 {
		results = append(results, <-h.async_results)
	}
	// the results can arrive in any order
	slices.SortFunc(results, func(a, b AsyncResult) int { return b.diff_request - a.diff_request })
	for _, r := range results {
		if err = h.handle_async_result(r); err != nil {
			t.Fatal(err)
		}
	}
	if n := h.diff_map[dir+"/left"].all_hunks[0].left_count; n != 9 {
		t.Fatalf("incorrect number of lines: %d", n)
	}
}

//kitty:race
func TestTogglingContextWhileDiffingKeepsPosition(t *testing.T) {
	use_defaults(t)
	defer func(l *loop.Loop) { lp, light_highlight_started, dark_highlight_started = l, false, false }(lp)
	lp, _ = loop.New()
	create_formatters()
	light_highlight_started, dark_highlight_started = true, true // no need for highlighting
	h := Handler{lp: lp, async_results: make(chan AsyncResult, 8), terminal_capabilities_received: true, current_context_count: 3}
	h.screen_size = screen_size{rows: 25, columns: 120, num_lines: 24, cell_width: 10, cell_height: 20}
	h.scroller.Paint = h.paint_row
	h.init_auto_scroll()
	dir, same := t.TempDir(), strings.Repeat("same\n", 20)
	var err error
	if h.collection, err = create_collection(
		write_file(t, dir, "left", strings.Repeat(same+"old\n", 50)), write_file(t, dir, "right", strings.Repeat(same+"new\n", 50))); err != nil {
		t.Fatal(err)
	}
	h.generate_diff()
	if err = h.handle_async_result(<-h.async_results); err != nil {
		t.Fatal(err)
	}
	expected := ScrollPos{logical_line: 100}
	h.set_scroll_pos(expected)
	// two of the results are for the same number of context lines
	for _, count := range []int{4, 3, 4} {
		h.change_context_count(count)
	}
	for range 3 {
		if err = h.handle_async_result(<-h.async_results); err != nil {
			t.Fatal(err)
		}
	}
	if h.diff_map == nil {
		t.Fatal("the last diff was not used")
	}
	if pos := h.scroll_pos(); pos != expected {
		t.Fatalf("the position changed to: %v", pos)
	}
}

//kitty:race
func TestDrawingDoesNotWaitForImages(t *testing.T) {
	defer func(c *graphics.ImageCollection) { image_collection = c }(image_collection)
	// reading the image blocks until the other end is opened
	path := filepath.Join(t.TempDir(), "a.png")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	image_collection = graphics.NewImageCollection(path)
	loaded, drawn := make(chan bool), make(chan bool)
	go func() {
		image_collection.LoadAll()
		close(loaded)
	}()
	for image_collection.ResolutionOf(path).Width != -1 {
		time.Sleep(time.Millisecond)
	}
	go func() {
		(&Handler{}).draw_image(path, 1, 0)
		close(drawn)
	}()
	select {
	case <-drawn:
	case <-time.After(5 * time.Second):
		t.Error("drawing waits for images to be loaded")
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	<-loaded
}

//kitty:race
func TestImagesAreResizedAfterLoading(t *testing.T) {
	use_defaults(t)
	defer func(c *graphics.ImageCollection) { image_collection = c }(image_collection)
	image_collection = graphics.NewImageCollection()
	buf := bytes.Buffer{}
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 4, 40))); err != nil {
		t.Fatal(err)
	}
	path := write_file(t, t.TempDir(), "image.png", buf.String())
	image_collection.AddPaths(path)
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{lp: lp, async_results: make(chan AsyncResult, 2), image_count: 1, logical_lines: &LogicalLines{columns: 80, margin_size: 3}}
	h.screen_size = screen_size{rows: 25, columns: 80, num_lines: 24, cell_width: 10, cell_height: 20}
	handle := func(r AsyncResult) {
		if err := h.handle_async_result(r); err != nil {
			t.Fatal(err)
		}
		h.resize_all_images_if_needed()
	}
	// the diff is drawn before any image is loaded
	h.resize_all_images_if_needed()
	select {
	case r := <-h.async_results:
		handle(r)
	case <-time.After(50 * time.Millisecond):
	}
	image_collection.LoadAll()
	handle(AsyncResult{rtype: IMAGE_LOAD})
	select {
	case r := <-h.async_results:
		handle(r)
	case <-time.After(5 * time.Second):
		t.Fatal("images not resized after loading")
	}
	if _, err := image_collection.GetSizeIfAvailable(path, h.images_resized_to); err != nil {
		t.Fatal(err)
	}
	// no space for images
	h.logical_lines = &LogicalLines{columns: 9, margin_size: 5}
	h.resize_all_images_if_needed()
	handle(<-h.async_results)
	if _, err = image_lines(path, "", h.screen_size, 5, h.images_resized_to, nil); err != nil {
		t.Fatal(err)
	}
}

//kitty:race
func TestHighlightingWaitsForDiffWithManyAddedFiles(t *testing.T) {
	use_defaults(t)
	defer func(l *loop.Loop, light bool) {
		lp, use_light_colors, dark_highlight_started = l, light, false
	}(lp, use_light_colors)
	use_light_colors, dark_highlight_started = false, false
	lp, _ = loop.New()
	h := Handler{lp: lp, async_results: make(chan AsyncResult, 2)}
	h.init_auto_scroll()
	left, right := t.TempDir(), t.TempDir()
	for i := range 100 {
		write_file(t, right, fmt.Sprintf("%d.py", i), fmt.Sprintf("a = %d\n", i))
	}
	c, err := create_collection(left, right)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.handle_async_result(AsyncResult{rtype: COLLECTION, collection: c}); err != nil {
		t.Fatal(err)
	}
	if dark_highlight_started {
		t.Fatal("highlighting started before the diff was ready")
	}
	<-h.async_results
}

//kitty:race
func TestHighlightingWaitsForDiffOfManyFiles(t *testing.T) {
	use_defaults(t)
	defer func(l *loop.Loop, light bool) {
		lp, use_light_colors, dark_highlight_started = l, light, false
	}(lp, use_light_colors)
	use_light_colors = false
	create_formatters()
	for _, num := range []int{2, 100} {
		dark_highlight_started = false
		lp, _ = loop.New()
		h := Handler{lp: lp, async_results: make(chan AsyncResult, 2), terminal_capabilities_received: true}
		h.screen_size = screen_size{rows: 25, columns: 120, num_lines: 24}
		h.init_auto_scroll()
		left, right := t.TempDir(), t.TempDir()
		for i := range num {
			name := fmt.Sprintf("%d.py", i)
			write_file(t, left, name, "a = 1\n")
			write_file(t, right, name, "a = 2\n")
		}
		c, err := create_collection(left, right)
		if err != nil {
			t.Fatal(err)
		}
		if err = h.handle_async_result(AsyncResult{rtype: COLLECTION, collection: c}); err != nil {
			t.Fatal(err)
		}
		if dark_highlight_started != (num == 2) {
			t.Fatalf("highlighting started for %d files: %v", num, dark_highlight_started)
		}
		// the files on screen are highlighted before the rest
		for num_left := utils.IfElse(num == 2, 1, 2); num_left > 0; {
			seen := <-h.async_results
			if seen.rtype == HIGHLIGHT {
				num_left--
			}
			if err = h.handle_async_result(seen); err != nil {
				t.Fatal(err)
			}
			if seen.rtype == DIFF && num == 100 {
				visible, rest := h.files_to_highlight()
				if len(visible)+len(rest) != 2*num || !slices.Contains(visible, left+"/0.py") || !slices.Contains(visible, right+"/0.py") || slices.Contains(visible, left+"/99.py") {
					t.Fatalf("incorrect files to highlight first: %v", visible)
				}
			}
		}
	}
}
