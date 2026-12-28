// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

func new_test_app(t *testing.T, src *Source, follow bool) *app {
	t.Helper()
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	a := new_app(lp, NewConfig(), src, "test", follow)
	// as if the terminal replied to the queries sent at the start
	a.terminal_replied = true
	// the loop is not run, so it cannot have timers
	a.timers = &idle_timers{}
	return a
}

func TestAppScrollWhileFollowing(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 12))
	s := new_source(r, 64, view_test_data(r, 100))
	a := new_test_app(t, s, true)
	a.columns = 20
	if err := a.view.SetSize(20, 10); err != nil {
		t.Fatal(err)
	}
	a.input_changed.Store(true)
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if !a.was_at_end {
		t.Fatal("a view that follows is not at the end")
	}
	// the input grows and the user scrolls up before it is drawn, which
	// scrolls up from the new end, rather than being undone
	s.Feed([]byte("more\n"))
	a.input_changed.Store(true)
	if err := a.dispatch_action("scroll_by", "-3"); err != nil {
		t.Fatal(err)
	}
	if a.was_at_end {
		t.Fatal("scrolling up while the input grows was undone")
	}
	ref := full_layout(t, s, 20)
	top := ref.num_rows() - 10 - 3
	check_rows(t, a.view, ref.rows(top, top+10), "scrolling up while the input grows")
}

func TestAppWheel(t *testing.T) {
	a := new_test_app(t, NewSource(), false)
	a.conf.Wheel_scroll_multiplier = 3
	wheel := func(unit loop.WheelUnit, dx, dy int) *loop.MouseEvent {
		return &loop.MouseEvent{Event_type: loop.MOUSE_WHEEL, Wheel: loop.WheelEvent{Unit: unit, DX: dx, DY: dy}}
	}
	press := func(button loop.MouseButtonFlag) *loop.MouseEvent {
		return &loop.MouseEvent{Event_type: loop.MOUSE_PRESS, Buttons: button}
	}
	for i, tc := range []struct {
		ev       *loop.MouseEvent
		expected int
		sideways int
	}{
		// clicks of a wheel that are not reported in detail
		{press(loop.MOUSE_WHEEL_DOWN), 3, 0},
		{press(loop.MOUSE_WHEEL_UP), -3, 0},
		{press(loop.MOUSE_WHEEL_RIGHT), 0, 3},
		{&loop.MouseEvent{Event_type: loop.MOUSE_PRESS, Buttons: loop.LEFT_MOUSE_BUTTON}, 0, 0},
		// parts of a click add up: 0.75 rows each
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 0, 0},
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 1, 0},
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 1, 0},
		{wheel(loop.WHEEL_UNIT_V120, 0, 30), 1, 0},
		// scrolling sideways does not change the part of a row pending
		{wheel(loop.WHEEL_UNIT_V120, 120, 0), 0, 3},
		{wheel(loop.WHEEL_UNIT_V120, 0, 120), 3, 0},
		// pixels, of a cell height of 20 and width of 10, add up too
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, 15), 0, 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, 15), 1, 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, 15, 0), 0, 1},
		{wheel(loop.WHEEL_UNIT_PIXELS, 7, 0), 0, 1},
		// a change of direction starts again
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, -15), 0, 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, 0, -25), -2, 0},
		{wheel(loop.WHEEL_UNIT_PIXELS, -5, 0), 0, 0},
	} {
		if x, y := a.wheel_scroll(tc.ev, 10, 20); y != tc.expected || x != tc.sideways {
			t.Fatalf("event %d scrolled by %d, %d not %d, %d", i, x, y, tc.sideways, tc.expected)
		}
	}
}

