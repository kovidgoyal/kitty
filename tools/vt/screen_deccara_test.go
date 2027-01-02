// License: GPLv3

package vt

import (
	"slices"
	"strings"
	"testing"
)

func TestDECCARARedraw(t *testing.T) {
	s, err := NewScreen(6, 4, 0)
	if err != nil {
		t.Fatal(err)
	}
	p := new_test_parser(s)
	s.Draw([]rune(strings.Repeat("abcdef", 4)))
	for _, tc := range []struct {
		name string
		seq  string
		rows []uint
	}{
		{"single line stream", "\x1b[2;2;2;4;1$r", []uint{1}},
		{"multi line stream", "\x1b[2;2;3;4;22$r", []uint{1, 2}},
		{"rectangle", "\x1b[2*x\x1b[1;2;3;4;1$r", []uint{0, 1, 2}},
		{"empty rectangle", "\x1b[3;5;4;2;1$r", nil},
		{"empty single line stream", "\x1b[0*x\x1b[3;5;3;2;1$r", nil},
		{"below screen", "\x1b[9;1;10;4;1$r", nil},
	} {
		s.UpdateLineGraphics()
		if s.IsDirty || len(s.linebuf.DirtyLines()) != 0 {
			t.Fatalf("%s: screen not clean before DECCARA", tc.name)
		}
		p.Parse([]byte(tc.seq))
		if got := s.linebuf.DirtyLines(); !slices.Equal(got, tc.rows) {
			t.Errorf("%s: dirty lines = %v, want %v", tc.name, got, tc.rows)
		}
		want_dirty := len(tc.rows) > 0
		if s.IsDirty != want_dirty {
			t.Errorf("%s: IsDirty = %v, want %v", tc.name, s.IsDirty, want_dirty)
		}
	}

	// Verify style updates took effect on the targeted cell.
	cell := &s.linebuf.cells_for_line_readonly(1)[1]
	if s.text_cache.Styles.Get(cell.W2.Style_idx()).Attrs.Bold() != 1 {
		t.Errorf("expected cell (1,1) to be bold after rectangle DECCARA")
	}

	// Verify DECOM offsets the region by margin_top.
	p.Parse([]byte("\x1b[2;3r\x1b[?6h"))
	s.UpdateLineGraphics()
	p.Parse([]byte("\x1b[1;1;2;4;1$r"))
	if got := s.linebuf.DirtyLines(); !slices.Equal(got, []uint{1, 2}) {
		t.Errorf("DECOM: dirty lines = %v, want [1 2]", got)
	}
	if !s.IsDirty {
		t.Errorf("DECOM: IsDirty = false, want true")
	}

	// Empty ranges must not touch Line() and mark blank rows as fully used.
	blank, err := NewScreen(6, 4, 0)
	if err != nil {
		t.Fatal(err)
	}
	bp := new_test_parser(blank)
	for _, tc := range []struct {
		name string
		seq  string
		rows []uint
	}{
		{"empty rectangle on blank", "\x1b[2*x\x1b[3;5;4;2;1$r", []uint{2, 3}},
		{"empty single line stream on blank", "\x1b[0*x\x1b[3;5;3;2;1$r", []uint{2}},
	} {
		blank.IsDirty = false
		if len(blank.linebuf.DirtyLines()) != 0 {
			t.Fatalf("%s: blank screen has dirty lines before DECCARA", tc.name)
		}
		for _, y := range tc.rows {
			if used := blank.linebuf.used_cells(y); used != 0 {
				t.Fatalf("%s: row %d used_cells = %d before DECCARA, want 0", tc.name, y, used)
			}
		}
		bp.Parse([]byte(tc.seq))
		if blank.IsDirty || len(blank.linebuf.DirtyLines()) != 0 {
			t.Errorf("%s: unexpectedly dirtied screen", tc.name)
		}
		for _, y := range tc.rows {
			if used := blank.linebuf.used_cells(y); used != 0 {
				t.Errorf("%s: row %d used_cells = %d, want 0", tc.name, y, used)
			}
		}
	}
}
