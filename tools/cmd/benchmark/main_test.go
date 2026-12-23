// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package benchmark

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

func line_widths(t *testing.T, text string) (widths []int, tabs []int) {
	lines := strings.Split(strings.TrimSuffix(text, "\r\n"), "\r\n")
	for _, line := range lines {
		tab := -1
		if i := strings.IndexByte(line, '\t'); i > -1 {
			tab = wcswidth.Stringwidth(line[:i])
			line = line[:i] + line[i+1:]
		}
		if strings.ContainsAny(line, "\t\r\n") {
			t.Fatalf("Unexpected control characters in line: %q", line)
		}
		widths = append(widths, wcswidth.Stringwidth(line))
		tabs = append(tabs, tab)
	}
	return
}

func TestBenchmarkTextPayloadsAreComparable(t *testing.T) {
	a, acells := ascii_text()
	u, ucells := unicode_text()
	if acells != ucells {
		t.Fatalf("The payloads have different numbers of cells: %d != %d", acells, ucells)
	}
	aw, at := line_widths(t, a)
	uw, ut := line_widths(t, u)
	if len(aw) != num_text_lines || len(uw) != num_text_lines {
		t.Fatalf("Wrong number of lines: %d %d", len(aw), len(uw))
	}
	total := 0
	for i := range aw {
		if aw[i] != uw[i] || at[i] != ut[i] {
			t.Fatalf("Line %d differs: width %d != %d or tab %d != %d", i, aw[i], uw[i], at[i], ut[i])
		}
		total += aw[i]
	}
	if total != acells {
		t.Fatalf("Cell count %d does not match the widths of the lines: %d", acells, total)
	}
	// Every character except spaces and control characters must be non-ASCII,
	// letters with combining marks are allowed to have an ASCII base
	for _, g := range wcswidth.SplitIntoGraphemes(u) {
		switch g {
		case " ", "\t", "\r", "\n", "\r\n":
			continue
		}
		if strings.IndexFunc(g, func(r rune) bool { return r >= 0x80 }) < 0 {
			t.Fatalf("The unicode payload contains the ASCII character: %q", g)
		}
	}
}

func TestIndicPayloadIsFixed(t *testing.T) {
	// Runs of the benchmark with different width rules are compared by MB/s, so
	// the payload must not change from run to run
	a := indic_text()
	if a != indic_text() {
		t.Fatalf("The indic payload is not the same every time")
	}
	if strings.ContainsAny(strings.ReplaceAll(a, "\r\n", ""), "\t\r\n") {
		t.Fatalf("The indic payload contains unexpected control characters")
	}
	if !strings.Contains(a, "কোং") {
		t.Fatalf("The indic payload is missing a cluster with a two part vowel and an anusvara")
	}
}

func TestBenchmarkWritePayloads(t *testing.T) {
	dir := t.TempDir()
	if err := write_payloads(dir, []string{"ascii"}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("Unexpected files: %v", entries)
	}
	data, err := os.ReadFile(filepath.Join(dir, "ascii.data"))
	if err != nil {
		t.Fatal(err)
	}
	// the text is random, but its size and the reset after it are not
	if _, cells := ascii_text(); len(data) < cells || !strings.HasSuffix(string(data), resume_rendering+pause_rendering) {
		t.Fatalf("Unexpected data of %d bytes", len(data))
	}
	if payload_consumer != nil {
		t.Fatal("Benchmarks no longer use the terminal after writing the payloads")
	}
}