func TestAppSideways(t *testing.T) {
	s := NewSource()
	s.Feed([]byte(strings.Repeat("0123456789", 20) + "\nshort\n"))
	a := new_test_app(t, s, false)
	a.columns = 50
	if err := a.view.SetSize(50, 5); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action, args string
		x            int
	}{
		// lines are wrapped
		{"scroll_sideways", "half-page-right", 0},
		{"toggle_wrap", "", 0},
		{"scroll_sideways", "half-page-right", 25},
		{"scroll_sideways", "7", 32},
		{"scroll_to", "line-end", 150},
		{"scroll_sideways", "half-page-right", 150},
		{"scroll_sideways", "half-page-left", 125},
		{"scroll_to", "line-start", 0},
		{"scroll_sideways", "-3", 0},
	} {
		if err := a.dispatch_action(tc.action, tc.args); err != nil {
			t.Fatal(err)
		}
		if x := a.view.X(); x != tc.x {
			t.Fatalf("after %s %s the first column is %d not %d", tc.action, tc.args, x, tc.x)
		}
	}
	rows := plain(render(t, a.view).Rows)
	if !cmp.Equal(rows, []string{strings.Repeat("0123456789", 5), "short"}) {
		t.Fatalf("rows: %#v", rows)
	}
	if err := a.dispatch_action("toggle_wrap", ""); err != nil {
		t.Fatal(err)
	}
	if rows := plain(render(t, a.view).Rows); len(rows) != 5 {
		t.Fatalf("rows with lines wrapped: %#v", rows)
	}
}

// Cells not drawn since they moved into the window
const unknown_cell = '?'

// A terminal for tests, with the text of the rows of the window, whose
// smooth scroll region scrolls as described in the protocol docs, keeping the
// row (or the column of each row) that moved out of it last, on each side
type sim_terminal struct {
	t                       *testing.T
	rows                    [][]rune
	cell_width, cell_height int
	defined, horizontal     bool
	pos, first, offset      int
	// the row, or the column of each row, kept before and after the
	// region, nil if none
	before, after []rune
	// the images placed, by image and placement id
	images map[[2]string]*sim_image
	// the images transmitted, by id, see image(), and the number of transmissions
	transmitted   map[string]string
	transmissions int
	// the ids of the images of the virtual placements made, which have to
	// be transmitted before
	virtual []string
	// the commands that read the data of images, as a=r,i=<id>, and as written
	reads         []string
	read_commands string
	// the cell of the cursor, if it is shown
	cursor *[2]int
	// the title of the window, as last set
	title string
	// the queries of colors written, and the stack of pointer shapes
	color_queries int
	pointers      []loop.PointerShape
	// called with the text drawn, with its escape codes, if not nil
	on_draw func(x, y int, text string)
}

// An image placed on a sim_terminal, at a cell, with the keys of the command
// that placed it other than the ids, and whether it moves with the region
type sim_image struct {
	x, y      int
	cmd       string
	in_region bool
	// for a placement relative to another, the ids of its parent, and x and y are the offsets from it
	parent *[2]string
}

// The keys of a graphics command, and whether the text is one
func parse_graphics_command(text string) (map[string]string, bool) {
	if !strings.HasPrefix(text, "\x1b_G") || !strings.HasSuffix(text, "\x1b\\") {
		return nil, false
	}
	ans := map[string]string{}
	keys, _, _ := strings.Cut(text[3:len(text)-2], ";")
	for _, kv := range strings.Split(keys, ",") {
		k, v, _ := strings.Cut(kv, "=")
		ans[k] = v
	}
	return ans, true
}

// Place an image, the keys other than the ids are those of shown_image.cmd
func (self *sim_terminal) place(x, y int, g map[string]string) {
	if g["a"] != "p" || g["C"] != "1" {
		self.t.Fatalf("not a placement that keeps the cursor where it is: %v", g)
	}
	var cmd []string
	for _, k := range []string{"x", "y", "w", "h", "c", "r", "X", "Y", "z"} {
		cmd = append(cmd, k+"="+g[k])
	}
	if self.images == nil {
		self.images = map[[2]string]*sim_image{}
	}
	self.images[[2]string{g["i"], g["p"]}] = &sim_image{x: x, y: y, cmd: strings.Join(cmd, ","), in_region: self.defined && y < len(self.rows)}
}

