// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package unicode_names

import (
	"fmt"
	"github.com/kovidgoyal/kitty/tools/utils"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

var _ = fmt.Print

func TestUnicodeInputQueries(t *testing.T) {
	ts := func(query string, expected ...rune) {
		if expected == nil {
			expected = make([]rune, 0)
		}
		expected = utils.Sort(expected, func(a, b rune) int { return int(a) - int(b) })
		actual := CodePointsForQuery(query)
		actual = utils.Sort(actual, func(a, b rune) int { return int(a) - int(b) })
		diff := cmp.Diff(expected, actual)
		if diff != "" {
			t.Fatalf("Failed query: %#v\n%s", query, diff)
		}
	}
	ts("horiz ell", 0x2026, 0x22ef, 0x2b2c, 0x2b2d, 0xfe19)
	ts("horizontal ell", 0x2026, 0x22ef, 0x2b2c, 0x2b2d, 0xfe19)
	ts("kfjhgkjdsfhgkjds")
	ts("pound sign", 0xa3, 0xffe1, 0x1f4b7)
	if slices.Index(CodePointsForQuery("bee"), 0x1f41d) < 0 {
		t.Fatalf("The query bee did not match the codepoint: 0x1f41d")
	}
}

func TestAllUnicodeNames(t *testing.T) {
	raw, err := os.ReadFile("names.txt")
	if err != nil {
		t.Fatal(err)
	}
	words := make(map[rune][]string)
	for line := range strings.Lines(string(raw[slices.Index(raw, '\n')+1:])) {
		num, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		name, aliases, _ := strings.Cut(rest, "\t")
		cp, err := strconv.Atoi(num)
		if err != nil {
			t.Fatal(err)
		}
		if actual := NameForCodePoint(rune(cp)); actual != name {
			t.Fatalf("Incorrect name for %x: %#v != %#v", cp, actual, name)
		}
		if cp > 32 && (cp < 127 || cp > 159) {
			words[rune(cp)] = slices.DeleteFunc(strings.Fields(name+" "+aliases), func(w string) bool { return len(w) < 2 })
		}
	}
	for _, query := range []string{"a", "x", "arrow", "ARROW Left", "le arrow", "arrow left arrow", "digit two", "a b c", "-", "cjk 4", "", " ", "arrow ", " arrow", "arrow  left", "a\tb", "a\n"} {
		expected := []rune{}
		for cp, w := range words {
			if !slices.ContainsFunc(strings.Split(strings.ToLower(query), " "), func(prefix string) bool {
				return !slices.ContainsFunc(w, func(x string) bool { return strings.HasPrefix(x, prefix) })
			}) {
				expected = append(expected, cp)
			}
		}
		slices.Sort(expected)
		if diff := cmp.Diff(expected, CodePointsForQuery(query)); diff != "" {
			t.Fatalf("Failed query: %#v\n%s", query, diff)
		}
	}
}
