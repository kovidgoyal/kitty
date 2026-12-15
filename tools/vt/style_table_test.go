// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"testing"
	"unsafe"
)

var _ = fmt.Print

func TestCellLayout(t *testing.T) {
	// Must match CPUCell in kitty/line.h
	if s := unsafe.Sizeof(Cell{}); s != 12 {
		t.Fatalf("Size of Cell is %d not 12", s)
	}
	if s := unsafe.Sizeof(CellStyle{}); s != 16 {
		t.Fatalf("Size of CellStyle is %d not 16", s)
	}
	var w1 CellWord1
	w1.Set_hyperlink_id(0xabcd)
	w1.Set_scale(5)
	w1.Set_next_char_was_wrapped(1)
	if expected := CellWord1(0xabcd | 5<<16 | 1<<31); w1 != expected {
		t.Fatalf("W1 is %#x not %#x", uint32(w1), uint32(expected))
	}
	var w2 CellWord2
	w2.Set_is_multicell(1)
	w2.Set_x(33)
	w2.Set_width(2)
	w2.Set_style_idx(1<<18 - 2)
	if expected := CellWord2(1 | 33<<2 | 2<<11 | (1<<18-2)<<14); w2 != expected {
		t.Fatalf("W2 is %#x not %#x", uint32(w2), uint32(expected))
	}
	var a CellAttrs
	a.Set_decoration(3)
	a.Set_bold(1)
	a.Set_dim(1)
	a.Set_mark(2)
	if expected := CellAttrs(3 | 1<<3 | 1<<7 | 2<<9); a != expected {
		t.Fatalf("Attrs is %#x not %#x", uint32(a), uint32(expected))
	}
	if IndexColor(7) != 7<<8|1 || RGBColor(1, 2, 3) != (1<<16|2<<8|3)<<8|2 {
		t.Fatalf("Colors are not encoded like in C")
	}
}

// The words of a CPUCell with all fields set, as packed by the C compiler, see
// kitty/line.h. Obtained by a C program setting the same values via the bitfields.
func TestCellLayoutMatchesC(t *testing.T) {
	var c Cell
	c.Ch.Set_ch_or_idx(0x1234567)
	c.Ch.Set_is_idx(1)
	c.W1.Set_hyperlink_id(0xabcd)
	c.W1.Set_scale(5)
	c.W1.Set_subscale_n(9)
	c.W1.Set_subscale_d(6)
	c.W1.Set_valign(2)
	c.W1.Set_halign(3)
	c.W1.Set_next_char_was_wrapped(1)
	c.W2.Set_is_multicell(1)
	c.W2.Set_natural_width(1)
	c.W2.Set_x(33)
	c.W2.Set_y(5)
	c.W2.Set_width(6)
	c.W2.Set_style_idx(0x2abcd)
	if c.Ch != 0x81234567 || c.W1 != 0xf34dabcd || c.W2 != 0xaaf37587 {
		t.Fatalf("Cell words are %#x %#x %#x", uint32(c.Ch), uint32(c.W1), uint32(c.W2))
	}
	var a CellAttrs
	a.Set_decoration(5)
	for _, f := range []func(uint8){a.Set_bold, a.Set_italic, a.Set_reverse, a.Set_strike, a.Set_dim, a.Set_blink} {
		f(1)
	}
	a.Set_mark(3)
	if a != 0x7fd {
		t.Fatalf("Attrs are %#x", uint32(a))
	}
}

func rgb_style(r uint8) *CellStyle {
	return &CellStyle{Fg: RGBColor(r, 0, 0)}
}

