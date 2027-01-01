// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

var region_eq = cmpopts.EquateComparable(Region{})

func TestDiffWithCarriageReturns(t *testing.T) {
	conf = NewConfig()
	defer func() { conf = nil }()
	init_caches()
	tdir := t.TempDir()
	// a \r in the middle of a context line and of a changed line, plus a \r\n line ending
	left, right := filepath.Join(tdir, "left"), filepath.Join(tdir, "right")
	if err := os.WriteFile(left, []byte("one\r\n10%\r20%\nfoo\rbar\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(right, []byte("one\r\n10%\r20%\nfoo\rbaz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	patch, err := do_diff(left, right, 3)
	if err != nil {
		t.Fatal(err)
	}
	if patch.added_count != 1 || patch.removed_count != 1 {
		t.Fatalf("unexpected number of changed lines: +%d -%d", patch.added_count, patch.removed_count)
	}
}

func TestDiffIgnoresGitSettings(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	orig_diff_cmd := diff_cmd
	defer func() { conf, diff_cmd = nil, orig_diff_cmd }()
	const clean_filter = "[filter \"x\"]\n\trequired = true\n\tclean = "
	for name, tc := range map[string]struct{ attributes, config, left, right string }{
		"textconv": {
			"* diff=twice", "[diff \"twice\"]\n\ttextconv = sed -e p", "one\ntwo\n", "one\nthree\n",
		},
		"binary attribute": {"* -diff", "", "one\ntwo\n", "one\nthree\n"},
		"suppressBlankEmpty": {
			"", "[diff]\n\tsuppressBlankEmpty = true", "one\ntwo\n\n", "one\nthree\n\n",
		},
		"clean filter adding lines": {"* filter=x", clean_filter + "sed -e p", "one\ntwo\n", "one\nthree\n"},
		"clean filter removing lines": {
			"* filter=x", clean_filter + "head -n1", "one\ntwo\n", "one\nthree\n",
		},
		"failing clean filter": {"* filter=x", clean_filter + "false", "one\ntwo\n", "one\nthree\n"},
		"autocrlf":             {"", "[core]\n\tautocrlf = true", "one\ntwo\n", "one\ntwo\r\n"},
		"text and eol":         {"* text eol=crlf", "", "one\ntwo\n", "one\ntwo\r\n"},
		"crlf":                 {"* crlf", "", "one\ntwo\n", "one\ntwo\r\n"},
		"ident":                {"* ident", "", "one\n$Id: a $\n", "one\n$Id: b $\n"},
		"working-tree-encoding": {
			"* working-tree-encoding=UTF-16", "", "one\ntwo\n", "one\nthree\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			conf = NewConfig()
			init_caches()
			tdir := t.TempDir()
			t.Setenv("HOME", tdir)
			t.Setenv("XDG_CONFIG_HOME", tdir)
			// these take precedence over the above, so the settings below would not be read
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(tdir, "git", "config"))
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			left, right := filepath.Join(tdir, "left"), filepath.Join(tdir, "right")
			if err := os.Mkdir(filepath.Join(tdir, "git"), 0o700); err != nil {
				t.Fatal(err)
			}
			for path, data := range map[string]string{
				filepath.Join(tdir, "git", "attributes"): tc.attributes + "\n",
				filepath.Join(tdir, "git", "config"):     tc.config + "\n",
				left:                                     tc.left, right: tc.right,
			} {
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := set_diff_command("git"); err != nil {
				t.Fatal(err)
			}
			patch, err := do_diff(left, right, 3)
			if err != nil {
				t.Fatal(err)
			}
			if patch.added_count != 1 || patch.removed_count != 1 {
				t.Fatalf("unexpected number of changed lines: +%d -%d", patch.added_count, patch.removed_count)
			}
		})
	}
}

// git difftool runs the kitten with GIT_DIR set to the repository
func TestDiffWithGitRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	orig_diff_cmd := diff_cmd
	defer func() { conf, diff_cmd = nil, orig_diff_cmd }()
	conf = NewConfig()
	init_caches()
	tdir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := filepath.Join(tdir, "repo")
	if output, err := exec.Command("git", "init", "--quiet", "--bare", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %s: %s", err, output)
	}
	left, right := filepath.Join(tdir, "left"), filepath.Join(tdir, "right")
	for path, data := range map[string]string{
		filepath.Join(repo, "info", "attributes"): "* filter=x\n",
		// the two changed lines are only in one hunk because of interHunkContext
		filepath.Join(repo, "config"): "[core]\n\tbare = true\n[filter \"x\"]\n\tclean = head -n1\n[diff]\n\tinterHunkContext = 10\n",
		left:                          "a\n1\n2\n3\nb\n", right: "A\n1\n2\n3\nB\n",
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_DIR", repo)
	t.Setenv("GIT_COMMON_DIR", repo)
	if err := set_diff_command("git"); err != nil {
		t.Fatal(err)
	}
	patch, err := do_diff(left, right, 1)
	if err != nil {
		t.Fatal(err)
	}
	if patch.Len() != 1 || patch.added_count != 2 || patch.removed_count != 2 {
		t.Fatalf("unexpected diff: hunks=%d +%d -%d", patch.Len(), patch.added_count, patch.removed_count)
	}
}

// Use the default config for the duration of the test
func use_defaults(t *testing.T) {
	prev_conf, prev_cmd, prev_git := conf, diff_cmd, isolated_git
	t.Cleanup(func() { conf, diff_cmd, isolated_git = prev_conf, prev_cmd, prev_git })
	conf, isolated_git = NewConfig(), nil
	init_caches()
}

func write_file(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDiffWithTooManyLines(t *testing.T) {
	use_defaults(t)
	conf.Mark_moved_lines = true
	tdir := t.TempDir()
	left, right := write_file(t, tdir, "left", ""), write_file(t, tdir, "right", "\rab\n")
	// what the diff program in macOS outputs
	diff_cmd = []string{"/bin/sh", "-c", `printf '@@ -0,0 +1,2 @@\n+\r+ab\n+x\n'; exit 1`}
	patch, err := do_diff(left, right, 3)
	if err != nil {
		t.Fatal(err)
	}
	if patch.added_count != 1 || patch.removed_count != 0 {
		t.Fatalf("unexpected number of changed lines: +%d -%d", patch.added_count, patch.removed_count)
	}
}

func TestDiffProgramWithCarriageReturns(t *testing.T) {
	if _, err := exec.LookPath("diff"); err != nil {
		t.Skip("diff not available")
	}
	use_defaults(t)
	if err := set_diff_command("diff"); err != nil {
		t.Fatal(err)
	}
	tdir := t.TempDir()
	text := "x\ry\none\r\ntwo\nOLD\nfour\n" + strings.Repeat("same\n", 20)
	left, right := write_file(t, tdir, "left", text), write_file(t, tdir, "right", strings.Replace(text, "OLD", "NEW", 1))
	patch, err := do_diff(left, right, 3)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := lines_for_path(left)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range patch.all_hunks[0].chunks {
		if !c.is_context && lines[c.left_start] != "OLD" {
			t.Fatalf("incorrect line shown as removed: %#v", lines[c.left_start])
		}
	}
}

func TestWordDiffCenter(t *testing.T) {
	re := regexp.MustCompile(`\S+`)
	many_words := strings.Repeat("a ", 100000)
	too_many_words := strings.Repeat("a ", max_word_diff_words)
	type tc struct {
		left, right   string
		left_regions  []Region
		right_regions []Region
	}
	tests := []tc{
		{
			// word count equal, single substitution at index 1 → positional pair
			// "quick" vs "slow": no common chars → full words
			left: "the quick brown fox", right: "the slow brown fox",
			left_regions:  []Region{{4, 5}},
			right_regions: []Region{{4, 4}},
		},
		{
			left: "hello world", right: "hello world",
			left_regions:  nil,
			right_regions: nil,
		},
		{
			// word count equal, single substitution at index 1 → positional pair
			// "bar" vs "qux": no common chars → full words
			left: "foo bar baz", right: "foo qux baz",
			left_regions:  []Region{{4, 3}},
			right_regions: []Region{{4, 3}},
		},
		{
			// left has 3 words, right has 4 → word counts differ with unmatched
			// changed words → fall back to changed_center
			// changed_center gives: offset=4 (common "aaa "), suffix="ccc"(4)
			// left_size=3 ("bbb"), right_size=7 ("xxx yyy")
			left: "aaa bbb ccc", right: "aaa xxx yyy ccc",
			left_regions:  []Region{{4, 3}},
			right_regions: []Region{{4, 7}},
		},
		{
			// word on left deleted: unmatched changed word → fall back to changed_center
			// changed_center: prefix="aaa "(4), suffix="ccc ddd"(7)
			// left_size=4 ("bbb "), right_size=0 → nil
			left: "aaa bbb ccc ddd", right: "aaa ccc ddd",
			left_regions:  []Region{{4, 4}},
			right_regions: nil,
		},
		{
			// only the whitespace between words changed → fall back to changed_center
			left: "a b", right: "a  b",
			left_regions:  nil,
			right_regions: []Region{{2, 1}},
		},
		{
			// word appended that repeats the last word → fall back to changed_center
			// changed_center: prefix="x = 1"(5), suffix can't overlap the prefix
			left: "x = 1", right: "x = 1 1",
			left_regions:  nil,
			right_regions: []Region{{5, 2}},
		},
		{
			// word counts equal, single substitution at index 3 → positional pair
			// "fox" vs "cat": no common chars → full words
			left: "the quick brown fox over the lazy dog", right: "the quick brown cat over the lazy dog",
			left_regions:  []Region{{16, 3}},
			right_regions: []Region{{16, 3}},
		},
		{
			// single word, positional pair with common char prefix "version" (7)
			left:          "version1",
			right:         "version2",
			left_regions:  []Region{{7, 1}},
			right_regions: []Region{{7, 1}},
		},
		{
			// positional pair where only the last byte of a UTF-8 character
			// differs, the whole character is highlighted
			left: "a 😀 b", right: "a 😁 b",
			left_regions:  []Region{{2, 4}},
			right_regions: []Region{{2, 4}},
		},
		{
			// positional pair at index 1, char prefix="prefix"(6), suffix="suffix"(6)
			// word at offset 7 → highlight offset 13, size 2
			left:          "update prefixABsuffix done",
			right:         "update prefixCDsuffix done",
			left_regions:  []Region{{13, 2}},
			right_regions: []Region{{13, 2}},
		},
		{
			// equal word count, multiple positional pairs (all words changed)
			// each pair has no common chars → full-word regions
			left: "aaa bbb ccc", right: "xxx yyy zzz",
			left_regions:  []Region{{0, 3}, {4, 3}, {8, 3}},
			right_regions: []Region{{0, 3}, {4, 3}, {8, 3}},
		},
		{
			// pure insertion on right side → unmatched changed word → fall back to changed_center
			// changed_center finds common prefix "aaa bbb ccc" (11 bytes) and suffix "";
			// left_size=0 (nil), right_size=4 (" ddd" inserted at the end)
			left: "aaa bbb ccc", right: "aaa bbb ccc ddd",
			left_regions:  nil,
			right_regions: []Region{{11, 4}},
		},
		{
			// very long line, word counts differ → changed_center without
			// running the LCS over 100000 words
			left: many_words, right: "x " + many_words + "y",
			left_regions:  []Region{{0, len(many_words)}},
			right_regions: []Region{{0, len(many_words) + 3}},
		},
		{
			// word counts equal, but more than max_word_diff_words words
			// between the first and last changed word → changed_center
			left: "x " + too_many_words + "y", right: "X " + too_many_words + "Y",
			left_regions:  []Region{{0, len(too_many_words) + 3}},
			right_regions: []Region{{0, len(too_many_words) + 3}},
		},
		{
			// more than max_word_diff_words words, but the changed ones are
			// close together → still diffed by word
			left: too_many_words + "x a y", right: too_many_words + "X a Y",
			left_regions:  []Region{{len(too_many_words), 1}, {len(too_many_words) + 4, 1}},
			right_regions: []Region{{len(too_many_words), 1}, {len(too_many_words) + 4, 1}},
		},
	}
	for _, tc := range tests {
		c := word_diff_center(tc.left, tc.right, re)
		if diff := cmp.Diff(tc.left_regions, c.left_regions, region_eq); diff != "" {
			t.Errorf("word_diff_center(%q, %q) left_regions mismatch: %s", tc.left, tc.right, diff)
		}
		if diff := cmp.Diff(tc.right_regions, c.right_regions, region_eq); diff != "" {
			t.Errorf("word_diff_center(%q, %q) right_regions mismatch: %s", tc.left, tc.right, diff)
		}
	}
}

func TestDefaultWordRegex(t *testing.T) {
	if r := NewConfig().Word_regex; r != default_word_regex {
		t.Fatalf("the default for word_regex has changed to: %s", r)
	}
	// the group prevents the special casing of the default
	regex, slow_regex := regexp.MustCompile(default_word_regex), regexp.MustCompile("("+default_word_regex+")")
	parts := []string{"a", "bc", "é", "字", "\u0301", "1", " ", "\t", "\n", "\v", "\f", "\r", "\u00a0", "\u2003", ".", "_", "$", "+", "。", "«", "\xff", "\xe9"}
	for range 10000 {
		text := ""
		for range rand.Intn(12) {
			text += parts[rand.Intn(len(parts))]
		}
		if diff := cmp.Diff(words_in(text, slow_regex), words_in(text, regex), cmp.AllowUnexported(word{}), cmpopts.EquateEmpty()); diff != "" {
			t.Fatalf("incorrect words in %#v:\n%s", text, diff)
		}
	}
}

func TestChangedCenter(t *testing.T) {
	type tc struct {
		left, right   string
		left_regions  []Region
		right_regions []Region
	}
	tests := []tc{
		{
			left: "the quick brown fox", right: "the slow brown fox",
			left_regions:  []Region{{4, 5}},
			right_regions: []Region{{4, 4}},
		},
		{
			left: "hello world", right: "hello world",
			left_regions:  nil,
			right_regions: nil,
		},
		// the common prefix and suffix must not overlap
		{
			left: "x = 1", right: "x = 1 1",
			left_regions:  nil,
			right_regions: []Region{{5, 2}},
		},
		{
			left: "foo bar bar", right: "foo bar",
			left_regions:  []Region{{7, 4}},
			right_regions: nil,
		},
		{
			left: "if (a == b)", right: "if (a === b)",
			left_regions:  nil,
			right_regions: []Region{{8, 1}},
		},
		{
			left: "}", right: "}}",
			left_regions:  nil,
			right_regions: []Region{{1, 1}},
		},
		// the regions must not start or end inside a UTF-8 character
		{
			left: "café", right: "cafè",
			left_regions:  []Region{{3, 2}},
			right_regions: []Region{{3, 2}},
		},
		{
			left: "日本", right: "日木",
			left_regions:  []Region{{3, 3}},
			right_regions: []Region{{3, 3}},
		},
		{
			left: "ä", right: "Ĥ",
			left_regions:  []Region{{0, 2}},
			right_regions: []Region{{0, 2}},
		},
		// nor inside a grapheme made of several characters
		{
			left: "👍🏻", right: "👍🏽",
			left_regions:  []Region{{0, 8}},
			right_regions: []Region{{0, 8}},
		},
		{
			left: "🇮🇳", right: "🇮🇩",
			left_regions:  []Region{{0, 8}},
			right_regions: []Region{{0, 8}},
		},
		{
			left: "cafe", right: "cafe\u0301",
			left_regions:  []Region{{3, 1}},
			right_regions: []Region{{3, 3}},
		},
		{
			left: "e\u0301x", right: "a\u0301x",
			left_regions:  []Region{{0, 3}},
			right_regions: []Region{{0, 3}},
		},
	}
	for _, tc := range tests {
		c := changed_center(tc.left, tc.right)
		if diff := cmp.Diff(tc.left_regions, c.left_regions, region_eq); diff != "" {
			t.Errorf("changed_center(%q, %q) left_regions mismatch: %s", tc.left, tc.right, diff)
		}
		if diff := cmp.Diff(tc.right_regions, c.right_regions, region_eq); diff != "" {
			t.Errorf("changed_center(%q, %q) right_regions mismatch: %s", tc.left, tc.right, diff)
		}
	}
}

func TestBuiltinDiff(t *testing.T) {
	orig_diff_cmd := diff_cmd
	defer func() { conf, diff_cmd = nil, orig_diff_cmd }()
	conf = NewConfig()
	conf.Syntax_aliases = map[string]string{"xyz": "py"}
	init_caches()
	if err := set_diff_command("auto"); err != nil {
		t.Fatal(err)
	}
	tdir := t.TempDir()
	const text = "class A:\n\tdef f(self):\n\t\ta\n\t\tb\n\t\tc\n\t\td\n"
	for _, tc := range []struct {
		name, left, right    string
		context              int
		title                string
		left_start, hunks    int
		added, removed_count int
	}{
		{"a.py", text, strings.Replace(text, "\tc\n", "\tC\n", 1), 1, "def f(self):", 3, 1, 1, 1},
		{"a.xyz", text, strings.Replace(text, "\tc\n", "\tC\n", 1), 1, "def f(self):", 3, 1, 1, 1},
		{"a.txt", text, strings.Replace(text, "\tc\n", "\tC\n", 1), 1, "class A:", 3, 1, 1, 1},
		{"add.py", text, text + "e\n", 0, "def f(self):", 5, 1, 1, 0},
		{"new.py", "", "a\nb\n", 3, "", -1, 1, 2, 0},
		{"same.py", text, text, 3, "", 0, 0, 0, 0},
		{"eol.py", "a\nb", "a\nb\n", 3, "", 0, 1, 1, 1},
	} {
		left, right := filepath.Join(tdir, "left-"+tc.name), filepath.Join(tdir, "right-"+tc.name)
		for path, data := range map[string]string{left: tc.left, right: tc.right} {
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		patch, err := do_diff(left, right, tc.context)
		if err != nil {
			t.Fatalf("%s: %s", tc.name, err)
		}
		if patch.Len() != tc.hunks || patch.added_count != tc.added || patch.removed_count != tc.removed_count {
			t.Fatalf("%s: unexpected diff: hunks=%d +%d -%d", tc.name, patch.Len(), patch.added_count, patch.removed_count)
		}
		if tc.hunks > 0 {
			if h := patch.all_hunks[0]; h.title != tc.title || h.left_start != tc.left_start {
				t.Fatalf("%s: unexpected hunk: title=%q left_start=%d", tc.name, h.title, h.left_start)
			}
		}
	}
}
