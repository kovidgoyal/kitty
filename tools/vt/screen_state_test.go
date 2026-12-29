// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"bytes"
	"cmp"
	"compress/zlib"
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// Parse the state as it is read from a pty, in pieces
func parse_in_reads(p *Parser, state string) {
	for len(state) > 0 {
		n := min(len(state), 4096)
		p.Parse([]byte(state[:n]))
		state = state[n:]
	}
}

// The state of a screen that WriteState() must reproduce, as text, so that
// failures show what differs
func state_dump(s *Screen) string {
	var b strings.Builder
	text := func(alt bool) string {
		return s.AsText(AsTextOptions{ANSI: true, History: true, WrapMarkers: true, AlternateScreen: alt})
	}
	fmt.Fprintf(&b, "text: %q\nother text: %q\n", text(false), text(true))
	fmt.Fprintf(&b, "main: %v history: %d\n", s.IsMainLineBuf(), s.historybuf.Count())
	fmt.Fprintf(&b, "char that REP repeats: %q\n", s.last_graphic_char)
	fmt.Fprintf(&b, "cursor: %+v\nmodes: %+v\nsaved modes: %+v\n", s.Cursor, s.Modes, s.saved_modes)
	fmt.Fprintf(&b, "margins: %d %d charset: %+v\n", s.margin_top, s.margin_bottom, s.charset)
	fmt.Fprintf(&b, "savepoints: %+v %+v\n", s.main_savepoint, s.alt_savepoint)
	fmt.Fprintf(&b, "tabstops: %v %v\n", s.main_tabstops, s.alt_tabstops)
	fmt.Fprintf(&b, "key flags: %v %v\n", s.main_key_encoding_flags, s.alt_key_encoding_flags)
	fmt.Fprintf(&b, "pointer shapes: %v %v\n", s.main_pointer_shapes, s.alt_pointer_shapes)
	fmt.Fprintf(&b, "bidi: %v %v %+v\n", s.bidi_rtl, s.saved_bidi_rtl, s.main_bidi_stash)
	fmt.Fprintf(&b, "cwd: %q prompt settings: %+v\n", s.last_reported_cwd, s.prompt_settings)
	cp := s.ColorProfile
	fmt.Fprintf(&b, "colors: %+v %v %v %v %+v %+v\n", cp.Overridden, cp.ColorTable, cp.ColorTableMask, cp.TransparentColors, cp.MarkColors, cp.stack[:cp.stack_idx])
	fmt.Fprintf(&b, "extra cursors: %+v\n", s.extra_cursors)
	prompts := func(lb *LineBuf) (ans []uint8) {
		for y := range s.lines {
			ans = append(ans, lb.attrs[y].Prompt_kind())
		}
		return
	}
	fmt.Fprintf(&b, "prompts: %v %v\n", prompts(s.main_linebuf), prompts(s.alt_linebuf))
	for i := range s.historybuf.Count() {
		if pk := s.historybuf.Line(i).Attrs.Prompt_kind(); pk != 0 {
			fmt.Fprintf(&b, "history prompt %d: %d\n", i, pk)
		}
	}
	for i, g := range s.glyph_registry().glyphs {
		if g != nil {
			fmt.Fprintf(&b, "glyph %d: %q\n", i, g.key)
		}
	}
	for y := range s.lines {
		l := s.linebuf.Line(y)
		for x := range s.columns {
			if g := s.cell_registered_glyph(&l.Cells[x]); g != nil {
				fmt.Fprintf(&b, "cell %d,%d glyph %q\n", x, y, g.key)
			}
		}
	}
	tabs := func(name string, y int, cells []Cell) {
		var found []string
		for x := range cells {
			if c := &cells[x]; c.is_tab_filler() {
				found = append(found, fmt.Sprintf("%d", x))
			} else if text := s.text_of_cell(c); len(text) > 1 && text[0] == '\t' {
				found = append(found, fmt.Sprintf("%d:tab(%d)", x, text[1]))
			}
		}
		if len(found) > 0 {
			fmt.Fprintf(&b, "%s row %d tab cells: %v\n", name, y, found)
		}
	}
	for i := range s.historybuf.Count() {
		tabs("history", int(i), s.historybuf.Line(i).Cells)
	}
	for y := range s.lines {
		tabs("main", int(y), s.main_linebuf.Line(y).Cells)
		tabs("alternate", int(y), s.alt_linebuf.Line(y).Cells)
	}
	for _, gm := range []*graphics_manager{s.main_grman, s.alt_grman} {
		imgs := slices.Clone(gm.images)
		// images without an id can be recreated in any order
		first_ref := func(img *graphics_image) (ans string) {
			for _, r := range img.refs {
				ans += fmt.Sprintf("%d,%d ", r.start_row, r.start_column)
			}
			return
		}
		slices.SortFunc(imgs, func(a, b *graphics_image) int {
			return cmp.Or(cmp.Compare(a.client_id, b.client_id), cmp.Compare(a.width, b.width), cmp.Compare(a.height, b.height),
				cmp.Compare(first_ref(a), first_ref(b)))
		})
		for _, img := range imgs {
			fmt.Fprintf(&b, "image %d %d %dx%d frames: %d %d %d %d\n", img.client_id, img.client_number, img.width, img.height,
				len(img.extra_frames)+1, img.current_frame_index, img.animation_state, img.max_loops)
			d, f := gm.frame_pixels(img, &img.root_frame)
			fmt.Fprintf(&b, "  root %d %d %x transient: %v\n", img.root_frame.gap, f, d, img.root_frame.transient)
			for i := range img.extra_frames {
				d, f := gm.frame_pixels(img, &img.extra_frames[i])
				x := img.extra_frames[i]
				fmt.Fprintf(&b, "  frame %d %d %x stored: %d,%d %dx%d transient: %v base: %d\n", x.gap, f, d, x.x, x.y, x.width, x.height, x.transient,
					slices.IndexFunc(img.extra_frames, func(y graphics_frame) bool { return y.id == x.base_frame_id }))
			}
			for _, r := range img.refs {
				if r.virtual_ref_id == 0 {
					fmt.Fprintf(&b, "  ref %d at %d,%d virtual: %v %dx%d z: %d src: %v,%v,%v,%v sampling: %v offset: %d,%d\n", r.client_id, r.start_row, r.start_column,
						r.is_virtual_ref, r.num_cols, r.num_rows, r.z_index, r.src_x, r.src_y, r.src_width, r.src_height, r.sampling_mode, r.cell_x_offset, r.cell_y_offset)
					if parent := gm.img_by_internal_id(r.parent.img); parent != nil {
						var pid uint32
						if pr := parent.ref_by_internal_id(r.parent.ref); pr != nil {
							pid = pr.client_id
						}
						fmt.Fprintf(&b, "    relative to %d %d offset: %d,%d\n", parent.client_id, pid, r.parent.offset.x, r.parent.offset.y)
					}
				}
			}
		}
	}
	return b.String()
}

