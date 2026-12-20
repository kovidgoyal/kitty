// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/vt"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// All the data of the source
func source_data(s *Source) string {
	generation, _, _ := s.State()
	var b strings.Builder
	for {
		d := s.DataAt(generation, int64(b.Len()), math.MaxInt)
		if len(d) == 0 {
			return b.String()
		}
		b.Write(d)
	}
}

// A source with the data, fed in random chunks, with checkpoints every interval bytes
func new_source(r *rand.Rand, interval int64, data string) *Source {
	s := NewSource()
	s.checkpoint_interval = interval
	s.Clear()
	for len(data) > 0 {
		n := min(len(data), 1+r.IntN(200))
		s.Feed([]byte(data[:n]))
		data = data[n:]
	}
	return s
}

// A window of all of the source, from its start, that keeps all of its rows
func full_layout(t *testing.T, s *Source, columns uint) *window {
	t.Helper()
	return full_layout_as(t, s, layout{wrap: true, columns: columns})
}

func full_layout_as(t *testing.T, s *Source, l layout) *window {
	t.Helper()
	generation, _, _ := s.State()
	w, err := new_window(s, generation, checkpoint{}, l, vt.UnlimitedScrollback, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.parse_to_end()
	return w
}

// The rows of the window, without formatting
// The text of the rows, without formatting and the blank cells at their ends
func plain(rows []string) []string {
	ans := make([]string, len(rows))
	for i, r := range rows {
		ans[i] = strings.TrimRight(wcswidth.StripEscapeCodes(r), " ")
	}
	return ans
}

func TestSourceCheckpoints(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	// newlines in an OSC and a CSI code are not hard line breaks
	s := new_source(r, 1, "a\n\x1b]2;x\ny\x07b\n\x1b[1\nmc\nd")
	var offsets, lines []int
	for _, cp := range s.checkpoints {
		offsets, lines = append(offsets, int(cp.offset)), append(lines, cp.line)
	}
	if diff := cmp.Diff([]int{0, 2, 12, 19}, offsets); diff != "" {
		t.Fatalf("checkpoint offsets:\n%s", diff)
	}
	if diff := cmp.Diff([]int{0, 1, 2, 3}, lines); diff != "" {
		t.Fatalf("checkpoint lines:\n%s", diff)
	}
	if _, _, n := s.State(); n != 4 {
		t.Fatalf("%d lines not 4", n)
	}
	if _, _, n := new_source(r, 1, "a\nb\n").State(); n != 2 {
		t.Fatalf("%d lines not 2", n)
	}
	for _, line := range []int{-3, 0, 1, 2, 3, 100} {
		idx, cp, ok := s.CheckpointForLine(s.generation, line)
		if expected := max(0, min(line, 3)); !ok || idx != expected || cp.line != expected {
			t.Fatalf("checkpoint for line %d: %d %#v %v", line, idx, cp, ok)
		}
	}

	// scaled text takes up rows of the lines below it, so that the lines it
	// can reach do not have safe checkpoints
	s = new_source(r, 1, "a\n\x1b]66;s=3;S\x07\nb\nc\nd\n")
	var safe []bool
	for _, cp := range s.checkpoints {
		safe = append(safe, cp.safe)
	}
	if diff := cmp.Diff([]bool{true, true, false, false, true, true}, safe); diff != "" {
		t.Fatalf("safe checkpoints:\n%s", diff)
	}

	// the formatting and hyperlinks are carried across checkpoints, so that
	// laying out from a checkpoint gives the rows of laying out from the start
	var b strings.Builder
	for i := range 300 {
		switch i % 7 {
		case 0:
			fmt.Fprintf(&b, "\x1b[3%dm", r.IntN(8))
		case 1:
			fmt.Fprintf(&b, "\x1b]8;id=%d;http://x/%d\x1b\\", i, i)
		case 2:
			b.WriteString("\x1b]8;;\x1b\\")
		case 3:
			b.WriteString("\x1b[1;4m")
		case 4:
			b.WriteString("\x1b]2;title\nwith newline\x07")
		}
		fmt.Fprintf(&b, "line %d %s 中文\n", i, strings.Repeat("x", r.IntN(30)))
	}
	data := b.String()
	s = new_source(r, 100, data)
	if source_data(s) != data {
		t.Fatal("the data of the source is not that fed to it")
	}
	ref := full_layout(t, s, 13)
	if len(s.checkpoints) < 50 {
		t.Fatalf("only %d checkpoints", len(s.checkpoints))
	}
	for i, cp := range s.checkpoints {
		w, err := new_window(s, s.generation, cp, layout{wrap: true, columns: 13}, vt.UnlimitedScrollback, nil)
		if err != nil {
			t.Fatal(err)
		}
		w.parse_to_end()
		expected := ref.rows(ref.line_start(cp.line), math.MaxInt)
		if diff := cmp.Diff(expected, w.rows(0, math.MaxInt)); diff != "" {
			t.Fatalf("rows from checkpoint %d at line %d:\n%s", i, cp.line, diff)
		}
	}
}

// Truncating a source leaves it as a source fed the data up to the offset,
// in a new generation, that more data continues, see Source.Truncate()
func TestSourceTruncate(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var b strings.Builder
	for i := range 120 {
		switch r.IntN(8) {
		case 0:
			fmt.Fprintf(&b, "\x1b_Ga=p,i=%d,r=%d\x1b\\", 1+r.IntN(5), 1+r.IntN(4))
		case 1:
			fmt.Fprintf(&b, "\x1b_Ga=p,U=1,i=%d,c=2,r=1\x1b\\", 1+r.IntN(5))
		case 2:
			fmt.Fprintf(&b, "\x1b]66;s=2;ab\x07")
		case 3:
			fmt.Fprintf(&b, "\x1b[3%dm\x1b]8;;http://%d\x1b\\", r.IntN(8), i)
		}
		fmt.Fprintf(&b, "line %d", i)
		if r.IntN(4) > 0 {
			b.WriteString("\n")
		}
	}
	data := b.String()
	// the offsets the parser is in ground state at, after a line or text
	var offsets []int
	for i := range len(data) {
		if data[i] == '\n' || data[i] == ' ' {
			offsets = append(offsets, i+1)
		}
	}
	state := func(s *Source) string {
		g, size, lines := s.State()
		_ = g
		h := s.scanner
		return fmt.Sprintf("size: %d lines: %d checkpoints: %#v placed: %#v virtual: %d images: %#v reach: %d style: %#v link: %s graphics: %d after: %v",
			size, lines, s.checkpoints, h.placed, len(h.virtual), h.image_lines(), h.reach, h.style, h.hyperlink_url, h.graphics, h.text_after_break)
	}
	for range 20 {
		at, more := offsets[r.IntN(len(offsets))], offsets[r.IntN(len(offsets))]
		s := new_source(r, int64(1+r.IntN(300)), data)
		generation, _, _ := s.State()
		s.Truncate(int64(at))
		expected := new_source(r, s.checkpoint_interval, data[:at])
		if diff := cmp.Diff(state(expected), state(s)); diff != "" {
			t.Fatalf("truncated at %d:\n%s", at, diff)
		}
		lines, ok := s.Unchanged(generation)
		if _, _, n := expected.State(); !ok || lines != n-1 && lines != n {
			t.Fatalf("unchanged lines after truncating at %d: %d %v of %d", at, lines, ok, n)
		}
		if g, _, _ := s.State(); g == generation || s.DataAt(generation, 0, 1) != nil {
			t.Fatal("not a new generation")
		}
		s.Feed([]byte(data[at:max(at, more)]))
		s.Feed([]byte(data[max(at, more):]))
		expected = new_source(r, s.checkpoint_interval, data)
		if diff := cmp.Diff(state(expected), state(s)); diff != "" {
			t.Fatalf("fed after truncating at %d:\n%s", at, diff)
		}
		if source_data(s) != source_data(expected) {
			t.Fatal("the data differs")
		}
	}
	// the generations before the truncations it no longer remembers
	s := NewSource()
	s.Feed([]byte("a\nb"))
	first, _, _ := s.State()
	for range max_truncations + 1 {
		s.Feed([]byte("c"))
		s.Truncate(3)
	}
	if _, ok := s.Unchanged(first); ok {
		t.Fatal("a generation too old is unchanged")
	}
	g, _, _ := s.State()
	if lines, ok := s.Unchanged(g); !ok || lines != math.MaxInt {
		t.Fatalf("the current generation: %d %v", lines, ok)
	}
	s.Clear()
	if _, ok := s.Unchanged(g); ok {
		t.Fatal("unchanged after clearing")
	}
}

func TestSourceClear(t *testing.T) {
	s := NewSource()
	s.Feed([]byte("abc\ndef\n"))
	generation, _, _ := s.State()
	s.Clear()
	if g, size, n := s.State(); g == generation || size != 0 || n != 0 {
		t.Fatalf("after clearing: generation %d size %d lines %d", g, size, n)
	}
	s.Feed([]byte("x\n"))
	if s.DataAt(generation, 0, 10) != nil {
		t.Fatal("data of an old generation was returned")
	}
	if source_data(s) != "x\n" {
		t.Fatalf("data after clearing: %#v", source_data(s))
	}
	if d := s.DataAt(s.generation, 1, math.MaxInt); string(d) != "\n" {
		t.Fatalf("data at 1: %#v", d)
	}
	if d := s.DataAt(s.generation, 0, 1); string(d) != "x" {
		t.Fatalf("data at 0: %#v", d)
	}
}
