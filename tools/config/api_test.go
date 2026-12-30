// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

var _ = fmt.Print

func TestConfigParsing(t *testing.T) {
	tdir := t.TempDir()
	conf_file := filepath.Join(tdir, "a.conf")
	if err := os.Mkdir(filepath.Join(tdir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	w := func(path string, data []byte) {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w(filepath.Join(tdir, "g.py"), []byte(`
print('gpy 1')
print('gpy 2')
`))
	w(conf_file, []byte(
		`error main
# igno
     \re me
a	one
#: other
include
\ sub/b.conf
b x
include non-exis
\tent
globin
\clude sub/c?.c
   \onf
badline
geninclude g.py
`))
	w(filepath.Join(tdir, "sub/b.conf"), []byte("incb cool\ninclude a.conf"))
	w(filepath.Join(tdir, "sub/c1.conf"), []byte("inc1 cool"))
	w(filepath.Join(tdir, "sub/c2.conf"), []byte("inc2 cool\nenvinclude ENVINCLUDE"))
	w(filepath.Join(tdir, "sub/c.conf"), []byte("inc notcool\nerror sub"))

	var parsed_lines []string
	pl := func(key, val string) error {
		if key == "error" {
			return fmt.Errorf("%s", val)
		}
		parsed_lines = append(parsed_lines, key+" "+val)
		return nil
	}

	p := ConfigParser{LineHandler: pl, override_env: []string{"ENVINCLUDE=env cool\ninclude c.conf"}}
	err := p.ParseFiles(conf_file)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.ParseOverrides("over one", "over two"); err != nil {
		t.Fatal(err)
	}
	diff := cmp.Diff([]string{"a one", "incb cool", "b x", "inc1 cool", "inc2 cool", "env cool", "inc notcool", "gpy 1", "gpy 2", "over one", "over two"}, parsed_lines)
	if diff != "" {
		t.Fatalf("Unexpected parsed config values:\n%s", diff)
	}
	bad_lines := []string{}
	for _, bl := range p.BadLines() {
		bad_lines = append(bad_lines, fmt.Sprintf("%s: %d", filepath.Base(bl.Src_file), bl.Line_number))
	}
	diff = cmp.Diff([]string{"a.conf: 1", "c.conf: 2", "a.conf: 14"}, bad_lines)
	if diff != "" {
		t.Fatalf("Unexpected bad lines:\n%s", diff)
	}

	// geninclude runs no program when not allowed, the other includes are read
	defer SetGenincludeAllowed(SetGenincludeAllowed(false))
	parsed_lines = nil
	p = ConfigParser{LineHandler: pl, override_env: []string{"ENVINCLUDE=env cool\ninclude c.conf"}}
	if err = p.ParseFiles(conf_file); err != nil {
		t.Fatal(err)
	}
	if err = p.ParseOverrides("over one", "geninclude g.py"); err != nil {
		t.Fatal(err)
	}
	diff = cmp.Diff([]string{"a one", "incb cool", "b x", "inc1 cool", "inc2 cool", "env cool", "inc notcool", "over one"}, parsed_lines)
	if diff != "" {
		t.Fatalf("Unexpected parsed config values without geninclude:\n%s", diff)
	}
	geninclude_lines := 0
	for _, bl := range p.BadLines() {
		if bl.Line == "geninclude g.py" {
			geninclude_lines++
		}
	}
	if geninclude_lines != 2 {
		t.Fatalf("geninclude was not a bad line, in the file and the overrides: %v", p.BadLines())
	}
}

func TestConfigLongLines(t *testing.T) {
	tdir := t.TempDir()
	long := strings.Repeat("x", 100*1024)
	text := "a " + long + "\nb end"
	conf_file := filepath.Join(tdir, "a.conf")
	for path, data := range map[string]string{conf_file: text + "\ninclude b.conf\nenvinclude ENVINCLUDE", filepath.Join(tdir, "b.conf"): text} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lines := []string{}
	p := ConfigParser{LineHandler: func(key, val string) error {
		lines = append(lines, fmt.Sprint(key, " ", len(val)))
		return nil
	}, override_env: []string{"ENVINCLUDE=" + text}}
	if err := p.ParseFiles(conf_file); err != nil {
		t.Fatal(err)
	}
	a, b := fmt.Sprint("a ", len(long)), "b 3"
	if diff := cmp.Diff([]string{a, b, a, b, a, b}, lines); diff != "" {
		t.Fatalf("Unexpected parsed config values:\n%s", diff)
	}
}

func TestGlobinclude(t *testing.T) {
	// the directory the patterns are relative to is not itself a pattern
	base := filepath.Join(t.TempDir(), "c{o}n[f]*")
	w := func(path string) {
		full_path := filepath.Join(base, path)
		if err := os.MkdirAll(filepath.Dir(full_path), 0o700); err != nil {
			t.Fatal(err)
		}
		// each file records its own name
		if err := os.WriteFile(full_path, []byte("file "+path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{
		"kitty.d/zero.conf", "kitty.d/.hidden.conf", "kitty.d/x/one.conf", "kitty.d/x/y/two.conf",
		"kitty.d/x-y/three.conf", "kitty.d/x/other.txt", "kitty.d/{a,b}.conf", "external/e.conf",
	} {
		w(path)
	}
	symlink := func(target, path string) {
		if err := os.Symlink(target, filepath.Join(base, path)); err != nil {
			t.Fatal(err)
		}
	}
	symlink("../external", "kitty.d/link")
	// following these in ** would take practically forever
	symlink(".", "kitty.d/loop1")
	symlink(".", "kitty.d/loop2")

	main_conf := filepath.Join(base, "a.conf")
	check := func(pattern string, expected ...string) {
		t.Helper()
		if err := os.WriteFile(main_conf, []byte("globinclude "+pattern), 0o600); err != nil {
			t.Fatal(err)
		}
		var actual []string
		p := ConfigParser{LineHandler: func(key, val string) error {
			actual = append(actual, val)
			return nil
		}}
		if err := p.ParseFiles(main_conf); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("Unexpected files included for %#v:\n%s", pattern, diff)
		}
		if len(p.BadLines()) > 0 {
			t.Fatalf("Unexpected bad lines for %#v: %v", pattern, p.BadLines())
		}
	}

	// ** matches any number of directories, including none, and the files
	// are read in the same order as kitty.conf, which sorts them by path components
	all := []string{
		"kitty.d/.hidden.conf", "kitty.d/x/one.conf", "kitty.d/x/y/two.conf", "kitty.d/x-y/three.conf",
		"kitty.d/zero.conf", "kitty.d/{a,b}.conf",
	}
	check("kitty.d/**/*.conf", all...)
	// an absolute pattern
	check(filepath.Join(filepath.Dir(base), "c*/kitty.d/**/**/*.conf"), all...)
	check("kitty.d/x/**", "kitty.d/x/one.conf", "kitty.d/x/other.txt", "kitty.d/x/y/two.conf")
	// other wildcards, and literal names, follow symlinks
	check("kitty.d/l*k/*.conf", "external/e.conf")
	check("*/link/e.conf", "external/e.conf")
	check("kitty.d/{a,b}.conf", "kitty.d/{a,b}.conf")
	check("kitty.d/[!.{]*.conf", "kitty.d/zero.conf")
	check("kitty.d/**/")
	check("missing/**/*.conf")
}

func TestPatcherCommentsOutSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kitty.conf")
	before := "\nfg a\n\n# my colors\n\n\nbg b\n\n \tfg c\nfg_x d\n\n# BEGIN_X\nold\n# END_X\n\nbg e\n"
	after := "\n# fg a\n\n# my colors\n\n\n# bg b\n\n# fg c\nfg_x d\n\n# BEGIN_X\nnew\n# END_X\n\n# bg e\n"
	for _, eol := range []string{"\n", "\r\n"} {
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(before, "\n", eol)), 0o600); err != nil {
			t.Fatal(err)
		}
		// the block that is replaced always uses \n
		expected := strings.Replace(strings.ReplaceAll(after, "\n", eol), "# BEGIN_X"+eol+"new"+eol, "# BEGIN_X\nnew\n", 1)
		for range 2 { // patching again must change nothing
			if _, err := (Patcher{}).Patch(path, "X", "new", "fg", "bg"); err != nil {
				t.Fatal(err)
			}
			actual, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(expected, string(actual)); diff != "" {
				t.Fatalf("Unexpected patched file:\n%s", diff)
			}
		}
	}
}

func TestPatcherFinalNewline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kitty.conf")
	const block = "# BEGIN_X\nnew\n# END_X"
	for before, expected := range map[string]string{
		"":                                   block + "\n",
		"a b\n":                              "a b\n\n\n" + block + "\n",
		"a b":                                "a b\n\n" + block + "\n",
		"# BEGIN_X\nold\n# END_X":            block + "\n",
		"# BEGIN_X\nold\n# END_X\n":          block + "\n",
		"# BEGIN_X\nold\n# END_X\n\na b\r\n": block + "\n\na b\r\n",
	} {
		if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		for range 2 { // patching again must change nothing
			if _, err := (Patcher{}).Patch(path, "X", "new", "fg"); err != nil {
				t.Fatal(err)
			}
			actual, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(expected, string(actual)); diff != "" {
				t.Fatalf("Unexpected result of patching %#v:\n%s", before, diff)
			}
		}
	}
}

func TestGlobComponentPattern(t *testing.T) {
	// the expected results are those of fnmatch.fnmatchcase() in Python
	for _, x := range []struct {
		pattern, name string
		matches       bool
	}{
		{"a*c", "abbc", true}, {"a?c", "ac", false}, {"*", ".x", true},
		{"[ab]", "b", true}, {"[!ab]", "b", false}, {"[^a]", "^", true}, {"[^a]", "b", false},
		{"[]a]", "]", true}, {"[!]a]", "b", true}, {"[a", "[a", true}, {"[]", "[]", true},
		{"[a-]", "-", true}, {"[z-a]", "b", false}, {"[!z-a]", "b", true},
		{`\*`, `\x`, true}, {`[\]`, `\`, true}, {"a.(b)+", "a.(b)+", true}, {"é?", "é€", true},
	} {
		pat, err := component_pattern(x.pattern)
		if err != nil {
			t.Fatalf("Failed to compile %#v: %s", x.pattern, err)
		}
		if actual := pat.MatchString(x.name); actual != x.matches {
			t.Errorf("Matching %#v against %#v gave: %v", x.pattern, x.name, actual)
		}
	}
}

// TestEnvincludeAgain checks that only recursion stops a variable from being
// included again.
func TestEnvincludeAgain(t *testing.T) {
	lines := []string{}
	p := ConfigParser{
		LineHandler: func(key, val string) error {
			lines = append(lines, key+" "+val)
			return nil
		},
		override_env: []string{"KC_A=a 1\nenvinclude KC_*", "KC_B=b 1\nenvinclude KC_*"},
	}
	if err := p.ParseOverrides("envinclude KC_A", "c 2", "envinclude KC_A"); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"a 1", "b 1", "c 2", "a 1", "b 1"}, lines); diff != "" {
		t.Fatalf("Unexpected parsed config values:\n%s", diff)
	}
}