// Place an image relative to another, which has to be placed, as with the P and Q keys
func (self *sim_terminal) place_relative(g map[string]string) {
	parent := [2]string{g["P"], g["Q"]}
	if _, ok := self.images[parent]; !ok || g["C"] != "1" {
		self.t.Fatalf("a relative placement without its parent: %v", g)
	}
	if _, ok := self.transmitted[g["i"]]; !ok {
		self.t.Fatalf("a placement of an image that is not transmitted: %v", g)
	}
	var cmd []string
	for _, k := range []string{"X", "Y", "z"} {
		cmd = append(cmd, k+"="+g[k])
	}
	h, _ := strconv.Atoi(g["H"])
	v, _ := strconv.Atoi(g["V"])
	self.images[[2]string{g["i"], g["p"]}] = &sim_image{x: h, y: v, cmd: strings.Join(cmd, ","), parent: &parent}
}

// Delete the placements of the image, and those relative to them
func (self *sim_terminal) delete_placements(id string) {
	for k := range self.images {
		if k[0] == id {
			delete(self.images, k)
		}
	}
	for k := range self.images {
		if _, _, placed := self.image_cell(k); !placed {
			delete(self.images, k)
		}
	}
}

// The cell of the image, following the chain of its parents, false if it is
// not placed, or a parent of it is not
func (self *sim_terminal) image_cell(key [2]string) (x, y int, ok bool) {
	for range 8 {
		im, found := self.images[key]
		if !found {
			return 0, 0, false
		}
		x, y = x+im.x, y+im.y
		if im.parent == nil {
			return x, y, true
		}
		key = *im.parent
	}
	return 0, 0, false
}

func (self *sim_terminal) write(text string) {
	for _, code := range strings.SplitAfter(text, "\x1b\\") {
		if code == "" {
			continue
		}
		if title, found := strings.CutPrefix(code, "\x1b]2;"); found {
			self.title = strings.TrimSuffix(title, "\x1b\\")
			continue
		}
		if slices.Contains([]string{"10", "11", "17", "19"}, strings.TrimSuffix(strings.TrimPrefix(code, "\x1b]"), ";?\x1b\\")) || strings.HasPrefix(code, "\x1b]4;") || strings.HasPrefix(code, "\x1b]21;") {
			self.color_queries++
			continue
		}
		g, ok := parse_graphics_command(code)
		// a transmission, t is the default action, in one chunk, uncompressed,
		// or compressed with zlib
		if ok && (g["a"] == "" || g["a"] == "t") && g["m"] == "" && (g["o"] == "" || g["o"] == "z") {
			// the image with the id is replaced, with its placements
			if self.transmitted == nil {
				self.transmitted = map[string]string{}
			}
			self.transmitted[g["i"]] = code
			self.transmissions++
			self.delete_placements(g["i"])
			continue
		}
		if ok && g["a"] == "r" {
			self.reads = append(self.reads, "a=r,i="+g["i"])
			self.read_commands += code
			continue
		}
		if ok && g["a"] == "p" && g["U"] == "1" {
			if _, sent := self.transmitted[g["i"]]; sent {
				self.virtual = append(self.virtual, g["i"])
			}
			continue
		}
		if ok && g["a"] == "p" && g["P"] != "" {
			self.place_relative(g)
			continue
		}
		if ok && g["a"] == "d" && g["d"] == "I" {
			// the image and its placements, and those relative to them
			delete(self.transmitted, g["i"])
			self.delete_placements(g["i"])
			continue
		}
		if !ok || g["a"] != "d" || g["d"] != "i" {
			self.t.Fatalf("unexpected escape code written: %#v", code)
		}
		if g["p"] == "" {
			// all the placements of the image, which is kept
			self.delete_placements(g["i"])
		} else {
			delete(self.images, [2]string{g["i"], g["p"]})
		}
	}
}

// The format, size and pixels of the image transmitted with the id
func (self *sim_terminal) image(id uint32) string {
	code, ok := self.transmitted[fmt.Sprint(id)]
	if !ok {
		return "not transmitted"
	}
	g, _ := parse_graphics_command(code)
	_, payload, _ := strings.Cut(code[:len(code)-2], ";")
	data, err := base64.RawStdEncoding.DecodeString(payload)
	if err != nil {
		self.t.Fatal(err)
	}
	return fmt.Sprintf("f=%s,s=%s,v=%s %v", g["f"], g["s"], g["v"], data)
}

