// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/utils"

	"github.com/google/go-cmp/cmp"
)

var _ = fmt.Print

func TestDiffCollectWalk(t *testing.T) {
	tdir := t.TempDir()
	j := func(x ...string) string { return filepath.Join(append([]string{tdir}, x...)...) }
	_ = os.MkdirAll(j("a", "b"), 0o700)
	_ = os.WriteFile(j("a/b/c"), nil, 0o600)
	_ = os.WriteFile(j("b"), nil, 0o600)
	_ = os.WriteFile(j("d"), nil, 0o600)
	_ = os.WriteFile(j("e"), nil, 0o600)
	_ = os.WriteFile(j("#d#"), nil, 0o600)
	_ = os.WriteFile(j("e~"), nil, 0o600)
	_ = os.MkdirAll(j("f"), 0o700)
	_ = os.WriteFile(j("f/g"), nil, 0o600)
	_ = os.WriteFile(j("h space"), nil, 0o600)
	// A symlink inside the tree is a single entry. Do not also visit linked/g.
	if err := os.Symlink("f", j("linked")); err != nil {
		t.Fatal(err)
	}

	checkDiffWalk(t, tdir)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(tdir, link); err != nil {
		t.Fatal(err)
	}
	checkDiffWalk(t, link)
}

func checkDiffWalk(t *testing.T, tdir string) {
	t.Helper()
	j := func(name string) string { return filepath.Join(tdir, name) }
	expected_names := utils.NewSetWithItems("d", "e", "f/g", "h space", "linked")
	expected_pmap := map[string]string{
		"d":       j("d"),
		"e":       j("e"),
		"f/g":     j("f/g"),
		"h space": j("h space"),
		"linked":  j("linked"),
	}
	names := utils.NewSet[string](16)
	pmap := make(map[string]string, 16)
	if err := walk(tdir, []string{"*~", "#*#", "b"}, names, pmap, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(
		utils.Sort(expected_names.AsSlice(), strings.Compare),
		utils.Sort(names.AsSlice(), strings.Compare),
	); diff != "" {
		t.Fatal(diff)
	}
	if diff := cmp.Diff(expected_pmap, pmap); diff != "" {
		t.Fatal(diff)
	}
}

func TestDiffCollectRenames(t *testing.T) {
	init_caches()
	conf = NewConfig()
	defer func() { conf = nil }()
	tdir := t.TempDir()
	left, right := filepath.Join(tdir, "left"), filepath.Join(tdir, "right")
	w := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// two removed files with the same contents and only one added file
	w(filepath.Join(left, "a"), "same\n")
	w(filepath.Join(left, "b"), "same\n")
	w(filepath.Join(right, "c"), "same\n")
	w(filepath.Join(left, "d"), "other\n")
	w(filepath.Join(right, "e"), "other\n")
	// a file with the same name is preferred over one that sorts earlier
	w(filepath.Join(left, "f", "LICENSE"), "license\n")
	w(filepath.Join(left, "g", "COPYING"), "license\n")
	w(filepath.Join(right, "h", "COPYING"), "license\n")
	c, err := create_collection(left, right)
	if err != nil {
		t.Fatal(err)
	}
	actual := []string{}
	if err = c.Apply(func(path, typ, changed_path string) error {
		ans := typ + " " + path_name_map[path]
		if changed_path != "" {
			ans += " " + path_name_map[changed_path]
		}
		actual = append(actual, ans)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	expected := []string{"rename a c", "removal b", "rename d e", "removal f/LICENSE", "rename g/COPYING h/COPYING"}
	if diff := cmp.Diff(expected, actual); diff != "" {
		t.Fatal(diff)
	}
}
