package ignorefiles

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

func TestGitignore(t *testing.T) {
	for line, expected := range map[string]struct {
		skipped, negated, only_dirs bool
		parts                       []string
	}{
		"":           {skipped: true},
		" ":          {skipped: true},
		"  ":         {skipped: true},
		"/":          {skipped: true},
		"//":         {skipped: true},
		"# abc":      {skipped: true},
		"!":          {skipped: true},
		"! ":         {skipped: true},
		`\!moose \ `: {parts: []string{`!moose  `}},
		`\#m\oose  `: {parts: []string{`#m\oose`}},
	} {
		p, skipped := CompileGitIgnoreLine(line)
		if skipped != expected.skipped {
			t.Fatalf("skipped: %v != %v for line: %s", expected.skipped, skipped, line)
		}
		if !skipped {
			if p.negated != expected.negated {
				t.Fatalf("negated: %v != %v for line: %s", expected.negated, p.negated, line)
			}
			if p.only_dirs != expected.only_dirs {
				t.Fatalf("only_dirs: %v != %v for line: %s", expected.only_dirs, p.only_dirs, line)
			}
			if diff := cmp.Diff(expected.parts, p.parts); diff != "" {
				t.Fatalf("parts not equal for line: %s\n%s", line, diff)
			}
		}
	}
	type ptest struct {
		path     string
		expected bool
	}
	for _, x := range []struct {
		line  string
		tests []ptest
	}{
		{"foo", []ptest{
			{"foo", true}, {"x/foo", true}, {"foo/x", false},
		}},
		{"/foo", []ptest{
			{"foo", true}, {"x/foo", false},
		}},
		{"doc/frotz/", []ptest{
			{"doc/frotz/", true}, {"a/doc/frotz/", false}, {"doc/frotz", false},
		}},
		{"frotz/", []ptest{
			{"frotz/", true}, {"a/doc/frotz/", true}, {"doc/frotz", false}, {"frotz/", true},
		}},
		{"foo.*", []ptest{
			{"foo.txt", true}, {"foo", false}, {"a/foo.x", true}, {"foo.", true},
		}},

		{"**", []ptest{
			{"foo", true}, {"x/foo", true}, {"foo/x", true},
		}},

		{"**/foo", []ptest{
			{"foo", true}, {"x/foo", true}, {"foo/x", false},
		}},
		{"**/foo/bar", []ptest{
			{"foo", false}, {"x/foo", false}, {"foo/bar", true}, {"a/foo/bar", true}, {"foo/bar/a", false},
		}},
		{"foo/**", []ptest{
			{"foo", false}, {"x/foo", false}, {"foo/bar", true}, {"foo/bar/a", true}, {"foo/bar/a/", true},
		}},
		{"a/**/b", []ptest{
			{"a/b", true}, {"a/x/b", true}, {"a/x/y/b", true}, {"x/a/b", false}, {"a/b/x", false},
		}},
		{"a/**/b/**/c", []ptest{
			{"a/b/c", true}, {"a/x/b/c", true}, {"a/x/y/b/m/n/c", true},
		}},
		{"a/**/b/c", []ptest{
			{"a/b/c", true}, {"a/b/x/b/c", true}, {"a/b/b/c", true}, {"a/b/x/c", false},
		}},
		{"**/*/foo", []ptest{
			{"foo", false}, {"a/foo", true}, {"a/b/foo", true},
		}},
		{"[!a-c]x", []ptest{
			{"ax", false}, {"dx", true}, {"!x", true},
		}},
		{"x/[^a]", []ptest{
			{"x/a", false}, {"x/b", true},
		}},
		{"[]a]", []ptest{
			{"]", true}, {"a", true}, {"b", false},
		}},
		{"[!]a]", []ptest{
			{"]", false}, {"a", false}, {"b", true},
		}},
		{`\[!a]`, []ptest{
			{"[!a]", true}, {"b", false},
		}},
		{"a[._-]b", []ptest{
			{"a.b", true}, {"a_b", true}, {"a-b", true}, {"axb", false},
		}},
		{"[-a]", []ptest{
			{"-", true}, {"a", true}, {"b", false},
		}},
		{"[!a-]", []ptest{
			{"-", false}, {"a", false}, {"b", true},
		}},
		{"[a-c-e]", []ptest{
			{"b", true}, {"-", true}, {"d", false}, {"e", true},
		}},
		{"[+--]", []ptest{
			{"+", true}, {",", true}, {"-", true}, {".", false},
		}},
		{`[a\-c]`, []ptest{
			{"a", true}, {"-", true}, {"b", false}, {"c", true},
		}},
		{"[a]-*", []ptest{
			{"a-x", true}, {"a-*", true}, {"b-x", false},
		}},
		{"x[[:digit:]]", []ptest{
			{"x1", true}, {"xd", false}, {"x:", false},
		}},
		{"[![:upper:][:space:]_-]", []ptest{
			{"a", true}, {"A", false}, {" ", false}, {"_", false}, {"-", false},
		}},
		{"[[:digit:]-z]", []ptest{
			{"1", true}, {"-", true}, {"z", true}, {"a", false},
		}},
		{"[[:nope:]]", []ptest{
			{"n", false}, {":", false}, {"n]", false},
		}},
		{"[[:a]", []ptest{
			{"[", true}, {":", true}, {"a", true}, {"b", false},
		}},
	} {
		p, skipped := CompileGitIgnoreLine(x.line)
		if skipped {
			t.Fatalf("Unexpectedly failed to compile: %#v", x.line)
		}
		for _, test := range x.tests {
			path := strings.TrimRight(test.path, "/")
			ftype := utils.IfElse(len(path) < len(test.path), fs.ModeDir, 0)
			if actual := p.Match(path, ftype); actual != test.expected {
				t.Fatalf("matched: %v != %v for pattern: %#v and path: %#v", test.expected, actual, x.line, test.path)
			}
		}
	}
	for text, tests := range map[string]map[string]bool{
		``: {"foo": false},
		`
# exclude everything except directory foo/bar
/*
!/foo
/foo/*
!/foo/bar`: {
			"a": true, "foo": false, "foo/x": true, "foo/bar": false, "foo/bar/": false,
		},
		`
**/foo
bar `: {
			"foo": true, "baz/foo": true, "bar": true, "baz/bar": true, "a": false,
		},
		`/*.c`: {"a.c": true, "b/a.c": false},
		// character classes never match /
		"/a[[:punct:]]b\n/c[!x]d\n/e[+-0]f": {
			"a.b": true, "a/b": false, "c.d": true, "c/d": false, "e.f": true, "e/f": false,
		},
		`
**/external/**/*.json
**/external/**/.*ignore
**/external/foobar/*.css`: {
			"external/foobar/angular.foo.css": true, "external/barfoo/.gitignore": true, "external/barfoo/.bower.json": true,
		},
		"abc/def\r\nxyz": {"abc/def": true, "a/xyz": true},
		`/**/foo`:        {"foo": true, "foo/": true, "a/b/foo": true, "fooo": false, "ofoo": false},
		"/.js":           {".js": true, ".js/": true, ".js/a": false, ".jsa": false},
		"*.js":           {".js": true, ".js/": true, ".js/a": false, "a.js/a": false, "a.js/a.js": true, ".jsa": false, "a.jsa": false},
		"foo/**/":        {"foo/": false, "foo": false, "foo/abc/": true, "foo/a/b/c/": true, "foo/a": false},
		"foo/**/*.bar":   {"foo/": false, "abc.bar": false, "foo/abc.bar": true, "foo/a.bar/": true, "foo/x/y/z.bar": true},
		`\#abc`:          {"abc": false, "#abc": true},
		"abc\n!abc/x":    {"abc": true, "abc/x": false, "abc/y": false},
		`abc/*`:          {"abc": false, "abc/": false, "abc/x": true},
		// a negation does not re-include what is inside a directory it names
		"x\n!a": {"a/x": true, "x": true, "a": false},
	} {
		p := NewGitignore()
		if err := p.LoadString(text); err != nil {
			t.Fatal(err)
		}
		for tpath, expected := range tests {
			path := strings.TrimRight(tpath, "/")
			ftype := utils.IfElse(len(path) < len(tpath), fs.ModeDir, 0)
			if actual, _, _ := p.IsIgnored(path, ftype); actual != expected {
				t.Fatalf("ignored: %v != %v for path: %#v and ignorefile:\n%s", expected, actual, tpath, text)
			}
		}
	}
	tdir := t.TempDir()
	gc := filepath.Join(tdir, ".gitconfig")
	os.WriteFile(gc, []byte(`
[core]
something
[else]
...
[core]
...
[core]
excludesfile = one
[core]
excludesfile = ~/global-gitignore
`), 0600)
	if ef := get_global_gitconfig_excludesfile(GitRepository{}, os.ReadFile, "", gc); ef != utils.Expanduser("~/global-gitignore") {
		t.Fatalf("global gitconfig excludes file incorrect: %s != %s", utils.Expanduser("~/global-gitignore"), ef)
	}

	write := func(config string) {
		t.Helper()
		if err := os.WriteFile(gc, []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(config, expected string) {
		t.Helper()
		write(config)
		if diff := cmp.Diff(expected, get_global_gitconfig_excludesfile(GitRepository{}, os.ReadFile, "", gc)); diff != "" {
			t.Fatalf("global gitconfig excludes file incorrect for config: %#v\n%s", config, diff)
		}
	}
	for raw, expected := range map[string]string{
		`"~/quoted"`:          "~/quoted",
		`~/comment # a`:       "~/comment",
		`~/comment;a`:         "~/comment",
		`"~/a #;b" ; comment`: "~/a #;b",
		`~/with space `:       "~/with space",
		`"~/trailing " # a`:   "~/trailing ",
		`~/partly" quo"ted`:   "~/partly quoted",
		`"~/a\\b\"c\td"`:      "~/a\\b\"c\td",
		`"" ~/empty-quotes`:   "~/empty-quotes",
		"~/con\\\ntinued":     "~/continued",
		"\"~/a \\\n b\"":      "~/a  b",
		"~/crlf\\\r\nb\r":     "~/crlfb",
		"~/a # b \\\nc = d":   "~/a",
		"~/space \\\n# a":     "~/space ",
		"relative/path":       "relative/path",
	} {
		check("[core]\n\texcludesfile = "+raw+"\n", utils.Expanduser(expected))
	}
	default_path := filepath.Join(tdir, "git", "ignore")
	t.Setenv("XDG_CONFIG_HOME", tdir)
	for config, expected := range map[string]string{
		"[core]\n":                                          default_path,
		"[core]\nexcludesfile = \"\"\n":                     "",
		"[core]\nexcludesfile =\n":                          "",
		"[core] # a\nexcludesfile = /a\n":                   "/a",
		"[CORE];a\nExcludesFile = /a\n":                     "/a",
		"[core] excludesfile = /a\n":                        "/a",
		"[x][core]excludesfile = /a\n":                      "/a",
		"[core]\n[Core]\nexcludesfile = /a\n":               "/a",
		"[core \"sub\"]\nexcludesfile = /a\n":               default_path,
		"[core]\n[other]\nexcludesfile = /a\n":              default_path,
		"[alias]\nx = a \\\n[core] \\\nexcludesfile = /a\n": default_path,
		"[core]\n# a \\\nexcludesfile = /a\n":               "/a",
	} {
		check(config, expected)
	}
}
