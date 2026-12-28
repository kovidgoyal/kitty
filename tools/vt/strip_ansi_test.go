// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStripKittyANSI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "kitty_tests", "strip_ansi_tests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Tests [][2]string `json:"tests"`
	}
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Tests) == 0 {
		t.Fatal("no tests")
	}
	for _, x := range data.Tests {
		if got := string(strip_kitty_ansi([]byte(x[0]))); got != x[1] {
			t.Errorf("%q: want %q got %q", x[0], x[1], got)
		}
	}

	// a wrapped line has no newlines and can be very long, this takes many seconds if quadratic in its length
	text := []byte(strings.Repeat("\x1b]8;;http://x\x1b\\a\x1b]8;;\x1b\\", 100_000))
	start := time.Now()
	if got := string(strip_kitty_ansi(text)); got != strings.Repeat("a", 100_000) {
		t.Errorf("the links were not removed: %d bytes left", len(got))
	}
	if taken := time.Since(start); taken > time.Second {
		t.Errorf("stripping a long line took %s", taken)
	}
}
