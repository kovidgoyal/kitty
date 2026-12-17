// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package cli

import (
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestRemoveCommonPrefixFromFiles(t *testing.T) {
	for _, tc := range []struct {
		prefix string
		words  []string
	}{
		{"foo/", []string{"foo/bar.png", "foo/baz.png"}},
		{"./foo/", []string{"./foo/bar.png", "./foo/baz.png"}},
		{"./", []string{"./bar.png", "./baz.png"}},
		{"../foo/", []string{"../foo/bar.png", "../foo/baz.png"}},
		{"foo//", []string{"foo//bar.png", "foo//baz.png"}},
		{"foo/../", []string{"foo/../bar.png", "foo/../baz.png"}},
		{"/", []string{"/bar.png", "/baz.png"}},
		{"~/foo/", []string{"~/foo/bar.png", "~/foo/baz.png"}},
		{"", []string{"bar.png", "baz.png"}},
	} {
		// The code under test splits on the OS path separator
		expected_prefix := filepath.FromSlash(tc.prefix)
		words := make([]string, len(tc.words))
		mg := MatchGroup{IsFiles: true}
		for i, w := range tc.words {
			words[i] = filepath.FromSlash(w)
			mg.AddMatch(words[i])
		}
		prefix := mg.remove_common_prefix()
		if prefix != expected_prefix {
			t.Errorf("Unexpected common prefix for %#v: %#v != %#v", words, prefix, expected_prefix)
		}
		// zsh puts the prefix back in front of every candidate
		actual := make([]string, len(mg.Matches))
		for i, m := range mg.Matches {
			actual[i] = prefix + m.Word
		}
		if diff := cmp.Diff(words, actual); diff != "" {
			t.Errorf("Removing the common prefix changed the candidates for %#v:\n%s", words, diff)
		}
	}
}
