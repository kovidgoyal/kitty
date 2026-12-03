// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_app

import (
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestExpandStdinArgs(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, name := range []string{"report.txt", "report.txt ", " notes:2026 ", "notes:missing", " \t"} {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		args     []string
		stdin    string
		expected []string
	}{
		{[]string{"a", "b"}, "x\n", []string{"a", "b"}},
		{[]string{"a", "-", "b"}, " https://example.com \n\n\t\nc d\r\nlast", []string{"a", "https://example.com", "c d", "last", "b"}},
		{[]string{"-"}, "report.txt \n notes.txt\t\r\nmissing.txt \nlast.txt\r", []string{"report.txt ", " notes.txt\t", "missing.txt ", "last.txt\r"}},
		{[]string{"-"}, " notes:2026 \nnotes:missing \n \t\n", []string{" notes:2026 ", "notes:missing ", " \t"}},
		{[]string{"-", "-"}, "x\ny\n", []string{"x", "y"}},
		{[]string{"-"}, "\n  \n", nil},
		{nil, "x", nil},
	} {
		actual, err := expand_stdin_args(tc.args, strings.NewReader(tc.stdin))
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(tc.expected, actual); diff != "" {
			t.Fatalf("Incorrect expansion of %v with stdin %q:\n%s", tc.args, tc.stdin, diff)
		}
	}
}
