// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package cli

import (
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/cli/markup"
)

func TestZshCompletionEscapesFiles(t *testing.T) {
	completions := &Completions{Groups: []*MatchGroup{{Title: "Files", IsFiles: true, Matches: []*Match{
		{Word: "d[1]/a*b.png"}, {Word: "d[1]/{x,y}.png"},
	}}}}
	data, err := serialize(completions, markup.New(false), 80)
	if err != nil {
		t.Fatal(err)
	}
	// compadd -Q inserts the prefix and the words as is, so they must be escaped
	expected := `-p 'd\[1\]/' -- 'a\*b.png' '\{x,y\}.png' ;`
	if !strings.Contains(string(data), expected) {
		t.Fatalf("%#v not found in zsh completion output:\n%s", expected, data)
	}
}
