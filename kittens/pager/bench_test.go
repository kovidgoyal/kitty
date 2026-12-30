package pager

import (
	"bytes"
	"testing"
)

// Benchmarks of the pager on large inputs, run with:
// go test -run '^$' -bench . -benchmem ./kittens/pager

// A source of n bytes made of copies of record
func bench_source(record string, n int) *Source {
	src := NewSource()
	src.Feed(bytes.Repeat([]byte(record), n/len(record)))
	return src
}

// A log of 10 MiB in lines of 64 bytes
func bench_log() *Source {
	return bench_source("LOGLINE "+string(bytes.Repeat([]byte("a"), 55))+"\n", 10<<20)
}

func BenchmarkSearch(b *testing.B) {
	log := bench_log()
	for _, c := range []struct {
		name, query string
		src         *Source
	}{
		{"miss", "ABSENT", log},
		// lines that are text and formatting
		{"miss_formatted", "ABSENT", bench_source("\x1b[31mLOGLINE\x1b[m "+string(bytes.Repeat([]byte("a"), 46))+"\n", 10<<20)},
		{"miss_formatted_utf8", "ABSENT", bench_source("\x1b[31m│ журнал\x1b[m "+string(bytes.Repeat([]byte("a"), 46))+"\n", 10<<20)},
		{"miss_formatted_tabs", "ABSENT", bench_source("\x1b[31mLOGLINE\x1b[m\t"+string(bytes.Repeat([]byte("a"), 46))+"\n", 10<<20)},
		// lines that are laid out to be searched
		{"miss_laid_out", "ABSENT", bench_source("\x1b[31mLOGLIN\x1b[me\u0301 "+string(bytes.Repeat([]byte("a"), 46))+"\n", 10<<20)},
		{"miss_smart_case", "absent", log},
		{"short_lines", "ABSENT", bench_source("\n", 1<<20)},
		{"dense", "a", bench_source("a", 1<<20)},
	} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				s, err := NewSearch(c.src, c.query, false)
				if err != nil {
					b.Fatal(err)
				}
				s.run(func() bool { return true }, func() {})
				if err = s.failure(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkScroll(b *testing.B) {
	log := bench_log()
	view := func(b *testing.B, src *Source) *View {
		v := NewView(src, false)
		if err := v.SetSize(120, 40); err != nil {
			b.Fatal(err)
		}
		return v
	}
	render := func(b *testing.B, v *View, err error) {
		if err == nil {
			_, err = v.Render()
		}
		if err != nil {
			b.Fatal(err)
		}
	}
	b.Run("row", func(b *testing.B) {
		v := view(b, log)
		for b.Loop() {
			render(b, v, v.ScrollBy(1))
		}
	})
	b.Run("jump", func(b *testing.B) {
		v := view(b, log)
		i := 0
		for b.Loop() {
			// lines far apart, in a scattered order
			i++
			render(b, v, v.ScrollToLine(i*7933%160000))
		}
	})
	for _, c := range []struct{ name, char string }{{"long_line_ascii", "A"}, {"long_line_utf8", "é"}} {
		b.Run(c.name, func(b *testing.B) {
			v := view(b, bench_source(c.char, 1<<20))
			for b.Loop() {
				render(b, v, v.ScrollBy(1))
			}
		})
	}
}