func TestStyleTableIntern(t *testing.T) {
	st := NewCellStyleTable()
	if st.Count() != 1 || st.MaxCount() != 1<<18 {
		t.Fatalf("Unexpected initial state: %d %d", st.Count(), st.MaxCount())
	}
	if idx := st.Intern(&CellStyle{}); idx != 0 {
		t.Fatalf("Default style has index %d", idx)
	}
	var bold CellStyle
	bold.Attrs.Set_bold(1)
	a, b := st.Intern(&bold), st.Intern(rgb_style(1))
	if a != 1 || b != 2 || st.Intern(&bold) != a || st.Intern(rgb_style(1)) != b || st.Count() != 3 {
		t.Fatalf("Unexpected indices: %d %d count: %d", a, b, st.Count())
	}
	if *st.Get(a) != bold || *st.Get(1000) != (CellStyle{}) {
		t.Fatal("Get() returns the wrong style")
	}
	var cache uint32
	if st.InternCached(rgb_style(1), &cache) != b || cache != b || st.InternCached(rgb_style(1), &cache) != b {
		t.Fatal("InternCached() returns the wrong index")
	}
	// many styles, forcing the set to grow
	for i := range 5000 {
		s := CellStyle{Fg: RGBColor(uint8(i), uint8(i>>8), 1), Bg: IndexColor(uint8(i))}
		idx := st.Intern(&s)
		if *st.Get(idx) != s {
			t.Fatalf("Style %d has the wrong index", i)
		}
	}
	count := st.Count()
	for i := range 5000 {
		s := CellStyle{Fg: RGBColor(uint8(i), uint8(i>>8), 1), Bg: IndexColor(uint8(i))}
		if idx := st.Intern(&s); *st.Get(idx) != s || st.Count() != count {
			t.Fatalf("Style %d was not found", i)
		}
	}
	gen := st.Generation()
	st.Reset()
	if st.Count() != 1 || st.Generation() == gen || st.Intern(rgb_style(1)) != 1 {
		t.Fatal("Reset() failed")
	}
}

func TestStyleTableQuantize(t *testing.T) {
	s := CellStyle{Fg: RGBColor(0xff, 0x13, 0), Bg: IndexColor(3)}
	q := s.Quantize(2)
	if q.Bg != s.Bg || q.Fg != RGBColor(0xff&0xc0|0x20, 0x13&0xc0|0x20, 0x20) {
		t.Fatalf("Unexpected quantization: %+v", q)
	}
	if s.Quantize(0) != s || s.Quantize(8) != s {
		t.Fatal("Quantizing to 0 or 8 bits must not change the style")
	}
}

func TestStyleTableGC(t *testing.T) {
	st := NewCellStyleTable()
	st.SetMaxCount(6)
	idx := make([]uint32, 0, 8)
	for i := range 5 {
		idx = append(idx, st.Intern(rgb_style(uint8(i*40))))
	}
	if st.Count() != 6 || st.NeedsGC() == false {
		t.Fatalf("Table not full, count: %d", st.Count())
	}
	// A new style when the table is full gets a similar existing one
	if got := st.Intern(rgb_style(2)); got != idx[0] {
		t.Fatalf("Approximate match is %d not %d", got, idx[0])
	}
	// Only styles 2 and 4 are live
	gen := st.Generation()
	gc := st.GCBegin(0)
	n2, n4 := st.GCMap(gc, idx[2], false), st.GCMap(gc, idx[4], false)
	if st.GCMap(gc, idx[2], false) != n2 || st.GCMap(gc, 0, false) != 0 {
		t.Fatal("GCMap() is not stable")
	}
	st.GCEnd(gc, false)
	if st.Count() != 3 || n2 != 1 || n4 != 2 || st.Generation() == gen || st.GCCount() != 1 || st.NeedsGC() {
		t.Fatalf("Unexpected state after GC: count: %d n2: %d n4: %d", st.Count(), n2, n4)
	}
	if *st.Get(n2) != *rgb_style(80) || *st.Get(n4) != *rgb_style(160) {
		t.Fatal("Styles changed by GC")
	}
	if st.Intern(rgb_style(160)) != n4 || st.Intern(rgb_style(7)) != 3 {
		t.Fatal("The table is inconsistent after GC")
	}
	// GC that reduces the precision of the colors
	st.Reset()
	st.SetMaxCount(4)
	a, b := st.Intern(rgb_style(0x11)), st.Intern(rgb_style(0x12))
	gc = st.GCBegin(2)
	na, nb := st.GCMap(gc, a, true), st.GCMap(gc, b, true)
	if !st.GCEnd(gc, true) {
		t.Fatal("GCEnd() did not report the first lossy GC")
	}
	if na != nb || na == 0 || st.Count() != 2 || !st.IsDegraded() || st.LastGCQuantizeBits() != 2 {
		t.Fatalf("Unexpected result of quantizing GC: %d %d count: %d", na, nb, st.Count())
	}
}

// Interning styles that are not in the table yet, as colored output with
// many different colors does
func BenchmarkStyleTableInternNew(b *testing.B) {
	styles := make([]CellStyle, 4096)
	for i := range styles {
		styles[i] = CellStyle{Fg: RGBColor(uint8(i), uint8(i>>8), 1)}
	}
	for b.Loop() {
		t := NewCellStyleTable()
		for i := range styles {
			t.Intern(&styles[i])
		}
	}
}
