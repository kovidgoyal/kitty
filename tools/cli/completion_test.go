// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package cli

import (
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
		mg := MatchGroup{IsFiles: true}
		for _, w := range tc.words {
			mg.AddMatch(w)
		}
		prefix := mg.remove_common_prefix()
		if prefix != tc.prefix {
			t.Fatalf("Unexpected common prefix for %#v: %#v != %#v", tc.words, prefix, tc.prefix)
		}
		// zsh puts the prefix back in front of every candidate
		actual := make([]string, len(mg.Matches))
		for i, m := range mg.Matches {
			actual[i] = prefix + m.Word
		}
		if diff := cmp.Diff(tc.words, actual); diff != "" {
			t.Fatalf("Removing the common prefix changed the candidates for %#v:\n%s", tc.words, diff)
		}
	}
}
