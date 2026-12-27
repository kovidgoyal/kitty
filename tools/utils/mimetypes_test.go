package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestLoadMimeFileLongLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mime.types")
	if err := os.WriteFile(path, []byte("text/a a\n# "+strings.Repeat("-", 100*1024)+"\ntext/b b # c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ans := map[string]string{}
	if err := load_mime_file(path, ans); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]string{".a": "text/a", ".b": "text/b"}, ans); diff != "" {
		t.Fatal(diff)
	}
}
