// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// Bidirectional controls are replaced in both plain and highlighted text
func TestBidiControlsAreReplaced(t *testing.T) {
	orig := conf
	defer func() { conf = orig }()
	conf = NewConfig()
	init_caches()
	path := filepath.Join(t.TempDir(), "a.go")
	if err := os.WriteFile(path, []byte("package a\n// x\u202e y\u2066\nvar s = \"\u05d0\u200f\u2069\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	expected := []string{"package a", "// x\ufffd y\ufffd", "var s = \"\u05d0\u200f\ufffd\""}
	lines, err := lines_for_path(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(lines, expected) {
		t.Fatalf("plain: %q", lines)
	}
	text, err := highlighter().HighlightFile(path, new(prefer_light_colors))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "\x1b[") {
		t.Fatalf("not highlighted: %q", text)
	}
	if lines = text_to_lines(wcswidth.StripEscapeCodes(text)); !slices.Equal(lines, expected) {
		t.Fatalf("highlighted: %q", lines)
	}
}
