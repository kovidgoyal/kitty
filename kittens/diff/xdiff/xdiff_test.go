// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package xdiff

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func hunk_headers(hunks []Hunk) (ans []string) {
	rng := func(start, count int) string {
		if count == 1 {
			return fmt.Sprint(start)
		}
		return fmt.Sprintf("%d,%d", start, count)
	}
	for _, h := range hunks {
		ans = append(ans, strings.TrimSpace(fmt.Sprintf("@@ -%s +%s @@ %s", rng(h.Start1, h.Count1), rng(h.Start2, h.Count2), strings.TrimSpace(h.Title))))
	}
	return
}

func test_text(r *rand.Rand, num_lines, vocabulary int) []string {
	words := []string{"\n", "{\n", "}\n", "\treturn\n", "def f():\n", "    x = 1\n", "func g() {\n", "label:\n"}
	ans := make([]string, num_lines)
	for i := range ans {
		if n := r.Intn(vocabulary); n < len(words) {
			ans[i] = words[n]
		} else {
			ans[i] = fmt.Sprintf("line%d\n", n)
		}
	}
	return ans
}

func TestSameAsGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	tdir := t.TempDir()
	r := rand.New(rand.NewSource(1))
	run := func(a, b []string, algorithm Algorithm, context int) {
		for name, lines := range map[string][]string{"a": a, "b": b} {
			if err := os.WriteFile(filepath.Join(tdir, name), []byte(strings.Join(lines, "")), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(git, "diff", "--no-index", "--no-color", "--no-ext-diff",
			"--diff-algorithm="+[]string{"myers", "minimal", "histogram"}[algorithm], fmt.Sprintf("-U%d", context), "--", "a", "b")
		cmd.Dir = tdir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_CEILING_DIRECTORIES="+filepath.Dir(tdir), "GIT_DIR="+os.DevNull)
		output, err := cmd.Output()
		if err != nil {
			if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 1 {
				t.Fatal(err)
			}
		}
		// compare the hunk headers and the changed lines
		var expected, actual []string
		for line := range strings.Lines(string(output)) {
			if strings.HasPrefix(line, "@@ ") {
				expected = append(expected, strings.TrimSpace(line))
			} else if len(expected) > 0 && (line[0] == '+' || line[0] == '-') {
				expected = append(expected, line)
			}
		}
		hunks := MakeHunks(Diff(a, b, algorithm), a, b, context, nil)
		for i, header := range hunk_headers(hunks) {
			actual = append(actual, header)
			for _, c := range hunks[i].Changes {
				for _, line := range a[c.Start1 : c.Start1+c.Count1] {
					actual = append(actual, "-"+line)
				}
				for _, line := range b[c.Start2 : c.Start2+c.Count2] {
					actual = append(actual, "+"+line)
				}
			}
		}
		if !slices.Equal(expected, actual) {
			t.Fatalf("algorithm=%d context=%d differs from git for:\n%q\n%q\ngit: %q\nours: %q", algorithm, context, a, b, expected, actual)
		}
	}
	edit := func(a []string, vocabulary, num_edits int) []string {
		b := slices.Clone(a)
		for range num_edits {
			pos, n := r.Intn(len(b)+1), 1+r.Intn(20)
			if r.Intn(2) == 0 {
				b = slices.Insert(b, pos, test_text(r, n, vocabulary)...)
			} else {
				b = slices.Delete(b, pos, min(len(b), pos+n))
			}
		}
		return b
	}
	for i, vocabulary := range []int{3, 8, 30, 1000} {
		for algorithm := range Algorithm(3) {
			a := test_text(r, 200, vocabulary)
			run(a, edit(a, vocabulary, 8), algorithm, 1+i)
		}
	}
	// large enough to need the heuristics that limit the cost of Myers
	a := test_text(r, 20000, 300)
	run(a, edit(a, 300, 600), Myers, 3)
}

func TestTitles(t *testing.T) {
	for _, tc := range []struct{ language, text, expected string }{
		{"go", "func f() {\nx := 1", "func f() {"},
		{"py", "class A:\n    async def f(self):\n        pass", "async def f(self):"},
		// labels are excluded by a negated pattern
		{"c", "int main(void)\nout:\n  x", "int main(void)"},
		// case insensitive
		{"css", "BODY {\n  color: red;", "BODY {"},
		{"markdown", "## Title\ntext", "## Title"},
		{"rs", "pub(crate) fn f() {\n    x", "pub(crate) fn f() {"},
		{"unknown", "start\n  indented", "start"},
		{"go", "x\n  y", ""},
		{"unknown", "a" + strings.Repeat("é", 50), "a" + strings.Repeat("é", 39)},
	} {
		lines := SplitLines(tc.text + "\n1\n")
		changed := slices.Clone(lines)
		changed[len(changed)-1] = "2\n"
		hunks := MakeHunks(Diff(lines, changed, Myers), lines, changed, 0, TitleFinderFor(tc.language))
		if len(hunks) != 1 || hunks[0].Title != tc.expected {
			t.Fatalf("unexpected title for %s %q: %#v", tc.language, tc.text, hunks)
		}
	}
	for name := range drivers {
		TitleFinderFor(name)("x") // the patterns of every language must compile
	}
}
