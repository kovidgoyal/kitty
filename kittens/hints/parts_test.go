// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package hints

import (
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty"
)

func TestMatchingInParts(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	fragments := strings.Split("http|https|file|s|://|:|/|//|.|..|,|a|b1|.py|.c|.h|.txt|.abcdefghi|.a1b2c3d4|foo|bar_|deadbeef|0123abc|DEAD|ABCDEF|10|255|1.2.3.4|::1|fe80:|:12|:7:|"+
		"(|)|[|]|<|>|'|\"|“|”|`_|link:|[::1]|[fe80::1%25en0]|@|é|漢字|\u00a0|\u0301|😀|\ufffd|\xff|\x7f|\u0085|-|#|?|=|%20|~|^|\\|{|}", "|")
	spaces := []string{" ", " ", "  ", "\t", "\n", "\n", "\r", "\r\n", "\f", "\v", "\x00", "\x00\x00\x00\n", "\x00\n", "\x1b"}
	num_of_matches := 0
	for i := range 5000 {
		buf := strings.Builder{}
		for range r.Intn(40) {
			if r.Intn(4) == 0 {
				buf.WriteString(spaces[r.Intn(len(spaces))])
			} else {
				buf.WriteString(fragments[r.Intn(len(fragments))])
			}
		}
		text := buf.String()
		opts := &Options{Type: []string{"url", "path", "linenum", "hash", "ip"}[i%5], Regex: kitty.HintsDefaultRegex, UrlExcludedCharacters: "default", UrlPrefixes: "default"}
		switch r.Intn(4) {
		case 0:
			opts.UrlPrefixes = "a,é,https,b1/,x y"
		case 1:
			opts.UrlExcludedCharacters = "\\n\\r/a"
			opts.UrlPrefixes = "http,foo,漢字,://"
		}
		pattern, _, _, next_part, err := functions_for(opts)
		if err != nil {
			t.Fatal(err)
		}
		re := regexp.MustCompile(pattern)
		needs_proxy := opts.Type == "path" || opts.Type == "linenum"
		expected := find_all_matches_stdlib(re, text, needs_proxy, nil)
		num_of_matches += len(expected)
		if diff := cmp.Diff(expected, find_all_matches_stdlib(re, text, needs_proxy, next_part)); diff != "" {
			t.Fatalf("Matching %q in parts for %s failed:\n%s", text, opts.Type, diff)
		}
	}
	if num_of_matches < 500 {
		t.Fatalf("Too few matches: %d", num_of_matches)
	}
}

func TestReplacingMarks(t *testing.T) {
	text := "ab cd\x00 ef"
	marks := []Mark{{Start: 0, End: 2}, {Start: 3, End: 5, Index: 1}, {Start: 5, End: 5, Index: 2}, {Start: 7, End: 9, Index: 3}}
	actual := replace_marks(text, marks, func(m *Mark, x string) string { return fmt.Sprintf("<%d%s>", m.Index, x) })
	if expected := "<0ab> <1cd><2>\x00 <3ef>"; actual != expected {
		t.Fatalf("%q != %q", expected, actual)
	}
	if actual = replace_marks(text, nil, nil); actual != text {
		t.Fatalf("%q != %q", text, actual)
	}
}
