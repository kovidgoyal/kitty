// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"strings"
	"testing"
)

var _ = fmt.Print

func TestHyperlinkPool(t *testing.T) {
	p := NewHyperlinkPool()
	if p.GetID(nil, nil) != 0 || p.GetID([]byte("x"), nil) != 0 {
		t.Fatal("No url must give id 0")
	}
	a, b := p.GetID(nil, []byte("http://a")), p.GetID([]byte("i"), []byte("http://a"))
	if a != 1 || b != 2 || p.GetID(nil, []byte("http://a")) != a || p.Count() != 2 {
		t.Fatalf("Unexpected ids %d %d", a, b)
	}
	if p.Get(b, false) != "i:http://a" || p.Get(b, true) != "http://a" || p.Get(0, false) != "" || p.Get(9, true) != "" {
		t.Fatal("Get() is wrong")
	}
	// control chars and invalid UTF-8 are replaced
	id := p.GetID([]byte("a\x01"), []byte("u\x1b\x7f\xc2\x85\xe2\x82x\xff"))
	if got := p.Get(id, false); got != "a␁:u␛␡��x�" {
		t.Fatalf("Bad key: %q", got)
	}
	// truncation to the maximum length, at a character boundary
	id = p.GetID([]byte(strings.Repeat("é", 200)), []byte(strings.Repeat("u", 5000)))
	if k := p.Get(id, false); len(k) != hyperlink_max_id_len+1+hyperlink_max_key_len-3-hyperlink_max_id_len {
		t.Fatalf("Key has length %d", len(k))
	}
}

func TestHyperlinkPoolGC(t *testing.T) {
	p := NewHyperlinkPool()
	cells := []uint16{0, 0, 0}
	collections := 0
	p.Collect = func(preserve bool) {
		collections++
		gc := p.GCBegin()
		for i, c := range cells {
			cells[i] = p.GCMap(gc, c)
		}
		p.GCEnd(gc)
	}
	for i := range 3 {
		cells[i] = p.GetID(nil, []byte(fmt.Sprintf("http://%d", i)))
	}
	cells[1] = 0 // the second link is no longer used
	for i := range hyperlink_adds_between_gcs {
		p.GetID(nil, []byte(fmt.Sprintf("http://x/%d", i)))
	}
	if collections != 1 || p.Count() > 10 {
		t.Fatalf("collections: %d count: %d", collections, p.Count())
	}
	if p.Get(cells[0], true) != "http://0" || p.Get(cells[2], true) != "http://2" || cells[1] != 0 {
		t.Fatalf("Cells have the wrong ids: %v", cells)
	}
	if id := p.GetID(nil, []byte("http://2")); id != cells[2] {
		t.Fatal("Collected link not found by url")
	}
}