// The images placed, as sorted strings of the id, cell and command of each
func (self *sim_terminal) images_placed() (ans []string) {
	for k, im := range self.images {
		ans = append(ans, fmt.Sprintf("%s %d,%d %s", k[0], im.x, im.y, im.cmd))
	}
	slices.Sort(ans)
	return
}

func new_sim_terminal(t *testing.T, columns, rows int) *sim_terminal {
	ans := &sim_terminal{t: t, rows: make([][]rune, rows), cell_width: 10, cell_height: 20}
	for y := range ans.rows {
		ans.rows[y] = []rune(strings.Repeat(string(unknown_cell), columns))
	}
	return ans
}

func (self *sim_terminal) show_cursor(x, y int) { self.cursor = &[2]int{x, y} }
func (self *sim_terminal) hide_cursor()         { self.cursor = nil }
func (self *sim_terminal) start_update()        {}
func (self *sim_terminal) push_pointer_shape(shape loop.PointerShape) {
	self.pointers = append(self.pointers, shape)
}
func (self *sim_terminal) pop_pointer_shape() {
	if len(self.pointers) == 0 {
		self.t.Fatal("a pointer shape that was not pushed is popped")
	}
	self.pointers = self.pointers[:len(self.pointers)-1]
}
func (self *sim_terminal) end_update() {}
func (self *sim_terminal) remove_region() {
	self.defined, self.offset, self.before, self.after = false, 0, nil, nil
}

func (self *sim_terminal) clear_screen() {
	for _, r := range self.rows {
		for x := range r {
			r[x] = unknown_cell
		}
	}
	// the region is not shifted, its position is kept
	self.offset, self.before, self.after = 0, nil, nil
}

func (self *sim_terminal) draw(x, y int, text string) {
	if self.on_draw != nil {
		self.on_draw(x, y, text)
	}
	if g, ok := parse_graphics_command(text); ok {
		self.place(x, y, g)
		return
	}
	if y >= len(self.rows) {
		return
	}
	text = wcswidth.StripEscapeCodes(text)
	if x+len([]rune(text)) > len(self.rows[y]) {
		self.t.Fatalf("%#v drawn at %d is wider than the window", text, x)
	}
	copy(self.rows[y][x:], []rune(text))
}

func (self *sim_terminal) define_region(horizontal bool, columns, rows int) {
	if columns != len(self.rows[0]) || rows != len(self.rows) {
		self.t.Fatalf("the region is %dx%d not the window", columns, rows)
	}
	self.defined, self.horizontal, self.pos, self.first, self.offset, self.before, self.after = true, horizontal, 0, 0, 0, nil, nil
	// assume the worst, that the images placed before do not move with the region
	for _, im := range self.images {
		im.in_region = false
	}
}

func floor_div(a, b int) int {
	if a < 0 {
		return -((-a + b - 1) / b)
	}
	return a / b
}

func (self *sim_terminal) scroll_region_to(pos int) {
	if !self.defined {
		self.t.Fatal("a region that is not defined is scrolled")
	}
	h := self.cell_height
	if self.horizontal {
		h = self.cell_width
	}
	floor, ceil := floor_div(pos, h), -floor_div(-pos, h)
	s := floor
	if pos > self.pos || pos == self.pos && self.first >= ceil {
		s = ceil
	}
	n := s - self.first
	self.pos, self.first, self.offset = pos, s, s*h-pos
	for _, im := range self.images {
		if im.in_region {
			if self.horizontal {
				im.x -= n
			} else {
				im.y -= n
			}
		}
	}
	if self.horizontal {
		// each row moves as a vertical region would, in a transposed window
		before, after := make([]rune, len(self.rows)), make([]rune, len(self.rows))
		for y, row := range self.rows {
			cells := make([][]rune, len(row))
			for x := range row {
				cells[x] = []rune{row[x]}
			}
			var b, a []rune
			if self.before != nil {
				b = []rune{self.before[y]}
			}
			if self.after != nil {
				a = []rune{self.after[y]}
			}
			b, a = move_cells(cells, n, b, a)
			for x := range row {
				row[x] = cells[x][0]
			}
			if b != nil {
				before[y] = b[0]
			} else {
				before = nil
			}
			if a != nil {
				after[y] = a[0]
			} else {
				after = nil
			}
		}
		self.before, self.after = before, after
	} else {
		self.before, self.after = move_cells(self.rows, n, self.before, self.after)
	}
}