// A restored cursor that waits to wrap is not put there by drawing, so the char
// that REP repeats is not replaced by the one in the last cell
func TestWriteStateREPWithRestoredCursor(t *testing.T) {
	screen := func(input string) *Screen {
		s, err := NewScreen(5, 4, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		new_test_parser(s).Parse([]byte(input))
		return s
	}
	a := screen("\x1b[1;5Ha\x1b7b\x1b[3;1Hz\x1b[2;3Hc\x1b8")
	if b := screen(a.WriteState(test_token)); b.last_graphic_char != a.last_graphic_char {
		t.Fatalf("REP repeats %q instead of %q", b.last_graphic_char, a.last_graphic_char)
	}
}

// The screen that parsed input and a new screen of the same size that parsed
// its state are in the same state. Returns false without checking when the
// cursor waits to wrap after a blank cell, which a new screen gets as a space,
// as the cursor gets there by drawing the cell.
// The cells and attributes of the rows of both screens and of the history,
// which the text in state_dump() does not fully show, such as whether a cell is
// empty or has a space, and the style of the cells at the end of a row
func cells_dump(s *Screen) string {
	var b strings.Builder
	original := s.linebuf
	defer func() { s.linebuf = original }()
	for _, lb := range []*LineBuf{s.main_linebuf, s.alt_linebuf} {
		s.linebuf = lb
		first := 0
		if lb == s.main_linebuf {
			first = -int(s.historybuf.Count())
		}
		for y := first; y < int(s.lines); y++ {
			line := s.range_line(y)
			fmt.Fprintf(&b, "row %d prompt: %d bidi: %d:", y, line.Attrs.Prompt_kind(), line.Attrs.Bidi_stamp())
			for x := range line.Cells {
				c := &line.Cells[x]
				text, id := string(s.text_of_cell(c)), c.W1.Hyperlink_id()
				link := ""
				// an empty cell with a hyperlink is written as a space
				if id != 0 && (c.Ch == 0 || text == " ") {
					text = " "
				} else if id != 0 {
					link = s.Hyperlinks.Get(id, false)
				}
				fmt.Fprintf(&b, " [%q %+v %q", text, *line.Style(uint(x)), link)
				if c.W2.Is_multicell() != 0 {
					fmt.Fprintf(&b, " multicell: %d %d %d,%d", c.W1.Scale(), c.W2.Width(), c.W2.X(), c.W2.Y())
				}
				if c.W1.Next_char_was_wrapped() != 0 {
					b.WriteString(" wrapped")
				}
				b.WriteString("]")
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func check_state_round_trip(t *testing.T, name string, cols, lines, scrollback uint, input string) bool {
	t.Helper()
	screen := func() *Screen {
		s, err := NewScreen(cols, lines, scrollback)
		if err != nil {
			t.Fatal(err)
		}
		s.CellWidth, s.CellHeight = 10, 20
		s.Output = &strings.Builder{}
		// release the glyphs of the screen now, rather than when it is garbage collected at some unspecified time,
		// which changes the global glyph memory under tests that check it, such as TestScreenCloseReleasesGlyphs
		t.Cleanup(s.Close)
		return s
	}
	a := screen()
	new_test_parser(a).Parse([]byte(input))
	if a.Cursor.X >= a.columns && !a.linebuf.Line(min(a.Cursor.Y, a.lines-1)).Cells[a.columns-1].HasText() {
		return false
	}
	// also with every image that can be transmitted blank and filled later
	for _, state := range []string{a.WriteState(test_token), a.write_state(test_token, 0, nil)} {
		b := screen()
		parse_in_reads(new_test_parser(b), state)
		if _, _, ok := a.cell_for_last_graphic_char(); !ok {
			// it cannot be reproduced, see last_graphic_char()
			b.last_graphic_char = a.last_graphic_char
		}
		if want, got := state_dump(a)+cells_dump(a), state_dump(b)+cells_dump(b); want != got {
			wl, gl := strings.Split(want, "\n"), strings.Split(got, "\n")
			for i := range min(len(wl), len(gl)) {
				if wl[i] != gl[i] {
					t.Fatalf("%s (%dx%d, scrollback %d): the state of the screen is not reproduced\ninput: %q\nstate: %q\nwant: %s\ngot:  %s", name, cols, lines, scrollback, input, state, wl[i], gl[i])
				}
			}
			t.Fatalf("%s: the state of the screen is not reproduced\ninput: %q\nwant:\n%s\ngot:\n%s", name, input, want, got)
		}
	}
	return true
}

func TestWriteState(t *testing.T) {
	px := func(n int, seed byte) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = seed + byte(i)
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	glyph := fmt.Sprintf("\x1b_25a1;r;cp=%x;fmt=vg;vb=0 0 24.5 24;fit=cover;align=start,end;fill=nonzero,fg:M0 0H12V12Z\x1b\\", glyph_block_first+5)
	for _, c := range []struct {
		name                    string
		cols, lines, scrollback uint
		input                   string
	}{
		{"empty", 10, 4, 10, ""},
		{"text", 10, 4, 10, "hello\r\n\x1b[31;1mred\x1b[m \x1b[4:3;58:5:9mcurly\r\n日本語 🎉x"},
		{"wrapped lines and history", 6, 3, 5, "abcdefghijklmnop\r\n1\r\n2\r\n3\r\nlast line that wraps"},
		{"pending wrap", 5, 3, 5, "abcde"},
		{"pending wrap after a wide char", 6, 3, 5, "abcd日"},
		{"blank cells with style", 10, 3, 5, "a\x1b[44m\x1b[3X\x1b[5Cb\x1b[m\r\n\x1b[42m\x1b[K"},
		{"blank last cell of a wrapped row", 5, 3, 5, "abcd\x1b[41m\x1b[X\x1b[5Gxyz"},
		{"alternate screen", 10, 4, 10, "main\r\n\x1b[?1049h\x1b[2Jalt\x1b[2;3H\x1b[?25l"},
		{"modes", 10, 4, 10, "\x1b[4h\x1b[20h\x1b[?1h\x1b[?5h\x1b[?7l\x1b[?1002h\x1b[?1006h\x1b[?2004h\x1b[?1004h\x1b[?2031h\x1b[?2048h\x1b[?2033h\x1b[>5u\x1b[?737769l"},
		{"saved modes", 10, 4, 10, "\x1b[?1h\x1b[?7l\x1b[?s\x1b[?1l\x1b[?7h"},
		{"saved IME mode", 10, 4, 10, "\x1b[?8441l\x1b[?s\x1b[?8441h"},
		{"multiline chars whose first rows are not on the screen", 20, 8, 10, "\x1b]66;s=5:n=1:d=2;long t\x1b\\"},
		{"pending wrap after a multiline char", 5, 5, 10, "\x1b]66;s=5;ab\x1b\\"},
		{"pending wrap after the lower rows of a multiline char", 6, 5, 10, "\x1b]66;s=3;ab\x1b\\\x1b[2;6H\x1b[C\x1b[1;1H\x1b[2;4H\x1b]66;s=3:w=1:y=1;b\x1b\\"},
		{"saved cursor waiting to wrap in a line that continues", 5, 3, 5, "\x1b[1;5H~\x1b7~\x1b[1;1Hx"},
		{"cursor restored to wait to wrap in a line that continues", 5, 3, 5, "\x1b[1;5H~\x1b7~\x1b[1;1Hx\x1b8"},
		{"restored cursor with modes changed since it was saved", 5, 3, 5, "\x1b[?7l\x1b[1;5H~\x1b7\x1b[?7h~\x1b[1;1H\x1b8\x1b[?7h"},
		{"scaled text wrapping past its own lower rows", 6, 4, 0, "\x1b[2;2H\x1b]66;s=4:n=1:d=2;fg\x1b\\"},
		{"text before scaled text that wraps past rows", 6, 5, 2, "a\x1b]66;s=4:n=1:d=2;fg\x1b\\"},
		{"text before scaled text that wraps on a narrow screen", 4, 2, 0, "~\x1b]66;s=2:n=1:d=2;hij\x1b\\"},
		{"part of scaled text with nothing above it after a wrapped line", 3, 4, 3, "\x1b[4;2H\x1b]66;s=2:w=1:y=1;b\x1b\\svu\\\x1b82X日"},
		// cells are left empty in rows that are in the history, or are wrapped past
		{"wide chars wrapped on a narrow screen", 2, 2, 0, "\x1b[1;5H🎉🎉"},
		{"wide char repeated after its row scrolled", 2, 2, 0, "日\x1b[T\x1b[3b"},
		{"empty cell before a wide char on the next row", 2, 3, 0, "\x1b[2;2H日abcdefg"},
		{"empty cells before text of an explicit width", 2, 2, 0, "\x1b[3;4H\x1b]66;w=2;k\x1b\\日"},
		{"scaled text that scrolled the screen", 6, 4, 0, "\x1b]66;s=4:n=1:d=2;fg\x1b\\"},
		{"scaled text of two sizes", 4, 2, 0, "\x1b]66;s=2:n=1:d=2;hij\x1b\\\x1b[4;2H\t\x1b]66;s=2;ab\x1b\\"},
		{"lower part of scaled text before scaled text", 6, 2, 0, "\x1b]66;s=2:w=1:y=1;b\x1b\\\x1b]66;s=2:n=1:d=2;hij\x1b\\\x1b[@"},
		{"lower part of scaled text erased before scaled text", 3, 3, 0, "\x1b]66;s=2:w=1:y=1;b\x1b\\\x1b[1K\x1b]66;s=3;c\x1b\\"},
		{"image before scaled text", 4, 5, 0, "\x1b_Ga=T,f=24,s=1,v=1,i=5,c=2,r=2,q=2;AAAA\x1b\\\x1b]66;s=4:n=1:d=2;fg\x1b\\"},
		{"empty cell with a hyperlink", 3, 2, 0, "\x1b]8;;http://a\x1b\\🎉\b\x1b[K\t"},
		{"flag before empty cells with a hyperlink", 2, 4, 0, "\x1b]8;;http://a\x1b\\🇮\b\x1b[@abcdefg"},
		{"empty cell of a row with no text after styled scaled text", 5, 3, 0, "\x1b[44m\x1b]66;s=2;ab\x1b\\ \t"},
		{"empty cell of a row with no text after unstyled text", 5, 3, 2, "\x1b[41m\x1b]66;s=2;ab\x1b\\c\x1b[m\t"},
		{"bidi row started by a wide char that wraps after empty cells", 5, 2, 0, "日本❤️\x1b[8h\x1b[3b"},
		{"margins and origin mode", 10, 6, 10, "abc\x1b[2;5r\x1b[?6h\x1b[2;3Hx"},
		{"saved cursor in origin mode", 10, 6, 10, "abc\x1b[2;5r\x1b[?6h\x1b[3;3H\x1b7\x1b[?6l\x1b[r\x1b[H"},
		{"saved cursor waiting to wrap after a blank cell", 5, 3, 5, "abcde\x1b7\x1b[1;5H\x1b[X\x1b[H"},
		{"inserted chars", 10, 3, 5, "abc\tx\x1b[1G\x1b[44m\x1b[2@\x1b[m\r\n\x1b[5Gdef\x1b[3G\x1b[@"},
		{"tabs", 12, 3, 5, "a\tb\r\n\x1b[44m\t\x1b[m\tc\x1b[3g\x1b[4G\x1bH\r\n\tx"},
		{"tabstops", 20, 3, 5, "\x1b[3g\x1b[4GH\x1bH\x1b[11G\x1bH"},
		{"savepoints and charsets", 10, 4, 10, "\x1b[3;4H\x1b[7m\x1b(0\x1b7\x1b[m\x1b(B\x1b[H\x1b)0\x0e"},
		{"colors", 10, 4, 10, "\x1b]10;#123456\x1b\\\x1b]4;5;#abcdef\x1b\\\x1b[#P\x1b]11;#654321\x1b\\\x1b]21;cursor=#ff0000\x1b\\"},
		{"transparent colors in the color stack", 10, 4, 10, "\x1b]21;transparent_background_color1=#ff0000\x1b\\\x1b]30001\x1b\\\x1b]21;transparent_background_color1\x1b\\"},
		{"pointer shapes and cwd", 10, 4, 10, "\x1b]22;>wait\x1b\\\x1b]22;>text\x1b\\\x1b]7;file://host/tmp\x1b\\"},
		{"hyperlink", 10, 4, 10, "\x1b]8;;http://a.com\x1b\\link\x1b]8;;\x1b\\ \x1b]8;id=x;http://b.com\x1b\\open"},
		{"bidi", 10, 4, 10, "\x1b[8h\x1b[?2501h\x1b[1 k"},
		{"prompts", 10, 4, 10, "\x1b]133;A;redraw=0\x1b\\$ ls\r\n\x1b]133;C\x1b\\a\r\nb\r\n\x1b]133;A;redraw=0\x1b\\$ for x\r\n\x1b]133;A;k=s;redraw=0\x1b\\> do\r\n"},
		{"extra cursors", 10, 5, 10, "\x1b[>1;2:2:3:4:5 q\x1b[>29;2:1:1 q\x1b[>3;4:3:3:4:4 q\x1b[>30;2:1:2:3 q\x1b[>40;5:7 q"},
		{"registered glyphs", 10, 4, 10, glyph + "a" + string(rune(glyph_block_first+5)) + "b"},
		{"images", 20, 6, 50, "hello\r\n" +
			"\x1b_Ga=T,f=32,s=2,v=2,i=7,p=3,c=3,r=2,z=-1,q=2;" + px(16, 1) + "\x1b\\after\r\n" +
			"\x1b[3C\x1b_Ga=T,f=24,s=1,v=1,q=2,C=1;" + px(3, 50) + "\x1b\\x\r\n" +
			"\x1b_Ga=t,f=32,s=1,v=1,i=9,q=2;" + px(4, 90) + "\x1b\\" +
			"\x1b_Ga=f,i=9,f=32,s=1,v=1,z=40,q=2;" + px(4, 120) + "\x1b\\" +
			"\x1b_Ga=a,i=9,s=3,v=2,q=2\x1b\\" +
			"\x1b_Ga=p,i=9,U=1,c=2,r=1,q=2\x1b\\" + strings.Repeat("line\r\n", 8)},
		{"animation gaps", 10, 4, 10, "\x1b_Ga=t,f=24,s=1,v=1,i=1,q=2;" + px(3, 1) + "\x1b\\" +
			"\x1b_Ga=f,i=1,f=24,s=1,v=1,z=-1,q=2;" + px(3, 2) + "\x1b\\\x1b_Ga=f,i=1,f=24,s=1,v=1,z=70,q=2;" + px(3, 3) + "\x1b\\" +
			"\x1b_Ga=a,i=1,r=1,z=500,q=2\x1b\\" +
			// an image with a single frame can also have a gap
			"\x1b_Ga=t,f=24,s=1,v=1,i=2,q=2;" + px(3, 4) + "\x1b\\\x1b_Ga=a,i=2,r=1,z=30,q=2\x1b\\"},
		{"animation state with a single frame", 10, 4, 10, "\x1b_Ga=t,f=24,s=1,v=1,i=1,q=2;" + px(3, 1) + "\x1b\\\x1b_Ga=a,i=1,s=2,q=2\x1b\\" +
			"\x1b_Ga=t,f=24,s=1,v=1,i=2,q=2;" + px(3, 2) + "\x1b\\\x1b_Ga=a,i=2,v=3,q=2\x1b\\"},
		// the id of the image with number 5 is 2, which a new screen gives it while an image has id 1
		{"images with numbers", 10, 4, 10, "\x1b_Ga=t,f=24,s=1,v=1,i=1,q=2;" + px(3, 1) + "\x1b\\\x1b_Ga=t,f=24,s=1,v=1,I=5,q=2;" + px(3, 2) + "\x1b\\" +
			"\x1b_Ga=d,d=I,i=1,q=2\x1b\\\x1b_Ga=T,f=24,s=1,v=1,i=3,q=2;" + px(3, 3) + "\x1b\\"},
		{"relative placements", 20, 6, 10, "\x1b_Ga=t,f=24,s=1,v=1,i=3,q=2;" + px(3, 1) + "\x1b\\\x1b_Ga=t,f=24,s=1,v=1,i=2,q=2;" + px(3, 2) + "\x1b\\" +
			"\x1b[2;4H\x1b_Ga=T,f=24,s=1,v=1,i=1,p=1,q=2;" + px(3, 3) + "\x1b\\\x1b_Ga=p,i=2,p=2,P=1,Q=1,H=2,V=1,q=2\x1b\\" +
			"\x1b[5;1H\x1b_Ga=p,i=3,p=7,P=2,Q=2,H=-1,V=2,q=2\x1b\\\x1b_Ga=p,i=3,p=8,P=1,H=3,q=2\x1b\\"},
		// the rows of the line that scroll into the history before it ends have an image and a mark
		{"wrapped line taller than the screen", 5, 3, 10, "x\x1b_Ga=T,f=24,s=1,v=1,i=1,C=1,q=2;" + px(3, 1) + "\x1b\\abcdefghij\x1b]133;C\x1b\\klmnopqrstuvwxy" +
			"\x1b_Ga=T,f=24,s=1,v=1,i=2,C=1,q=2;" + px(3, 2) + "\x1b\\z"},
		{"images that are not sampled outside their source rectangle", 20, 6, 50, "\x1b_Ga=T,f=24,s=2,v=2,i=1,x=1,w=1,c=4,k=1,q=2;" + px(12, 1) +
			"\x1b\\\x1b_Ga=T,f=24,s=2,v=2,i=2,U=1,c=2,r=1,k=2,q=2;" + px(12, 2) + "\x1b\\\x1b_Ga=p,i=1,p=5,k=2,q=2\x1b\\"},
		{"images on the alternate screen", 20, 6, 50, "\x1b[?1049h\x1b_Ga=T,f=24,s=1,v=1,i=4,q=2;" + px(3, 7) + "\x1b\\"},
	} {
		if !check_state_round_trip(t, c.name, c.cols, c.lines, c.scrollback, c.input) {
			t.Fatalf("%s: not checked", c.name)
		}
	}
}

// Tabs that sending a tab again cannot recreate, as they are split between lines by a resize, are in the last column or
// have had their cells changed
func TestWriteStateTabs(t *testing.T) {
	screen := func(cols uint) *Screen {
		s, err := NewScreen(cols, 6, 20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	for name, input := range map[string]string{
		"tab":                "abc\tZ",
		"styled":             "abc\x1b[44m\tZ\x1b[m",
		"hyperlink":          "\x1b]8;;http://a.com\x1b\\abc\tZ\x1b]8;;\x1b\\",
		"two tabs":           "a\t\tb",
		"in the last column": "abcdefghij\x1b[1;20H\x08\t",
		"typed over":         "abc\tZ\x1b[1;6H Q",
		"inserted chars":     "abc\tZ\x1b[1;1H\x1b[3@",
		"deleted tab cell":   "abc\tZ\x1b[1;4H\x1b[P",
		"in the history":     "abc\tZ\r\n1\r\n2\r\n3\r\n4\r\n5\r\n6\r\n7",
	} {
		for cols := uint(2); cols <= 20; cols++ {
			a := screen(20)
			new_test_parser(a).Parse([]byte(input))
			if err := a.Resize(6, cols); err != nil {
				t.Fatal(err)
			}
			state := a.WriteState(test_token)
			b := screen(cols)
			new_test_parser(b).Parse([]byte(state))
			check := func(when string) {
				t.Helper()
				// the cells and the text of the rows, and what is copied
				dump := func(s *Screen) string {
					_, rows, _ := strings.Cut(state_dump(s), "text: ")
					var tab_rows []string
					for _, line := range strings.Split(rows, "\n") {
						if strings.Contains(line, "tab cells") {
							tab_rows = append(tab_rows, line)
						}
					}
					return fmt.Sprintf("%q %q", s.AsText(AsTextOptions{History: true}), tab_rows)
				}
				if want, got := dump(a), dump(b); want != got {
					t.Fatalf("%s (%d columns) %s: want: %s got: %s\nstate: %q", name, cols, when, want, got, state)
				}
			}
			check("restored")
			for _, s := range []*Screen{a, b} {
				if err := s.Resize(6, 20); err != nil {
					t.Fatal(err)
				}
			}
			check("widened again")
		}
	}
}

// The text and images after a resize or a change of the size of a cell are reproduced, and behave the same when the
// screen is resized again
func TestWriteStateAfterResize(t *testing.T) {
	img := func(id, width, height int, keys string) string {
		return fmt.Sprintf("\x1b_Ga=T,f=24,s=%d,v=%d,i=%d,C=1,q=2%s;%s\x1b\\", width, height, id, keys, base64.StdEncoding.EncodeToString(make([]byte, 3*width*height)))
	}
	ph := string(rune(image_placeholder_char))
	for _, c := range []struct {
		name                    string
		cols, lines, scrollback uint
		input                   string
		new_cols, new_lines     uint
		cell_width, cell_height uint
		num_layers              int
	}{
		{name: "blanks at the end of wrapped rows", cols: 20, lines: 5, scrollback: 10, input: "ab\x1b[15Gcd\r\n\x1b[31mx\x1b[11Gy", new_cols: 5, new_lines: 5, cell_width: 10, cell_height: 20},
		{name: "image after wrapped text", cols: 20, lines: 5, scrollback: 10, input: "abcdefghijkl" + img(1, 10, 20, "") + "\x1b[1;4H" + img(2, 10, 20, ""), new_cols: 5, new_lines: 5, cell_width: 10, cell_height: 20, num_layers: 2},
		{name: "image kept in view", cols: 20, lines: 5, scrollback: 10, input: "\x1b[2;18H" + img(1, 30, 20, ""), new_cols: 9, new_lines: 5, cell_width: 10, cell_height: 20, num_layers: 1},
		{name: "image that is past the right edge", cols: 20, lines: 5, scrollback: 10, input: "ab\x1b[1;18H" + img(1, 30, 20, "") + "\x1b[2;1H" + img(2, 10, 20, ""), new_cols: 9, new_lines: 5, cell_width: 10, cell_height: 20, num_layers: 1},
		{name: "larger cells", cols: 20, lines: 5, scrollback: 10, input: "a" + img(1, 40, 20, "") + "\x1b[2;2H" + img(2, 20, 60, "") + "\x1b[2;8H" + img(3, 20, 60, ",X=5,Y=10,c=3,r=2"), new_cols: 20, new_lines: 5, cell_width: 15, cell_height: 30, num_layers: 3},
		{name: "size of the cells is known later", cols: 20, lines: 5, scrollback: 10, input: "\x1b[2;2H" + img(1, 40, 20, ""), new_cols: 20, new_lines: 5, num_layers: 1},
		{name: "placeholders for an image without a size in cells", cols: 20, lines: 5, scrollback: 10, input: img(42, 40, 20, ",U=1") + "\x1b[38;5;42m" + ph + "\u0305\u0305" + ph + ph + ph + "\x1b[m", new_cols: 3, new_lines: 5, cell_width: 20, cell_height: 40, num_layers: 2},
	} {
		screen := func(cols, lines, cell_width, cell_height uint) *Screen {
			s, err := NewScreen(cols, lines, c.scrollback)
			if err != nil {
				t.Fatal(err)
			}
			s.CellWidth, s.CellHeight = cell_width, cell_height
			s.Output = &strings.Builder{}
			t.Cleanup(s.Close)
			return s
		}
		a := screen(c.cols, c.lines, 10, 20)
		if c.cell_width == 0 {
			a = screen(c.cols, c.lines, 0, 0)
			c.cell_width, c.cell_height = 10, 20
		}
		new_test_parser(a).Parse([]byte(c.input))
		if err := a.Resize(c.new_lines, c.new_cols); err != nil {
			t.Fatal(err)
		}
		a.SetCellSize(c.cell_width, c.cell_height)
		b := screen(c.new_cols, c.new_lines, c.cell_width, c.cell_height)
		state := a.WriteState(test_token)
		parse_in_reads(new_test_parser(b), state)
		check := func(when string, num_layers int) {
			t.Helper()
			text := func(s *Screen) string {
				return s.AsText(AsTextOptions{ANSI: true, History: true, WrapMarkers: true})
			}
			if want, got := text(a), text(b); want != got {
				t.Errorf("%s: %s: text: want: %q got: %q", c.name, when, want, got)
			}
			layers := func(s *Screen) []image_render_data {
				s.UpdateLineGraphics()
				ans := s.grman.update_layers(0, 0, -1, -1, 2/float32(s.columns), 2/float32(s.lines), s.columns, s.lines, s.cell_pixel_size(), nil)
				// those past the right edge are not drawn
				return slices.DeleteFunc(ans, func(l image_render_data) bool { return l.dest_rect.left >= 0.9999 })
			}
			want, got := layers(a), layers(b)
			if len(want) != num_layers || len(got) != num_layers {
				t.Fatalf("%s: %s: number of layers: want: %d original: %d got: %d\nstate: %q", c.name, when, num_layers, len(want), len(got), state)
			}
			for i := range want {
				w, g := want[i].dest_rect, got[i].dest_rect
				for _, x := range [][2]float32{{w.left, g.left}, {w.top, g.top}, {w.right, g.right}, {w.bottom, g.bottom}} {
					if diff := x[0] - x[1]; diff > 0.0001 || diff < -0.0001 {
						t.Errorf("%s: %s: layer %d: want: %v got: %v", c.name, when, i, w, g)
						break
					}
				}
			}
		}
		check("after the resize", c.num_layers)
		if c.name == "image kept in view" || c.name == "image that is past the right edge" {
			continue // where these were is not reproduced
		}
		for _, s := range []*Screen{a, b} {
			if err := s.Resize(c.lines, c.cols); err != nil {
				t.Fatal(err)
			}
		}
		if strings.Contains(c.input, ph) {
			c.num_layers = 1 // they are joined again
		}
		check("after another resize", c.num_layers)
	}
}

// The pager history is reproduced, also when the history is not full: the
// oldest line of the history continues the pager history, and has a mark
func TestWriteStatePagerHistory(t *testing.T) {
	img := "\x1b_Ga=T,f=24,s=1,v=1,i=1,C=1,q=2;" + base64.StdEncoding.EncodeToString([]byte{1, 2, 3}) + "\x1b\\"
	for _, c := range []struct {
		name        string
		cols, lines uint
		input       string
		// when not zero, the screen is resized to this many columns after the input, and the input after it is parsed
		resize_cols uint
		after       string
		// whether the history is not full, see push_pager_history()
		not_full bool
	}{
		{name: "oldest line continues the pager history", cols: 5, lines: 2, input: "abcdefghijk\x1b]133;C\x1b\\l\r\n1\r\n2\r\n3"},
		{name: "marks of rows of the pager history that continue the row above", cols: 5, lines: 2,
			input: "\x1b]133;A\x1b\\abcdefghij\x1b]133;C\x1b\\kl\r\n\x1b]133;A\x1b\\$ abcdefg\x1b]133;A;k=s\x1b\\h\r\n1\r\n2\r\n3\r\n4"},
		{name: "history not full after lines were taken back from it", cols: 5, lines: 2,
			input: "p1\r\np2\r\np3\r\nh1\r\nh2\r\n\x1b[31mabcdefg\r\n\x1b]133;A\x1b\\$ x\x1b[2+T", not_full: true},
		{name: "history not full after the screen was made wider", cols: 5, lines: 3,
			input: "p1\r\np2\r\np3\r\nh1\r\nabcdefghij\r\nk\r\n" + img + "s1\r\ns2", resize_cols: 10, not_full: true},
		{name: "image, wrapped line and scaled text at the bottom of the history", cols: 6, lines: 3,
			input: "p1\r\np2\r\np3\r\nh1\r\n" + img + "abcdefghij\x1b]66;s=2;W\x1b\\x\r\n\r\nl1\r\nl2\x1b[2+T", not_full: true},
		{name: "alternate screen in use", cols: 5, lines: 2,
			input: "p1\r\np2\r\np3\r\nh1\r\nh2\r\ns1\r\ns2\x1b[2+T\x1b[?1049halt", not_full: true},
	} {
		screen := func() *Screen {
			s, err := NewScreen(c.cols, c.lines, 2)
			if err != nil {
				t.Fatal(err)
			}
			s.CellWidth, s.CellHeight = 10, 20
			s.Output = &strings.Builder{}
			s.SetScrollbackPagerHistorySize(4096)
			return s
		}
		a := screen()
		new_test_parser(a).Parse([]byte(c.input))
		if c.resize_cols != 0 {
			if err := a.Resize(c.lines, c.resize_cols); err != nil {
				t.Fatal(err)
			}
			new_test_parser(a).Parse([]byte(c.after))
		}
		if a.historybuf.pagerhist.len() == 0 {
			t.Fatalf("%s: there is no pager history", c.name)
		}
		if not_full := a.historybuf.count < a.historybuf.ynum; not_full != c.not_full {
			t.Fatalf("%s: the history is not full: %v", c.name, not_full)
		}
		b := screen()
		if c.resize_cols != 0 {
			if err := b.Resize(c.lines, c.resize_cols); err != nil {
				t.Fatal(err)
			}
		}
		parse_in_reads(new_test_parser(b), a.WriteState(test_token))
		if c.resize_cols != 0 {
			// The pager history of a has the form it is rewrapped to, that
			// of b has rows of the width of the screen, so only their text is
			// the same
			if want, got := a.pager_history_text(false, false), b.pager_history_text(false, false); want != got {
				t.Fatalf("%s: the pager history is not reproduced\nwant: %q\ngot:  %q", c.name, want, got)
			}
			a.historybuf.pagerhist.clear()
			b.historybuf.pagerhist.clear()
		}
		if want, got := state_dump(a), state_dump(b); want != got {
			t.Fatalf("%s: the state of the screen is not reproduced\ninput: %q\nwant:\n%s\ngot:\n%s", c.name, c.input, want, got)
		}
	}
}

// The pager history keeps only its last bytes, so it starts in the middle of a
// row, which is dropped, rather than drawn with the escape code it can start
// in the middle of
func TestWriteStatePagerHistoryCut(t *testing.T) {
	cut_in_escape_code := false
	for size := uint(40); size < 80; size++ {
		screen := func() *Screen {
			s, err := NewScreen(5, 2, 2)
			if err != nil {
				t.Fatal(err)
			}
			s.CellWidth, s.CellHeight = 10, 20
			s.Output = &strings.Builder{}
			s.SetScrollbackPagerHistorySize(size)
			return s
		}
		a, b := screen(), screen()
		new_test_parser(a).Parse([]byte(strings.Repeat("\x1b[31mab\x1b[1mcd\r\n", 10) + "x"))
		ph := string(a.ScrollbackPagerHistory(false))
		if strings.HasPrefix(ph, "\x1b[m") {
			continue
		}
		start, _, _ := strings.Cut(ph, "\r")
		cut_in_escape_code = cut_in_escape_code || strings.Contains(start, "m") && !strings.Contains(start, "\x1b")
		parse_in_reads(new_test_parser(b), a.WriteState(test_token))
		if want, got := ph[strings.Index(ph, "\r\n")+2:], string(b.ScrollbackPagerHistory(false)); want != got {
			t.Fatalf("size %d: the pager history is not reproduced\nwant: %q\ngot:  %q", size, want, got)
		}
		a.historybuf.pagerhist.clear()
		b.historybuf.pagerhist.clear()
		if want, got := state_dump(a), state_dump(b); want != got {
			t.Fatalf("size %d: the state of the screen is not reproduced\nwant:\n%s\ngot:\n%s", size, want, got)
		}
	}
	if !cut_in_escape_code {
		t.Fatal("the pager history was never cut in an escape code")
	}
}

// Random input made of pieces that escape codes can reproduce, not, for
// example, combining chars after a cursor movement, which would be segmented
// differently when drawn again, or hyperlinks, which blank cells cannot have
// when they are drawn, or origin mode, with which the cursor can be above the
// scroll region, where it cannot be moved to with origin mode on, or
// inserting chars, which can move a tab to the last cell, where a tab cannot
// be drawn
func TestWriteStateRandom(t *testing.T) {
	pieces := []string{
		"hello", "x", " ", "日本", "🎉", "\r\n", "\r", "\n", "\b", "\t", "\x1b[m", "\x1b[1;31m", "\x1b[44m", "\x1b[7m", "\x1b[4:3m",
		"\x1b[H", "\x1b[3;4H", "\x1b[2A", "\x1b[3C", "\x1b[K", "\x1b[1K", "\x1b[2J", "\x1b[J", "\x1b[2X", "\x1b[P",
		"\x1b[L", "\x1b[M", "\x1b[S", "\x1b[T", "\x1bM", "\x1bD", "\x1b[2;4r", "\x1b[r", "\x1b[?7l", "\x1b[?7h",
		"\x1b[4h", "\x1b[4l", "\x1b7", "\x1b8", "\x1b[?1049h", "\x1b[?1049l", "\x1b[?25l", "\x1b[3 q", "\x1bH", "\x1b[g", "\x1b(0", "\x1b(B",
		"\x1b[3b", "\x1b]133;A\x1b\\", "\x1b]133;C\x1b\\", "\x1b]4;3;#102030\x1b\\", "\x1b[#P", "\x1b[#Q",
	}
	r := rand.New(rand.NewPCG(1, 2))
	checked := 0
	for i := range 300 {
		var sb strings.Builder
		for range 5 + r.IntN(60) {
			sb.WriteString(pieces[r.IntN(len(pieces))])
		}
		if check_state_round_trip(t, fmt.Sprintf("random %d", i), uint(3+r.IntN(12)), uint(2+r.IntN(6)), uint(r.IntN(8)), sb.String()) {
			checked++
		}
	}
	if checked < 270 {
		t.Fatalf("only %d of the random cases were checked", checked)
	}
}

// Catching up in the middle of the input: a screen that parsed the start of
// it, and a new screen that parsed its state and the bytes of the escape code
// or char it had not finished, parse the rest of the input to the same state
// with the same replies, for every point the input can be cut at
func TestWriteStateMidStream(t *testing.T) {
	img := base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4})
	for _, input := range []string{
		"a🎉b日本\x1b[31mred\x1b[m e\u0301x \U0001F1FA\U0001F1F8!\r\n",
		"\x1b]8;id=1;http://a.com\x1b\\link\x1b]8;;\x1b\\ \x1b]2;title\x07\x1b]10;?\x1b\\\x1b[6n\x1b[c",
		"\x1b[?1049h\x1b[2;3Hx\x1b7\x1b[?1049l\x1bP+q544e\x1b\\\x1b[>1u\x1b[?u",
		"\x1b_Ga=T,f=32,s=1,v=1,i=3,q=2;" + img + "\x1b\\x\x1b]133;A\x1b\\$ \x1b]133;C\x1b\\\x1b(0lqk\x1b(B",
		"\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("copied text")) + "\x1b\\\x1b]52;c;?\x07",
		// REP repeats the char drawn last, before the catch up
		"xy\x1b[2;5H\x1b[3b\x1b[3;1H日\x1b[H\x1b[2b",
		// a compressed image sent in chunks and displayed, with replies
		func() string {
			var z bytes.Buffer
			zw := zlib.NewWriter(&z)
			_, _ = zw.Write(bytes.Repeat([]byte{9, 8, 7, 6}, 4*3))
			_ = zw.Close()
			enc := base64.StdEncoding.EncodeToString(z.Bytes())
			n := (len(enc) / 3) &^ 3
			return "ab\x1b_Ga=T,f=32,s=4,v=3,i=9,o=z,m=1;" + enc[:n] + "\x1b\\\x1b_Gm=1;" + enc[n:2*n] + "\x1b\\\x1b_Gm=0;" + enc[2*n:] + "\x1b\\cd"
		}(),
		// an image with a number sent in chunks, whose reply has its id and number
		"\x1b_Ga=T,f=24,s=2,v=1,I=7,m=1;" + base64.StdEncoding.EncodeToString([]byte{1, 2, 3}) + "\x1b\\x\x1b_Gm=0;" + base64.StdEncoding.EncodeToString([]byte{4, 5, 6}) + "\x1b\\y",
		// an image sent in chunks, with a catch up between them
		// a chunked query, which is replied to, and one that fails, with file data
		"\x1b_Ga=q,f=24,s=2,v=1,i=7,m=1;AQID\x1b\\x\x1b_Gm=0;BAUG\x1b\\y",
		"\x1bP@kitty-image|tk|f0123456789abcdef|a=q,f=100,i=7,m=1;" + base64.StdEncoding.EncodeToString([]byte("not a")) + "\x1b\\x\x1bP@kitty-image|tk|F0123456789abcdef|m=0;" + base64.StdEncoding.EncodeToString([]byte(" PNG")) + "\x1b\\y",
		"\x1b_Ga=T,f=24,s=2,v=1,i=7,q=2,m=1;" + base64.StdEncoding.EncodeToString([]byte{1, 2, 3}) + "\x1b\\x\x1b_Gm=0;" + base64.StdEncoding.EncodeToString([]byte{4, 5, 6}) + "\x1b\\y",
	} {
		for i := range 2 * (len(input) + 1) {
			// the start is parsed at once, then a byte at a time, as it can arrive
			bytewise := i > len(input)
			i %= len(input) + 1
			screen := func() (*Screen, *Parser, *strings.Builder) {
				s, err := NewScreen(10, 4, 10)
				if err != nil {
					t.Fatal(err)
				}
				s.CellWidth, s.CellHeight = 10, 20
				out := &strings.Builder{}
				s.Output = out
				return s, new_test_parser(s), out
			}
			a, ap, aout := screen()
			ap.KeepUnfinished = true
			if bytewise {
				for j := range i {
					ap.Parse([]byte{input[j]})
				}
			} else {
				ap.Parse([]byte(input[:i]))
			}
			b, bp, bout := screen()
			parse_in_reads(bp, a.WriteState(test_token))
			bp.Parse(ap.Unfinished())
			aout.Reset()
			bout.Reset()
			ap.Parse([]byte(input[i:]))
			bp.Parse([]byte(input[i:]))
			if want, got := state_dump(a), state_dump(b); want != got {
				t.Fatalf("cut at %d (bytewise: %v) of %q, unfinished: %q\nwant:\n%s\ngot:\n%s", i, bytewise, input, ap.Unfinished(), want, got)
			}
			if aout.String() != bout.String() {
				t.Fatalf("cut at %d of %q, unfinished: %q, replies differ:\n%q\n%q", i, input, ap.Unfinished(), aout.String(), bout.String())
			}
		}
	}
}

// An OSC 52 longer than an escape code can be is dispatched in parts, the
// unfinished bytes are the part that is not, other codes that long are
// dropped, and what comes after them is text for a new parser as well
func TestUnfinishedTooLong(t *testing.T) {
	s, err := NewScreen(10, 4, 10)
	if err != nil {
		t.Fatal(err)
	}
	p := new_test_parser(s)
	p.KeepUnfinished = true
	p.Parse([]byte("\x1b]52;c;"))
	chunk := []byte(strings.Repeat("QUJD", 4096))
	for range 3 * max_escape_code_length / len(chunk) {
		p.Parse(chunk)
	}
	if u := p.Unfinished(); !bytes.HasPrefix(u, []byte("\x1b]52;;")) || len(u) > max_escape_code_length+2 {
		t.Fatalf("the unfinished OSC 52 is %d bytes starting with %q", len(u), u[:min(len(u), 16)])
	}
	p.Parse([]byte("\x1b\\"))
	if u := p.Unfinished(); len(u) != 0 {
		t.Fatalf("finished OSC 52 left: %q", u[:min(len(u), 16)])
	}
	p.Parse([]byte("\x1b]2;"))
	for range 3 * max_escape_code_length / len(chunk) {
		p.Parse(chunk)
	}
	if u := p.Unfinished(); len(u) != 0 {
		t.Fatalf("a dropped OSC 2 left %d bytes starting with %q", len(u), u[:min(len(u), 16)])
	}
}

// The data received so far of an image sent in chunks is more than fits in one escape code
func TestWriteStateLargeUnfinishedImage(t *testing.T) {
	data := make([]byte, 1024*67*3)
	for i := range data {
		data[i] = byte(i * 7)
	}
	enc := base64.StdEncoding.EncodeToString(data)
	var chunks []string
	for first := true; enc != ""; first = false {
		c := enc[:min(len(enc), 4096)]
		enc = enc[len(c):]
		m := 1
		if enc == "" {
			m = 0
		}
		if first {
			chunks = append(chunks, fmt.Sprintf("\x1b_Ga=T,f=24,s=1024,v=67,i=3,q=2,m=%d;%s\x1b\\", m, c))
		} else {
			chunks = append(chunks, fmt.Sprintf("\x1b_Gm=%d;%s\x1b\\", m, c))
		}
	}
	start, last := strings.Join(chunks[:len(chunks)-1], ""), chunks[len(chunks)-1]
	a, err := NewScreen(80, 24, 10)
	if err != nil {
		t.Fatal(err)
	}
	a.CellWidth, a.CellHeight = 10, 20
	new_test_parser(a).Parse([]byte(start))
	b, err := NewScreen(80, 24, 10)
	if err != nil {
		t.Fatal(err)
	}
	b.CellWidth, b.CellHeight = 10, 20
	bp := new_test_parser(b)
	parse_in_reads(bp, a.WriteState(test_token))
	new_test_parser(a).Parse([]byte(last))
	bp.Parse([]byte(last))
	if want, got := state_dump(a), state_dump(b); want != got {
		t.Fatalf("the image was not finished:\n%s", got[:min(len(got), 2000)])
	}
	if len(a.main_grman.images) != 1 {
		t.Fatalf("the original has %d images", len(a.main_grman.images))
	}
}
