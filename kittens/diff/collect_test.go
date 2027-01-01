// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/kittens/ssh"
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

//kitty:race
func TestDiffCollectDirectories(t *testing.T) {
	use_defaults(t)
	left, right := t.TempDir(), t.TempDir()
	big := strings.Repeat("0123456789abcdef", 8192)
	expected := map[string]string{}
	var expected_paths []string
	changed := func(name, left_text, right_text string) {
		l, r := write_file(t, left, name, left_text), write_file(t, right, name, right_text)
		expected[l] = "diff:" + r
		expected_paths = append(expected_paths, l)
	}
	for i := range 100 {
		name := fmt.Sprintf("same/%d", i)
		write_file(t, left, name, big[:i*1000])
		write_file(t, right, name, big[:i*1000])
	}
	changed("a/last-byte", big+"x", big+"y")
	changed("b/longer", big, big+"y")
	changed("c/empty", "", "y")
	changed("d/mode", "text", "text")
	if err := os.Chmod(filepath.Join(right, "d/mode"), 0o700); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"e/moved1", "e/moved2", "e/moved3"} {
		l := write_file(t, left, name, "moved")
		expected_paths = append(expected_paths, l)
		if i < 2 { // only two copies are present on the right
			expected[l] = "rename:" + write_file(t, right, fmt.Sprintf("z%d", i), "moved")
		} else {
			expected[l] = "removal:"
		}
	}
	l := write_file(t, left, "f/removed", "1\n2\n3")
	r := write_file(t, right, "g/added", "1\n2")
	expected_paths = append(expected_paths, l, r)
	expected[l], expected[r] = "removal:", "add:"

	c, err := create_collection(left, right)
	if err != nil {
		t.Fatal(err)
	}
	actual := map[string]string{}
	var actual_paths []string
	_ = c.Apply(func(path, typ, changed_path string) error {
		actual[path] = typ + ":" + changed_path
		actual_paths = append(actual_paths, path)
		return nil
	})
	if diff := cmp.Diff(expected, actual); diff != "" {
		t.Fatalf("incorrect collection:\n%s", diff)
	}
	if diff := cmp.Diff(expected_paths, actual_paths); diff != "" {
		t.Fatalf("incorrect order:\n%s", diff)
	}
	if c.added_count != 2 || c.removed_count != 4 {
		t.Fatalf("incorrect counts: %d %d", c.added_count, c.removed_count)
	}
	if err = os.Chmod(filepath.Join(right, "same/7"), 0); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 {
		if _, err = create_collection(left, right); err == nil {
			t.Fatal("unreadable file did not cause an error")
		}
	}
}

func TestDiffCachesKeepAllFiles(t *testing.T) {
	use_defaults(t)
	const num = 10000
	for i := range num {
		dark_highlighted_lines_cache.Set(fmt.Sprint(i), nil)
	}
	for i := range num {
		if _, found := dark_highlighted_lines_cache.Get(fmt.Sprint(i)); !found {
			t.Fatalf("highlighting of file %d was lost", i)
		}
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

// Symlinks that cannot be read as files are compared by their targets
func TestDiffCollectSymlinks(t *testing.T) {
	init_caches()
	conf = NewConfig()
	diff_cmd = []string{"false"} // must not be used for such symlinks
	defer func() { conf, diff_cmd = nil, nil }()
	tdir := t.TempDir()
	left, right := filepath.Join(tdir, "left"), filepath.Join(tdir, "right")
	for _, x := range []string{left, right} {
		if err := os.MkdirAll(filepath.Join(x, "d"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ln := func(target, side, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(side, name)); err != nil {
			t.Fatal(err)
		}
	}
	// unchanged
	ln("d", left, "same-dir")
	ln("d", right, "same-dir")
	ln("missing", left, "same-broken")
	ln("missing", right, "same-broken")
	// changed target, with a name that looks like an image
	ln("d", left, "changed.png")
	ln("missing", right, "changed.png")
	// a symlink replaced by a file whose contents are the old target
	ln("missing", left, "replaced")
	if err := os.WriteFile(filepath.Join(right, "replaced"), []byte("missing"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln("loop", right, "loop")
	ln("d", right, "added")

	c, err := create_collection(left, right)
	if err != nil {
		t.Fatal(err)
	}
	actual := []string{}
	if err = c.Apply(func(path, typ, changed_path string) error {
		actual = append(actual, typ+" "+path_name_map[path])
		if !is_path_text(path) || is_image(path) {
			t.Fatalf("%s is not treated as text", path)
		}
		if typ == "diff" {
			patch, err := do_diff(path, changed_path, 3)
			if err != nil {
				return err
			}
			// identical text is reported as a mode change
			expected := 1
			if path_name_map[path] == "replaced" {
				expected = 0
			}
			if patch.Len() != expected {
				t.Fatalf("unexpected number of hunks for %s: %d", path, patch.Len())
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"add added", "diff changed.png", "add loop", "diff replaced"}, actual); diff != "" {
		t.Fatal(diff)
	}
}

func TestDiffRemoteNames(t *testing.T) {
	init_caches()
	conf = NewConfig()
	defer func() { conf = nil }()
	tdir := t.TempDir()
	t.Setenv("TMPDIR", tdir)
	// SSHExe() caches its result, so changing PATH is not enough
	orig_ssh_exe := ssh.SSHExe
	ssh.SSHExe = func() string { return filepath.Join(tdir, "ssh") }
	defer func() { ssh.SSHExe = orig_ssh_exe }()
	// a fake ssh that runs the command locally
	if err := os.WriteFile(filepath.Join(tdir, "ssh"), []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tdir, "f"), []byte("data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	name := strings.TrimPrefix(filepath.Join(tdir, "f"), "/")
	for _, hosts := range [][2]string{{"one", "two"}, {"web-prod", "db-prod"}, {"user@my-host.example.com", "my-host-2"}} {
		var paths [2]string
		for i, host := range hosts {
			path, err := get_remote_file("ssh:" + host + ":/" + name)
			if err != nil {
				t.Fatal(err)
			}
			paths[i] = path
		}
		c, err := create_collection(paths[0], paths[1])
		if err != nil {
			t.Fatal(err)
		}
		if err = c.Apply(func(path, typ, changed_path string) error {
			actual := [2]string{path_name_map[path], path_name_map[changed_path]}
			if diff := cmp.Diff([2]string{hosts[0] + ":" + name, hosts[1] + ":" + name}, actual); diff != "" {
				t.Fatal(diff)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