// Move the rows up by n, down if negative, as the terminal moves the rows of
// a region, returning the rows kept before and after it
func move_cells(rows [][]rune, n int, before, after []rune) ([]rune, []rune) {
	unknown := func() []rune { return []rune(strings.Repeat(string(unknown_cell), len(rows[0]))) }
	h := len(rows)
	switch {
	case n > 0:
		before = nil
		if n <= h {
			before = rows[n-1]
		}
		copy(rows, rows[min(n, h):])
		for y := max(0, h-n); y < h; y++ {
			rows[y] = unknown()
		}
		if after != nil && n <= h {
			// the row that moved out of the region last moves back in
			rows[h-n] = after
		}
		after = nil
	case n < 0:
		n = -n
		after = nil
		if n <= h {
			after = rows[h-n]
		}
		copy(rows[min(n, h):], rows)
		for y := range min(n, h) {
			rows[y] = unknown()
		}
		if before != nil && n <= h {
			rows[n-1] = before
		}
		before = nil
	}
	return before, after
}

func TestAppSmoothScrolling(t *testing.T) {
	r := rand.New(rand.NewPCG(21, 22))
	var b strings.Builder
	letters := "abcdefghijklmnopqrstuvwxyz0123456789"
	// images placed in some lines, as kitty writes them for the pager, see images.go
	ri := rand.New(rand.NewPCG(23, 24))
	images := []string{
		"x=0,y=0,w=30,h=50,c=0,r=0,X=0,Y=0,z=0", "x=5,y=10,w=40,h=40,c=0,r=2,X=3,Y=5,z=-1",
		"x=0,y=0,w=20,h=30,c=4,r=0,X=0,Y=0,z=1", "x=0,y=0,w=200,h=400,c=5,r=9,X=0,Y=0,z=0",
	}
	// and images transmitted in the input, which replace those with the same id
	transmitted := []struct {
		w, h int
		keys string
	}{{20, 30, "c=0,r=0"}, {12, 40, "x=2,y=10,c=0,r=2,Y=5"}, {3, 5, "c=3,r=0"}}
	for i := range 300 {
		fmt.Fprintf(&b, "%d:", i)
		n := r.IntN(max(1, 300*(i%3)))
		at := -1
		if ri.IntN(6) == 0 {
			at = ri.IntN(n + 1)
		}
		for j := range n + 1 {
			if j == at {
				if ri.IntN(2) > 0 {
					fmt.Fprintf(&b, "\x1b_Ga=p,q=2,C=1,i=%d,p=0,%s\x1b\\", 1+ri.IntN(9), images[ri.IntN(len(images))])
				} else {
					im := transmitted[ri.IntN(len(transmitted))]
					data := make([]byte, im.w*im.h*3)
					for k := range data {
						data[k] = byte(ri.IntN(256))
					}
					fmt.Fprintf(&b, "\x1b_Ga=T,q=2,C=1,i=%d,f=24,s=%d,v=%d,%s;%s\x1b\\", 10+ri.IntN(40), im.w, im.h, im.keys,
						base64.StdEncoding.EncodeToString(data))
				}
			}
			if j < n {
				b.WriteByte(letters[r.IntN(len(letters))])
			}
		}
		b.WriteString("\n")
	}
	s := new_source(r, 64, b.String())
	const columns, height = 23, 7
	for _, wrap := range []bool{true, false} {
		a := new_test_app(t, s, false)
		term := new_sim_terminal(t, columns, height)
		a.term = term
		// the transmitted images shown
		shown := map[uint64]bool{}
		a.smooth.supported, a.smooth.horizontal_supported = true, true
		a.set_size(loop.ScreenSize{WidthCells: columns, HeightCells: height + 1, CellWidth: 10, CellHeight: 20})
		if err := a.view.SetSize(columns, height); err != nil {
			t.Fatal(err)
		}
		if err := a.view.SetWrap(wrap); err != nil {
			t.Fatal(err)
		}
		var ref *window
		if wrap {
			ref = full_layout(t, s, columns)
		} else {
			ref = nowrap_reference(t, s, 8192)
		}
		// the text of the row of the input at the column of the screen
		expected_row := func(row, x int) string {
			if row < 0 || row >= ref.num_rows() || x < 0 {
				return strings.Repeat(" ", columns)
			}
			text := plain(ref.rect(row, row+1, uint(x), uint(x+columns)))[0]
			return text + strings.Repeat(" ", columns-len(text))
		}
		check := func(step int, what string) {
			t.Helper()
			msg := fmt.Sprintf("step %d: wrap: %v: %s", step, wrap, what)
			if !term.defined || term.horizontal != a.smooth.horizontal || term.pos != a.smooth.pos || term.offset != a.smooth.offset {
				t.Fatalf("%s: the region is at %d shifted by %d, not %d, %d", msg, term.pos, term.offset, a.smooth.pos, a.smooth.offset)
			}
			top, x := ref.line_start(a.view.line)+a.view.skip(), a.view.X()
			for y, row := range term.rows {
				if e := expected_row(top+y, x); string(row) != e {
					t.Fatalf("%s: row %d is %#v not %#v", msg, y, string(row), e)
				}
			}
			var want []string
			// the transmitted images shown, by their id
			images := map[uint32]string{}
			for i := range ref.h.placements {
				p := &ref.h.placements[i]
				px := p.col
				if !wrap {
					px -= x
				}
				if s, ok := p.shown(px, p.row-top, columns, height, 10, 20); ok {
					if p.image != 0 {
						// a transmitted image, which the terminal must have, unless the input replaced it
						data, format, w, h, ok := a.src.ImagePixels(p.image)
						if !ok {
							continue
						}
						images[s.id] = fmt.Sprintf("f=%d,s=%d,v=%d %v", format, w, h, data)
						shown[p.image] = true
					}
					want = append(want, fmt.Sprintf("%d %d,%d %s", s.id, s.x, s.y, s.cmd))
				}
			}
			slices.Sort(want)
			if d := cmp.Diff(want, term.images_placed()); d != "" {
				t.Fatalf("%s: the images placed are not those shown:\n%s", msg, d)
			}
			for id, e := range images {
				if a := term.image(id); a != e {
					t.Fatalf("%s: image %d transmitted as %s not %s", msg, id, a, e)
				}
			}
			// the rows (columns) partly shown at the edges
			if term.horizontal {
				for side, edge := range map[int][]rune{x - 1: term.before, x + columns: term.after} {
					if (side < x) != (term.offset > 0) || (side >= x) != (term.offset < 0) {
						continue
					}
					if edge == nil {
						t.Fatalf("%s: the column at %d partly shown is not kept", msg, side)
					}
					for y := range height {
						if e := expected_row(top+y, side)[0]; edge[y] != rune(e) {
							t.Fatalf("%s: row %d of the column at %d partly shown is %c not %c", msg, y, side, edge[y], e)
						}
					}
				}
			} else if term.offset != 0 {
				row, edge := top-1, term.before
				if term.offset < 0 {
					row, edge = top+height, term.after
				}
				if e := expected_row(row, x); string(edge) != e {
					t.Fatalf("%s: row %d partly shown is %#v not %#v", msg, row, string(edge), e)
				}
			}
		}
		if err := a.draw(); err != nil {
			t.Fatal(err)
		}
		check(0, "drawn")
		for i := range 600 {
			var err error
			var what string
			switch k := r.IntN(20); {
			case k < 9:
				d := r.IntN(91) - 45
				what = fmt.Sprintf("scrolling by %d pixels", d)
				err = a.on_mouse_event(&loop.MouseEvent{Event_type: loop.MOUSE_WHEEL, Wheel: loop.WheelEvent{Unit: loop.WHEEL_UNIT_PIXELS, DY: d}})
			case k < 17:
				d := r.IntN(51) - 20
				what = fmt.Sprintf("scrolling sideways by %d pixels", d)
				err = a.on_mouse_event(&loop.MouseEvent{Event_type: loop.MOUSE_WHEEL, Wheel: loop.WheelEvent{Unit: loop.WHEEL_UNIT_PIXELS, DX: d}})
			case k == 17:
				what = "a key"
				err = a.dispatch_action("scroll_by", fmt.Sprint(r.IntN(7)-3))
			case k == 18:
				what = "the start"
				err = a.dispatch_action("scroll_to", "start")
			default:
				what = "the end"
				err = a.dispatch_action("scroll_to", "end")
			}
			if err != nil {
				t.Fatal(err)
			}
			check(i, what)
		}
		// each image is transmitted once, as no two have the same id
		if len(shown) == 0 || term.transmissions != len(shown) {
			t.Fatalf("wrap: %v: %d transmissions of %d images", wrap, term.transmissions, len(shown))
		}
	}
}

