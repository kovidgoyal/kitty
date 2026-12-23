// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package config

import (
	"fmt"
	"os"
	"path/filepath"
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

func TestGlobinclude(t *testing.T) {
	tdir := t.TempDir()
	w := func(path, data string) {
		path = filepath.Join(tdir, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w("a.conf", "globinclude kitty.d/**/*.conf")
	w("kitty.d/zero.conf", "zero 0")
	w("kitty.d/x/one.conf", "one 1")
	w("kitty.d/x/y/two.conf", "two 2")
	w("kitty.d/x-y/three.conf", "three 3")
	w("kitty.d/x/other.txt", "other 4")
	var parsed_lines []string
	p := ConfigParser{LineHandler: func(key, val string) error {
		parsed_lines = append(parsed_lines, key+" "+val)
		return nil
	}}
	if err := p.ParseFiles(filepath.Join(tdir, "a.conf")); err != nil {
		t.Fatal(err)
	}
	// ** matches any number of directories, including none, and the files
	// are read in the same order as kitty.conf, which sorts them by path components
	if diff := cmp.Diff([]string{"one 1", "two 2", "three 3", "zero 0"}, parsed_lines); diff != "" {
		t.Fatalf("Unexpected parsed config values:\n%s", diff)
	}
	if len(p.BadLines()) > 0 {
		t.Fatalf("Unexpected bad lines: %v", p.BadLines())
	}
}
