// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"math/rand/v2"
	"strings"
	"testing"
)

type graphics_counter struct {
	NoopHandler
	count int
}

func (c *graphics_counter) HandleGraphicsCommand(g *GraphicsCommand, payload []byte) {
	// those in DCS codes are not observed
	if g.Handle_verb == 0 {
		c.count++
	}
}

// The observer is told where each graphics command is, however the data is split
func TestParserObserver(t *testing.T) {
	pieces := []string{
		"\x1b", "[", "]", "P", "_", "X", "^", "\\", "G", "\x07", ";", "=", ",", "i=1", "QUJD", "text", "#", "(", "m", "?", "1", "-", "\n",
		"\xc3", "\xa9", "\x1b[", "\x1b]", "\x1b_", "\x1b\\", "\x1b_G", "\x1b_Gi=2;QUJD\x1b\\", "\x1b]21;", "\x1bP+q", "@kitty-echo|",
	}
	rng := rand.New(rand.NewPCG(1, 2))
	total := 0
	for range 4000 {
		var b strings.Builder
		for range 1 + rng.IntN(40) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		data := b.String()
		c := &graphics_counter{}
		p := new_test_parser(c)
		p.KeepUnfinished = true
		observed, rejected, pos, held := 0, 0, 0, 0
		p.Observer = func(event ParserEvent, start, end int, command []byte) {
			observed++
			// where the code that was unfinished before this piece of data started
			from := pos - held
			if start >= 0 {
				from = pos + start
			}
			code := data[from : pos+end]
			if code != "\x1b_"+string(command)+"\x1b\\" && code != "\x1b_"+string(command)+"\x07" {
				t.Fatalf("Wrong position of %q in %q: %q", command, data, code)
			}
			q := &graphics_counter{}
			new_test_parser(q).Parse([]byte(code))
			rejected += 1 - q.count
		}
		for pos < len(data) {
			chunk := data[pos:min(len(data), pos+1+rng.IntN(12))]
			p.Parse([]byte(chunk))
			pos += len(chunk)
			held = len(p.Unfinished())
		}
		if observed-rejected != c.count {
			t.Fatalf("Observed %d commands, %d invalid, instead of %d in %q", observed, rejected, c.count, data)
		}
		total += c.count
	}
	if total < 100 {
		t.Fatalf("Too few commands to be a test: %d", total)
	}
}
