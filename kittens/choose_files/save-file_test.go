package choose_files

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestFilePromptCompleter(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	for _, x := range []string{filepath.Join(home, "Documents", "work"), filepath.Join(home, "Downloads"), filepath.Join(cwd, "Data")} {
		if err := os.MkdirAll(x, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cwd, "~backup"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	complete := FilePromptCompleter(func() string { return cwd })
	for before_cursor, expected := range map[string][]string{
		"~/Doc":            {"~/Documents"},
		"~/":               {"~/Documents", "~/Downloads"},
		"~/Documents/":     {"~/Documents/work"},
		"~":                {"~backup"},
		"Da":               {"Data"},
		home + "/Down":     {home + "/Downloads"},
		"~/does-not-exist": {},
	} {
		actual := []string{}
		if c := complete(before_cursor, ""); c != nil {
			for _, g := range c.Groups {
				for _, m := range g.Matches {
					actual = append(actual, m.Word)
				}
			}
		}
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("Incorrect completions for: %#v\n%s", before_cursor, diff)
		}
	}
}