func TestAppPasteIntoSearch(t *testing.T) {
	s := NewSource()
	s.Feed([]byte("some needle\n"))
	a := new_test_app(t, s, false)
	a.input_done.Store(true)
	a.columns = 60
	if err := a.view.SetSize(60, 5); err != nil {
		t.Fatal(err)
	}
	if err := a.dispatch_action("start_search", "forward"); err != nil {
		t.Fatal(err)
	}
	// pasted text arrives a character at a time and is searched for only once
	// the paste ends, which is reported with empty text
	for _, ch := range "needle" {
		if err := a.on_text(string(ch), false, true); err != nil {
			t.Fatal(err)
		}
		if a.incremental_is_current(a.prompt) {
			t.Fatal("searched in the middle of a paste")
		}
	}
	if err := a.on_text("", false, false); err != nil {
		t.Fatal(err)
	}
	if string(a.prompt.text) != "needle" || !a.incremental_is_current(a.prompt) {
		t.Fatalf("the pasted text was not searched for: %q", string(a.prompt.text))
	}
}

func TestAppSearch(t *testing.T) {
	var b strings.Builder
	for i := range 50 {
		if i == 10 || i == 30 {
			fmt.Fprintf(&b, "%d needle\n", i)
		} else {
			fmt.Fprintf(&b, "line %d\n", i)
		}
	}
	s := NewSource()
	s.Feed([]byte(b.String()))
	a := new_test_app(t, s, false)
	a.input_done.Store(true)
	a.columns = 60
	if err := a.view.SetSize(60, 5); err != nil {
		t.Fatal(err)
	}
	key := func(name string) *loop.KeyEvent { return &loop.KeyEvent{Type: loop.PRESS, Key: name} }
	// wait for the search to find the match to go to, as the loop does
	wait_for_jump := func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for a.jump != nil {
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for the jump to a match")
			}
			time.Sleep(time.Millisecond)
			if err := a.on_wakeup(); err != nil {
				t.Fatal(err)
			}
		}
	}
	type_in := func(kind, text string) {
		t.Helper()
		action, args := "start_search", "forward"
		switch kind {
		case "?":
			args = "backward"
		case ":":
			action, args = "command_mode", ""
		}
		if err := a.dispatch_action(action, args); err != nil {
			t.Fatal(err)
		}
		if a.prompt == nil || string(a.prompt.kind) != kind {
			t.Fatalf("no %s prompt", kind)
		}
		// keys that are shortcuts are typed as text in the prompt
		ev := key("q")
		if err := a.on_key_event(ev); err != nil || ev.Handled || a.prompt == nil {
			t.Fatalf("a shortcut was used while typing: %v", err)
		}
		if err := a.on_text(text+"\n", false, false); err != nil {
			t.Fatal(err)
		}
		if string(a.prompt.text) != text {
			t.Fatalf("the text typed is %#v", string(a.prompt.text))
		}
		if err := a.on_key_event(key("ENTER")); err != nil {
			t.Fatal(err)
		}
		if a.prompt != nil {
			t.Fatal("the prompt is still there after enter")
		}
		wait_for_jump()
	}
	check := func(line int, status string) {
		t.Helper()
		if a.view.line != line {
			t.Fatalf("the view is at line %d not %d", a.view.line, line)
		}
		if st := a.status_text(""); !strings.Contains(st, status) {
			t.Fatalf("the status line %#v does not have %#v", st, status)
		}
	}
	type_in("/", "needle")
	check(10, "[needle: match 1 of 2]")
	for _, tc := range []struct {
		which    string
		expected int
	}{{"next", 30}, {"next", 10}, {"previous", 30}, {"previous", 10}} {
		if err := a.dispatch_action("next_match", tc.which); err != nil {
			t.Fatal(err)
		}
		wait_for_jump()
		check(tc.expected, "[needle: match ")
	}
	// n and N continue from the match gone to while it is shown, otherwise
	// from the top of the rows shown going forward, or their bottom going
	// backward, as less and vim do
	for _, tc := range []struct {
		scroll_to int
		which     string
		expected  int
		wrapped   string
	}{
		{8, "next", 30, ""},
		{35, "next", 10, "wrapped to the top"},
		{0, "previous", 30, "wrapped to the bottom"},
		{12, "previous", 10, ""},
		// the match in the last row shown is found going backward
		{26, "previous", 30, ""},
		// and the match gone to, shown below the top, is gone on from
		{28, "next", 10, "wrapped to the top"},
	} {
		if err := a.view.ScrollToLine(tc.scroll_to); err != nil {
			t.Fatal(err)
		}
		// as a key press does
		a.message = ""
		if err := a.dispatch_action("next_match", tc.which); err != nil {
			t.Fatal(err)
		}
		wait_for_jump()
		check(tc.expected, "[needle: match ")
		if st := a.status_text(""); strings.Contains(st, "wrapped") != (tc.wrapped != "") || !strings.Contains(st, tc.wrapped) {
			t.Fatalf("the status line %#v does not tell it wrapped: %#v", st, tc.wrapped)
		}
	}
	if err := a.view.ScrollToLine(25); err != nil {
		t.Fatal(err)
	}
	type_in("?", "NEEDLE")
	check(25, "Pattern not found: NEEDLE")
	// the message goes away with the next key
	if err := a.on_key_event(key("x")); err != nil || strings.Contains(a.status_text(""), "Pattern") {
		t.Fatalf("the message stayed: %v", err)
	}
	type_in("?", "need")
	check(10, "[need: match 1 of 2]")
	// a regular expression, case insensitive as it has no upper case letter
	if err := a.dispatch_action("start_search", "forward"); err != nil {
		t.Fatal(err)
	}
	if err := a.on_key_event(&loop.KeyEvent{Type: loop.PRESS, Key: "r", Mods: loop.CTRL}); err != nil || !a.regex {
		t.Fatalf("ctrl+r did not toggle regex: %v", err)
	}
	if err := a.on_key_event(key("ESCAPE")); err != nil || a.prompt != nil {
		t.Fatalf("esc did not close the prompt: %v", err)
	}
	type_in("/", "^3. n")
	check(30, "[^3. n: match 1 of 1]")
	a.regex = false
	type_in(":", "41")
	check(40, "")
	type_in(":", "50%")
	check(25, "")
	type_in(":", "zz")
	check(25, "Not a command: zz")
}

// The images of virtual placements are transmitted before them, unless the
// terminal has them, as with the scrollback
func TestAppTransmitsImagesOfVirtualPlacements(t *testing.T) {
	s := NewSource()
	s.Feed([]byte("a\x1b_Ga=T,U=1,i=5,f=24,s=1,v=1,c=2,r=1;AAAA\x1b\\\x1b_Ga=p,U=1,i=7,c=1,r=1\x1b\\\n"))
	a := new_test_app(t, s, false)
	term := new_sim_terminal(t, 10, 3)
	a.term = term
	a.set_size(loop.ScreenSize{WidthCells: 10, HeightCells: 4, CellWidth: 10, CellHeight: 20})
	if err := a.view.SetSize(10, 3); err != nil {
		t.Fatal(err)
	}
	if err := a.draw(); err != nil {
		t.Fatal(err)
	}
	if d := cmp.Diff([]string{"5"}, term.virtual); d != "" || term.image(5) != "f=24,s=1,v=1 [0 0 0]" {
		t.Fatalf("virtual placements of images transmitted: %v, image: %s", term.virtual, term.image(5))
	}
}

// The text of the status line, without its colors
func (self *app) status_text(pos string) string {
	return wcswidth.StripEscapeCodes(self.status_line(pos))
}
